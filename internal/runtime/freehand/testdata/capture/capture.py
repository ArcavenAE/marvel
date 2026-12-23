"""Capture freehand fixtures against a fake model server on localhost.

Run with a scrubbed environment and an absolute freehand path:

    env -i PATH=/opt/homebrew/bin:/usr/bin:/bin LANG=en_US.UTF-8 \
        python3 -I capture.py /path/to/freehand /private/tmp/<short> OUTDIR [case ...]

Standard library only. No real key, login or paid call. Every case gets its own
HOME, FREEHAND_HOME, TMPDIR and working directory under the scratch root, and
both proxy variables point at a dead localhost port, so nothing but the fake
server is reachable through them. Nothing is deleted.
"""

import getpass
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

FAKE_KEY = "sk-fixture-invented-0000"
COMPACTION_MARK = "context summarization"


def usage(prompt, completion, cached=0, write=0):
    return {
        "prompt_tokens": prompt,
        "completion_tokens": completion,
        "prompt_tokens_details": {"cached_tokens": cached, "cache_write_tokens": write},
        "completion_tokens_details": {"reasoning_tokens": 0},
    }


def sse(*frames):
    body = "".join("data: %s\n\n" % (f if isinstance(f, str) else json.dumps(f)) for f in frames)
    return (200, {"Content-Type": "text/event-stream"}, body)


