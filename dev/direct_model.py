"""Direct provider HTTP transports and one bounded caller-owned tool exchange.

The caller supplies the persona, reply schema and actor-bound dispatcher. This
module owns no game connection, shell, task scheduler or persistent action state.
"""
import copy
import fcntl
import hashlib
import http.client
import json
import math
import os
from pathlib import Path
import queue
import re
import socket
import stat
import subprocess
import tempfile
import threading
import time
import urllib.parse
import uuid


FINAL_REPLY = "final_reply"
ANTHROPIC_VERSION = "2026-10-21"


class ModelError(RuntimeError):
    def __init__(self, reason, receipt=None):
        super().__init__(reason)
        self.reason = reason
        self.receipt = copy.deepcopy(receipt or {})


class Cancelled(ModelError):
    pass


class ToolOutcomeUnknown(RuntimeError):
    """The caller cannot safely repeat an attempted tool operation."""
    outcome_unknown = True


class LMStudioPromptCounter:
    """Bounded local SDK utility only, querying an already loaded exact model."""
    phases = frozenset(('input', 'connect', 'model_lookup', 'render', 'count', 'model_recheck'))
    failures = frozenset(('input_invalid', 'configuration_invalid', 'runtime_unsupported',
        'sdk_timeout', 'sdk_connection_failed', 'sdk_protocol_invalid', 'sdk_rpc_failed',
        'sdk_failed', 'loaded_model_unavailable', 'loaded_model_changed', 'sdk_render_invalid', 'sdk_count_invalid'))

    def __init__(self, sdk_url, model, runner=subprocess.run, *, process_timeout=30, sdk_timeout=10):
        try:
            url = urllib.parse.urlsplit(sdk_url)
            valid = (url.scheme == 'ws' and url.hostname in ('127.0.0.1','localhost','::1')
                and url.port is not None and 0 < url.port < 65536 and not url.username and not url.password
                and not url.query and not url.fragment and url.path == '')
        except (ValueError, TypeError): valid = False
        if not valid: raise ModelError('explicit_loopback_sdk_url_required')
        if (type(process_timeout) is not int or not 2 <= process_timeout <= 60 or
                type(sdk_timeout) is not int or not 1 <= sdk_timeout <= 30 or sdk_timeout >= process_timeout):
            raise ModelError('local_prompt_meter_requires_sdk_1_to_30_process_2_to_60_seconds_and_sdk_less_than_process')
        self.process_timeout, self.sdk_timeout = process_timeout, sdk_timeout
        self.sdk_url, self.model, self.runner, self.last_measurement = sdk_url, model, runner, None

    def _phase(self, raw):
        if not isinstance(raw, bytes): return None
        for line in reversed(raw[-4096:].splitlines()):
            try: value = _decode(line)
            except (ValueError, UnicodeError, RecursionError): continue
            if isinstance(value, dict) and set(value) == {'meterPhase'} and isinstance(value['meterPhase'], str) and value['meterPhase'] in self.phases:
                return value['meterPhase']
        return None

    def __call__(self, payload):
        self.last_measurement = None
        if not isinstance(payload, dict) or payload.get('model') != self.model: raise ModelError('prompt_meter_model_mismatch')
        started = time.monotonic()
        def failure(code, phase=None):
            self.last_measurement = dict(status='failed', reason='local_prompt_meter_'+code,
                phase=phase, processElapsedMs=round((time.monotonic()-started)*1000),
                processTimeoutSeconds=self.process_timeout, sdkTimeoutSeconds=self.sdk_timeout)
            return ModelError('local_prompt_meter_'+code, receipt={'promptMeter':self.last_measurement})
        try: raw = _packed(payload, 8*1024*1024)
        except (ModelError, ValueError, UnicodeError, RecursionError):
            raise failure('input_invalid', 'input') from None
        try:
            result = self.runner(['node', str(Path(__file__).with_name('local_prompt_meter.mjs')),
                self.sdk_url, str(self.sdk_timeout*1000)], input=raw, capture_output=True,
                timeout=self.process_timeout, check=False)
        except subprocess.TimeoutExpired as error:
            phase = self._phase(error.stderr)
            raise failure('process_timeout' if phase else 'startup_timeout', phase) from None
        except OSError:
            raise failure('runtime_unavailable') from None
        except subprocess.SubprocessError:
            raise failure('process_failed') from None
        try:
            if len(result.stdout) > 4096: raise ValueError()
            measured = _decode(result.stdout)
        except (ValueError, UnicodeError, RecursionError, TypeError):
            raise failure('response_invalid', self._phase(getattr(result, 'stderr', None))) from None
        if result.returncode:
            error = measured.get('error') if isinstance(measured, dict) else None
            if isinstance(error, dict) and isinstance(error.get('code'), str) and error['code'] in self.failures and (error.get('phase') is None or isinstance(error['phase'], str) and error['phase'] in self.phases):
                raise failure(error['code'], error.get('phase')) from None
            raise failure('process_failed', self._phase(getattr(result, 'stderr', None))) from None
        try:
            if (not isinstance(measured, dict) or measured.get('model') != self.model or measured.get('scope') != 'sdk_tool_aware_template'
                    or type(measured.get('tokens')) is not int or measured['tokens'] < 0
                    or not isinstance(measured.get('instanceReference'), str) or not measured['instanceReference']): raise ValueError()
        except (ValueError, TypeError):
            raise failure('response_invalid') from None
        if type(measured.get('sdkTimeoutMs')) is not int or measured['sdkTimeoutMs'] != self.sdk_timeout*1000:
            raise failure('helper_configuration_mismatch') from None
        self.last_measurement = {key:measured[key] for key in ('tokens','model','instanceReference','scope',
            'renderedBytes','renderedSHA256','sdkElapsedMs','sdkTimeoutMs') if key in measured}
        self.last_measurement.update(processElapsedMs=round((time.monotonic()-started)*1000),
            processTimeoutSeconds=self.process_timeout, sdkTimeoutSeconds=self.sdk_timeout)
        return measured['tokens']


