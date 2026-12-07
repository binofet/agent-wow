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
        fd = os.open(path, flags | os.O_NOFOLLOW, 0o600)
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
def _store(state_dir, *, create=False):
    state = _directory(state_dir)
    folder = state / 'owner-inbox'
    if create:
        folder.mkdir(mode=0o700, exist_ok=True)
    _directory(folder)
    with os.fdopen(_open(folder / 'lock', os.O_RDWR | (os.O_CREAT if create else 0)), 'a+b') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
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
            return dict(binding=binding, messages=list(messages.values()), activity=activity,
                status=dict(running=running, phase=phase))
    except InboxError as error:
        return dict(empty, activity=dict(phase='unavailable', tools=[], error=str(error)))
