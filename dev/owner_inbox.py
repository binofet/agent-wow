"""Private external-owner inbox for the existing captain, never game chat."""
from collections import OrderedDict
from contextlib import contextmanager
import fcntl
import json
import os
from pathlib import Path
import re
import stat
import time
import uuid

MAX_PROMPT_BYTES = 32768
MAX_EVENT_BYTES = 8 * 1024 * 1024
RECENT_MESSAGES = 100
NON_CONSUMING_GOAL_PHASES = frozenset(('complete', 'completing', 'cancelled', 'body_changed', 'cancellation_requested', 'cancellation_unconfirmed'))


class InboxError(ValueError):
    pass


def _directory(path):
    path = Path(path).absolute()
    try:
        info = path.lstat()
    except OSError:
        raise InboxError('captain_state_unavailable') from None
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        raise InboxError('owned_private_captain_state_required')
    return path


def _open(path, flags):
    try:
        fd = os.open(path, flags | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)
    except OSError:
        raise InboxError('private_inbox_file_unavailable') from None
    info = os.fstat(fd)
    if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_nlink != 1 or info.st_mode & 0o077:
        os.close(fd)
        raise InboxError('private_inbox_file_required')
    return fd


def _json(path):
    with os.fdopen(_open(path, os.O_RDONLY), 'rb') as stream:
        raw = stream.read(MAX_EVENT_BYTES + 1)
    try:
        value = json.loads(raw) if len(raw) <= MAX_EVENT_BYTES else None
    except (ValueError, UnicodeError):
        value = None
    if not isinstance(value, dict):
        raise InboxError('invalid_captain_state')
    return value


def _valid_binding(binding):
    return (isinstance(binding, dict) and set(binding) == {'sessionId', 'selfGuid', 'goalId'}
        and isinstance(binding['sessionId'], str) and re.fullmatch(r'[A-Za-z0-9._-]{1,128}', binding['sessionId'])
        and isinstance(binding['selfGuid'], str) and re.fullmatch(r'[1-9][0-9]{0,14}', binding['selfGuid'])
        and int(binding['selfGuid']) < 2**48 and isinstance(binding['goalId'], str)
        and re.fullmatch(r'[A-Za-z0-9_.:-]{1,80}', binding['goalId']))


@contextmanager
def _store(state_dir, *, create=False, blocking=True):
    state = _directory(state_dir)
    folder = state / 'owner-inbox'
    if create:
        folder.mkdir(mode=0o700, exist_ok=True)
    _directory(folder)
    with os.fdopen(_open(folder / 'lock', os.O_RDWR | (os.O_CREAT if create else 0)), 'a+b') as lock:
        try:fcntl.flock(lock, fcntl.LOCK_EX | (0 if blocking else fcntl.LOCK_NB))
        except BlockingIOError:raise InboxError('diagnostic_publication_busy') from None
        yield state, folder


def _events(folder):
    path = folder / 'events.ndjson'
    if not path.exists():
        return
    with os.fdopen(_open(path, os.O_RDONLY), 'rb') as stream:
        sequence = 0
        while True:
            raw = stream.readline(MAX_EVENT_BYTES + 1)
            if not raw:
                return
            if len(raw) > MAX_EVENT_BYTES or not raw.endswith(b'\n'):
                raise InboxError('inbox_journal_needs_reconciliation')
            try:
                value = json.loads(raw)
            except (ValueError, UnicodeError):
                raise InboxError('inbox_journal_needs_reconciliation') from None
            if (not isinstance(value, dict) or type(value.get('sequence')) is not int
                    or value['sequence'] != sequence + 1 or not _valid_binding(value.get('binding'))
                    or value.get('kind') not in ('binding', 'prompt', 'prompt_state', 'reply')):
                raise InboxError('inbox_journal_needs_reconciliation')
            sequence = value['sequence']
            yield value


def _append(folder, value, sequence):
    value = dict(value, sequence=sequence + 1, createdAtUnixMs=int(time.time() * 1000))
    raw = (json.dumps(value, ensure_ascii=False, separators=(',', ':')) + '\n').encode('utf-8')
    if len(raw) > MAX_EVENT_BYTES:
        raise InboxError('inbox_event_exceeds_value_budget')
    with os.fdopen(_open(folder / 'events.ndjson', os.O_WRONLY | os.O_APPEND | os.O_CREAT), 'ab') as stream:
        stream.write(raw)
        stream.flush()
        os.fsync(stream.fileno())
    fd = os.open(folder, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)
    return value