class _Transcript:
    """Private API conversation, not a queue of actions to execute."""
    def __init__(self, path, binding, limit, memory):
        self.path, self.binding, self.limit = Path(path) if path is not None else None, binding, limit
        self.memory, self.lock = memory, None

    def __enter__(self):
        if self.path is None:
            self.state = self.memory.setdefault(self.binding, {})
        else:
            if self.path.is_symlink(): raise ModelError("conversation_symlink_refused")
            self.path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            self.path = self.path.parent.resolve() / self.path.name
            info = self.path.parent.stat()
            if info.st_uid != os.geteuid() or info.st_mode & 0o077:
                raise ModelError("private_conversation_directory_required")
            fd = os.open(str(self.path)+".lock", os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
            self.lock = os.fdopen(fd, "r+")
            try:
                info = os.fstat(fd)
                if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077 or info.st_nlink != 1:
                    raise ModelError("private_conversation_lock_required")
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                try:
                    with os.fdopen(os.open(self.path, os.O_RDONLY | os.O_NOFOLLOW), "rb") as source:
                        info = os.fstat(source.fileno())
                        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o077:
                            raise ModelError("private_conversation_file_required")
                        raw = source.read(self.limit+1)
                    if len(raw) > self.limit: raise ModelError("conversation_storage_bound")
                    self.state = _decode(raw)
                except FileNotFoundError:
                    self.state = {}
                if not isinstance(self.state, dict): raise ModelError("invalid_conversation_state")
            except BaseException:
                self.lock.close(); self.lock = None
                raise
        if self.state and self.state.get("binding") != self.binding:
            self.__exit__(); raise ModelError("conversation_binding_changed")
        if not self.state:
            self.state.update(version=1, binding=self.binding, messages=[], requests={}, seen={}, unknown={}, pending=None)
        return self

    def save(self):
        raw = _packed(self.state, self.limit)
        if self.path is None: return
        fd, name = tempfile.mkstemp(prefix=".conversation-", dir=self.path.parent)
        try:
            with os.fdopen(fd, "wb") as output:
                output.write(raw); output.flush(); os.fsync(output.fileno())
            os.replace(name, self.path)
            directory = os.open(self.path.parent, os.O_RDONLY)
            try: os.fsync(directory)
            finally: os.close(directory)
        finally:
            if os.path.exists(name): os.unlink(name)

    def __exit__(self, *_):
        if self.lock: self.lock.close(); self.lock = None


def _safe(value, limit=384):
    if not isinstance(value, str):
        return None
    value = " ".join("".join(c if c.isprintable() else " " for c in value).split())
    value = re.sub(r"(?i)\b(Bearer|Basic)\s+[A-Za-z0-9./_+~=-]+", r"\1 [redacted]", value)
    value = re.sub(r"(?i)(https?://)[^/\s@]+@", r"\1[redacted]@", value)
    value = re.sub(r"(?i)\b(api[_-]?key|access[_-]?token|refresh[_-]?token|token|authorization|password|secret|key)"
                   r"[\"']?\s*[:=]\s*[\"']?[^\s,\"'&;}]+", r"\1=[redacted]", value)
    value = re.sub(r"\bsk-[A-Za-z0-9_-]+", "[redacted]", value)
    raw = value.encode("utf-8", "replace")
    return raw.decode() if len(raw) <= limit else raw[:limit-3].decode("utf-8", "ignore") + "..."


def _provider_error(value):
    """Retain bounded diagnostic fields, never the response/prompt wholesale."""
    nested = value.get("error") if isinstance(value, dict) else None
    sources = [nested, value] if isinstance(nested, dict) else [value]
    result = {}
    for source in sources:
        if not isinstance(source, dict): continue
        for key in ("type", "code", "reason", "message", "status"):
            item = source.get(key)
            if key not in result and (isinstance(item, str) or type(item) is int and abs(item) < 2**53):
                result[key] = _safe(item, 384 if key in ("message", "reason") else 128) if isinstance(item, str) else item
    if "message" not in result and isinstance(nested, str): result["message"] = _safe(nested)
    if "message" not in result and isinstance(value, dict) and isinstance(value.get("detail"), str):
        result["message"] = _safe(value["detail"])
    return result or dict(reason="empty_error_object" if nested == {} else "provider_error_without_detail")


def context_overflow_diagnostic(diagnostic):
    if not isinstance(diagnostic, dict): return False
    code = str(diagnostic.get("code", "")).lower()
    message = str(diagnostic.get("message", "")).lower()
    return (code in ("context_length_exceeded", "context_size_exceeded") or
        re.search(r"\bcontext (?:size |length |window )?(?:has been )?exceeded\b", message) is not None)


_CONTENTION = re.compile(r"\b(?:server (?:is )?busy|overloaded|no (?:free|available|idle) slots?|"
    r"slots? (?:are |is )?(?:busy|unavailable|full)|temporarily unavailable|try again later|"
    r"(?:model|server) is (?:still )?loading)\b")
RETRYABLE_PROVIDER_REASONS = frozenset(("provider_stream_error", "provider_http_error",
    "local_context_overflow_no_safe_reduction"))


def retryable_provider_failure(reason, api):
    """Classify a failed direct API request whose provider itself refused work.

    Only provider-side capacity refusals qualify: context/KV overflow (shared
    local KV is contended by every host) or explicit contention. A caller must
    still prove separately that the failed request produced no tool calls.
    """
    if reason not in RETRYABLE_PROVIDER_REASONS or not isinstance(api, dict): return None
    diagnostic = api.get("providerError")
    if context_overflow_diagnostic(diagnostic): return "context_overflow"
    if reason == "provider_http_error" and api.get("httpStatus") in (429, 503): return "provider_unavailable"
    if isinstance(diagnostic, dict) and _CONTENTION.search(str(diagnostic.get("message", "")).lower()):
        return "provider_contention"
    return None


def _stream_provider_error(value):
    """Bounded diagnostic for an in-band SSE error event.

    Stream error text may echo model/prompt content, so only a recognised
    provider capacity diagnostic (context/KV overflow, contention) is retained
    verbatim; any other message is kept as a digest and byte count only.
    """
    if not isinstance(value, dict): return dict(reason="non_object_stream_event")
    nested = value.get("error")
    full = _provider_error(value)
    result = {key: full[key] for key in ("type", "code", "status") if key in full}
    message = full.get("message")
    if isinstance(message, str) and (context_overflow_diagnostic(dict(message=message))
            or _CONTENTION.search(message.lower())):
        result["message"] = message
    else:
        raw = (nested.get("message") if isinstance(nested, dict) else nested if isinstance(nested, str)
            else value.get("message"))
        if isinstance(raw, str) and raw:
            encoded = raw.encode("utf-8", "replace")
            result.update(messageSHA256=hashlib.sha256(encoded).hexdigest(), messageBytes=len(encoded))
    return result or dict(reason=full.get("reason") if full.get("reason") in
        ("empty_error_object", "provider_error_without_detail") else "provider_error_without_detail")



def _scalar_outcome(value, limit=40):
    """Top-level (and nested result-level) scalar fields of a completed action.

    Strings are copied verbatim up to 240 characters, never paraphrased.
    """
    out = {}
    def take(row, prefix=""):
        for key, item in row.items():
            if len(out) >= limit: return
            if isinstance(item, (bool, int, float)) or item is None:
                out[prefix+key] = item
            elif isinstance(item, str) and len(item) <= 240:
                out[prefix+key] = item
    take(value)
    if isinstance(value.get("result"), dict): take(value["result"], "result.")
    return out

def _read_custody(value):
    """Explicit unresolved action evidence must remain in the active window."""
    if isinstance(value, list): return any(_read_custody(row) for row in value)
    if not isinstance(value, dict): return False
    if value.get("ok") is False or value.get("outcomeUnknown") is True or value.get("replayAllowed") is False:
        return True
    for key, item in value.items():
        name = key.lower() if isinstance(key, str) else ""
        if (name.startswith("pending") or name.endswith(("pending", "unconfirmed")) or
                name in ("unknownreceipt", "unknownreceipts", "unknownactions", "reservations", "custody")) and item:
            return True
        if name in ("phase", "status", "outcome") and isinstance(item, str) and (
                re.search(r"unknown|unconfirmed|(?:^|_)(?:pending|issued|reserved|offered|entered|attempted|waiting)(?:_|$)", item, re.I)
                or item.upper() in ("REQUESTED", "INVITED", "OPENING", "OPEN", "ACCEPT_SENT", "CANCEL_SENT")):
            return True
        if _read_custody(item): return True
    return False


def _receipt_evidence(value):
    """A completed reconciliation receipt is protected too, not just UNKNOWN."""
    if isinstance(value, list): return any(_receipt_evidence(row) for row in value)
    if not isinstance(value, dict): return False
    for key, item in value.items():
        name = key.lower() if isinstance(key, str) else ""
        if (name in {"commandwritten", "transportwritten", "outcome", "operationid", "operationrevision",
                "knownnotdispatched", "outcomeunknown", "replayallowed"} or
                item and ("receipt" in name or name.endswith("operation") or "failure" in name)):
            return True
        if _receipt_evidence(item): return True
    return False


def _pageable_gm_selection(value, args):
    """Identify the duplicate World snapshot attached to a written native command receipt."""
    if (not isinstance(args, dict) or not isinstance(value, dict) or
            set(value) != {"ok", "result"} or value["ok"] is not True):
        return False
    receipt = value["result"]
    if not isinstance(receipt, dict):
        return False
    command, selected = args.get("command"), args.get("select_guid")
    if (not isinstance(command, str) or receipt.get("command") != command or
            "selectedGuid" not in receipt or receipt["selectedGuid"] != selected or
            receipt.get("commandTransportWritten") is not True or receipt.get("transportWritten") is not True or
            type(receipt.get("selectionTransportWritten")) is not bool or receipt.get("gameEffectClaimed") is not False or
            not isinstance(receipt.get("operationId"), str) or not receipt["operationId"] or
            not isinstance(receipt.get("sessionId"), str) or not receipt["sessionId"] or
            receipt.get("commandOutcomeUnknown") or receipt.get("selectionOutcomeUnknown") or _read_custody(value)):
        return False
    command_key = json.dumps(dict(command=command, selectGuid=selected), separators=(",", ":")).encode()
    if receipt.get("commandSHA256") != hashlib.sha256(command_key).hexdigest():
        return False
    selection = receipt.get("selection")
    if (not isinstance(selection, dict) or selection.get("sessionId") != receipt["sessionId"] or
            "requestedGuid" not in selection or selection["requestedGuid"] != selected or
            selection.get("resolutionEvidence") != "client_observation_only_not_realm_command_receipt"):
        return False
    raw = selection.get("rawSelf")
    return (isinstance(raw, dict) and raw.get("present") is True and raw.get("guid") is not None and
            str(raw["guid"]) == str(selection.get("selfGuid")) and not _receipt_evidence(raw))


def protected_read_evidence(value):
    return _read_custody(value) or _receipt_evidence(value)


def _gm_request_spans(messages, start, requests, limit):
    """Recover old input boundaries from the actual hashes, including consecutive independent whispers."""
    known, legacy = {}, {}
    for key, row in requests.items():
        if not isinstance(row, dict): continue
        first = row.get("firstMessage")
        if type(first) is int:
            if 0 <= first < start:
                known[first] = (key, row)
        elif isinstance(row.get("inputSHA256"), str):
            legacy.setdefault(row["inputSHA256"], []).append(key)
    boundaries = dict(known)
    i = 0
    while i < start:
        if i in known:
            end = known[i][1].get("endMessage")
            if type(end) is int and i < end <= start:
                i = end
                continue
        if messages[i].get("role") != "user" or i in known:
            i += 1
            continue
        end = i+1
        while end < start and end not in known and messages[end].get("role") == "user": end += 1
        # A run may be several independent requests which received no answer, or a single
        # request with several USER messages. Only the unique complete hash segmentation binds them.
        raw = [_packed(row,limit) for row in messages[i:end]]
        ways, edges = {end:1}, {}
        for first in reversed(range(i,end)):
            digest = hashlib.sha256(b"[")
            for last in range(first,end):
                if last != first: digest.update(b",")
                digest.update(raw[last-i])
                completed = digest.copy()
                completed.update(b"]")
                identities = legacy.get(completed.hexdigest())
                if identities and ways.get(last+1):
                    ways[first] = min(2, ways.get(first,0) + ways[last+1])
                    edges[first] = (last+1,identities)
        if ways.get(i) == 1:
            pos = i
            while pos < end:
                following, identities = edges[pos]
                boundaries[pos] = (identities[0] if len(identities)==1 else None, {})
                pos = following
        else:
            # Leave all unmatched/ambiguous owner rows in the working prompt.
            for pos in range(i,end): boundaries[pos] = (None,None)
        i = end
    starts = sorted(boundaries)
    return [(first, end, *boundaries[first]) for first, end in zip(starts,starts[1:]+[start])]


def _gm_returned_batch(messages, first, end, read_only, unknown, limit):
    """Describe writes only when all results match this exact assistant tool batch."""
    try:
        calls = {}
        for call in messages[first]["tool_calls"]:
            call_id, fn = call["id"], call["function"]
            args = _decode(fn["arguments"])
            if (not isinstance(call_id,str) or not call_id or call_id in calls or
                    not isinstance(fn["name"],str) or not isinstance(args,dict)): return None
            calls[call_id] = (fn["name"],args)
        if not calls or len(calls) != end-first-1: return None
        issued = []
        for i in range(first+1,end):
            row = messages[i]
            call_id = row["tool_call_id"]
            name, args = calls.pop(call_id)
            value = _decode(row["content"])
            fingerprint = hashlib.sha256(_packed([name,args],limit)).hexdigest()
            if fingerprint in unknown or _read_custody(value): return None
            if name == "gm_execute":
                if not _pageable_gm_selection(value,args): return None
                result = value["result"]
                feedback = result.get("feedback")
                if (not isinstance(feedback,dict) or feedback.get("error") or feedback.get("cursorLost")
                        or feedback.get("status") not in ("observed","no_reply_yet")): return None
                if any(item for key,item in result.items() if key.lower().endswith(("error","failure","unknown"))):
                    return None
                issued.append(dict(toolCallId=call_id,message=i,**{key:result[key] for key in
                    ("command","commandSHA256","selectedGuid","sessionId","operationId","transportWritten",
                     "selectionTransportWritten","commandTransportWritten","gameEffectClaimed","completion")}))
            elif not DirectModel._read_only_call(name,args,read_only) or protected_read_evidence(value):
                return None
        return issued
    except (ValueError,TypeError,KeyError,RecursionError,UnicodeError,ModelError):
        return None


def _gm_history_window(messages, start, requests, read_only, unknown, incoming, limit):
    """Keep current intent, last real evidence and every unsafe older tool pair in its original role."""
    spans = _gm_request_spans(messages,start,requests,limit)
    current_text = [row["content"] for row in incoming if row.get("role") == "user"]
    matching = next((first for first,end,_,_ in reversed(spans) if current_text and
        [row.get("content") for row in messages[first:end] if row.get("role")=="user"] == current_text),None)
    recent_batches = [i for i in range(start) if messages[i].get("role")=="assistant" and messages[i].get("tool_calls")][-2:]
    turns, archived, hidden = {}, {}, set()
    issued = 0
    for first,end,identity,record in spans:
        owners, written, eligible = [], [], []
        safe = True
        i = first
        while i < end:
            row = messages[i]
            if row.get("role") == "user":
                owners.append(i)
            elif row.get("role") == "assistant" and row.get("tool_calls"):
                batch_end = i+1
                while batch_end < end and messages[batch_end].get("role") == "tool": batch_end += 1
                batch = _gm_returned_batch(messages,i,batch_end,read_only,unknown,limit)
                if batch is None or i in recent_batches: safe = False
                else:
                    written.extend(batch)
                    eligible.extend(range(i,batch_end))
                i = batch_end
                continue
            elif row.get("role") != "assistant":
                safe = False
            i += 1
        if not owners: continue
        final = messages[end-1]
        replied = (final.get("role")=="assistant" and not final.get("tool_calls") and
            isinstance(final.get("content"),str) and bool(final["content"]))
        closed = end < start and safe and replied and record is not None and (
            "firstMessage" not in record or record.get("endMessage")==end)
        if not closed and not eligible: continue
        turn = dict(firstMessage=first,lastMessage=end-1,ownerMessages=owners,issuedCommands=written,
            wholeTurnPaged=closed)
        if replied and record is not None: turn["assistantReply"] = end-1
        if identity is not None: turn["requestId"] = identity
        issued += len(written)
        turns[str(first)] = turn
        hidden.update(range(first,end) if closed else eligible)
        for i in range(first,end):
            archived[str(i)] = {key:value for key,value in messages[i].items()
                if key not in ("reasoning","reasoning_content")}
    if not turns: return None
    archive = dict(turns=turns,messages=archived)
    note = dict(archivedOwnerTurns=len(turns),issuedCommandReceipts=issued,
        turnsPath=["conversationArchive","turns"],messagesPath=["conversationArchive","messages"])
    if str(matching) in turns and turns[str(matching)]["wholeTurnPaged"]:
        note["lastIdenticalOwnerTextTurn"] = ["conversationArchive","turns",str(matching)]
    return [i for i in range(start) if i not in hidden],archive,note


def _decode(raw):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError("duplicate JSON key")
            result[key] = value
        return result
    return json.loads(raw, object_pairs_hook=unique,
        parse_constant=lambda _: (_ for _ in ()).throw(ValueError("nonfinite JSON")))


def _packed(value, limit):
    try:
        raw = json.dumps(value, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode()
    except (TypeError, ValueError, UnicodeError, RecursionError):
        raise ModelError("invalid_json_value") from None
    if len(raw) > limit:
        raise ModelError("json_value_bound")
    return raw


def _schema(value, schema, depth=0):
    """Validate the bounded JSON Schema subset used by the supplied reply/tools."""
    if depth > 32 or not isinstance(schema, dict):
        raise ModelError("unsupported_json_schema")
    supported = {"type", "properties", "required", "additionalProperties", "items", "enum", "const",
        "minimum", "maximum", "exclusiveMinimum", "minLength", "maxLength", "minItems", "maxItems", "pattern",
        "anyOf", "oneOf", "allOf", "description", "title", "default", "examples", "$schema"}
    if set(schema) - supported:
        raise ModelError("unsupported_json_schema")
    if "exclusiveMinimum" in schema:
        lower = schema["exclusiveMinimum"]
        if type(lower) is not int and (type(lower) is not float or not math.isfinite(lower)):
            raise ModelError("unsupported_json_schema")
        if type(value) in (int, float) and value <= lower:
            raise ModelError("json_schema_mismatch")
    for key in ("anyOf", "oneOf", "allOf"):
        if key not in schema:
            continue
        matches = 0
        for option in schema[key]:
            try:
                _schema(value, option, depth+1)
                matches += 1
            except ModelError as error:
                if error.reason == "unsupported_json_schema":
                    raise
        if (key == "anyOf" and not matches or key == "oneOf" and matches != 1
                or key == "allOf" and matches != len(schema[key])):
            raise ModelError("json_schema_mismatch")
    kind = schema.get("type")
    types = kind if isinstance(kind, list) else [kind] if kind else []
    checks = {"object": isinstance(value, dict), "array": isinstance(value, list), "string": isinstance(value, str),
        "integer": type(value) is int, "number": type(value) is int or type(value) is float and math.isfinite(value),
        "boolean": type(value) is bool, "null": value is None}
    if types and (any(t not in checks for t in types) or not any(checks[t] for t in types)):
        raise ModelError("json_schema_mismatch")
    if "enum" in schema and not any(type(value) is type(v) and value == v for v in schema["enum"]):
        raise ModelError("json_schema_mismatch")
    if "const" in schema and (type(value) is not type(schema["const"]) or value != schema["const"]):
        raise ModelError("json_schema_mismatch")
    if isinstance(value, dict):
        properties = schema.get("properties", {})
        if not set(schema.get("required", [])) <= set(value):
            raise ModelError("json_schema_mismatch")
        extra = schema.get("additionalProperties", True)
        for key, item in value.items():
            child = properties.get(key, extra)
            if child is False:
                raise ModelError("json_schema_mismatch")
            if isinstance(child, dict):
                _schema(item, child, depth+1)
    if isinstance(value, list):
        if len(value) < schema.get("minItems", 0) or len(value) > schema.get("maxItems", math.inf):
            raise ModelError("json_schema_mismatch")
        if "items" in schema:
            for item in value:
                _schema(item, schema["items"], depth+1)
    if isinstance(value, str):
        if len(value) < schema.get("minLength", 0) or len(value) > schema.get("maxLength", math.inf):
            raise ModelError("json_schema_mismatch")
        if "pattern" in schema and re.search(schema["pattern"], value) is None:
            raise ModelError("json_schema_mismatch")
    if type(value) in (int, float) and not schema.get("minimum", -math.inf) <= value <= schema.get("maximum", math.inf):
        raise ModelError("json_schema_mismatch")


class _ChatStream:
    """Assemble one OpenAI-compatible SSE response before any tool dispatch."""
    def __init__(self, limit=1024*1024):
        self.data=[]; self.done=False; self.model=None; self.usage=None
        self.message=dict(role='assistant',content=''); self.tools={}; self.finish=None
        self.limit=limit; self.data_bytes=0; self.payload_bytes=0

    def _value(self):
        message=dict(self.message)
        if self.tools:message['tool_calls']=[self.tools[n] for n in sorted(self.tools)]
        value=dict(choices=[dict(message=message,finish_reason=self.finish)])
        if self.model is not None:value['model']=self.model
        if self.usage is not None:value['usage']=self.usage
        return value

    def _check_payload(self):
        try:self.payload_bytes=len(_packed(self._value(),self.limit))
        except ModelError as error:
            if error.reason=='json_value_bound':raise ModelError('provider_response_bound') from None
            raise

    def line(self, raw):
        try:line=raw.decode('utf-8').rstrip('\r\n')
        except UnicodeError:raise ModelError('provider_stream_invalid_encoding') from None
        if line.startswith('data:'):
            part=line[5:].lstrip(' ')
            self.data_bytes+=len(part.encode())+bool(self.data)
            if self.data_bytes>self.limit:raise ModelError('provider_stream_event_bound')
            self.data.append(part); return []
        if line or not self.data:return []
        data='\n'.join(self.data);self.data=[];self.data_bytes=0
        if data=='[DONE]':self.done=True;return []
        try:value=_decode(data.encode())
        except (ValueError,UnicodeError,RecursionError):raise ModelError('provider_stream_invalid_json') from None
        if not isinstance(value,dict) or value.get('error'):
            # Keep the provider's own bounded diagnostic (e.g. a local KV/context
            # overflow); the assembled partial response is discarded unparsed.
            raise ModelError('provider_stream_error',receipt=dict(providerError=_stream_provider_error(value)))
        if isinstance(value.get('model'),str):self.model=value['model']
        if isinstance(value.get('usage'),dict):self.usage=value['usage']
        choices=value.get('choices',[])
        if not isinstance(choices,list) or len(choices)>1:raise ModelError('provider_stream_invalid_choices')
        events=[]
        for choice in choices:
            if not isinstance(choice,dict) or choice.get('index',0)!=0:raise ModelError('provider_stream_invalid_choice')
            delta=choice.get('delta',{})
            if not isinstance(delta,dict):raise ModelError('provider_stream_invalid_delta')
            if 'role' in delta and delta['role']!='assistant':raise ModelError('provider_stream_invalid_role')
            for key in ('content','reasoning','reasoning_content'):
                text=delta.get(key)
                if text is not None and not isinstance(text,str):
                    if key=='content':raise ModelError('provider_stream_invalid_text')
                    continue  # Unknown diagnostic metadata cannot veto the response.
                if text:
                    self.message[key]=self.message.get(key,'')+text
                    events.append(dict(kind='provider_text' if key=='content' else 'provider_reasoning',text=text,field=key,source='provider'))
            if delta.get('refusal'):raise ModelError('provider_invalid_response')
            fragments=delta.get('tool_calls',[])
            if not isinstance(fragments,list):raise ModelError('provider_stream_invalid_tools')
            for fragment in fragments:
                if not isinstance(fragment,dict):raise ModelError('provider_stream_invalid_tools')
                index=fragment.get('index')
                if type(index) is not int or not 0<=index<16:raise ModelError('provider_stream_invalid_tool_index')
                tool=self.tools.setdefault(index,dict(id='',type='function',function=dict(name='',arguments='')))
                if 'type' in fragment and fragment['type']!='function':raise ModelError('provider_stream_invalid_tool_type')
                if 'id' in fragment:
                    if not isinstance(fragment['id'],str):raise ModelError('provider_stream_invalid_tool_id')
                    tool['id']+=fragment['id']
                function=fragment.get('function',{})
                if not isinstance(function,dict):raise ModelError('provider_stream_invalid_function')
                for key in ('name','arguments'):
                    if key in function:
                        if not isinstance(function[key],str):raise ModelError('provider_stream_invalid_function')
                        tool['function'][key]+=function[key]
            finish=choice.get('finish_reason')
            if finish is not None:
                if self.finish is not None and finish!=self.finish:raise ModelError('provider_stream_changed_finish')
                self.finish=finish
        self._check_payload()
        return events

    def result(self):
        if not self.done or self.finish not in ('tool_calls','stop') or self.data:
            raise ModelError('provider_incomplete_stream')
        return self._value()


class DirectModel:
    def __init__(self, provider, model, base_url, api_key_env=None, timeout=None, *,
                 max_tool_rounds=None, max_request_bytes=8*1024*1024, max_response_bytes=1024*1024,
                 max_stream_bytes=8*1024*1024,
                 max_output_tokens=8192, local_prompt_budget_bytes=None,
                 local_prompt_token_limit=None, local_token_counter=None, local_max_output_tokens=None,
                 local_sdk_url=None, local_prompt_meter_timeout=None, local_prompt_meter_sdk_timeout=None):
        if provider not in ("local", "openai", "claude", "gemini"):
            raise ModelError("unsupported_provider")
        if not isinstance(model, str) or re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}", model) is None:
            raise ModelError("explicit_model_required")
        if not isinstance(base_url, str) or not base_url or len(base_url) > 2048 or any(c.isspace() or ord(c)<32 for c in base_url):
            raise ModelError("explicit_endpoint_required")
        try:
            parsed = urllib.parse.urlsplit(base_url)
            port = parsed.port
        except ValueError:
            raise ModelError("invalid_endpoint") from None
        local = parsed.hostname in ("127.0.0.1", "localhost", "::1")
        if (parsed.scheme not in ("http", "https") or not parsed.hostname or parsed.username is not None
                or parsed.password is not None or parsed.query or parsed.fragment
                or port is not None and not 0 < port < 65536 or parsed.scheme == "http" and not local
                or provider == "local" and not local):
            raise ModelError("invalid_endpoint")
        if api_key_env is not None and (not isinstance(api_key_env,str) or re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,127}",api_key_env) is None):
            raise ModelError("api_key_environment_name_required")
        if provider != "local" and api_key_env is None:
            raise ModelError("api_key_environment_name_required")
        if timeout is not None and (type(timeout) not in (int,float) or not math.isfinite(timeout) or timeout <= 0):
            raise ModelError("invalid_timeout")
        if (max_tool_rounds is not None and (type(max_tool_rounds) is not int or max_tool_rounds <= 0)
                or any(type(v) is not int or v <= 0 for v in (max_request_bytes,max_response_bytes,max_stream_bytes,max_output_tokens))):
            raise ModelError("positive_limits_required")
        self.provider, self.model, self.base_url, self.api_key_env = provider, model, base_url.rstrip("/"), api_key_env
        self.timeout, self.max_tool_rounds = timeout, max_tool_rounds if max_tool_rounds is not None else 16
        self.natural_tool_rounds, self._conversations = max_tool_rounds, {}
        self.max_request_bytes, self.max_response_bytes = max_request_bytes, max_response_bytes
        self.max_stream_bytes=max_stream_bytes
        self.max_output_tokens, self.last_receipt = max_output_tokens, None
        if local_prompt_budget_bytes is not None and (provider != "local" or
                type(local_prompt_budget_bytes) is not int or local_prompt_budget_bytes <= 0):
            raise ModelError("local_positive_prompt_byte_budget_required")
        self.local_prompt_budget_bytes = local_prompt_budget_bytes
        if (local_prompt_meter_timeout is not None or local_prompt_meter_sdk_timeout is not None) and local_sdk_url is None:
            raise ModelError('local_prompt_meter_timeouts_require_explicit_local_sdk')
        if local_sdk_url is not None:
            if provider != 'local' or local_prompt_token_limit is None or local_token_counter is not None:
                raise ModelError('local_sdk_requires_token_limit_without_custom_counter')
            local_token_counter = LMStudioPromptCounter(local_sdk_url, model,
                process_timeout=30 if local_prompt_meter_timeout is None else local_prompt_meter_timeout,
                sdk_timeout=10 if local_prompt_meter_sdk_timeout is None else local_prompt_meter_sdk_timeout)
        if ((local_prompt_token_limit is not None and (provider != "local" or
                type(local_prompt_token_limit) is not int or local_prompt_token_limit <= 0 or not callable(local_token_counter)))
                or local_token_counter is not None and local_prompt_token_limit is None
                or local_max_output_tokens is not None and (provider != "local" or
                    type(local_max_output_tokens) is not int or local_max_output_tokens <= 0)):
            raise ModelError("local_explicit_prompt_counter_and_limits_required")
        self.local_prompt_token_limit, self.local_token_counter = local_prompt_token_limit, local_token_counter
        self.local_max_output_tokens = local_max_output_tokens

    def _emit(self, kind, **fields):
        callback=getattr(self,'_telemetry_callback',None)
        if not callable(callback):return
        self._telemetry_sequence+=1
        event=dict(kind=kind,sequence=self._telemetry_sequence,atUnixMs=int(time.time()*1000),
                   requestId=self.last_receipt.get('requestId'),requestIndex=self.last_receipt.get('requestIndex'))
        event.update(fields)
        try:callback(event)
        except Exception:
            # Display failures must not alter transport, action custody or retries.
            self.last_receipt['telemetryErrors']=self.last_receipt.get('telemetryErrors',0)+1

    @staticmethod
    def _token_metrics(usage):
        if not isinstance(usage,dict):usage={}
        def count(*keys):
            for key in keys:
                value=usage
                for part in key.split('.'):
                    value=value.get(part) if isinstance(value,dict) else None
                if type(value) is int and 0<=value<2**53:return value
            return None
        return dict(inputTokens=count('prompt_tokens','input_tokens','promptTokenCount'),
                    outputTokens=count('completion_tokens','output_tokens','candidatesTokenCount'),
                    totalTokens=count('total_tokens','totalTokenCount'),
                    cachedInputTokens=count('prompt_tokens_details.cached_tokens','input_tokens_details.cached_tokens','cache_read_input_tokens'),
                    reasoningOutputTokens=count('completion_tokens_details.reasoning_tokens','output_tokens_details.reasoning_tokens','thoughtsTokenCount'))

    def _check(self, cancelled, deadline):
        if cancelled is not None and cancelled():
            raise Cancelled("cancelled")
        if deadline is not None and time.monotonic() >= deadline:
            raise ModelError("timeout")

    def _http(self, payload, cancelled, deadline, progress=None):
        self._check(cancelled, deadline)
        headers = {"Content-Type": "application/json", "Accept": "text/event-stream, application/json" if payload.get("stream") is True else "application/json"}
        if self.api_key_env:
            key = os.environ.get(self.api_key_env)
            if not key or any(ord(c)<33 or ord(c)>126 for c in key):
                raise ModelError("provider_key_unavailable")
            headers["x-goog-api-key" if self.provider == "gemini" else "Authorization"] = key if self.provider == "gemini" else "Bearer " + key
        if self.provider == "claude":
            headers["anthropic-version"] = ANTHROPIC_VERSION
        suffix = "/messages" if self.provider == "claude" else (
            "/models/" + urllib.parse.quote(self.model, safe="") + ":generateContent" if self.provider == "gemini" else "/chat/completions")
        target = urllib.parse.urlsplit(self.base_url + suffix)
        body = _packed(payload, self.max_request_bytes)
        index = self.last_receipt["httpRequests"] + 1
        for field in ('httpStatus','providerError','transportErrorType','providerStream'):
            self.last_receipt.pop(field,None)
        self.last_receipt.update(lastRequestBytes=len(body), requestIndex=index,
            requestPreparedAtUnixMs=int(time.time()*1000), requestPhase="prepared")
        if index == 1:
            self.last_receipt["initialRequestBytes"] = len(body)
        if progress is not None:
            progress(copy.deepcopy(self.last_receipt))
        self._check(cancelled, deadline)
        entered = getattr(cancelled, 'entered', None)
        if callable(entered): entered()
        connection_type = http.client.HTTPSConnection if target.scheme == "https" else http.client.HTTPConnection
        remaining = None if deadline is None else max(.001, deadline-time.monotonic())
        connection = connection_type(target.hostname, target.port, timeout=remaining)
        result, aborted, holder = queue.Queue(maxsize=1), threading.Event(), {}
        chunks=queue.Queue()
        def worker():
            try:
                connection.connect()
                holder["socket"] = connection.sock
                if aborted.is_set():
                    return
                connection.request("POST", target.path or "/", body=body, headers=headers)
                response = connection.getresponse()
                holder['httpStatus']=response.status
                if payload.get('stream') is True and 200<=response.status<300 and 'text/event-stream' in response.getheader('Content-Type','').lower():
                    # The retained message budget is unchanged. SSE framing has
                    # its own finite wire bound; repeated envelopes are not text.
                    parser=_ChatStream(self.max_response_bytes)
                    stream=holder['stream']=dict(wireBytes=0,assembledBytes=0,
                        wireLimitBytes=self.max_stream_bytes,eventLimitBytes=self.max_response_bytes,
                        lineLimitBytes=self.max_response_bytes+8,assembledLimitBytes=self.max_response_bytes)
                    while not parser.done and not aborted.is_set():
                        line=response.readline(min(stream['lineLimitBytes'],self.max_stream_bytes-stream['wireBytes'])+1)
                        if not line:break
                        stream['wireBytes']+=len(line)
                        if stream['wireBytes']>self.max_stream_bytes:raise ModelError('provider_stream_wire_bound')
                        if len(line)>stream['lineLimitBytes']:raise ModelError('provider_stream_line_bound')
                        for event in parser.line(line):chunks.put(event)
                        stream['assembledBytes']=parser.payload_bytes
                    raw=_packed(parser.result(),self.max_response_bytes)
                    stream['assembledBytes']=len(raw)
                    holder['streamed']=True
                else:raw = response.read(self.max_response_bytes+1)
                result.put((response.status, raw, None))
            except ModelError as error:
                result.put((holder.get('httpStatus'),None,error))
            except Exception as error:
                result.put((holder.get('httpStatus'), None, type(error).__name__))
            finally:
                connection.close()
        self.last_receipt["httpRequests"] += 1
        self._emit('provider_request',model=self.model,requestBytes=len(body),streaming=payload.get('stream') is True,phase='started',transportWritten=None)
        def publish_chunks():
            while True:
                try:event=chunks.get_nowait()
                except queue.Empty:break
                self._emit(event.pop('kind'),**event)
        threading.Thread(target=worker, name="direct-model-http", daemon=True).start()
        waiting = getattr(cancelled, "waiting", None)
        try:
            while True:
                self._check(cancelled, deadline)
                publish_chunks()
                try:
                    status, raw, error = result.get(timeout=.05)
                    break
                except queue.Empty:
                    if waiting is not None: waiting()
            self._check(cancelled, deadline)
            publish_chunks()
        except BaseException:
            aborted.set()
            sock = holder.get("socket")
            if sock is not None:
                try: sock.shutdown(socket.SHUT_RDWR)
                except OSError: pass
            connection.close()
            raise
        if status is not None:self.last_receipt['httpStatus']=status
        if 'stream' in holder:self.last_receipt['providerStream']=dict(holder['stream'])
        if isinstance(error,ModelError):
            if isinstance(error.receipt.get('providerError'),dict):
                self.last_receipt['providerError']=copy.deepcopy(error.receipt['providerError'])
            raise error
        if error:
            self.last_receipt["transportErrorType"] = error
            raise ModelError("provider_transport_unconfirmed")
        self.last_receipt["httpStatus"] = status
        if len(raw) > self.max_response_bytes:
            raise ModelError("provider_response_bound")
        try:
            value = _decode(raw)
        except (ValueError,UnicodeError,RecursionError):
            if not 200 <= status < 300:
                self.last_receipt["providerError"] = dict(reason="non_json_error_response", responseBytes=len(raw))
                raise ModelError("provider_http_error") from None
            raise ModelError("provider_invalid_json") from None
        if not 200 <= status < 300:
            self.last_receipt["providerError"] = _provider_error(value)
            raise ModelError("provider_http_error")
        if not isinstance(value,dict):
            raise ModelError("provider_invalid_response")
        if holder.get('streamed'):self._streamed_requests.add(index)
        return value

    def _payload(self, system, conversation, tools, *, natural=False):
        if self.provider in ("local", "openai"):
            result = dict(model=self.model, messages=[dict(role="system",content=system),*conversation],
                tools=[dict(type="function",function=t) for t in tools], tool_choice="auto" if natural else "required", stream=False)
            if natural and self.provider=='local' and callable(getattr(self,'_telemetry_callback',None)):
                result.update(stream=True,stream_options=dict(include_usage=True))
            if not natural: result["max_tokens"] = self.max_output_tokens
            elif self.provider == "local" and self.local_max_output_tokens is not None:
                result["max_tokens"] = self.local_max_output_tokens
            return result
        if self.provider == "claude":
            return dict(model=self.model, system=system, messages=conversation,
                tools=[dict(name=t["name"],description=t.get("description",""),input_schema=t["parameters"]) for t in tools],
                tool_choice=dict(type="auto" if natural else "any"), max_tokens=self.max_output_tokens)
        return dict(systemInstruction=dict(parts=[dict(text=system)]), contents=conversation,
            tools=[dict(functionDeclarations=[dict(name=t["name"],description=t.get("description",""),parametersJsonSchema=t["parameters"]) for t in tools])],
            toolConfig=dict(functionCallingConfig=dict(mode="AUTO" if natural else "ANY")),
            **({} if natural else dict(generationConfig=dict(maxOutputTokens=self.max_output_tokens))))

    def _natural_http(self, payload, cancelled, deadline, progress):
        try:
            return self._http(payload, cancelled, deadline, progress)
        except ModelError as error:
            status = self.last_receipt.get("httpStatus")
            if error.reason != "provider_http_error" or status not in (429, 503) or "availabilityRecovery" in self.last_receipt:
                raise
            # An HTTP error has produced no tool calls to dispatch. Retry the
            # same API window once, never a tool or an uncertain game write.
            recovery = dict(httpStatus=status, providerError=copy.deepcopy(self.last_receipt.get("providerError", {})),
                            retryStarted=False, recovered=False)
            self.last_receipt["availabilityRecovery"] = recovery
            until = time.monotonic()+.25
            while time.monotonic() < until:
                self._check(cancelled, deadline)
                time.sleep(min(.05, max(0, until-time.monotonic())))
            self._check(cancelled, deadline)
            recovery["retryStarted"] = True
            for key in ("httpStatus", "providerError", "transportErrorType"):
                self.last_receipt.pop(key, None)
            value = self._http(payload, cancelled, deadline, progress)
            recovery["recovered"] = True
            return value

    def _parse(self, value, round_index):
        usage = value.get("usageMetadata" if self.provider == "gemini" else "usage", {})
        allowed_usage = {"input_tokens","output_tokens","prompt_tokens","completion_tokens","total_tokens",
                         "promptTokenCount","candidatesTokenCount","totalTokenCount","thoughtsTokenCount"}
        if isinstance(usage,dict):
            for key, count in usage.items():
                if key in allowed_usage and type(count) is int and 0 <= count < 2**53:
                    self.last_receipt["usage"][key] = self.last_receipt["usage"].get(key,0) + count
        metrics=self._token_metrics(usage)
        if callable(getattr(self,'_telemetry_callback',None)):
            self._telemetry_usage_reports+=1
            for key,count in metrics.items():
                if count is None:self._telemetry_usage_unknown.add(key)
                else:self._telemetry_usage_totals[key]=self._telemetry_usage_totals.get(key,0)+count
            complete=self._telemetry_usage_reports==self.last_receipt['httpRequests']
            turn={key:self._telemetry_usage_totals.get(key) if complete and key not in self._telemetry_usage_unknown else None for key in metrics}
            self._emit('provider_usage',source='provider',tokens=metrics,turnTokens=turn,
                       usageReports=self._telemetry_usage_reports,httpRequests=self.last_receipt['httpRequests'])
        reported = value.get("modelVersion" if self.provider == "gemini" else "model")
        if isinstance(reported,str):self.last_receipt["providerReportedModel"] = _safe(reported,128)
        if self.provider in ("local", "openai"):
            choices = value.get("choices")
            if not isinstance(choices,list) or len(choices)!=1 or not isinstance(choices[0],dict) or choices[0].get("finish_reason") not in ("tool_calls","stop"):
                raise ModelError("provider_incomplete_response")
            native = choices[0].get("message")
            if not isinstance(native,dict) or native.get("role")!="assistant" or native.get("refusal"):
                raise ModelError("provider_invalid_response")
            if self.last_receipt.get('requestIndex') not in getattr(self,'_streamed_requests',set()):
                for field in ('reasoning','reasoning_content','content'):
                    text=native.get(field)
                    if isinstance(text,str) and text:self._emit('provider_text' if field=='content' else 'provider_reasoning',text=text,field=field,source='provider')
            self._emit('provider_complete',source='provider',finishReason=choices[0]['finish_reason'],httpStatus=self.last_receipt.get('httpStatus'))
            raw_calls = native.get("tool_calls", [])
            if not isinstance(raw_calls,list):raise ModelError("invalid_tool_call")
            calls = []
            for row in raw_calls:
                if not isinstance(row,dict):raise ModelError("invalid_tool_call")
                function = row.get("function",{})
                if row.get("type")!="function" or not isinstance(function.get("arguments"),str):
                    raise ModelError("invalid_tool_call")
                try: arguments = _decode(function["arguments"])
                except (ValueError,UnicodeError,RecursionError): raise ModelError("invalid_tool_arguments") from None
                calls.append(dict(id=row.get("id"),name=function.get("name"),arguments=arguments))
            return copy.deepcopy(native), calls
        if self.provider == "claude":
            native = value.get("content")
            if value.get("stop_reason") not in ("tool_use", "end_turn") or not isinstance(native,list):
                raise ModelError("provider_incomplete_response")
            return dict(role="assistant",content=copy.deepcopy(native)), [dict(id=r.get("id"),name=r.get("name"),arguments=r.get("input"))
                for r in native if isinstance(r,dict) and r.get("type")=="tool_use"]
        candidates = value.get("candidates")
        if not isinstance(candidates,list) or len(candidates)!=1 or not isinstance(candidates[0],dict) or candidates[0].get("finishReason")!="STOP":
            raise ModelError("provider_incomplete_response")
        native = candidates[0].get("content")
        if not isinstance(native,dict) or native.get("role")!="model" or not isinstance(native.get("parts"),list):
            raise ModelError("provider_invalid_response")
        calls = []
        for index, part in enumerate(native["parts"]):
            if not isinstance(part,dict) or "functionCall" not in part:continue
            call = part["functionCall"]
            if not isinstance(call,dict):raise ModelError("invalid_tool_call")
            calls.append(dict(id=call.get("id") or f"gemini-{round_index}-{index}", nativeId=call.get("id"),
                name=call.get("name"),arguments=call.get("args",{})))
        # Preserve opaque thoughtSignature and all original model parts verbatim.
        return copy.deepcopy(native), calls

    def _append_results(self, conversation, native, results, *, append_native=True):
        if append_native: conversation.append(native)
        if self.provider in ("local", "openai"):
            conversation.extend(dict(role="tool",tool_call_id=c["id"],content=_packed(v,self.max_request_bytes).decode()) for c,v in results)
        elif self.provider == "claude":
            conversation.append(dict(role="user",content=[dict(type="tool_result",tool_use_id=c["id"],content=_packed(v,self.max_request_bytes).decode()) for c,v in results]))
        else:
            parts = []
            for call, value in results:
                reply = dict(name=call["name"], response=value if isinstance(value,dict) else dict(result=value))
                if call.get("nativeId"):reply["id"] = call["nativeId"]
                parts.append(dict(functionResponse=reply))
            conversation.append(dict(role="user",parts=parts))

    def _text(self, native):
        if self.provider in ("local", "openai"):
            value = native.get("content")
            return value if isinstance(value, str) else ""
        parts = native.get("content", []) if self.provider == "claude" else native.get("parts", [])
        return "".join(part["text"] for part in parts
                       if isinstance(part, dict) and isinstance(part.get("text"), str)
                       and (part.get("type")=="text" if self.provider=="claude" else part.get("thought") is not True))

    def _explicit_empty_completion(self, value, native):
        # Silence must be an explicit successful textual completion, not a
        # missing payload, truncated generation, refusal, or empty tool turn.
        if self.provider in ('local','openai'):
            return (value['choices'][0].get('finish_reason') == 'stop'
                and isinstance(native.get('content'),str) and native['content'] == '')
        parts = native.get('content',[]) if self.provider == 'claude' else native.get('parts',[])
        if not parts:return False
        if self.provider == 'claude':
            return value.get('stop_reason') == 'end_turn' and all(isinstance(part,dict)
                and part.get('type') == 'text' and part.get('text') == '' for part in parts)
        return all(isinstance(part,dict) and part.get('text') == ''
            and part.get('thought') is not True and set(part) <= {'text','thought','thoughtSignature'} for part in parts)

    @staticmethod
    def _read_only_call(name, args, read_only_tools):
        if name not in read_only_tools or not isinstance(args, dict):
            return False
        # policy_show also snapshots source into the owned workspace. Never
        # treat that write (or an unknown future argument) as an archivable read.
        if name == 'policy_show':
            return set(args) <= {'path', 'offset', 'limit', 'find', 'first_line', 'tuning', 'tuning_field'}
        return True

    def _read_only_function(self, function, read_only_tools):
        try:
            return self._read_only_call(function['name'], _decode(function['arguments']), read_only_tools)
        except (KeyError, TypeError, ValueError, UnicodeError, RecursionError):
            return False

    def _local_protected_rows(self, conversation, read_only_tools, unknown):
        batches = [index for index, row in enumerate(conversation)
            if row.get('role') == 'assistant' and row.get('tool_calls')]
        protected = set(range(batches[-2], len(conversation))) if len(batches) >= 2 else (
            set(range(batches[0], len(conversation))) if batches else set())
        calls, assistant_index = {}, None
        for index, row in enumerate(conversation):
            if row.get('role') == 'assistant':
                assistant_index = index
                calls = {call.get('id'):call for call in row.get('tool_calls',[]) if isinstance(call,dict)}
                if any(not self._read_only_function(call.get('function', {}), read_only_tools) for call in calls.values()):
                    protected.add(index)
            elif row.get('role') == 'tool':
                try:
                    function=calls[row['tool_call_id']]['function']
                    fingerprint=hashlib.sha256(_packed([function['name'],_decode(function['arguments'])],self.max_request_bytes)).hexdigest()
                    value=_decode(row['content'])
                    if not self._read_only_call(function['name'], _decode(function['arguments']), read_only_tools) or fingerprint in unknown or protected_read_evidence(value):
                        protected.add(index)
                        if assistant_index is not None: protected.add(assistant_index)
                except (KeyError,TypeError,ValueError,UnicodeError,RecursionError):
                    protected.add(index)
                    if assistant_index is not None: protected.add(assistant_index)
        return protected

    def _active_conversation(self, conversation, read_only_tools, unknown, pending, *, protect_local=False, transcript_indices=None):
        """Supersede only repeated, completed pure-read bodies in the API copy.

        The original calls/results, human messages and action custody remain in
        the durable transcript. Each marker addresses that original message;
        the newest recorded result for the exact tool/arguments stays verbatim.
        No observation is promoted to current merely because it is retained.
        """
        active = copy.deepcopy(conversation)
        if pending: return active
        protected = self._local_protected_rows(conversation,read_only_tools,unknown) if protect_local else set()
        pairs, calls = [], {}
        for index, message in enumerate(conversation):
            if not isinstance(message, dict): continue
            role = message.get("role")
            if self.provider in ("local", "openai"):
                if role == "assistant":
                    calls = {}
                    rows = message.get("tool_calls", [])
                    for row in rows if isinstance(rows, list) else []:
                        try:
                            function = row["function"]
                            calls[row["id"]] = (function["name"], _decode(function["arguments"]))
                        except (KeyError, TypeError, ValueError, UnicodeError): continue
                elif role == "tool" and message.get("tool_call_id") in calls:
                    pairs.append((index, ("content",), calls.pop(message["tool_call_id"]), message["tool_call_id"]))
            elif self.provider == "claude":
                blocks = message.get("content")
                if not isinstance(blocks, list): continue
                if role == "assistant":
                    calls = {row.get("id"): (row.get("name"), row.get("input")) for row in blocks
                             if isinstance(row, dict) and row.get("type") == "tool_use"}
                elif role == "user":
                    for part, row in enumerate(blocks):
                        if isinstance(row, dict) and row.get("type") == "tool_result" and row.get("tool_use_id") in calls:
                            pairs.append((index, ("content", part, "content"), calls.pop(row["tool_use_id"]), row["tool_use_id"]))
            else:
                parts = message.get("parts", [])
                if not isinstance(parts, list): continue
                if role == "model":
                    calls = []
                    for row in parts:
                        if isinstance(row, dict) and isinstance(row.get("functionCall"), dict):
                            call = row["functionCall"]
                            calls.append((call.get("id"), call.get("name"), call.get("args", {})))
                elif role == "user" and isinstance(calls, list):
                    for part, row in enumerate(parts):
                        response = row.get("functionResponse") if isinstance(row, dict) else None
                        if not isinstance(response, dict): continue
                        matches = [n for n, call in enumerate(calls) if call[1] == response.get("name")
                                   and call[0] == response.get("id")]
                        if not matches: continue
                        native_id, name, args = calls.pop(matches[0])
                        pairs.append((index, ("parts", part, "functionResponse", "response"), (name, args), native_id))
        latest, eligible = {}, []
        for index, path, (name, args), call_id in pairs:
            if index in protected: continue
            if not isinstance(name, str) or not self._read_only_call(name, args, read_only_tools): continue
            fingerprint = hashlib.sha256(_packed([name, args], self.max_request_bytes)).hexdigest()
            if fingerprint in unknown: continue
            original = conversation[index]
            for segment in path: original = original[segment]
            try: value = _decode(original) if isinstance(original, str) else original
            except (ValueError, UnicodeError, RecursionError): continue
            if _read_custody(value): continue
            # Object key order does not create a different observation query.
            key = json.dumps([name, args], ensure_ascii=False, sort_keys=True, separators=(",", ":"))
            row = (index, path, name, call_id, original)
            eligible.append((key, row)); latest[key] = row
        superseded = 0
        for key, row in eligible:
            if row is latest[key]: continue
            index, path, name, call_id, original = row
            raw = original.encode() if isinstance(original, str) else _packed(original, self.max_request_bytes)
            marker = dict(historicalRead=True, tool=name,
                original=dict(transcriptMessage=transcript_indices[index] if transcript_indices is not None else index,
                    toolCallId=call_id, resultPath=list(path)),
                resultSHA256=hashlib.sha256(raw).hexdigest(), resultBytes=len(raw),
                supersededBy=dict(transcriptMessage=transcript_indices[latest[key][0]] if transcript_indices is not None
                    else latest[key][0], toolCallId=latest[key][3]),
                note="Full result remains in the durable transcript. The newer recorded result is not proof of current state; refresh this read for current facts.")
            replacement = _packed(marker, self.max_request_bytes)
            if len(replacement) >= len(raw): continue
            target = active[index]
            for segment in path[:-1]: target = target[segment]
            target[path[-1]] = replacement.decode() if isinstance(original, str) else marker
            superseded += 1
        self.last_receipt["contextProjection"] = dict(supersededReadResults=superseded,
            canonicalConversationBytes=len(_packed(conversation, self.max_request_bytes*8)),
            activeConversationBytes=len(_packed(active, self.max_request_bytes*8)))
        return active

    def _local_prompt(self, system, active, tools, read_only_tools, unknown, pending, *, canonical,
                      aggressive=False, archive_read=None, transcript_indices=None, archived_turns=None):
        """Page historical reads and redundant selection observations on the outgoing copy.

        Byte limits are transport limits, not token estimates. An optional trusted
        host counter must count this exact model's rendered payload (including
        schema/template overhead); this module never guesses bytes/token.
        """
        projected = copy.deepcopy(active)
        protected = self._local_protected_rows(canonical,read_only_tools,unknown)
        for index in protected:
            projected[index] = copy.deepcopy(canonical[index])
        auxiliary = []
        positions = range(len(canonical)) if transcript_indices is None else transcript_indices
        for index, message in enumerate(projected):
            # Auxiliary provider thinking is not visible content or tool custody.
            # Restore protected semantics first, then omit these API-only keys
            # on every local assistant row. Canonical bytes remain untouched.
            if message.get('role') != 'assistant': continue
            for key in ('reasoning_content','reasoning'):
                if isinstance(message.get(key),str):
                    raw=message.pop(key).encode()
                    auxiliary.append(dict(transcriptMessage=positions[index],field=key,bytes=len(raw),
                        sha256=hashlib.sha256(raw).hexdigest()))
        def payload(): return self._payload(system, projected, tools, natural=True)
        def measure():
            value = payload()
            size = len(_packed(value, self.max_request_bytes*8))
            tokens = None
            if self.local_token_counter is not None:
                try: tokens = self.local_token_counter(copy.deepcopy(value))
                except Exception as error:
                    self.last_receipt['promptMeterFailure'] = dict(reason=_safe(
                        getattr(error,'reason',type(error).__name__)))
                    if isinstance(self.local_token_counter, LMStudioPromptCounter):
                        self.last_receipt['promptMeterFailure']['meter'] = copy.deepcopy(self.local_token_counter.last_measurement)
                    raise ModelError("local_prompt_count_unavailable") from error
                if type(tokens) is not int or tokens < 0:
                    raise ModelError("local_prompt_count_invalid")
            return size, tokens
        def fits(size, tokens):
            return ((self.local_prompt_budget_bytes is None or size <= self.local_prompt_budget_bytes)
                    and (self.local_prompt_token_limit is None or tokens <= self.local_prompt_token_limit))
        before_bytes, before_tokens = measure()
        size, tokens = before_bytes, before_tokens
        changed = []
        archived_selections = 0
        current_selections = []
        current_user = max((i for i, row in enumerate(canonical) if row.get("role") == "user"), default=-1)
        page_selections = archive_read is not None and "context_read" in read_only_tools and any(
            tool.get("name") == "context_read" for tool in tools)
        # Recent batches retain exact visible content, calls and results,
        # including mixed read/mutation batches. Only auxiliary thinking keys
        # above are omitted; no partial pair or altered call ID is produced.
        groups, current = [], None
        for index, message in enumerate(active):
            if message.get("role") == "assistant":
                rows = message.get("tool_calls")
                current = None
                if isinstance(rows, list) and rows:
                    calls = {row.get("id"): row for row in rows if isinstance(row, dict)}
                    if len(calls) == len(rows):
                        current = dict(calls=calls, results=[])
                        groups.append(current)
            elif message.get("role") == "tool" and current is not None:
                current["results"].append((index, message))
            else:
                current = None
        if not pending and (aggressive or not fits(size, tokens)):
            for group in groups[:-2]:
                results = group["results"]
                if (len(results) != len(group["calls"]) or
                        {m.get("tool_call_id") for _, m in results} != set(group["calls"])):
                    continue
                for index, message in results:
                    call_id = message.get("tool_call_id")
                    call = group["calls"][call_id]
                    function = call.get("function", {})
                    name, original = function.get("name"), message.get("content")
                    if not isinstance(original, str): continue
                    historical_gm = name == "gm_execute" and current_user >= 0 and page_selections
                    if index in protected and not historical_gm: continue
                    try:
                        args = _decode(function["arguments"])
                        fingerprint = hashlib.sha256(_packed([name, args], self.max_request_bytes)).hexdigest()
                        if fingerprint in unknown: continue
                        full = canonical[index]["content"]
                        result = _decode(full)
                        page_selection = historical_gm and _pageable_gm_selection(result, args)
                        if not page_selection and (index in protected or
                                not self._read_only_call(name, args, read_only_tools) or protected_read_evidence(result)):
                            continue
                    except (KeyError, TypeError, ValueError, RecursionError, UnicodeError): continue
                    raw = full.encode()
                    reference = dict(transcriptMessage=positions[index], toolCallId=call_id,
                        resultSHA256=hashlib.sha256(raw).hexdigest(), resultBytes=len(raw))
                    path = ['conversationArchive', str(positions[index]), 'content']
                    if page_selection:
                        selection = result["result"]["selection"]
                        raw_self = selection["rawSelf"]
                        selection["rawSelf"] = {key:raw_self[key] for key in
                            ("guid", "present", "mapKnown", "mapId", "targetKnown", "targetGuid") if key in raw_self}
                        result["hostArchivedSelection"] = dict(reference, field="result.selection.rawSelf", contextPath=path)
                        marker = result
                    else:
                        marker = dict(hostArchivedRead=reference, tool=name,
                            note="Historical pure-read body omitted from this API copy, not a summary or current fact. "
                                "Exact call and full result remain in the same durable transcript. "
                                "Refresh the original read for current facts; no action or receipt was omitted.")
                        if archive_read is not None: marker['contextPath'] = path
                    replacement = _packed(marker, self.max_request_bytes*8).decode()
                    if len(replacement.encode()) >= len(original.encode()): continue
                    if page_selection and index > current_user:
                        current_selections.append((index,replacement,reference,full))
                        continue
                    if archive_read is not None:
                        archive_read(copy.deepcopy(reference), full)
                    projected[index]["content"] = replacement
                    if page_selection: archived_selections += 1
                    else: changed.append(reference)
        if changed or archived_selections: size, tokens = measure()
        # A long running owner turn can itself outgrow the window. Only defer its older
        # ancillary World snapshots if paging earlier turns still leaves the payload over budget.
        if current_selections and not fits(size, tokens):
            for index, replacement, reference, full in current_selections:
                archive_read(copy.deepcopy(reference), full)
                projected[index]["content"] = replacement
            archived_selections += len(current_selections)
            size, tokens = measure()
        lookup_count = 0
        if page_selections and not pending and (aggressive or not fits(size, tokens)):
            from gm_lookup_context import project_lookup_feedback
            for group in groups:
                results = group["results"]
                if (len(results) != len(group["calls"]) or
                        {row.get("tool_call_id") for _,row in results} != set(group["calls"])): continue
                for index,row in results:
                    call_id = row["tool_call_id"]
                    function = group["calls"][call_id].get("function",{})
                    if function.get("name") != "gm_execute": continue
                    try:
                        args = _decode(function["arguments"])
                        if not isinstance(args,dict) or not str(args.get("command","")).lower().startswith(".lookup "): continue
                        if hashlib.sha256(_packed(["gm_execute",args], self.max_request_bytes)).hexdigest() in unknown: continue
                        full = canonical[index]["content"]
                        if not _pageable_gm_selection(_decode(full),args): continue
                        raw = full.encode()
                        pos = positions[index]
                        reference = dict(transcriptMessage=pos,toolCallId=call_id,resultSHA256=hashlib.sha256(raw).hexdigest(),
                            resultBytes=len(raw),contextPath=["conversationArchive",str(pos),"content"])
                        existing = projected[index]["content"]
                        view = project_lookup_feedback(_decode(existing),args,reference)
                        if view is None: continue
                        replacement = _packed(view,self.max_request_bytes*8).decode()
                        if len(replacement.encode()) >= len(existing.encode()): continue
                    except (KeyError,TypeError,ValueError,UnicodeError,RecursionError): continue
                    archive_read(reference, full)
                    projected[index]["content"] = replacement
                    lookup_count += 1
            if lookup_count: size, tokens = measure()
        # A long turn keeps issuing actions. Their full bodies would grow the
        # protected floor without bound, so once paging reads is not enough,
        # each older completed action keeps its exact call, its outcome fields
        # and an archive reference. The newest two batches, pending writes and
        # UNKNOWN results stay verbatim: custody is preserved, size is bounded.
        compacted_actions = []
        if not pending and not fits(size, tokens):
            for group in groups[:-2]:
                results = group["results"]
                if (len(results) != len(group["calls"]) or
                        {m.get("tool_call_id") for _, m in results} != set(group["calls"])):
                    continue
                for index, message in results:
                    if index not in protected: continue
                    call_id = message.get("tool_call_id")
                    function = group["calls"][call_id].get("function", {})
                    name, original = function.get("name"), message.get("content")
                    if not isinstance(original, str): continue
                    try:
                        args = _decode(function["arguments"])
                        if hashlib.sha256(_packed([name, args], self.max_request_bytes)).hexdigest() in unknown: continue
                        full = canonical[index]["content"]
                        result = _decode(full)
                    except (KeyError, TypeError, ValueError, RecursionError, UnicodeError): continue
                    if not isinstance(result, dict) or _read_custody(result): continue
                    if any(result.get(key) is True for key in ("outcomeUnknown", "uncertain", "pending")): continue
                    raw = full.encode()
                    reference = dict(transcriptMessage=positions[index], toolCallId=call_id,
                        resultSHA256=hashlib.sha256(raw).hexdigest(), resultBytes=len(raw))
                    marker = dict(hostCompactedActionResult=reference, tool=name,
                        outcome=_scalar_outcome(result),
                        note="Completed action from earlier in this turn. Its exact call and full result remain in the "
                            "durable transcript; outcome fields are copied verbatim. Not a current fact.")
                    if archive_read is not None:
                        marker["contextPath"] = ["conversationArchive", str(positions[index]), "content"]
                    replacement = _packed(marker, self.max_request_bytes*8).decode()
                    if len(replacement.encode()) >= len(original.encode()): continue
                    if archive_read is not None:
                        archive_read(copy.deepcopy(reference), full)
                    projected[index]["content"] = replacement
                    compacted_actions.append(reference)
            if compacted_actions: size, tokens = measure()
        audit = dict(reason="context_overflow" if aggressive else "configured_budget",
            canonicalMessagesUnchanged=True, archivedReadResults=changed, archivedSelectionSnapshotCount=archived_selections,
            pagedItemLookupCount=lookup_count, compactedActionResults=compacted_actions,
            archivedAssistantReasoning=auxiliary,
            beforeBytes=before_bytes, afterBytes=size, byteLimit=self.local_prompt_budget_bytes,
            beforeTokens=before_tokens, afterTokens=tokens, tokenLimit=self.local_prompt_token_limit,
            tokenCountKnown=tokens is not None, exactPayloadSHA256=hashlib.sha256(
                _packed(payload(), self.max_request_bytes*8)).hexdigest())
        if archived_turns is not None: audit["priorOwnerTurns"] = archived_turns
        if isinstance(self.local_token_counter, LMStudioPromptCounter):
            audit['meter'] = copy.deepcopy(self.local_token_counter.last_measurement)
        self.last_receipt["promptBudget"] = copy.deepcopy(audit)
        if callable(getattr(self,'_telemetry_callback',None)):
            self._emit('provider_context',requestIndex=self.last_receipt.get('httpRequests',0)+1,source='sdk_tool_aware_template' if isinstance(self.local_token_counter,LMStudioPromptCounter) else 'configured_token_counter',
                       contextUsedTokens=tokens,configuredLimitTokens=self.local_prompt_token_limit,contextWindowTokens=None,
                       tokenCountKnown=tokens is not None,payloadBytes=size,payloadSHA256=audit['exactPayloadSHA256'])
        if not fits(size, tokens):
            raise ModelError("local_prompt_protected_floor_exceeds_budget")
        return payload(), audit

    def _local_context_overflow(self, error):
        # An HTTP 400/413 rejection, or an in-band SSE error event on an HTTP 200
        # stream (LM Studio reports KV/context overflow this way). Neither
        # produced parsed tool calls, so neither has anything to dispatch.
        if self.provider != "local" or not (error.reason == "provider_http_error" and
                self.last_receipt.get("httpStatus") in (400, 413) or error.reason == "provider_stream_error"):
            return False
        return context_overflow_diagnostic(self.last_receipt.get("providerError"))

    def _generate_natural(self, system, messages, reply_schema, tools, dispatch, *, cancelled,
                          request_id, progress, transcript_path, conversation_key, assistant_text, read_only_tools, archive_read,
                          archive_history=None, allow_empty=False, preflight_resume=None):
        identifier = request_id or uuid.uuid4().hex
        self.last_receipt = dict(requestId=identifier, execution="direct_api", provider=self.provider,
            requestedModel=self.model, baseURL=self.base_url, outcome="in_progress", httpRequests=0,
            toolCalls=0, tools=[], omittedTools=0, usage={}, naturalConversation=True)
        deadline = None if self.timeout is None else time.monotonic()+self.timeout
        try:
            if (not isinstance(system, str) or not isinstance(messages, list) or not isinstance(tools, list)
                    or len(tools)>64 or not callable(dispatch) or archive_read is not None and not callable(archive_read)
                    or archive_history is not None and not callable(archive_history)):
                raise ModelError("invalid_generation_input")
            if (self.provider == "local" and (self.local_prompt_budget_bytes is not None or
                    self.local_prompt_token_limit is not None) and transcript_path is None):
                raise ModelError("local_prompt_budget_requires_durable_transcript")
            if not isinstance(identifier, str) or re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", identifier) is None:
                raise ModelError("invalid_request_id")
            if conversation_key is None and transcript_path is None: conversation_key = "in-memory"
            if not isinstance(conversation_key, str) or not 0 < len(conversation_key) <= 4096:
                raise ModelError("conversation_identity_required")
            functions = {}
            if read_only_tools is None: read_only_tools = frozenset()
            if not isinstance(read_only_tools, (list, tuple, set, frozenset)) or not all(isinstance(name, str) for name in read_only_tools):
                raise ModelError("invalid_read_only_tool_declaration")
            read_only_tools = frozenset(read_only_tools)
            for row in copy.deepcopy(tools):
                function = row.get("function") if isinstance(row, dict) and row.get("type")=="function" else None
                if (not isinstance(function, dict) or not isinstance(function.get("name"), str)
                        or re.fullmatch(r"[A-Za-z_][A-Za-z0-9_-]{0,63}", function["name"]) is None
                        or function["name"] in functions or function["name"]==FINAL_REPLY
                        or not isinstance(function.get("parameters"), dict)):
                    raise ModelError("invalid_tool_schema")
                functions[function["name"]] = {k:function[k] for k in ("name", "description", "parameters") if k in function}
            # Optional compatibility for existing explicit control actions;
            # ordinary conversation is normal assistant text, never forced JSON.
            if reply_schema is not None:
                functions[FINAL_REPLY] = dict(name=FINAL_REPLY, description=
                    "Optional structured game control reply. Ordinary conversation needs no tool.", parameters=copy.deepcopy(reply_schema))
            incoming = []
            for message in copy.deepcopy(messages):
                if (not isinstance(message, dict) or message.get("role") not in ("user", "assistant")
                        or not isinstance(message.get("content"), str)):
                    raise ModelError("invalid_message")
                incoming.append(dict(role="model" if message["role"]=="assistant" else "user", parts=[dict(text=message["content"])])
                    if self.provider=="gemini" else dict(role=message["role"], content=message["content"]))
            binding = json.dumps([self.provider, self.model, self.base_url, conversation_key], separators=(",", ":"))
            with _Transcript(transcript_path, binding, self.max_request_bytes*8, self._conversations) as journal:
                state = journal.state
                conversation = state["messages"]
                # Recover an interrupted tool exchange as factual results, not
                # commands waiting to be retried by this or the next listener.
                if state["pending"]:
                    pending = state["pending"]
                    recovered = []
                    for row in pending["calls"]:
                        call = row["call"]
                        result = row.get("result")
                        if result is None:
                            if row.get("readOnly", False):
                                result = dict(ok=False, readOnly=True, refreshAllowed=True, reason="read_interrupted")
                            else:
                                result = dict(ok=False, outcomeUnknown=row["phase"]=="entered", replayAllowed=False,
                                              reason="interrupted_tool_exchange" if row["phase"]=="entered" else "not_dispatched")
                        if isinstance(result, dict) and result.get("outcomeUnknown") is True and not row.get("readOnly", False):
                            state["unknown"][call["fingerprint"]] = copy.deepcopy(result)
                        recovered.append((call, result))
                    self._append_results(conversation, None, recovered, append_native=False)
                    state["pending"] = None
                    journal.save()
                digest = hashlib.sha256(_packed(incoming, self.max_request_bytes)).hexdigest()
                prior = state["requests"].get(identifier)
                if prior is not None:
                    if prior["inputSHA256"] != digest: raise ModelError("conversation_request_identity_changed")
                    proof = dict(requestId=identifier, reason="local_prompt_protected_floor_exceeds_budget", httpRequests=0, toolCalls=0)
                    first = prior.get("firstMessage")
                    # The host supplies this only after reading the original bound
                    # private failure receipt. Old journals have no phase marker;
                    # exact original user-only input and zero seen tools are also
                    # required. Once HTTP may enter, no old receipt can reopen it.
                    valid_proof = (isinstance(preflight_resume,dict) and preflight_resume == proof
                        and type(preflight_resume.get("httpRequests")) is int and type(preflight_resume.get("toolCalls")) is int)
                    if (not valid_proof or prior.get("httpEntered") is not False and "httpEntered" in prior
                            or "httpEntered" in prior and prior.get("preflightFailure") != proof
                            or "endMessage" in prior or type(first) is not int or first < 0
                            or conversation[first:] != incoming or state["seen"].get(identifier) != {}
                            or state["pending"] is not None):
                        raise ModelError("conversation_request_already_entered")
                    owner_turn_start = first
                    prior.setdefault("preflightAttempts", []).append(dict(proof, legacy="httpEntered" not in prior))
                else:
                    if preflight_resume is not None: raise ModelError("original_preflight_request_required")
                    owner_turn_start = len(conversation)
                    state["requests"][identifier] = dict(inputSHA256=digest,firstMessage=owner_turn_start,httpEntered=False)
                    conversation.extend(incoming)
                    state["seen"][identifier] = {}
                seen = state["seen"][identifier]
                journal.save()
                local_window = None
                archived_turns = None
                enabled = self.provider == "local" and (self.local_prompt_budget_bytes is not None or
                    self.local_prompt_token_limit is not None)
                if (enabled and archive_history is not None and archive_read is not None
                        and "context_read" in functions and "context_read" in read_only_tools and not state["pending"]):
                    plan = _gm_history_window(conversation,owner_turn_start,state["requests"],read_only_tools,
                        state["unknown"],incoming,self.max_request_bytes)
                    if plan is not None:
                        local_window, history, archived_turns = plan
                        archive_history(history)
                        system = ("Host conversation archive. Earlier messages and original native command receipts "
                            "are available through context_read. Each turn identifies any observed reply and each write retains its "
                            "transport and effect evidence. Use the current owner instruction for new actions. " +
                            json.dumps(archived_turns,separators=(",",":")) + "\n" + system)
                index = 0
                while self.natural_tool_rounds is None or index < self.natural_tool_rounds:
                    self._check(cancelled, deadline)
                    positions = None if local_window is None else local_window + list(range(owner_turn_start,len(conversation)))
                    window = conversation if positions is None else [conversation[i] for i in positions]
                    active = self._active_conversation(window, read_only_tools, state["unknown"], state["pending"],
                        protect_local=enabled,transcript_indices=positions)
                    def prepare(aggressive=False):
                        self.last_receipt.pop("promptBudget", None)
                        try:
                            retained = state.get("compactHistoricalReads") is True and not aggressive
                            prepared, audit = self._local_prompt(system, active, list(functions.values()), read_only_tools,
                                state["unknown"], state["pending"], canonical=window, aggressive=aggressive or retained,
                                archive_read=archive_read,transcript_indices=positions,archived_turns=archived_turns)
                            if retained:
                                audit["reason"] = "retained_overflow_projection"
                                self.last_receipt["promptBudget"] = audit
                            return prepared
                        except ModelError as error:
                            if (error.reason == "local_prompt_protected_floor_exceeds_budget"
                                    and self.last_receipt["httpRequests"] == 0 and self.last_receipt["toolCalls"] == 0
                                    and state["requests"][identifier].get("httpEntered") is not True):
                                state["requests"][identifier]["preflightFailure"] = dict(
                                    requestId=identifier,reason=error.reason,httpRequests=0,toolCalls=0)
                                journal.save()
                            raise
                        finally:
                            audit = copy.deepcopy(self.last_receipt.get("promptBudget"))
                            if audit is not None:
                                state.setdefault("contextProjections", []).append(dict(requestId=identifier,
                                    round=index, **audit))
                                journal.save()  # References only; never changes original messages/results.
                    payload = prepare() if enabled else self._payload(system, active, list(functions.values()), natural=True)
                    try:
                        state["requests"][identifier]["httpEntered"] = True
                        journal.save()  # Before any provider request can leave this process.
                        value = self._natural_http(payload, cancelled, deadline, progress)
                    except ModelError as error:
                        if not enabled or not self._local_context_overflow(error) or "contextOverflowRecovery" in self.last_receipt:
                            raise
                        recovery = dict(httpStatus=self.last_receipt.get("httpStatus"),
                            providerError=copy.deepcopy(self.last_receipt.get("providerError", {})),
                            retryStarted=False, recovered=False)
                        self.last_receipt["contextOverflowRecovery"] = recovery
                        smaller = prepare(aggressive=True)
                        if len(_packed(smaller, self.max_request_bytes)) >= len(_packed(payload, self.max_request_bytes)):
                            raise ModelError("local_context_overflow_no_safe_reduction") from error
                        state["compactHistoricalReads"] = True
                        journal.save()  # Reuse the safer projection in later rounds/restarts, not the rejected window.
                        self._check(cancelled, deadline)
                        recovery["retryStarted"] = True
                        for key in ("httpStatus", "providerError", "transportErrorType"):
                            self.last_receipt.pop(key, None)
                        # The rejected HTTP response yielded no calls. Only a
                        # genuinely smaller projection is retried, in this same
                        # request/journal/seen namespace, never dispatch again.
                        value = self._natural_http(smaller, cancelled, deadline, progress)
                        recovery["recovered"] = True
                    native, calls = self._parse(value, index)
                    self._check(cancelled, deadline)
                    if not calls:
                        text = self._text(native)
                        if not text and (allow_empty is not True or not self._explicit_empty_completion(value,native)):
                            raise ModelError("provider_empty_reply")
                        conversation.append(native)
                        state["requests"][identifier]["endMessage"] = len(conversation)
                        journal.save()
                        self.last_receipt["outcome"] = "completed"
                        return dict(text=text, emote="NONE", action="NONE")
                    if len(calls)>16: raise ModelError("unbounded_tool_calls")
                    identifiers = set()
                    for call in calls:
                        if (not isinstance(call["id"], str) or not 1 <= len(call["id"]) <= 256 or call["id"] in identifiers
                                or call["name"] not in functions or not isinstance(call["arguments"], dict)):
                            raise ModelError("invalid_tool_call")
                        identifiers.add(call["id"])
                        _schema(call["arguments"], functions[call["name"]]["parameters"])
                        call["fingerprint"] = hashlib.sha256(_packed([call["name"], call["arguments"]], self.max_request_bytes)).hexdigest()
                        if call["id"] in seen and seen[call["id"]][0] != call["fingerprint"]:
                            raise ModelError("tool_call_identity_changed")
                    if any(call["name"]==FINAL_REPLY for call in calls):
                        if len(calls)!=1: raise ModelError("mixed_final_reply")
                        conversation.append(native)
                        self._append_results(conversation, None, [(calls[0], dict(replyReturned=True))], append_native=False)
                        state["requests"][identifier]["endMessage"] = len(conversation)
                        journal.save()
                        self.last_receipt["outcome"] = "completed"
                        return copy.deepcopy(calls[0]["arguments"])
                    conversation.append(native)
                    state["pending"] = dict(calls=[dict(call=call, phase="not_entered", readOnly=self._read_only_call(call["name"], call["arguments"], read_only_tools)) for call in calls])
                    journal.save()
                    text = self._text(native)
                    if text and assistant_text is not None:
                        self._check(cancelled, deadline)
                        assistant_text(text)
                    results = []
                    for row in state["pending"]["calls"]:
                        call = row["call"]
                        self._check(cancelled, deadline)
                        fingerprint = call["fingerprint"]
                        if call["id"] in seen:
                            returned = copy.deepcopy(seen[call["id"]][1])
                        elif fingerprint in state["unknown"]:
                            returned = copy.deepcopy(state["unknown"][fingerprint])
                        else:
                            row["phase"] = "entered"
                            journal.save()  # Written before the caller can enter a mutation.
                            try:
                                self._check(cancelled, deadline)
                            except Cancelled:
                                row["phase"], row["result"] = "returned", dict(ok=False, reason="not_dispatched", outcomeUnknown=False)
                                journal.save()
                                raise
                            self.last_receipt["toolCalls"] += 1
                            try:
                                returned = dispatch(call["name"], copy.deepcopy(call["arguments"]))
                                _packed(returned, self.max_request_bytes)
                            except BaseException as error:
                                if row["readOnly"]:
                                    returned = dict(ok=False, readOnly=True, refreshAllowed=True,
                                        reason="read_failed", errorType=type(error).__name__)
                                else:
                                    row["result"] = dict(ok=False, outcomeUnknown=True, replayAllowed=False,
                                        reason="tool_outcome_unknown", receipt=copy.deepcopy(getattr(error, "receipt", {})))
                                    state["unknown"][fingerprint] = copy.deepcopy(row["result"])
                                    journal.save()
                                    raise ModelError("tool_outcome_unknown") from error
                        row["phase"], row["result"] = "returned", copy.deepcopy(returned)
                        seen[call["id"]] = [fingerprint, copy.deepcopy(returned)]
                        journal.save()
                        results.append((call, returned))
                        if isinstance(returned, dict) and returned.get("outcomeUnknown") is True:
                            raise ModelError("tool_outcome_unknown")
                        self._check(cancelled, deadline)
                    self._append_results(conversation, None, results, append_native=False)
                    state["pending"] = None
                    journal.save()
                    index += 1
                raise ModelError("tool_round_bound")
        except BaseException as error:
            reason = error.reason if isinstance(error, ModelError) else type(error).__name__
            self.last_receipt.update(outcome="cancelled" if isinstance(error, Cancelled) else "failed", reason=reason)
            if isinstance(error, Cancelled): raise Cancelled(reason, self.last_receipt) from None
            raise ModelError(reason, self.last_receipt) from error

    def generate(self, system, messages, reply_schema, tools, dispatch, *, cancelled=None, request_id=None, progress=None,
                 natural=False, transcript_path=None, conversation_key=None, assistant_text=None, read_only_tools=None,
                 archive_read=None, archive_history=None, allow_empty=False, preflight_resume=None, telemetry=None):
        self._telemetry_callback=telemetry
        self._telemetry_sequence=0
        self._streamed_requests=set()
        self._telemetry_usage_reports=0
        self._telemetry_usage_totals={}
        self._telemetry_usage_unknown=set()
        if natural:
            return self._generate_natural(system, messages, reply_schema, tools, dispatch, cancelled=cancelled,
                request_id=request_id, progress=progress, transcript_path=transcript_path, conversation_key=conversation_key,
                assistant_text=assistant_text, read_only_tools=read_only_tools, archive_read=archive_read,
                archive_history=archive_history, allow_empty=allow_empty, preflight_resume=preflight_resume)
        if preflight_resume is not None: raise ModelError("natural_preflight_resume_required")
        identifier = request_id or uuid.uuid4().hex
        self.last_receipt = dict(requestId=identifier,execution="direct_api",provider=self.provider,
            requestedModel=self.model,baseURL=self.base_url,outcome="in_progress",httpRequests=0,
            toolCalls=0,tools=[],omittedTools=0,usage={})
        deadline = None if self.timeout is None else time.monotonic()+self.timeout
        try:
            if not isinstance(system,str) or not isinstance(messages,list) or not isinstance(tools,list) or len(tools)>64 or not callable(dispatch):
                raise ModelError("invalid_generation_input")
            if not isinstance(identifier,str) or re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}",identifier) is None:
                raise ModelError("invalid_request_id")
            functions = {}
            for tool in copy.deepcopy(tools):
                function = tool.get("function") if isinstance(tool,dict) and tool.get("type")=="function" else None
                if (not isinstance(function,dict) or not isinstance(function.get("name"),str)
                        or re.fullmatch(r"[A-Za-z_][A-Za-z0-9_-]{0,63}",function["name"]) is None
                        or function["name"] in functions or function["name"]==FINAL_REPLY
                        or not isinstance(function.get("parameters"),dict)):
                    raise ModelError("invalid_tool_schema")
                functions[function["name"]] = {k:function[k] for k in ("name","description","parameters") if k in function}
            functions[FINAL_REPLY] = dict(name=FINAL_REPLY,description="Finish with the caller's exact reply JSON, after tool results. Call this alone.",parameters=copy.deepcopy(reply_schema))
            system += "\nFinish using final_reply alone, after observing any tool results. Never mix final_reply with another call."
            conversation = []
            for message in copy.deepcopy(messages):
                if not isinstance(message,dict) or message.get("role") not in ("user","assistant") or not isinstance(message.get("content"),str):
                    raise ModelError("invalid_message")
                conversation.append(dict(role="model" if message["role"]=="assistant" else "user",parts=[dict(text=message["content"])])
                    if self.provider=="gemini" else dict(role=message["role"],content=message["content"]))
            seen = {}
            for index in range(self.max_tool_rounds):
                self._check(cancelled, deadline)
                value = self._http(self._payload(system,conversation,list(functions.values())),cancelled,deadline,progress)
                native, calls = self._parse(value,index)
                if not calls or len(calls)>16:
                    raise ModelError("missing_or_unbounded_tool_calls")
                identifiers = set()
                for call in calls:
                    if (not isinstance(call["id"],str) or not 1<=len(call["id"])<=256 or call["id"] in identifiers
                            or call["name"] not in functions or not isinstance(call["arguments"],dict)):
                        raise ModelError("invalid_tool_call")
                    identifiers.add(call["id"])
                    _schema(call["arguments"],functions[call["name"]]["parameters"])
                    call["fingerprint"] = hashlib.sha256(_packed([call["name"],call["arguments"]],self.max_request_bytes)).hexdigest()
                    if call["id"] in seen and seen[call["id"]][0] != call["fingerprint"]:
                        raise ModelError("tool_call_identity_changed")
                self._check(cancelled, deadline)
                if any(c["name"]==FINAL_REPLY for c in calls):
                    if len(calls)!=1:raise ModelError("mixed_final_reply")
                    self.last_receipt["outcome"] = "completed"
                    return copy.deepcopy(calls[0]["arguments"])
                results = []
                for call in calls:
                    self._check(cancelled, deadline)
                    fingerprint = call["fingerprint"]
                    if call["id"] in seen:
                        previous, returned = seen[call["id"]]
                        if previous!=fingerprint:raise ModelError("tool_call_identity_changed")
                        results.append((call,copy.deepcopy(returned)))
                        continue
                    row = dict(id=_safe(call["id"],128),name=call["name"],outcome="unknown")
                    self.last_receipt["toolCalls"] += 1
                    self.last_receipt["tools"].append(row)
                    if len(self.last_receipt["tools"])>16:
                        self.last_receipt["tools"].pop(0);self.last_receipt["omittedTools"]+=1
                    try:
                        returned = dispatch(call["name"],copy.deepcopy(call["arguments"]))
                    except BaseException as error:
                        row["errorType"] = type(error).__name__
                        if isinstance(error,ToolOutcomeUnknown) or getattr(error,"outcome_unknown",False):
                            raise ModelError("tool_outcome_unknown") from error
                        raise ModelError("tool_dispatch_failed") from error
                    _packed(returned,self.max_request_bytes)
                    if isinstance(returned,dict) and returned.get("outcomeUnknown") is True:
                        raise ModelError("tool_outcome_unknown")
                    row["outcome"] = "returned"
                    seen[call["id"]] = (fingerprint,copy.deepcopy(returned))
                    results.append((call,returned))
                    self._check(cancelled, deadline)
                self._append_results(conversation,native,results)
            raise ModelError("tool_round_bound")
        except BaseException as error:
            reason = error.reason if isinstance(error,ModelError) else type(error).__name__
            self.last_receipt.update(outcome="cancelled" if isinstance(error,Cancelled) else "failed",reason=reason)
            if isinstance(error,Cancelled):raise Cancelled(reason,self.last_receipt) from None
            raise ModelError(reason,self.last_receipt) from error
