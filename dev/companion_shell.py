"""A direct actor's ordinary, interruptible terminal in its real workspace.

This is not a sandbox. Commands inherit the host's working environment/network;
no other model/provider executes them. Durable operation custody prevents an
entered command from being replayed after a lost result or owner interruption.
"""
import contextlib
import codecs
import fcntl
import hashlib
import json
import os
from pathlib import Path
import signal
import subprocess
import tempfile
import time


class ShellError(ValueError):
    pass


class ShellUnknown(RuntimeError):
    def __init__(self, receipt):
        self.receipt = receipt
        super().__init__('Entered shell command has an unconfirmed effect; never replay this operation')


def encoded(value):
    return json.dumps(value, sort_keys=True, separators=(',', ':'), allow_nan=False).encode()


def digest(value):
    return hashlib.sha256(value).hexdigest()


def save(path, value):
    fd, temporary = tempfile.mkstemp(dir=path.parent)
    try:
        with os.fdopen(fd, 'wb') as stream:
            stream.write(encoded(value)); stream.flush(); os.fsync(stream.fileno())
        os.replace(temporary, path)
        directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try: os.fsync(directory)
        finally: os.close(directory)
    finally:
        if os.path.exists(temporary): os.unlink(temporary)


@contextlib.contextmanager
def locked(path):
    fd = os.open(path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    try:
        try: fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError: raise ShellError('shell_operation_already_running') from None
        yield
    finally: os.close(fd)


class CompanionShell:
    OUTPUT_BYTES = 24 * 1024

    def __init__(self, workspace, receipt_root, session_id, guid):
        self.workspace = Path(workspace).resolve()
        if not self.workspace.is_dir(): raise ShellError('developer_workspace_missing')
        self.identity = dict(sessionId=session_id, characterGuid=str(guid), workspace=str(self.workspace))
        self.executor_sha256 = digest(Path(__file__).read_bytes())
        self.folder = Path(receipt_root) / 'shell' / digest(encoded(self.identity))
        self.folder.mkdir(mode=0o700, parents=True, exist_ok=True)

    def view(self):
        return dict(**self.identity, sandboxed=False, executorSourceSHA256=self.executor_sha256, environment='inherited host environment',
                    meaning='Commands edit the actual developer workspace. Shell exit is not a game effect; apply Lua through the existing policy CAS workflow.')

    def location(self, cwd):
        if not isinstance(cwd, str) or not cwd or '\0' in cwd: raise ShellError('shell_cwd_required')
        path=Path(cwd)
        if not path.is_absolute():path=self.workspace/path
        path=path.resolve()
        if not path.is_dir():raise ShellError('shell_cwd_missing')
        return path

    @staticmethod
    def argv(command):
        if not isinstance(command, str) or not command or '\0' in command or len(command.encode()) > 128 * 1024:
            raise ShellError('shell_command_required')
        return ['/usr/bin/bash', '--noprofile', '--norc', '-c', command]

    @staticmethod
    def _stop(process):
        if process.returncode is not None:return
        # Do not reap the group leader until group cleanup is complete. Its
        # unreaped PID keeps this owned process-group identity from recycling.
        try: os.killpg(process.pid, signal.SIGTERM)
        except ProcessLookupError: pass
        grace=time.monotonic()+2
        while time.monotonic()<grace:
            try: os.killpg(process.pid,0)
            except ProcessLookupError: break
            time.sleep(.025)
        # Leader exit alone says nothing about TERM-resistant descendants.
        try: os.killpg(process.pid,signal.SIGKILL)
        except ProcessLookupError: pass
        process.wait()

    def execute(self, command, cwd, request_id, operation_id, current, telemetry=None):
        if not isinstance(request_id, str) or not request_id or not isinstance(operation_id, str) or not operation_id:
            raise ShellError('host_request_and_operation_identity_required')
        sequence=0
        def emit(kind, **fields):
            nonlocal sequence
            if not callable(telemetry):return
            sequence+=1
            event=dict(kind=kind,sequence=sequence,atUnixMs=int(time.time()*1000),
                       requestId=request_id,operationId=operation_id,sessionId=self.identity['sessionId'],
                       characterGuid=self.identity['characterGuid'],source='shell',**fields)
            try:telemetry(event)
            except Exception:pass  # Visibility must not change command custody.
        argv=self.argv(command); location=self.location(cwd)
        key=digest(encoded([request_id, operation_id]))
        receipt=self.folder/(key+'.json')
        arguments=digest(encoded([command,str(location)]))
        with locked(self.folder/(key+'.lock')):
            if receipt.exists():
                old=json.loads(receipt.read_text())
                if old.get('argumentsSHA256')!=arguments:raise ShellError('shell_operation_arguments_changed')
                emit('shell_receipt',outcome=old['outcome'],historicalReceipt=True,exitStatus=old.get('exitStatus'),replayAllowed=False)
                if old['outcome']!='completed':raise ShellUnknown(old)
                return dict(old,historicalReceipt=True)
            current()
            record=dict(tool='shell_execute',**self.identity,requestId=request_id,operationId=operation_id,
                        argumentsSHA256=arguments,command=command,cwd=str(location),sandboxed=False,
                        executorSourceSHA256=self.executor_sha256,
                        outcome='entered',replayAllowed=False,enteredAt=time.time(),gameEffectClaimed=False)
            # A durable intent precedes Popen. A later host cannot safely infer
            # that a child never started, and may only read this original entry.
            save(receipt,record)
            process=None
            offsets=dict(stdout=0,stderr=0)
            decoders={key:codecs.getincrementaldecoder('utf-8')(errors='replace') for key in offsets}
            def read_output(final=False):
                if not callable(telemetry):return
                for label in offsets:
                    output=self.folder/(key+'.'+label)
                    if not output.exists():continue
                    # A background child may retain stdout after the shell
                    # leader exits. Drain only the bytes observed at this point,
                    # never chase a moving EOF as part of diagnostic delivery.
                    end=output.stat().st_size if final else None
                    with output.open('rb') as stream:
                        stream.seek(offsets[label])
                        remaining=max(0,end-offsets[label]) if final else 4096
                        while remaining:
                            if final:current()  # A new owner turn may skip display work.
                            chunk=stream.read(min(4096,remaining))
                            if not chunk:break
                            start=offsets[label];offsets[label]+=len(chunk)
                            text=decoders[label].decode(chunk)
                            emit('shell_output',stream=label,text=text,offsetBytes=start,bytes=len(chunk))
                            remaining-=len(chunk)
                            if not final:break
                    if final:
                        text=decoders[label].decode(b'',final=True)
                        if text:emit('shell_output',stream=label,text=text,offsetBytes=offsets[label],bytes=0)
            def pump(final=False):
                try:read_output(final)
                except Exception:pass  # Diagnostic reads cannot change execution.
            try:
                current()
                with (self.folder/(key+'.stdout')).open('w+b') as stdout, (self.folder/(key+'.stderr')).open('w+b') as stderr:
                    process=subprocess.Popen(argv,cwd=location,stdin=subprocess.DEVNULL,stdout=stdout,stderr=stderr,
                                             start_new_session=True,close_fds=True)
                    record.update(pid=process.pid);save(receipt,record)
                    emit('shell_start',command=command,cwd=str(location),pid=process.pid,status='running')
                    while process.poll() is None:
                        current()
                        pump()
                        time.sleep(.05)
                    pump(final=True)
                    record.update(outcome='completed',exitStatus=process.returncode,completedAt=time.time())
                    for label,stream in (('stdout',stdout),('stderr',stderr)):
                        size=stream.tell();stream.seek(0)
                        value=stream.read(self.OUTPUT_BYTES)
                        record[label]=value.decode('utf-8',errors='replace')
                        record[label+'Bytes']=size
                        record[label+'Truncated']=size>len(value)
                    save(receipt,record)
                emit('shell_exit',outcome=record['outcome'],exitStatus=process.returncode,status='completed')
                return record
            except BaseException as error:
                if process is not None:self._stop(process)
                pump(final=True)
                record.update(outcome='unknown',interrupted=True,errorType=type(error).__name__,completedAt=time.time())
                if process is not None:record['exitStatus']=process.returncode
                for label in ('stdout','stderr'):
                    output=self.folder/(key+'.'+label)
                    if output.exists():
                        with output.open('rb') as stream:value=stream.read(self.OUTPUT_BYTES)
                        size=output.stat().st_size
                        record[label]=value.decode('utf-8',errors='replace')
                        record[label+'Bytes']=size
                        record[label+'Truncated']=size>len(value)
                save(receipt,record)
                emit('shell_exit',outcome='unknown',exitStatus=record.get('exitStatus'),status='interrupted',replayAllowed=False)
                raise ShellUnknown(record) from error
