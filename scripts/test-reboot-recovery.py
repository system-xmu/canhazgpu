#!/usr/bin/env python3
"""Exercise reboot recovery in an isolated Docker container with fake GPUs.

Requires Go, Docker, and an existing redis:8-alpine image. No host services or
ports are used. Container restart and changed saved boot IDs simulate reboot.
"""

import concurrent.futures
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import uuid


ROOT = Path(__file__).resolve().parents[1]
HOST_ID = "1234567890abcdef1234567890abcdef"
PATH = "/test:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"


def checked(args, **kwargs):
    return subprocess.run(args, check=True, text=True, capture_output=True, **kwargs).stdout


def eventually(check, timeout=25):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = check()
        if value:
            return value
        time.sleep(0.1)
    raise AssertionError("condition did not become true before the deadline")


class RecoveryTest:
    def __init__(self, name):
        self.name = name

    def execute(self, *args, user="root", detached=False, data=None, directory="/"):
        options = ["docker", "exec", "-u", user, "-w", directory, "-e", "PATH=" + PATH]
        if detached:
            options.append("-d")
        if data is not None:
            options.append("-i")
        return checked([*options, self.name, *args], input=data)

    def write(self, path, data):
        self.execute("sh", "-c", 'cat > "$1"', "sh", path, data=data)

    def records(self, user="root"):
        home = "/root" if user == "root" else "/home/chgtest"
        directory = f"{home}/.local/state/canhazgpu/jobs/{HOST_ID}"
        result = self.execute("sh", "-c", 'test ! -d "$1" || find "$1" -name "*.json"', "sh", directory)
        return {
            path: json.loads(self.execute("cat", path))
            for path in result.splitlines()
        }

    def record(self, job_id, user="root"):
        return next(r for r in self.records(user).values() if r["ID"] == job_id)

    def submit(self, command, user="root", flags=()):
        existing = {r["ID"] for r in self.records(user).values()}
        log = "/tmp/chg-submit-" + uuid.uuid4().hex
        self.execute(
            "sh", "-c", 'log="$1"\nshift\nexec "$@" > "$log" 2>&1', "sh", log,
            "env", "RECOVERY_VALUE=preserved value", "USER=spoofed-account",
            "chg", "run", "--idle-timeout", "0", *flags, "--", *command,
            user=user, detached=True, directory="/work",
        )
        try:
            return eventually(lambda: next((r for r in self.records(user).values() if r["ID"] not in existing), None))
        except AssertionError:
            print(self.execute("cat", log))
            raise

    def wait_status(self, job_id, status, user="root"):
        try:
            return eventually(lambda: self.record(job_id, user)["Status"] == status)
        except AssertionError:
            record = self.record(job_id, user)
            print("job", job_id, "expected", status, "actual", record["Status"], record["LastError"])
            for path, value in self.records(user).items():
                if value["ID"] == job_id:
                    print(self.execute("sh", "-c", 'cat "$1" 2>/dev/null || true', "sh", path[:-5] + ".log"))
            print(self.events())
            raise

    def events(self):
        return self.execute("sh", "-c", "cat /work/events 2>/dev/null || true").splitlines()

    def scan(self):
        self.execute("chg", "recover", "--once")

    def reboot(self, abrupt=False):
        # A graceful shutdown must preserve active records before processes
        # exit. The fake systemctl supplies systemd's stopping state.
        if not abrupt:
            self.execute("touch", "/tmp/chg-stopping")
        for account in ("root", "chgtest"):
            for path, record in self.records(account).items():
                if record["Status"] in ("queued", "running", "retry"):
                    record["BootID"] = "previous-boot"
                    self.write(path, json.dumps(record))
        if abrupt:
            checked(["docker", "kill", "--signal", "KILL", self.name])
            checked(["docker", "start", self.name])
        else:
            checked(["docker", "restart", "-t", "1", self.name])
        eventually(lambda: self.execute("redis-cli", "ping").strip() == "PONG")
        self.execute("rm", "-f", "/tmp/chg-stopping")

    def supervisor_pid(self, job_id):
        for line in self.execute("ps", "-o", "pid,args").splitlines():
            if "supervisor " in line and "--recovery-job " + job_id in line:
                return line.split()[0]
        return None

    def process_exited(self, pid):
        return self.execute(
            "sh", "-c",
            'test ! -e "/proc/$1/stat" || awk \'$3 == "Z" { found = 1 } END { exit !found }\' "/proc/$1/stat"\n'
            'printf "%s" "$?"', "sh", str(pid),
        ) == "0"

    def run(self):
        eventually(lambda: self.execute("redis-cli", "ping").strip() == "PONG")
        self.execute("mkdir", "-p", "/work")
        self.execute("chmod", "777", "/work")
        self.execute("touch", "/work/events")
        self.execute("chmod", "666", "/work/events")
        self.execute("adduser", "-D", "-u", "12001", "chgtest")
        self.execute("chg", "admin", "--gpus", "1", "--provider", "fake")

        completed = self.submit(["sh", "-c", "echo completed >> /work/events"])
        self.wait_status(completed["ID"], "finished")
        holder = self.submit(["sh", "-c", 'echo "running|$RECOVERY_VALUE|$PWD|$(id -u)|$CUDA_VISIBLE_DEVICES" >> /work/events\nwhile [ ! -e /work/finish-running ]; do sleep 0.1; done'])
        eventually(lambda: len(self.events()) == 2)
        queued = self.submit(["sh", "-c", 'echo "queued|$RECOVERY_VALUE|$PWD|$(id -u)|$CUDA_VISIBLE_DEVICES" >> /work/events'], user="chgtest")
        self.wait_status(queued["ID"], "queued", "chgtest")
        eventually(lambda: queued["ID"][:8] in self.execute("chg", "queue"))

        cancelled = self.submit(["sh", "-c", "echo cancelled >> /work/events"])
        eventually(lambda: cancelled["ID"][:8] in self.execute("chg", "queue"))
        self.execute("chg", "cancel", cancelled["ID"][:8])
        self.wait_status(cancelled["ID"], "cancelled")

        # A same-boot scan leaves the original running and queued attempts.
        self.scan()
        assert self.record(holder["ID"])["Attempts"] == 1
        assert self.record(queued["ID"], "chgtest")["Attempts"] == 1

        self.reboot()
        # Concurrent scanners exercise inherited lock ownership and handoff.
        with concurrent.futures.ThreadPoolExecutor(max_workers=3) as executor:
            list(executor.map(lambda _: self.scan(), range(3)))
        eventually(lambda: sum(line.startswith("running|") for line in self.events()) == 2)
        eventually(lambda: self.record(queued["ID"], "chgtest")["Attempts"] == 2)
        assert self.record(queued["ID"], "chgtest")["Status"] in ("queued", "running", "finished")
        assert self.record(holder["ID"])["Attempts"] == 2
        assert self.record(queued["ID"], "chgtest")["Submitted"] == queued["Submitted"]
        assert self.record(queued["ID"], "chgtest")["Attempts"] == 2
        assert self.record(completed["ID"])["Attempts"] == 1
        assert self.record(cancelled["ID"])["Attempts"] == 1

        self.execute("touch", "/work/finish-running")
        self.wait_status(holder["ID"], "finished")
        self.wait_status(queued["ID"], "finished", "chgtest")
        events = self.events()
        assert events.count("completed") == 1, events
        assert "cancelled" not in events, events
        assert events.count("running|preserved value|/work|0|0") == 2, events
        assert events.count("queued|preserved value|/work|12001|0") == 1, events
        self.scan()
        assert self.events() == events
        print("PASS running and queued recovery, original identity, environment, cwd, GPU assignment, terminal states and concurrent scans")

        # A missing working directory remains retryable without duplicate jobs.
        retry = self.submit(["sh", "-c", "echo retry >> /work/events"])
        self.wait_status(retry["ID"], "finished")
        for path, record in self.records().items():
            if record["ID"] == retry["ID"]:
                record["Status"], record["BootID"], record["Directory"] = "queued", "previous-boot", "/work/missing"
                self.write(path, json.dumps(record))
        self.scan()
        self.wait_status(retry["ID"], "retry")
        assert self.record(retry["ID"])["LastError"]
        self.execute("mkdir", "/work/missing")
        self.scan()
        self.wait_status(retry["ID"], "finished")
        assert self.record(retry["ID"])["Attempts"] == 3
        print("PASS startup failure recording and retry after dependency recovery")

        # Root cancels another account before signalling its queue waiter.
        blocker = self.submit(["sh", "-c", "while [ ! -e /work/finish-blocker ]; do sleep 0.1; done"])
        self.wait_status(blocker["ID"], "running")
        other = self.submit(["sh", "-c", "echo forbidden >> /work/events"], user="chgtest")
        eventually(lambda: other["ID"][:8] in self.execute("chg", "queue"))
        self.execute("chg", "cancel", other["ID"][:8], "--force")
        self.wait_status(other["ID"], "cancelled", "chgtest")
        self.execute("touch", "/work/finish-blocker")
        self.wait_status(blocker["ID"], "finished")
        self.execute("chg", "jobs", "retry", other["ID"][:8], user="chgtest")
        self.wait_status(other["ID"], "finished", "chgtest")
        assert self.events().count("forbidden") == 1
        print("PASS root cross-account cancellation and explicit manual retry")

        # Shutdown signals preserve both active records, even when the
        # supervisor observes its command exiting before the next boot.
        stopping = self.submit([
            "sh", "-c", 'trap "exit 0" INT\nwhile [ ! -e /work/finish-stopping ]; do sleep 0.1; done',
        ])
        self.wait_status(stopping["ID"], "running")
        waiting = self.submit(["sh", "-c", "echo shutdown-queued >> /work/events"])
        eventually(lambda: waiting["ID"][:8] in self.execute("chg", "queue"))
        self.execute("touch", "/tmp/chg-stopping")
        self.execute("kill", "-TERM", str(waiting["PID"]))
        eventually(lambda: self.process_exited(waiting["PID"]))
        supervisor = eventually(lambda: self.supervisor_pid(stopping["ID"]))
        self.execute("kill", "-TERM", supervisor)
        eventually(lambda: self.process_exited(int(supervisor)))
        assert self.record(waiting["ID"])["Status"] == "queued"
        assert self.record(stopping["ID"])["Status"] == "running"
        self.reboot()
        self.execute("touch", "/work/finish-stopping")
        self.scan()
        self.wait_status(stopping["ID"], "finished")
        self.wait_status(waiting["ID"], "finished")
        assert self.events().count("shutdown-queued") == 1
        print("PASS shutdown signals preserve running and queued records for recovery")

        # SIGKILL bypasses shutdown handlers, as sudden power loss would.
        power = self.submit([
            "sh", "-c", 'echo abrupt >> /work/events\nwhile [ ! -e /work/finish-abrupt ]; do sleep 0.1; done',
        ])
        eventually(lambda: self.events().count("abrupt") == 1)
        self.reboot(abrupt=True)
        self.scan()
        eventually(lambda: self.events().count("abrupt") == 2)
        self.execute("touch", "/work/finish-abrupt")
        self.wait_status(power["ID"], "finished")
        assert self.record(power["ID"])["Attempts"] == 2
        print("PASS abrupt container termination and durable Redis recovery")

        # Invalid executable format fails after allocation and must release it.
        self.write("/work/invalid-executable", "invalid executable format\n")
        self.execute("chmod", "755", "/work/invalid-executable")
        invalid = self.submit(["/work/invalid-executable"])
        self.wait_status(invalid["ID"], "failed")
        assert "exec" in self.record(invalid["ID"])["LastError"]
        following = self.submit(["sh", "-c", "echo after-exec-failure >> /work/events"])
        self.wait_status(following["ID"], "finished")
        print("PASS failed exec releases its reservation and supervisor lock")

        # Idle release retains durable tracking until the actual command exits.
        idle = self.submit([
            "sh", "-c", "while [ ! -e /work/finish-idle ]; do sleep 0.1; done",
        ], flags=("--idle-timeout", "1s"))
        self.wait_status(idle["ID"], "running")
        successor = self.submit(["sh", "-c", "echo after-idle >> /work/events"])
        self.wait_status(successor["ID"], "finished")
        assert self.record(idle["ID"])["Status"] == "running"
        self.scan()
        assert self.record(idle["ID"])["Attempts"] == 1
        self.execute("touch", "/work/finish-idle")
        self.wait_status(idle["ID"], "finished")
        print("PASS idle GPU release retains running state and execution lock")

        # Explicit opt-out preserves the foreground execution path.
        count = len(self.records())
        self.execute("chg", "run", "--restart-on-reboot=false", "--idle-timeout", "0", "--", "true")
        assert len(self.records()) == count
        print("PASS recovery opt-out")


