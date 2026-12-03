"""Run with python3 native_fallback.py /path/to/higress-envoy /path/to/ai-balance-check.wasm."""

import json
import os
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.request import Request, urlopen

TEAM = "9943d4d9-d20b-49db-809d-88586f950fc7"
MODEL = "/v1/chat/completions"
PERSONAL = "/wj-open/v2/account/aipc/credit/status"
ADMIT = "/internal/model/usage/team-report"


class Backend(BaseHTTPRequestHandler):
    def handle_request(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.server.events.append((self.command, self.path, self.headers, body))
        status, result = 200, b"{}"
        if self.path == PERSONAL:
            result = b"true"
        elif self.command == "GET" and self.path == ADMIT:
            result = json.dumps({"receipt": "dc7e6b06-4119-4372-afbd-e617b1078be7", "teamId": "57", "teamUuid": TEAM}).encode()
        elif self.path == MODEL:
            status = 200 if self.headers.get("x-higress-fallback-from") else 503
        else:
            status = 404
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(result)))
        self.end_headers()
        self.wfile.write(result)

    do_GET = do_POST = handle_request


def check_call(port, server, headers, team):
    server.events.clear()
    message = b'{"model":"test"}'
    request = Request(f"http://127.0.0.1:{port}{MODEL}", message, headers={
        "Content-Type": "application/json", "X-Original-Api-Key": "fixture",
        "request-id": "native-fallback", **headers,
    })
    with urlopen(request, timeout=10) as response:
        assert response.status == 200
        response.read()
    check = ADMIT if team else PERSONAL
    events = list(server.events)
    assert [e[1] for e in events] == [check, MODEL, check, MODEL], events
    for method, _, fields, body in events[::2]:
        if team:
            assert method == "GET" and not body
            assert fields["gate-api-key"] == "fixture"
            assert fields["X-Wujie-Team-Id"] == TEAM
            assert fields["X-Wujie-Model-Request-Id"] == "native-fallback"
        else:
            assert method == "GET" and fields["Authorization"] == "Bearer fixture"
    for _, _, fields, body in events[1::2]:
        assert not fields.get("X-Wujie-Team-Id")
        assert body == message
    assert events[3][2]["x-higress-fallback-from"] == "ai-route-primary.internal"


def run(envoy, wasm):
    with tempfile.TemporaryDirectory() as directory, ThreadingHTTPServer(("127.0.0.1", 0), Backend) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        server.events = []
        config = Path(directory, "envoy.yaml")
        template = Path(__file__).with_suffix(".yaml").read_text()
        config.write_text(template.replace("__PORT__", str(server.server_port)).replace("__WASM__", json.dumps(str(Path(wasm).resolve()))))
        admin = Path(directory, "admin")
        command = [envoy]
        if envoy == "--container":
            # Linux CI runs the same Envoy distribution as hw-pref.
            wasm_file = str(Path(wasm).resolve())
            command = ["docker", "run", "--rm", "--network", "host", "--user", f"{os.getuid()}:{os.getgid()}",
                       "-v", f"{directory}:{directory}", "-v", f"{wasm_file}:{wasm_file}:ro",
                       "--entrypoint", "/usr/local/bin/envoy", "higress-registry.cn-hangzhou.cr.aliyuncs.com/higress/gateway:2.2.0"]
        proc = subprocess.Popen([*command, "-c", str(config), "--concurrency", "1", "--disable-hot-restart", "--admin-address-path", str(admin)])
        try:
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    raise RuntimeError(f"Envoy exited with {proc.returncode}")
                if admin.exists():
                    try:
                        with urlopen(f"http://{admin.read_text().strip()}/listeners?format=json", timeout=1) as response:
                            listeners = json.load(response)["listener_statuses"]
                        if listeners:
                            port = listeners[0]["local_address"]["socket_address"]["port_value"]
                            break
                    except (OSError, ValueError, KeyError):
                        pass
                time.sleep(0.1)
            else:
                raise RuntimeError("Envoy did not publish a listener")
            check_call(port, server, {}, False)
            check_call(port, server, {"X-Wujie-Team-Id": TEAM}, True)
            check_call(port, server, {"X-Wujie-Team-Id": TEAM, "X-Wujie-Billing-Version": "2"}, True)
        finally:
            proc.terminate()
            proc.wait(timeout=10)
            server.shutdown()


if __name__ == "__main__":
    run(*sys.argv[1:])