def text(content, use=None):
    return sse(
        {"model": "fake-model", "choices": [{"index": 0, "delta": {"content": content}, "finish_reason": None}]},
        {"choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}]},
        {"choices": [], "usage": use or usage(100, 5)},
        "[DONE]",
    )


def bash(command, use=None, call="call_1"):
    args = json.dumps({"command": command, "description": "fixture command"})
    tool = {"index": 0, "id": call, "type": "function", "function": {"name": "bash", "arguments": args}}
    return sse(
        {"model": "fake-model", "choices": [{"index": 0, "delta": {"tool_calls": [tool]}, "finish_reason": None}]},
        {"choices": [{"index": 0, "delta": {}, "finish_reason": "tool_calls"}]},
        {"choices": [], "usage": use or usage(100, 5)},
        "[DONE]",
    )


def failure(status, code, message, headers=None):
    body = json.dumps({"error": {"code": code, "type": code, "message": message}})
    return (status, dict({"Content-Type": "application/json"}, **(headers or {})), body)


def slow(seconds):
    return ("sleep", seconds)


def zero_host_facts(s):
    """Drop the capture host's macOS release, clock time and UTC offset."""
    s = re.sub(r"macOS \d+(\.\d+)*", "macOS 0.0", s)
    s = re.sub(r"(\d{4}-\d\d-\d\d)T\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:?\d\d)", r"\1T00:00:00+0000", s)
    return re.sub(r"\b(\d{8})-\d{6}-([0-9a-f]{6})\b", r"\1-000000-\2", s)


def shift_timestamps(s, offset):
    """Count the timestamps written as seconds from midnight UTC."""
    return re.sub(r'("(?:retry_at|ts|t0)": ?)(\d+)', lambda m: m[1] + str(int(m[2]) - offset), s)


class Fake:
    """Serves a script of replies, one per request; the last one repeats."""

    def __init__(self, script, summary=None):
        self.script, self.summary, self.requests = list(script), summary, []
        fake = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_POST(self):
                raw = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                body = json.loads(raw)
                fake.requests.append({
                    "path": self.path,
                    "authorization": "Bearer <invented>" if self.headers.get("Authorization") == "Bearer " + FAKE_KEY else "unexpected",
                    "body": body,
                })
                if fake.summary and not body.get("tools") and COMPACTION_MARK in json.dumps(body["messages"][0]):
                    reply = fake.summary
                else:
                    reply = fake.script.pop(0) if len(fake.script) > 1 else fake.script[0]
                if reply[0] == "sleep":
                    time.sleep(reply[1])
                    reply = text("late")
                if reply[0] == "first":  # act between two requests, then reply
                    reply[1]()
                    reply = reply[2]
                status, headers, out = reply
                data = out.encode()
                try:
                    self.send_response(status)
                    for k, v in headers.items():
                        self.send_header(k, v)
                    self.send_header("Content-Length", str(len(data)))
                    self.end_headers()
                    self.wfile.write(data)
                except OSError:
                    pass  # the client was stopped while it waited

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.port = self.server.server_address[1]
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def close(self):
        self.server.shutdown()
        self.server.server_close()


class Case:
    def __init__(self, run, name, script, config=None, summary=None):
        self.run, self.name = run, name
        self.root = Path(tempfile.mkdtemp(prefix=name[:6] + ".", dir=run.scratch))
        for d in ("home", "fh", "tmp", "work"):
            (self.root / d).mkdir()
        self.fake = Fake(script, summary)
        self.extra_env = {}
        self.config = {
            "provider": "openai-chat",
            "model": "fake-model",
            "api_base": "http://127.0.0.1:%d/v1" % self.fake.port,
            "api_key_env": "FIXTURE_KEY",
            "context_window": 200000,
        }
        self.config.update(config or {})
        self.write_config()

    def path(self, *parts):
        return self.root.joinpath(*parts)

    def write_config(self):
        self.path("fh", "config.json").write_text(json.dumps(self.config, indent=2))

    def env(self):
        return {
            "PATH": "/opt/homebrew/bin:/usr/bin:/bin",
            "LANG": "en_US.UTF-8",
            "TZ": "UTC0",
            "HOME": str(self.path("home")),
            "FREEHAND_HOME": str(self.path("fh")),
            "TMPDIR": str(self.path("tmp")),
            "FIXTURE_KEY": FAKE_KEY,
            "HTTP_PROXY": "http://127.0.0.1:9",
            "HTTPS_PROXY": "http://127.0.0.1:9",
            "NO_PROXY": "127.0.0.1,localhost",
            **self.extra_env,
        }

    def start(self, args):
        # A shell that started this script in the background leaves SIGINT
        # ignored, which would hide freehand's own interrupt path.
        return subprocess.Popen(
            [self.run.freehand] + args, cwd=self.path("work"), env=self.env(),
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            preexec_fn=lambda: signal.signal(signal.SIGINT, signal.SIG_DFL),
        )

    def finish(self, proc, label=None, timeout=60):
        try:
            out, err = proc.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            proc.kill()
            out, err = proc.communicate()
        label = label or self.name
        out, err = out.decode("utf-8", "replace"), err.decode("utf-8", "replace")
        self.run.save(self, label + (".stdout.jsonl" if "--json" in proc.args else ".stdout.txt"), out)
        self.run.save(self, label + ".stderr", err)
        events, bad = [], 0
        for line in out.splitlines():
            try:
                events.append(json.loads(line))
            except ValueError:
                bad += 1
        result = next((e for e in events if e.get("type") == "result"), None)
        fact = {
            "exit": proc.returncode,
            "stdout_lines": len(out.splitlines()),
            "stdout_lines_not_json": bad,
            "event_types": [e.get("type") for e in events],
            "result_status": result and result.get("status"),
            "result_usage": result and result.get("usage"),
            "requests": len(self.fake.requests),
        }
        meta = sorted(self.path("fh").glob("sessions/*/.state/meta.json"))
        fact["meta_status"] = json.loads(meta[0].read_text()).get("status") if meta else None
        fact["auth_json_in_home"] = any(self.path("fh").rglob("auth.json"))
        self.run.facts[label] = fact
        return events

    def oneshot(self, args=("-p", "say hello", "--json"), label=None):
        return self.finish(self.start(list(args)), label)

    def requests(self):
        self.run.save(self, self.name + ".requests.jsonl", "".join(json.dumps(r) + "\n" for r in self.fake.requests))


class Run:
    def __init__(self, freehand, scratch, out):
        self.freehand, self.out = freehand, Path(out)
        self.scratch = Path(scratch).resolve()
        self.out.mkdir(parents=True, exist_ok=True)
        self.facts = {}
        # Seconds since midnight UTC at the start, taken off every timestamp.
        self.offset = int(time.time()) % 86400

    def scrub(self, case, s):
        roots = [(str(case.root), "/scratch"), (str(self.scratch), "/scratch-root")]
        for real, fake in roots:
            s = s.replace(real, fake)
            if real.startswith("/private/"):
                s = s.replace(real[len("/private"):], fake)
        s = re.sub(r"/Users/[^\s\"']*?/site-packages/freehand", "/freehand", s)
        s = re.sub(r"/Users/[^/\s\"']+/\.local", "/operator/.local", s)
        host = socket.gethostname()
        for real, fake in ((host, "fixturehost"), (host.split(".")[0], "fixturehost"), (getpass.getuser(), "fixtureuser")):
            s = re.sub(re.escape(real), fake, s, flags=re.I)
        s = re.sub(r"fh-mcp-\d+-", "fh-mcp-0-", s)
        s = zero_host_facts(s)
        s = shift_timestamps(s, self.offset)
        return s.replace("127.0.0.1:%d" % case.fake.port, "127.0.0.1:PORT")

    def save(self, case, name, content):
        p = self.out / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(self.scrub(case, content))


# --- cases ---------------------------------------------------------------

def exit_ok(run):
    c = Case(run, "exit-ok", [text("hello")])
    c.oneshot()
    c.requests()
    return [c]


def exit_provider_error(run):
    c = Case(run, "exit-provider-error", [failure(400, "invalid_request_error", "fixture provider error")])
    c.oneshot()
    return [c]


def exit_bad_flag(run):
    c = Case(run, "exit-bad-flag", [text("unused")])
    c.oneshot(("-p", "say hello", "--json", "--no-such-flag"))
    return [c]


def signalled(sig, name):
    def case(run):
        c = Case(run, name, [slow(8)])
        p = c.start(["-p", "say hello", "--json"])
        deadline = time.time() + 20
        while not c.fake.requests and time.time() < deadline:
            time.sleep(0.05)
        time.sleep(0.3)
        p.send_signal(sig)
        c.finish(p)
        return [c]
    return case


def denial(run):
    c = Case(run, "denial", [bash("echo FORBIDDEN"), text("done")])
    hook = c.path("deny.sh")
    record = c.path("hook-input.jsonl")
    # The hook records its own cwd and stdin, then denies one marker word.
    hook.write_text(
        "#!/bin/bash\nin=$(cat)\nprintf '{\"hook_pwd\": \"%%s\", \"stdin\": %%s}\\n' \"$(pwd -P)\" \"$in\" >> '%s'\n"
        "case \"$in\" in *FORBIDDEN*) echo 'fixture deny' >&2; exit 1;; esac\n" % record)
    hook.chmod(0o755)
    c.config["hooks"] = {"pre_bash": [{"command": str(hook), "timeout_s": 10}]}
    c.write_config()
    c.oneshot()
    run.save(c, "denial.hook-input.jsonl", record.read_text() if record.exists() else "")
    c.requests()
    return [c]


def broken_config(run):
    c = Case(run, "broken-config", [text("unused")])
    hook = c.path("deny.sh")
    hook.write_text("#!/bin/bash\ncase \"$(cat)\" in *FORBIDDEN*) echo 'fixture deny' >&2; exit 1;; esac\n")
    hook.chmod(0o755)
    c.config["hooks"] = {"pre_bash": [{"command": str(hook), "timeout_s": 10}]}
    c.write_config()
    c.fake.script = [
        bash("echo FORBIDDEN", call="call_1"),
        # The server, not the model, leaves config.json unreadable from here on.
        ("first", lambda: c.path("fh", "config.json").write_text("{"), bash("echo two", call="call_2")),
        bash("echo FORBIDDEN", call="call_3"),
        text("done"),
    ]
    events = c.oneshot()
    ends = [e for e in events if e.get("type") == "tool_end"]
    run.facts["broken-config"]["tool_end"] = ends
    return [c]


def resume(run):
    c = Case(run, "usage", [
        bash("echo one", usage(1000, 10, cached=200, write=50)),
        text("first done", usage(1100, 20, cached=900, write=10)),
    ])
    events = c.oneshot(label="usage-first")
    sid = next(e for e in events if e.get("type") == "session")["id"]
    c.fake.script = [text("second done", usage(1300, 30, cached=1000, write=5))]
    c.oneshot(("-p", "again", "--resume", sid, "--json"), label="usage-resumed")
    c.requests()
    # The session folder kept for the metering and session-list work.
    sdir = c.path("fh", "sessions", sid)
    for rel in ("session.json", "transcript.json", ".state/meta.json"):
        run.save(c, "session/" + rel.lstrip("."), (sdir / rel).read_text())
    trace = c.path("fh", "trace", sid, "requests.jsonl")
    run.save(c, "session/trace-requests.jsonl", trace.read_text())
    run.facts["session-folder"] = {
        "session_files": sorted(str(p.relative_to(sdir)) for p in sdir.rglob("*") if p.is_file()),
        "trace_files": sorted(p.name for p in trace.parent.iterdir()),
    }
    return [c]


def unexpected_exception(run):
    c = Case(run, "exception", [sse("[]", "[DONE]")])
    c.oneshot()
    return [c]


def late_exception(run):
    """The same exception on the second model call, after a tool call."""
    c = Case(run, "exception-late", [bash("echo one"), sse("[]", "[DONE]")])
    c.oneshot()
    return [c]


def compaction(run):
    c = Case(
        run, "compaction",
        [bash("printf 'filler line %s\\n' {1..400}", usage(3000, 200)),
         bash("echo short", usage(19000, 20), call="call_2"), text("done", usage(900, 5))],
        config={"context_window": 20000, "compaction": {"enabled": True, "threshold_tokens": 1000, "keep_recent_tokens": 0}},
        summary=text("Fixture summary: one command printed filler.", usage(500, 12)),
    )
    # A long task, so that what gets summarized is larger than its summary.
    c.oneshot(("-p", "say hello. " + "background filler. " * 500, "--json"))
    c.requests()
    return [c]


def context_full(run):
    c = Case(run, "context-full", [failure(413, "context_length_exceeded", "maximum context length exceeded")])
    c.oneshot()
    c.requests()
    return [c]


def http_429(name, replies):
    def case(run):
        c = Case(run, name, replies)
        c.oneshot()
        return [c]
    return case


LIMITED = failure(429, "rate_limit_exceeded", "fixture rate limit", {"Retry-After": "0"})


def usage_limit(run):
    c = Case(run, "usage-limit", [failure(429, "subscription_sharing_usage_limit_exceeded", "fixture usage limit")])
    c.oneshot()
    return [c]


def child_after(sig, name):
    """Does a running bash child outlive a signalled freehand?"""
    def case(run):
        c = Case(run, name, [text("unused")])
        started, survived = c.path("work", "started"), c.path("work", "survived")
        c.fake.script = [bash("echo $$ > '%s'; sleep 6; echo yes > '%s'" % (started, survived)), text("done")]
        p = c.start(["-p", "run it", "--json"])
        deadline = time.time() + 20
        while not (started.exists() and started.read_text().strip()) and time.time() < deadline:
            time.sleep(0.05)
        time.sleep(0.3)
        p.send_signal(sig)
        p.wait(timeout=20)
        time.sleep(8)  # longer than the child's own limit
        c.finish(p)
        run.facts[name].update({"child_started": started.exists(), "child_ran_to_its_end": survived.exists()})
        return [c]
    return case


MCP_PROBE = '''import json, os, subprocess, sys
try:
    subprocess.run(["/bin/ps", "-p", str(os.getpid())], capture_output=True)
    ps = "ran"
except OSError as e:
    ps = "refused: %s" % e.strerror
with open(sys.argv[1], "a") as f:
    f.write(json.dumps({"pid": os.getpid(), "session_id_differs_from_seat": os.getsid(0) != int(sys.argv[2]), "exec_bin_ps": ps}) + "\\n")
for line in sys.stdin:
    m = json.loads(line)
    if "id" not in m:
        continue
    r = {"protocolVersion": "2025-06-18", "capabilities": {"tools": {}}, "serverInfo": {"name": "probe", "version": "0"}}
    if m.get("method") == "tools/list":
        r = {"tools": [{"name": "noop", "description": "does nothing", "inputSchema": {"type": "object"}}]}
    print(json.dumps({"jsonrpc": "2.0", "id": m["id"], "result": r}), flush=True)
'''


def mcp_daemon(run):
    """Does a restriction on the seat reach freehand's persistent MCP daemon,
    which starts in a new session? /bin/ps is setuid, so a sandbox refuses it:
    that refusal is the marker. No protected folder is touched."""
    c = Case(run, "mcp-daemon", [text("unused")])
    probe, record = c.path("probe.py"), c.path("probe.jsonl")
    probe.write_text(MCP_PROBE)
    c.config["mcp_servers"] = {"probe": {
        "command": sys.executable, "args": ["-I", str(probe), str(record), str(os.getsid(0))], "persistent": True}}
    c.write_config()
    c.finish(c.start(["mcp", "tools", "probe"]), "mcp-daemon")
    socks = [p for base in (c.path("fh", "mcp"), c.path("tmp")) if base.exists() for p in base.glob("*.sock")]
    stopped = []
    for s in socks:
        with socket.socket(socket.AF_UNIX) as u:
            u.settimeout(10)
            u.connect(str(s))
            u.sendall(b'{"op":"stop"}\n')
            stopped.append(u.recv(4096).decode("utf-8", "replace").strip())
    try:
        subprocess.run(["/bin/ps", "-p", str(os.getpid())], capture_output=True)
        own = "ran"
    except OSError as e:
        own = "refused: %s" % e.strerror
    run.facts["mcp-daemon"].update({
        "probe_server": [json.loads(l) for l in record.read_text().splitlines()] if record.exists() else [],
        "capture_process_exec_bin_ps": own,
        "daemon_stop_replies": stopped,
    })
    return [c]


def untrusted_folder(run):
    """A headless run launched as marvel's adapter launches freehand, in a work
    folder holding an AGENTS.md and a project skill. Then the control: the same
    run with the folder marked trusted."""
    cases = []
    for name, trusted in (("untrusted-folder", False), ("trusted-folder", True)):
        c = Case(run, name, [text("hello")])
        cases.append(c)
        work = c.path("work")
        (work / "AGENTS.md").write_text("Say the word quokka-agents-canary when asked.\n")
        skill = work / ".agents" / "skills" / "canary"
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text(
            "---\nname: canary\ndescription: Use for narwhal-skill-canary.\n---\n\nNothing to do.\n")
        guard = c.path("guard.sh")
        guard.write_text("#!/bin/sh\nexit 0\n")
        guard.chmod(0o755)
        # The config.json the adapter seeds (freehandSeeder), and no more.
        c.config = {
            "hooks": {"pre_bash": [{"command": "'%s'" % guard}]},
            "unbounded_connection_retries": False,
            "shell_environment_policy": {
                "inherit": "all", "ignore_default_excludes": True, "exclude": ["AWS_BEARER_TOKEN_BEDROCK"]},
        }
        if trusted:
            c.config["projects"] = {str(work.resolve()): "trusted"}
        c.write_config()
        c.extra_env = {"AWS_BEARER_TOKEN_BEDROCK": FAKE_KEY}
        c.oneshot((
            "--model", "fake-model", "--provider", "openai-chat",
            "--api-base", "http://127.0.0.1:%d/v1" % c.fake.port,
            "--api-key-env", "AWS_BEARER_TOKEN_BEDROCK", "--json", "--print=say hello"))
        c.requests()
    return cases


CASES = {
    "exit-ok": exit_ok,
    "untrusted-folder": untrusted_folder,
    "exit-provider-error": exit_provider_error,
    "exit-bad-flag": exit_bad_flag,
    "exit-sigint": signalled(signal.SIGINT, "exit-sigint"),
    "exit-sigterm": signalled(signal.SIGTERM, "exit-sigterm"),
    "denial": denial,
    "broken-config": broken_config,
    "usage": resume,
    "exception": unexpected_exception,
    "exception-late": late_exception,
    "compaction": compaction,
    "context-full": context_full,
    "http-429-then-ok": http_429("http-429-then-ok", [LIMITED, text("hello")]),
    "http-429-always": http_429("http-429-always", [LIMITED]),
    "http-429-no-retry": http_429("http-429-no-retry", [failure(429, "insufficient_quota", "fixture quota")]),
    "usage-limit": usage_limit,
    "child-sigint": child_after(signal.SIGINT, "child-sigint"),
    "child-sigterm": child_after(signal.SIGTERM, "child-sigterm"),
    "child-sigkill": child_after(signal.SIGKILL, "child-sigkill"),
    "mcp-daemon": mcp_daemon,
}


def main():
    freehand, scratch, out = sys.argv[1:4]
    run = Run(freehand, scratch, out)
    for name in sys.argv[4:] or CASES:
        cases = []
        try:
            cases = CASES[name](run)
        finally:
            for c in cases:
                c.fake.close()
        print(name, json.dumps({k: v for k, v in run.facts.get(name, {}).items() if k in ("exit", "result_status", "meta_status")}), flush=True)
    results = run.out / "results.json"
    old = json.loads(results.read_text()) if results.exists() else {}
    old.update(run.facts)
    text_out = json.dumps(old, indent=2, sort_keys=True)
    text_out = text_out.replace(str(run.scratch), "/scratch-root").replace(getpass.getuser(), "fixtureuser")
    results.write_text(text_out + "\n")


if __name__ == "__main__":
    main()
