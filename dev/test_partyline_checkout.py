"""Run two disposable checkouts with a synthetic login and fake output only."""
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import pty
import select
import shlex
import shutil
import signal
import subprocess
import tempfile
import time
import unittest

from partyline import cli, mux
from test_partyline_mux import clip


# Only injected into a disposable checkout. Nothing in the production command
# selects a synthetic transport. Exercise the real terminal, IPC and sender.
DESTINATION = """
import os, sys
from pathlib import Path
login = Path({home!r})
assert "fake-checkout-input" not in repr((sys.argv, dict(os.environ)))
def _AV():
    assert Path.home() == login
class Stream:
    def __init__(self, key):
        assert bytes(key) == b"fake-checkout-input"
    def __enter__(self):
        self.sink = (login / "sent.flv").open("ab")
        return self
    def put(self, packet):
        self.sink.write(packet)
        self.sink.flush()
    def __exit__(self, *args):
        self.sink.close()
"""


# A closed pair, with a distinct video marker so the test can verify output
# rather than just a status message. The real release worker checks both clocks.
CAMERA = """
import hashlib, sys, time
from partyline import release, sender

class Reader(release.Reader):
    def __init__(self, *args, until):
        super().__init__(*args)

def prepare(root, identity, take, origin, until, n, *, lane):
    return sender.Verified(n, origin + 2*n + 2, {flv!r}, origin + 2*n)

def serve(root, identity, take, origin, until, *, lane):
    # Reopening this take offers the very same two blocks. A moving clock
    # would occasionally supply two NEW blocks at the next cut.
    start = 33
    for n in [start, start+1]:
        item = prepare(root, identity, take, origin, until, n, lane=lane)
        data = release._OLDEST.pack(item.oldest) + item.flv
        sys.stdout.buffer.write(release._RECORD.pack(
            n, item.captured, len(item.flv) | release._HAS_OLDEST, hashlib.sha256(data).digest()))
        sys.stdout.buffer.write(data)
        sys.stdout.buffer.flush()
    time.sleep(15)
"""