def main():
    go = shutil.which("go")
    if go is None:
        raise SystemExit("Go must be on PATH")
    checked(["docker", "image", "inspect", "redis:8-alpine"])
    name = "chg-recovery-test-" + uuid.uuid4().hex[:10]
    with tempfile.TemporaryDirectory(prefix="chg-recovery-test-") as temporary:
        fixture = Path(temporary)
        fixture.chmod(0o755)
        checked([go, "build", "-o", str(fixture / "chg"), "./main.go"], cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"})
        (fixture / "chg").chmod(0o755)
        (fixture / "machine-id").write_text(HOST_ID + "\n")
        (fixture / "machine-id").chmod(0o644)
        (fixture / "systemctl").write_text('#!/bin/sh\nif [ -e /tmp/chg-stopping ]; then echo stopping; else echo running; fi\n')
        (fixture / "systemctl").chmod(0o755)
        try:
            checked(["docker", "run", "-d", "--name", name, "--network", "none", "-v", f"{fixture}:/test:ro", "-v", f"{fixture / 'machine-id'}:/etc/machine-id:ro", "-v", f"{fixture / 'chg'}:/usr/local/bin/chg:ro", "redis:8-alpine", "redis-server", "--bind", "127.0.0.1", "--save", "", "--appendonly", "yes", "--appendfsync", "always"])
            RecoveryTest(name).run()
        except subprocess.CalledProcessError as error:
            print(error.stdout, error.stderr)
            raise
        finally:
            subprocess.run(["docker", "rm", "-fv", name], check=False, capture_output=True)


if __name__ == "__main__":
    main()
