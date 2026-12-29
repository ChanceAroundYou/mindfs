"""Offline AGY gateway fixture. Run via run.sh in a loopback-only namespace."""
import http.server
import itertools
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import threading
import time

if [name for _, name in socket.if_nameindex()] != ["lo"]:
    raise RuntimeError("fixture requires loopback isolation")
root = Path(sys.argv[1])
if subprocess.check_output([os.environ["AGY"], "--version"], text=True).strip() != "1.6.5":
    raise RuntimeError("verify the new AGY version before enabling handoff")


def tool(name, index, **args):
    spec = dict(name=name, arguments=json.dumps(args))
    return dict(role="assistant", tool_calls=[dict(index=0, id=f"call_{index}", type="function", function=spec)])


class Model(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b'{"object":"list","data":[{"id":"local-test","object":"model","owned_by":"mock","created":12}]}')

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        n = next(self.server.counter) if body.get("tools") else -1
        if n > 15:
            self.send_error(400)
            return
        messages = str(body["messages"])
        stream = body.get("stream")
        self.server.seen.append(messages)
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream" if stream else "application/json")
        self.end_headers()

        def emit(msg, finish=None):
            choice = {"index": 0, "finish_reason": finish, "delta" if stream else "message": msg}
            row = dict(id=f"chatcmpl-{n}", object="chat.completion.chunk" if stream else "chat.completion",
                       model="local-test", created=int(time.time()), choices=[choice])
            data = json.dumps(row)
            self.wfile.write((("data: " + data + "\n\n") if stream else data).encode())
            self.wfile.flush()

        case = self.server.case
        msg = dict(role="assistant", content=f"REPLY_{n}")
        if case == "text" and n == 0:
            emit(dict(role="assistant", content="PARTIAL"))
            time.sleep(2)
            msg = dict(content="TAIL")
        elif case in ("timer", "any", "never", "mixed", "cancel") and n == 0:
            args = {"TimerCondition": case} if case in ("any", "never") else {}
            msg = tool("schedule", 1, DurationSeconds=5, Prompt="FIRED_PROBE", **args)
        elif case == "mixed" and n == 1:
            msg = tool("run_command", 2, CommandLine="sleep 2 && echo CMD_FINISHED",
                       WaitMsBeforeAsync=8000, toolSummary="offline wait")
        elif case == "child" and n >= 0:
            if n == 0:
                msg = tool("define_subagent", 1, Name="mockonly", Description="Fixture",
                           SystemPrompt="CHILD_MARKER", EnableWriteTools=False,
                           EnableSubagentTools=False, EnableMCPTools=False)
            elif n == 1:
                msg = tool("invoke_subagent", 2, TypeName="mockonly", Role="fixture", Prompt="CHILD_MARKER")
            elif "CHILD_MARKER" in messages and "USER_A" not in messages and "MOCK_CHILD_RESULT" not in messages:
                time.sleep(3)
                msg = dict(role="assistant", content="MOCK_CHILD_RESULT")
        finish = "tool_calls" if "tool_calls" in msg else "stop"
        if stream:
            emit(msg)
            emit({}, finish)
            self.wfile.write(b"data: [DONE]\n\n")
        else:
            emit(msg, finish)


for case in ["text", "timer", "any", "never", "mixed", "child", "cancel"]:
    home = root / case
    home.mkdir()
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Model) as srv:
        srv.counter = itertools.count()
        srv.seen = []
        srv.case = case
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        env = dict(os.environ, HOME=str(home), TMPDIR=str(home), MINDFS_AGY_LOOPBACK_CASE=case,
                   AGY_LLM_GATEWAY_URL=f"http://127.0.0.1:{srv.server_port}",
                   AGY_LLM_GATEWAY_MODELS="local-test", AGY_LLM_GATEWAY_API_KEY="offline-fixture",
                   AGY_LLM_GATEWAY_WIRE_PROTOCOL="openai")
        subprocess.run([root / "adapter.test", "-test.v", "-test.run=^TestAGYLoopbackChat$", "-test.timeout=25s"],
                       cwd=home, env=env, check=True)
        srv.shutdown()
        if case != "cancel":
            assert all(any(symbol in row for row in srv.seen) for symbol in ["USER_A", "USER_B", "USER_C"])
        if case == "child":
            assert any("MOCK_CHILD_RESULT" in row and "USER_A" in row for row in srv.seen)
        print(case, "passed", flush=True)