class Checkout(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name).resolve()
        self.home = self.base / "login"
        self.home.mkdir(mode=0o700)
        self.env = {"HOME": str(self.base / "unrelated"), "PATH": "/usr/bin:/bin"}
        self.key = self.home / ".config/yt/.key"
        self.host = cli.Host(self.home)
        cli.create(self.host.assets)
        self.slate = clip(160, 375)
        (self.host.assets / "recombobulating.flv").write_bytes(self.slate)
        self.a = self.copy("checkout one")
        self.b = self.copy("checkout two")

    def copy(self, name):
        repo = Path(__file__).resolve().parents[1]
        root = self.base / name
        target = root / "dev/partyline"
        target.mkdir(parents=True)
        # The wrapper deliberately ignores inherited HOME. Substitute the
        # login lookup before the copy can be executed, even for --help.
        wrapper = (repo / "connect").read_text()
        lookup = 'HOME="$(getent passwd "$UID" | cut -d: -f6)"'
        self.assertEqual(wrapper.count(lookup), 1)
        launcher = root / "connect"
        launcher.write_text(wrapper.replace(lookup, "HOME=" + shlex.quote(str(self.home))))
        launcher.chmod(0o700)
        for path in (repo / "dev/partyline").glob("*.py"):
            if path.name != "output.py":
                shutil.copy(path, target)
        (target / "output.py").write_text(DESTINATION.format(home=str(self.home)))
        with (target / "mux.py").open("a") as f:
            f.write(f"\nSTANDBY_SHA = {hashlib.sha256(self.slate).hexdigest()!r}\n")
        return launcher

    def command(self, launcher, *args, ok=True, stdin=subprocess.DEVNULL):
        proc = subprocess.run([launcher, *args], cwd=self.base, env=self.env, stdin=stdin,
                              start_new_session=True,
                              capture_output=True, text=True, timeout=10)
        self.assertNotIn("fake-checkout-input", proc.stdout + proc.stderr)
        self.assertEqual(proc.returncode == 0, ok, proc.stdout + proc.stderr)
        return proc.stdout + proc.stderr

    def wait_for(self, fd, buf, text):
        deadline = time.monotonic() + 10
        while text not in buf:
            if time.monotonic() >= deadline:
                self.fail(f"waiting for {text!r} in {bytes(buf)!r}")
            if select.select([fd], [], [], .2)[0]:
                try:
                    data = os.read(fd, 4096)
                except OSError:
                    data = b""
                self.assertTrue(data, bytes(buf))
                buf.extend(data)
        self.assertNotIn(b"fake-checkout-input", buf)

    @contextmanager
    def terminal(self, launcher, *, prompt=True, ok=True):
        pid, fd = pty.fork()
        if not pid:
            try:
                os.chdir(self.base)
                os.execve(launcher, [str(launcher)], self.env)
            finally:
                os._exit(97)
        buf = bytearray()

        def wait(text):
            self.wait_for(fd, buf, text)
            if not prompt:
                self.assertNotIn(b"Paste the stream key", buf)

        done = False
        try:
            if prompt:
                wait(b"Paste the stream key")
            yield fd, wait
            deadline = time.monotonic() + 8
            while time.monotonic() < deadline:
                got, status = os.waitpid(pid, os.WNOHANG)
                if got:
                    done = True
                    self.assertEqual(os.waitstatus_to_exitcode(status) == 0, ok, bytes(buf))
                    break
                time.sleep(.04)
            self.assertTrue(done, "sender did not exit")
        finally:
            os.close(fd)
            if not done:
                os.kill(pid, signal.SIGKILL)
                os.waitpid(pid, 0)

    def session(self):
        return self.host.state / "runs" / (self.host.state / "current").read_text()

    def save(self, data):
        self.key.parent.parent.mkdir(mode=0o700)
        self.key.parent.mkdir(mode=0o700)
        self.key.touch(mode=0o600)
        self.key.write_bytes(data)

    def assert_unstarted(self):
        run = self.session()
        receipt = json.loads((run / "ended.json").read_text())
        self.assertFalse(receipt["senderStarted"])
        self.assertIsNone(receipt["attemptedBytes"])
        self.assertFalse((run / "sender.started").exists())
        self.assertFalse((self.home / "sent.flv").exists())

    def test_detached_saved_key_with_stop_and_exclusion(self):
        self.save(b"fake-checkout-input\r\n")
        self.key.chmod(0o400)
        before = self.key.stat()
        buf = bytearray()
        with subprocess.Popen([self.a], cwd=self.base, env=self.env, start_new_session=True,
                              stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                              stderr=subprocess.STDOUT) as proc:
            try:
                self.wait_for(proc.stdout.fileno(), buf, b"standby 0")
                run = self.session()
                self.assertIn("already has an owner", self.command(self.b, ok=False))
                self.assertEqual(run, self.session())
                self.assertIn("standby", self.command(self.b, "status"))
                self.assertIn("Stopped", self.command(self.b, "stop"))
                buf.extend(proc.communicate()[0])
                self.assertEqual(proc.returncode, 0)
            finally:
                if proc.poll() is None:
                    proc.kill()
        self.assertNotIn(b"Paste the stream key", buf)
        self.assertNotIn(b"fake-checkout-input", buf)
        self.assertIn(b"broadcast ended", buf)
        self.assertEqual(before.st_ctime_ns, self.key.stat().st_ctime_ns)
        self.assertEqual(self.key.read_bytes(), b"fake-checkout-input\r\n")
        receipt = json.loads((run / "ended.json").read_text())
        self.assertTrue(receipt["senderStarted"])
        self.assertEqual(receipt["endReason"], "stop_marker")
        self.assertGreaterEqual(receipt["slowControlResamples"], 0)
        # A stop can interrupt a charged packet before the worker writes it.
        self.assertGreaterEqual(receipt["attemptedBytes"], 65536 + (self.home / "sent.flv").stat().st_size)
        for path in self.home.rglob("*"):
            if path.is_file() and path != self.key:
                self.assertNotIn(b"fake-checkout-input", path.read_bytes())

    def test_saved_key_takes_precedence_even_at_a_terminal(self):
        self.save(b"fake-checkout-input")
        with self.terminal(self.a, prompt=False) as (fd, wait):
            wait(b"standby 0")
            os.write(fd, b"\x03")
            wait(b"broadcast ended")
        self.assertEqual((self.home / "sent.flv").read_bytes().count(mux.HEADER), 1)
        receipt = json.loads((self.session() / "ended.json").read_text())
        self.assertEqual(receipt["endReason"], "signal")

    def test_bad_file_does_not_prompt_or_start(self):
        self.save(b"fake-checkout-input\n\n")
        with self.terminal(self.a, prompt=False, ok=False) as (_, wait):
            wait(b"Invalid key")
        self.assert_unstarted()
        self.key.unlink()
        os.mkfifo(self.key, 0o600)
        self.assertIn("private regular file", self.command(self.b, ok=False))
        self.assert_unstarted()

    def test_keyless_commands(self):
        self.save(b"fake-checkout-input\n")
        source = self.a.parent / "dev/partyline/terminal.py"
        with source.open("a") as f:
            f.write("\ndef _saved_key(*args):\n    raise AssertionError('unexpected lookup')\n")
        self.assertIn("~/.config/yt/.key", self.command(self.a, "--help"))
        self.assertIn("Standby verified", self.command(self.a, "check"))
        for command in ("status", "stop"):
            self.assertIn("idle", self.command(self.a, command))
        self.assertFalse(self.host.state.exists())

    def test_missing_key_does_not_consume_piped_input(self):
        reader, writer = os.pipe()
        with os.fdopen(reader, "rb") as stream:
            with os.fdopen(writer, "wb") as out:
                out.write(b"fake-checkout-input\n")
            self.assertIn("local terminal", self.command(self.a, stdin=stream, ok=False))
            self.assertEqual(stream.read(), b"fake-checkout-input\n")
        self.assert_unstarted()

    def test_start_stop_restart_same_checkout(self):
        self.assertIn("Standby verified", self.command(self.a, "check"))
        self.assertFalse(self.host.state.exists())
        runs = []
        for i in range(2):
            with self.terminal(self.a) as (fd, wait):
                run = self.session()
                self.assertNotIn(run, runs)
                runs.append(run)
                self.assertIn("already has an owner", self.command(self.b, ok=False))
                self.assertEqual(self.session(), run)
                os.write(fd, b"fake-checkout-input\n")
                wait(b"standby 0")
                self.assertIn("standby", self.command(self.b, "status"))
                self.assertTrue((run / "sender.started").is_file())
                if i == 0:
                    os.write(fd, b"\x03")
                else:
                    self.assertIn("Stop requested", self.command(self.b, "stop"))
                wait(b"broadcast ended")
            self.assertIn("Stopped", self.command(self.a, "status"))
            receipt = json.loads((run / "ended.json").read_text())
            self.assertTrue(receipt["senderStarted"])
            self.assertGreater(receipt["attemptedBytes"], 65536)
            for file in run.rglob("*"):
                if file.is_file():
                    self.assertNotIn(b"fake-checkout-input", file.read_bytes())
        self.assertEqual((self.home / "sent.flv").read_bytes().count(mux.HEADER), 2)
        self.assertTrue((runs[0] / "sender.started").exists())
        self.assertFalse((runs[0] / "STOP").exists())
        self.assertTrue((runs[1] / "STOP").exists())

    def test_cancel_before_key_then_restart(self):
        with self.terminal(self.a) as (fd, wait):
            os.write(fd, b"\x03")
            wait(b"Cancelled")
        self.assertFalse((self.session() / "sender.started").exists())
        self.assertFalse((self.home / "sent.flv").exists())
        with self.terminal(self.b) as (_, wait):
            self.command(self.a, "stop")
            wait(b"Cancelled")

    def test_guards(self):
        self.save(b"fake-checkout-input\n")
        old = self.host.legacy / "morning"
        cli.create(old)
        with old.joinpath("air-test").open("w") as f:
            f.write("preserve")
        import fcntl
        fd = os.open(old, os.O_RDONLY | os.O_DIRECTORY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX)
            self.assertIn("already has an owner", self.command(self.a, "check", ok=False))
            self.assertIn("already has an owner", self.command(self.a, ok=False))
        finally:
            os.close(fd)
        for folder, name in ((old, "STOP"), (self.host.state, "YOUTUBE-HOLD")):
            marker = folder / name
            marker.touch()
            self.assertIn("Operator hold", self.command(self.a, "check", ok=False))
            self.assertIn("Operator hold", self.command(self.a, ok=False))
            marker.unlink()
        (self.host.assets / "recombobulating.flv").write_bytes(b"bad asset")
        self.assertIn("Wrong standby", self.command(self.a, "check", ok=False))
        self.assertIn("Wrong standby", self.command(self.a, ok=False))
        self.assertFalse((self.host.state / "runs").exists())
        self.assertEqual(old.joinpath("air-test").read_text(), "preserve")

    def test_diagnostic_cannot_revive_an_orphan(self):
        name = "run-" + "1"*32
        old = cli.create(self.host.state / "runs" / name)
        self.host.state.chmod(0o700)
        pointer = self.host.state / "current"
        pointer.touch(mode=0o600)
        pointer.write_text(name)
        with cli.ownership(self.host, checking=True):
            for command in ("status", "stop"):
                self.assertIn("No launcher running", self.command(self.b, command))
        self.assertEqual(list(old.iterdir()), [])

    def test_camera_withdrawal_expires_queued_blocks(self):
        control = self.host.assets / "source.json"
        control.touch(mode=0o600)
        directory = cli.create(self.base / "camera")
        info = directory.stat()
        shot = cli.BoundShot(1, 60, b"example", 58, control=control,
                             version=cli.stamp(control), until=110,
                             directory=directory, identity=(info.st_dev, info.st_ino),
                             original=cli.sender.Verified(1, 60, b"example", 58))
        self.assertTrue(shot.current(100))
        self.assertFalse(shot.current(109))
        directory.chmod(0o755)
        self.assertFalse(shot.current(100))
        directory.chmod(0o700)
        control.unlink()
        self.assertFalse(shot.current(100))

    def test_program_then_owner_withdrawal_without_reconnecting(self):
        self.cut_on_first_picture("control.unlink()")

    def test_program_then_owner_replacement_without_reconnecting(self):
        self.cut_on_first_picture("control.with_suffix('.new').replace(control)")

    def cut_on_first_picture(self, withdraw):
        reader = self.a.parent / "dev/partyline/pvp.py"
        video = clip().replace(b"\x65\x00", b"\x65\xee")
        self.assertNotEqual(clip(), video)
        reader.write_text(CAMERA.format(flv=video))
        take = self.home / ".local/share/atlas-fleet/incoming/party-line-goo35/PVP/test"
        info = cli.create(take).stat()
        control = self.host.assets / "source.json"
        now = int(time.time())
        metadata = dict(take=take.name, device=info.st_dev, inode=info.st_ino,
                        origin=now-100, until=now+120)
        control.touch(mode=0o600)
        control.write_text(json.dumps(dict(metadata, inode=info.st_ino+1)))
        self.assertIn("Standby only", self.command(self.a, "check"))
        for field, other in [("take", "other"), ("inode", info.st_ino+1), ("until", now-1)]:
            duplicate = json.dumps({field: other})[1:-1]
            original = json.dumps(metadata)[1:-1]
            for pair in [(duplicate, original), (original, duplicate)]:
                control.write_text("{" + ",".join(pair) + "}")
                self.assertIn("Standby only", self.command(self.a, "check"))
        control.write_text(json.dumps(metadata))
        self.assertIn("Two delayed gameplay blocks verified", self.command(self.a, "check"))
        shutil.copy(control, control.with_suffix(".new"))
        # Cut at the first program picture before the worker acknowledges it.
        output = reader.with_name("output.py")
        output.write_text(output.read_text().replace("self.sink.flush()", f"""self.sink.flush()
        if packet[0] == 9 and int.from_bytes(packet[4:7], 'big') == 2000:
            control = Path({str(control)!r})
            {withdraw}
        if packet[0] == 9 and int.from_bytes(packet[4:7], 'big') == 4000:
            (login / 'complete').touch()"""))
        approved = control.with_suffix(".pending")
        control.rename(approved)
        with self.terminal(self.a) as (fd, wait):
            # An in-place checkout change must not change a session's workers.
            reader.write_text("raise RuntimeError")
            os.write(fd, b"fake-checkout-input\n")
            wait(b"standby 0")
            approved.rename(control)
            wait(b"program 1")
            sink = self.home / "sent.flv"
            wait(b"standby 1")
            deadline = time.monotonic() + 5
            while not (self.home / "complete").exists():
                self.assertLess(time.monotonic(), deadline)
                time.sleep(.03)
            self.command(self.b, "stop")
            wait(b"broadcast ended")
        self.assertEqual(sink.read_bytes().count(mux.HEADER), 1)
        self.assertEqual(sink.read_bytes().count(b"\x65\xee"), 1)
        _, pictures, silence = mux.parse(self.slate, 4)
        rows = list(mux.tags(sink.read_bytes()))
        video = [(ms, b) for k, ms, b in rows if k == mux.VIDEO and 2000 < ms < 4000]
        audio = [(ms, b) for k, ms, b in rows if k == mux.AUDIO and 2000 < ms < 4000]
        self.assertEqual(video, list(zip(range(2050, 4000, 50), pictures[40:79])))
        self.assertEqual(audio, [(mux.audio_ms(i), silence[-1]) for i in range(94, 188)])