def _tail(folder):
    last = None
    for last in _events(folder):
        pass
    return last


def _binding(folder):
    binding=None
    for row in _events(folder):
        if row['kind']=='binding':binding=row['binding']
    return binding


def initialize(state_dir, binding, recover=False):
    """Captain-only: publish its positively observed scope, retaining history."""
    if not _valid_binding(binding):
        raise InboxError('exact_captain_binding_required')
    with _store(state_dir, create=True) as (_, folder):
        last = _tail(folder)
        if _binding(folder) != binding:
            last=_append(folder, dict(kind='binding', binding=dict(binding)), last['sequence'] if last else 0)
        if recover:
            processing={}
            for row in _events(folder):
                if row['kind']=='prompt_state':processing[row['requestId']]=row
            for row in processing.values():
                if row['status']=='processing':
                    last=_append(folder,dict(row,kind='prompt_state',status='unknown'),last['sequence'])


def _current(state, folder, expected_session_id=None):
    status = _json(state / 'status.json')
    binding = _binding(folder)
    if (not binding or status.get('ownerInboxEnabled') is not True
            or status.get('phase') in ('stopped', 'starting', 'reconnecting')
            or status.get('coreSessionId') != binding['sessionId']
            or str(status.get('coreCharacterGuid')) != binding['selfGuid']
            or status.get('ownerGoalId') != binding['goalId']):
        raise InboxError('current_captain_binding_unavailable')
    goal_state = _json(state / 'external-owner-goal.json')
    if goal_state.get('phase') != 'active' or status.get('ownerGoalPhase') in NON_CONSUMING_GOAL_PHASES:
        raise InboxError('captain_goal_not_accepting_feedback')
    # An owned host lock, not a reused PID or old status file, proves liveness.
    with os.fdopen(_open(state / 'lock', os.O_RDWR), 'r+b') as host_lock:
        try:
            fcntl.flock(host_lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            pass
        else:
            fcntl.flock(host_lock, fcntl.LOCK_UN)
            raise InboxError('captain_not_running')
    if expected_session_id is not None and expected_session_id != binding['sessionId']:
        raise InboxError('captain_session_changed')
    return binding, status


def _receipt(row, status='queued'):
    return dict(requestId=row['requestId'], sequence=row['sequence'], sessionId=row['binding']['sessionId'],
        status=status, text=row['text'], createdAtUnixMs=row['createdAtUnixMs'])


def submit_prompt(state_dir, text, request_id, expected_session_id):
    try:
        valid = isinstance(text, str) and bool(text.strip()) and len(text.encode('utf-8')) <= MAX_PROMPT_BYTES
    except UnicodeError:
        valid = False
    if not valid:
        raise InboxError('prompt_requires_1_to_32768_utf8_bytes')
    try:
        canonical = str(uuid.UUID(request_id))
    except (ValueError, TypeError, AttributeError):
        raise InboxError('canonical_uuid_request_id_required') from None
    if canonical != request_id:
        raise InboxError('canonical_uuid_request_id_required')
    with _store(state_dir) as (state, folder):
        binding, _ = _current(state, folder, expected_session_id)
        original, phase, last = None, 'queued', None
        for row in _events(folder):
            last = row
            if row.get('requestId') == request_id:
                if row['kind'] == 'prompt':
                    original = row
                elif row['kind'] == 'prompt_state':
                    phase = row['status']
        if original is not None:
            if original['text'] != text or original['binding'] != binding:
                raise InboxError('request_id_conflict')
            return _receipt(original, phase)
        row = _append(folder, dict(kind='prompt', binding=dict(binding), requestId=request_id, text=text), last['sequence'])
        return _receipt(row)


def pending(state_dir, binding, after_sequence=0):
    """Captain-only factual queue read; no selector or transport retry."""
    with _store(state_dir) as (_, folder):
        rows = OrderedDict()
        for row in _events(folder):
            if row['binding'] != binding:
                continue
            if row['kind'] == 'prompt' and row['sequence'] > after_sequence:
                rows[row['requestId']] = row
            elif row['kind'] == 'prompt_state' and row['status'] != 'queued':
                rows.pop(row['requestId'], None)
        return list(rows.values())


def mark(state_dir, binding, requests, status, turn_key):
    if status not in ('processing', 'processed', 'interrupted', 'unknown', 'undelivered'):
        raise InboxError('invalid_prompt_state')
    with _store(state_dir) as (_, folder):
        wanted=set(requests);found=set();last=0
        for row in _events(folder):
            last=row['sequence']
            if row['kind']=='prompt' and row.get('requestId') in wanted:
                if row['binding']!=binding:raise InboxError('prompt_binding_changed')
                found.add(row['requestId'])
        if found!=wanted:raise InboxError('prompt_binding_changed')
        for request_id in requests:
            row=_append(folder,dict(kind='prompt_state',binding=dict(binding),requestId=request_id,
                status=status,turnKey=turn_key),last)
            last=row['sequence']


def natural_text(text):
    if not isinstance(text, str):
        return ''
    # Providers' separate reasoning fields never enter this API. Suppress tagged
    # reasoning if a provider incorrectly embeds it in ordinary content too.
    return re.sub(r'(?is)<(think|analysis)>.*?(</\1>|$)', '', text).strip()


def reply(state_dir, binding, text, event_id, reply_to=None):
    text = natural_text(text)
    if not text:
        return
    with _store(state_dir) as (_, folder):
        last = None
        for row in _events(folder):
            last = row
            if row['kind'] == 'reply' and row.get('id') == event_id:
                return
        _append(folder, dict(kind='reply', binding=dict(binding), id=event_id, text=text, replyTo=reply_to), last['sequence'])


def public_view(state_dir):
    empty = dict(binding=None, messages=[], activity=dict(phase='unavailable', tools=[]), status=dict(running=False, phase='unavailable'))
    try:
        with _store(state_dir) as (state, folder):
            try:
                binding, status = _current(state, folder)
                running = True
                unavailable = None
            except InboxError as error:
                binding, status, running = None, {}, False
                unavailable = str(error)
            messages = OrderedDict()
            for row in _events(folder):
                if row['kind'] in ('prompt', 'reply'):
                    key = row.get('requestId') if row['kind'] == 'prompt' else row['id']
                    messages[key] = dict(id=key, role='user' if row['kind'] == 'prompt' else 'assistant',
                        text=row['text'], status='queued' if row['kind'] == 'prompt' else 'reply',
                        createdAtUnixMs=row['createdAtUnixMs'], replyTo=row.get('replyTo'))
                    if len(messages) > RECENT_MESSAGES:
                        messages.popitem(last=False)
                elif row['kind'] == 'prompt_state' and row['requestId'] in messages:
                    messages[row['requestId']]['status'] = row['status']
            progress = status.get('brainProgress') if isinstance(status.get('brainProgress'), dict) else {}
            name = progress.get('lastTool')
            if isinstance(name, dict):name = name.get('name')
            tools = [name] if isinstance(name, str) and re.fullmatch(r'[A-Za-z][A-Za-z0-9_]{0,95}', name) else []
            phase = status.get('phase', 'unavailable')
            if not isinstance(phase,str) or not re.fullmatch(r'[a-z][a-z_0-9]{0,95}',phase):phase='unavailable'
            activity = dict(phase=phase, tools=tools)
            if unavailable:activity['error']=unavailable
            failure = status.get('brainFailure') if isinstance(status.get('brainFailure'), dict) else {}
            reason = failure.get('reason')
            if isinstance(reason, str) and re.fullmatch(r'[A-Za-z0-9_.:-]{1,160}', reason):
                activity['error'] = reason
            run={}
            if (folder/'run.json').exists():
                try:
                    observed=_json(folder/'run.json')
                    if observed.get('binding')==_binding(folder):run={k:v for k,v in observed.items() if k!='binding'}
                except (InboxError,OSError,ValueError):run=dict(phase='unavailable',error='diagnostic_snapshot_unavailable')
            if status.get('ownerRunError')=='diagnostic_publication_unavailable':run['error']='diagnostic_publication_unavailable'
            return dict(binding=binding, messages=list(messages.values()), activity=activity,
                status=dict(running=running, phase=phase),run=run)
    except InboxError as error:
        return dict(empty, activity=dict(phase='unavailable', tools=[], error=str(error)))

# Read-only run diagnostics share the existing private captain directory. They
# never reserve, authorize, replay or settle a model/game operation.
RUN_TIMELINE_BYTES = 256 * 1024
RUN_TIMELINE_EVENTS = 200
RUN_TEXT_CHARS = 32768
_PRIVATE_KEYS = re.compile(r'password|passwd|secret|credential|authorization|apikey|accesstoken|refreshtoken|cookie|privatechat|whisper|chathistory|recentchat|rawpayload|processenv|privateprovider', re.I)


def _safe_text(value):
    if re.search(r'-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----',value):return '[redacted private key]'
    value=re.sub(r'(?im)^\s*[A-Z0-9_]*(?:TOKEN|PASSWORD|SECRET|API_KEY|PRIVATE_KEY)\s*=.*$','[redacted environment value]',value)
    if re.search(r'(?i)[\"\'](?:senderGuid|chatType)[\"\']\s*:',value) or re.search(r'(?i)[\"\']channel[\"\']\s*:',value) and re.search(r'[\"\']text[\"\']\s*:',value):return '[redacted private game chat]'
    value=re.sub(r'(?i)\b(Bearer\s+)[A-Za-z0-9._~+/=-]+',r'\1[redacted]',value)
    value=re.sub(r'(?i)(["\']?(?:password|passwd|api[_-]?key|access[_-]?token|secret|authorization)["\']?\s*[:=]\s*)["\']?[^\s,"\'\n}]+',r'\1[redacted]',value)
    value=re.sub(r'\b(?:sk-[A-Za-z0-9_-]+|gh[pousr]_[A-Za-z0-9]{12,})\b','[redacted]',value)
    return re.sub(r'(?im)^.*\b(?:WHISPER|CHAT_MSG_[A-Z_]+)\b.*$','[redacted private game chat]',value)


def _display_value(value, *, budget=65536, string_limit=RUN_TEXT_CHARS):
    remaining=[budget];redactions=[];omissions=[]
    def visit(item,path,depth=0):
        if depth>10 or remaining[0]<=0:
            if len(omissions)<64:omissions.append(path)
            return '[omitted: display bound]'
        if type(item) is float:
            import math
            if not math.isfinite(item):
                if len(omissions)<64:omissions.append(path)
                return None
        if item is None or type(item) in (bool,int,float):
            remaining[0]-=len(json.dumps(item,ensure_ascii=False).encode())
            return item
        if isinstance(item,str):
            safe=_safe_text(item)
            if safe!=item and len(redactions)<64:redactions.append(path)
            keep=min(string_limit,max(0,remaining[0]-2));raw=safe.encode();prefix=raw[:keep].decode('utf-8','ignore');remaining[0]-=len(json.dumps(prefix,ensure_ascii=False).encode())
            if len(raw)>keep:
                if len(omissions)<64:omissions.append(path)
                return prefix+'\n[omitted: display bound]'
            return safe
        if isinstance(item,list):
            remaining[0]-=2;result=[]
            for n,v in enumerate(item[:256]):
                if remaining[0]<48:
                    if len(omissions)<64:omissions.append(path)
                    break
                remaining[0]-=1;result.append(visit(v,path+'['+str(n)+']',depth+1))
            if len(item)>256:
                result.append('[omitted: display bound]')
                if len(omissions)<64:omissions.append(path)
            return result
        if isinstance(item,dict):
            keys={re.sub('[^a-z0-9]','',str(k).lower()) for k in item}
            if 'text' in keys and ('senderguid' in keys or 'chattype' in keys or 'channel' in keys):
                if len(redactions)<64:redactions.append(path)
                return '[redacted private game chat]'
            remaining[0]-=2;result={}
            for n,(key,v) in enumerate(item.items()):
                if remaining[0]<64:
                    if len(omissions)<64:omissions.append(path)
                    break
                if n>=256:
                    result['displayOmitted']='remaining fields'
                    if len(omissions)<64:omissions.append(path)
                    break
                if not isinstance(key,str):continue
                remaining[0]-=len(json.dumps(key,ensure_ascii=False).encode())+2
                normal=re.sub('[^a-z0-9]','',key.lower())
                if _PRIVATE_KEYS.search(normal) or normal in ('chat','headers','environment','env','rawclient','clienthandle','rpcclient'):
                    result[key]='[redacted]'
                    if len(redactions)<64:redactions.append(path+'.'+key)
                else:result[key]=visit(v,path+'.'+key,depth+1)
            return result
        if len(omissions)<64:omissions.append(path)
        return '[omitted: non-JSON value]'
    result=visit(value,'$')
    if len(json.dumps(result,ensure_ascii=False).encode())>budget:
        omissions.append('$')
        result={'displayOmitted':True,'reason':'serialized_display_bound'} if budget>=64 else None
    return result,[_safe_text(p)[:256] for p in redactions],[_safe_text(p)[:256] for p in omissions]


def _write_run_json(folder,name,value):
    import tempfile
    fd,temp=tempfile.mkstemp(prefix='.run-',dir=folder)
    try:
        with os.fdopen(fd,'w') as stream:
            json.dump(value,stream,ensure_ascii=False,separators=(',',':'));stream.write('\n')
            stream.flush();os.fsync(stream.fileno())
        target=folder/name
        if target.is_symlink():raise InboxError('private_inbox_file_required')
        os.replace(temp,target)
        directory=os.open(folder,os.O_RDONLY|os.O_DIRECTORY)
        try:os.fsync(directory)
        finally:os.close(directory)
    finally:
        if os.path.exists(temp):os.unlink(temp)


def _context_name(run_id):
    import hashlib
    if not isinstance(run_id,str) or not 1<=len(run_id)<=256:raise InboxError('run_identity_required')
    return 'context-'+hashlib.sha256(run_id.encode()).hexdigest()+'.json'


class RunPublisher:
    """Single captain's diagnostic writer; streamed updates coalesce at 250ms."""
    def __init__(self,state_dir,binding):
        if not _valid_binding(binding):raise InboxError('exact_captain_binding_required')
        self.state_dir=state_dir;self.binding=dict(binding);self.last_flush=0;self.sequence=0
        self.data=dict(id=None,phase='unavailable',context={},usage={},timeline=[],omittedEvents=0)
        with _store(state_dir,blocking=False) as (_,folder):
            if (folder/'run.json').exists():
                prior=_json(folder/'run.json')
                if prior.get('binding')==binding and isinstance(prior.get('timeline'),list):
                    self.data=prior;self.sequence=prior.get('newestSequence',0)
        self.requests={};self.stream_text={};self.protected_operations=set();self.format_scans=OrderedDict();self.provider_totals=None
    def start(self,run_id,context):
        _context_name(run_id)
        self.data.update(id=run_id,phase='running',context=_display_value(context)[0],usage={})
        self.requests={};self.stream_text={};self.protected_operations=set();self.format_scans=OrderedDict();self.provider_totals=None
        self.emit(dict(kind='run_start',atUnixMs=int(time.time()*1000)))
    def context_snapshot(self,value):
        safe,redactions,omissions=_display_value(value,budget=1024*1024,string_limit=65536)
        text=json.dumps(safe,ensure_ascii=False,indent=2)
        if len(text.encode())>1024*1024:text=json.dumps(safe,ensure_ascii=False,separators=(',',':'))
        captured=int(time.time()*1000)
        record=dict(binding=self.binding,runId=self.data['id'],source='captain_prepared_input',capturedAtUnixMs=captured,text=text,
            redactions=redactions,omissions=omissions,snapshotBytes=len(text.encode()))
        with _store(self.state_dir,blocking=False) as (_,folder):_write_run_json(folder,_context_name(self.data['id']),record)
        self.data['context']['snapshot']=dict(runId=self.data['id'],available=True,bytes=record['snapshotBytes'],chars=len(text),capturedAtUnixMs=captured,
            redactionCount=len(redactions),omissionCount=len(omissions))
        self.flush()
    def emit(self,event):
        if not isinstance(event,dict) or not isinstance(event.get('kind'),str) or not re.fullmatch('[a-z_]{1,64}',event['kind']):return
        if event['kind']=='context_snapshot':self.context_snapshot(event.get('value'));return
        allowed=('kind','atUnixMs','requestId','requestIndex','operationId','name','arguments','result','command','cwd','pid',
            'stream','text','offsetBytes','outcome','exitStatus','exitCode','status','source','usage','rawUsage','tokens',
            'configuredInputLimit','actualModelCapacity','contextUsedTokens','configuredLimitTokens','contextWindowTokens','tokenCountKnown','payloadBytes','payloadSHA256','turnTokens','usageReports','httpRequests','inputTokens','outputTokens','totalTokens','finishReason','model','bytes','errorType')
        row={k:event[k] for k in allowed if k in event}
        operation=event.get('operationId')
        if isinstance(operation,str):row['toolId']=operation
        if event['kind']=='shell_output' and isinstance(operation,str) and operation not in self.protected_operations:
            key=(operation,event.get('stream'))
            scanned=self.format_scans.get(key,'')+event.get('text','')
            self.format_scans[key]=scanned[-4096:];self.format_scans.move_to_end(key)
            while len(self.format_scans)>RUN_TIMELINE_EVENTS*2:self.format_scans.popitem(last=False)
            if _safe_text(scanned)!=scanned:
                self.protected_operations.add(operation)
                # Privacy belongs to this original operation, not adjacency of
                # stdout/stderr chunks in the rendered timeline.
                for prior in self.data['timeline']:
                    if prior.get('operationId')==operation:
                        for field in ('arguments','result','command','stdout','stderr','text'):
                            if field in prior:prior[field]='[redacted protected tool payload]'
                        prior['redacted']=True;self.stream_text.pop(prior['id'],None)
        if event['kind']=='tool_start':
            args=event.get('arguments') if isinstance(event.get('arguments'),dict) else {}
            command=args.get('command','')
            if event.get('name')=='chat_read' or isinstance(command,str) and re.search(r'(?i)(?:\.ssh/|\.aws/|\.gnupg/|credentials|auth\.json|tokens?\.json|\.(?:pem|key)\b|private[-_]?chat|buddy-chat|/proc/[^ ]*/environ|os\.environ|(?:^|[;&|\s])(?:/usr/bin/)?(?:env|printenv|set|export)(?:\s|$|[;&|]))',command):
                self.protected_operations.add(operation)
        if operation in self.protected_operations:
            for key in ('arguments','result','command','stdout','stderr','text'):
                if key in row:row[key]='[redacted protected tool payload]'
            row['redacted']=True
        row,redactions,omissions=_display_value(row,budget=65536)
        if not isinstance(row,dict):row={'displayOmitted':True}
        row.setdefault('kind',event['kind'])
        row.update(runId=self.data['id'],atUnixMs=event.get('atUnixMs') if type(event.get('atUnixMs')) is int else int(time.time()*1000))
        if redactions:row['redactions']=redactions
        if omissions:row['omissions']=omissions
        stream=row['kind'] in ('provider_reasoning','provider_text','shell_output')
        previous=self.data['timeline'][-1] if self.data['timeline'] else None
        same=stream and previous and all(previous.get(k)==row.get(k) for k in ('kind','runId','requestId','requestIndex','operationId','stream'))
        if same and len(previous.get('text',''))+len(row.get('text',''))<=RUN_TEXT_CHARS:
            raw=self.stream_text.get(previous['id'],previous.get('text',''))+(row.get('text','') if operation in self.protected_operations else event.get('text',''))
            self.stream_text[previous['id']]=raw[:RUN_TEXT_CHARS]
            previous['text']=_safe_text(self.stream_text[previous['id']]);previous['lastAtUnixMs']=row['atUnixMs']
            previous['chunks']=previous.get('chunks',1)+1
        else:
            self.sequence+=1;row.update(id=str(self.sequence),sequence=self.sequence)
            self.data['timeline'].append(row)
            if stream:self.stream_text[row['id']]=(row.get('text','') if operation in self.protected_operations else event.get('text',''))[:RUN_TEXT_CHARS]
        if row['kind']=='provider_request':
            self.provider_totals=None
            index=str(row.get('requestIndex',row.get('requestId','unknown')))
            self.requests.setdefault(index,{})
            self.data['usage']['lastRequest']=dict(inputTokens=None,outputTokens=None,totalTokens=None,requestIndex=row.get('requestIndex'),source='provider',status='pending')
        if row['kind']=='provider_usage':
            usage=row.get('tokens') if isinstance(row.get('tokens'),dict) else row.get('usage') if isinstance(row.get('usage'),dict) else {}
            for key in ('inputTokens','outputTokens','totalTokens'):
                if type(row.get(key)) is int:usage[key]=row[key]
            usage={k:v for k,v in usage.items() if k in ('inputTokens','outputTokens','totalTokens','cachedInputTokens','reasoningOutputTokens') and type(v) is int and v>=0}
            index=str(row.get('requestIndex',row.get('requestId','unknown')))
            self.requests[index]=usage
            totals={k:sum(r[k] for r in self.requests.values() if k in r) if any(k in r for r in self.requests.values()) else None for k in ('inputTokens','outputTokens','totalTokens')}
            latest={key:usage.get(key) if type(usage.get(key)) is int and usage[key]>=0 else None for key in ('inputTokens','outputTokens','totalTokens','cachedInputTokens','reasoningOutputTokens')}
            self.data['usage'].update(lastRequest=dict(latest,requestIndex=row.get('requestIndex'),source=row.get('source','provider')),
                turnTotals=dict(totals,coveredRequests=len(self.requests),complete=all({'inputTokens','outputTokens','totalTokens'}<=set(r) for r in self.requests.values())))
        if self.requests:
            totals={k:sum(r[k] for r in self.requests.values() if k in r) if any(k in r for r in self.requests.values()) else None for k in ('inputTokens','outputTokens','totalTokens')}
            self.data['usage']['turnTotals']=self.provider_totals if self.provider_totals is not None else dict(totals,source='observed_response_sum',coveredRequests=sum(bool(r) for r in self.requests.values()),observedRequests=len(self.requests),complete=all({'inputTokens','outputTokens','totalTokens'}<=set(r) for r in self.requests.values()))
        if row['kind']=='provider_usage' and isinstance(row.get('turnTokens'),dict):
            self.data['usage']['turnTotals']=dict({k:v if type(v) is int and v>=0 else None for k,v in row['turnTokens'].items() if k in ('inputTokens','outputTokens','totalTokens','cachedInputTokens','reasoningOutputTokens')},source='provider_reported',coveredRequests=row.get('usageReports'),observedRequests=row.get('httpRequests'),complete=type(row.get('usageReports')) is int and row.get('usageReports')==row.get('httpRequests') and all(type(row['turnTokens'].get(k)) is int for k in ('inputTokens','outputTokens','totalTokens')))
            self.provider_totals=self.data['usage']['turnTotals']
        if row['kind']=='provider_context':
            tokens=row.get('contextUsedTokens',row.get('tokens'));limit=row.get('configuredLimitTokens',row.get('configuredInputLimit'));capacity=row.get('contextWindowTokens',row.get('actualModelCapacity'))
            self.data['usage']['context']=dict(tokens=tokens,configuredInputLimit=limit,actualModelCapacity=capacity,source=row.get('source'),tokenCountKnown=row.get('tokenCountKnown',type(tokens) is int),payloadBytes=row.get('payloadBytes'))
            self.data['usage']['context']['fill']=tokens/limit if type(tokens) is int and type(limit) is int and limit>0 else None
        if row['kind']=='run_end':self.data['phase']=row.get('outcome','unknown')
        while len(self.data['timeline'])>RUN_TIMELINE_EVENTS or len(json.dumps(self.data['timeline'],ensure_ascii=False).encode())>RUN_TIMELINE_BYTES:
            removed=self.data['timeline'].pop(0);self.stream_text.pop(removed['id'],None);self.data['omittedEvents']+=1
        if not stream or time.monotonic()-self.last_flush>=.25:self.flush()
    def flush(self):
        self.data.update(binding=self.binding,newestSequence=self.sequence,
            oldestSequence=self.data['timeline'][0]['sequence'] if self.data['timeline'] else self.sequence,
            hasEarlier=self.data['omittedEvents']>0)
        with _store(self.state_dir,blocking=False) as (_,folder):_write_run_json(folder,'run.json',self.data)
        self.last_flush=time.monotonic()


def public_context(state_dir,run_id,offset=0,limit=16384):
    if type(offset) is not int or offset<0 or type(limit) is not int or not 1<=limit<=65536:
        raise InboxError('invalid_context_page')
    with _store(state_dir) as (_,folder):
        record=_json(folder/_context_name(run_id))
        if record.get('binding')!=_binding(folder) or record.get('runId')!=run_id:raise InboxError('context_binding_changed')
        text=record.get('text')
        if not isinstance(text,str):raise InboxError('invalid_context_snapshot')
        end=min(offset+limit,len(text))
        return dict(runId=run_id,source='captain_prepared_input',capturedAtUnixMs=record.get('capturedAtUnixMs'),offset=offset,nextOffset=end,totalChars=len(text),
            snapshotBytes=record['snapshotBytes'],text=text[offset:end],hasMore=end<len(text),redactions=record['redactions'],omissions=record['omissions'])
