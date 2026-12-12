#!/usr/bin/env python3
"""Проверка собранного хоста на macOS и Linux с временным HOME и fakeupstream."""

import argparse
import http.client
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def ports():
    # Оба сокета остаются занятыми до выбора второго порта.
    with socket.socket() as front, socket.socket() as back:
        front.bind(("127.0.0.1", 0))
        back.bind(("127.0.0.1", 0))
        return front.getsockname()[1], back.getsockname()[1]


def request(port, path, key=None, body=None, expected=200):
    headers = {"Authorization": "Bearer " + key} if key else {}
    if body is not None:
        headers["Content-Type"] = "application/json"
        body = json.dumps(body)
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=20)
    try:
        conn.request("GET" if body is None else "POST", path, body, headers)
        response = conn.getresponse()
        check(response.status == expected, f"{path} returned HTTP {response.status}, expected {expected}")
        raw = response.read()
        return raw if path.startswith("/ui/") else json.loads(raw)
    finally:
        conn.close()


def wait_for(condition, message):
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        if condition():
            return
        time.sleep(0.1)
    raise RuntimeError(message)


def read_key(path):
    check(path.stat().st_mode & 0o077 == 0, f"insecure permissions on {path.name}")
    keys = [s for s in path.read_text().splitlines() if s and not s.startswith("#")]
    check(len(keys) == 1 and len(keys[0]) >= 32, f"invalid {path.name}")
    return keys[0]


def group_gone(pid):
    try:
        os.killpg(pid, 0)
    except ProcessLookupError:
        return True
    except PermissionError:
        # Darwin may report EPERM while the last group member is exiting.
        # Keep polling. Only ESRCH proves the group has disappeared.
        return False
    return False


def smoke(host, fake, home):
    port, backend = ports()
    xdg = home / ".config"
    config = (home / "Library/Application Support" if sys.platform == "darwin" else xdg) / "locallm"
    config.mkdir(parents=True, mode=0o700)
    runtime = home / "llama runtime"
    runtime.mkdir(mode=0o700)
    exe = runtime / "llama-server"
    shutil.copyfile(fake, exe)
    exe.chmod(0o700)
    model = runtime / "smoke.gguf"
    model.touch(mode=0o600)
    settings = f"""server:
  listen: 127.0.0.1:{port}
llama:
  port: {backend}
  load_timeout: 15s
  stop_timeout: 2s
vram:
  source: none
"""
    catalog = f"""version: 2
runtimes:
  llama:
    kind: llama
    dir: {json.dumps(str(runtime).replace('%', '%%'))}
    default_args: []
models:
  smoke:
    runtime: llama
    path: {json.dumps(str(model).replace('%', '%%'))}
"""
    (config / "locallm.yaml").write_text(settings)
    record = home / "launches.jsonl"
    env = {"HOME": str(home), "XDG_CONFIG_HOME": str(xdg), "TMPDIR": str(home),
           "PATH": os.defpath, "LOCALLM_FAKE_RECORD": str(record)}
    args = [host, "--no-tray", "--no-dialog", "--log-stderr", "--init"]

    def ready():
        check(proc.poll() is None, f"host exited during startup with code {proc.returncode}")
        try:
            return request(port, "/health")["status"] == "ok"
        except ConnectionRefusedError:
            return False

    def chat():
        answer = request(port, "/v1/chat/completions", client, {
            "model": "smoke", "messages": [{"role": "user", "content": "hello"}],
        })
        check(answer["model"] == "smoke" and answer["choices"][0]["message"]["content"].startswith("tok1 "),
              "unexpected chat response")
        status = request(port, "/api/status", client)
        pid = status["pid"]
        check(status["state"] == "ready" and pid > 1 and os.getpgid(pid) == pid and os.getsid(pid) == proc.pid,
              "llama-server is not running in its own process group")
        return pid

    # На втором старте ключи прежние, но сервер ещё долго будет отвечать 503 на /health.
    # Проверяем SIGTERM как в состоянии ready, так и в процессе загрузки.
    for run in range(2):
        if run == 1:
            catalog += '    args: ["--loading", "30s"]\n'
        (config / "models.yaml").write_text(catalog)
        proc = subprocess.Popen(args, env=env, cwd=home, start_new_session=True,
                                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            wait_for(ready, "host was not ready")
            check((config / "locallm.yaml").read_text() == settings and (config / "models.yaml").read_text() == catalog,
                  "--init changed an existing config")
            current = read_key(config / "keys.txt"), read_key(config / "admin-key.txt")
            if run == 0:
                client, admin = current
            check(current == (client, admin) and client != admin, "keys changed or are not distinct")
            check(b"app.js" in request(port, "/ui/") and request(port, "/ui/app.js"), "panel assets missing")
            request(port, "/v1/models", expected=401)
            models = request(port, "/v1/models", client)
            check([m["id"] for m in models["data"]] == ["smoke"], "unexpected model catalog")
            check(request(port, "/api/admin/state", admin)["state"] == "empty", "unexpected initial host state")
            if run == 0:
                first = chat()
                check(request(port, "/api/unload", client, {}, 202)["accepted"], "unload was not accepted")
                wait_for(lambda: group_gone(first) and request(port, "/api/status", client)["state"] == "empty",
                         "unload did not release the model process")
                child = chat()
                launches = [json.loads(line)["pid"] for line in record.read_text().splitlines()]
                check(launches == [first, child], "expected exactly two llama-server launches")
            else:
                request(port, "/api/admin/load", admin, {"model": "smoke"}, 202)
                wait_for(lambda: record.read_text().count("\n") == 3, "loading process was not started")
                child = json.loads(record.read_text().splitlines()[-1])["pid"]
                check(request(port, "/api/status", client)["state"] == "loading" and os.getsid(child) == proc.pid,
                      "expected a live child still loading")
            proc.send_signal(signal.SIGTERM)
            check(proc.wait(timeout=15) == 0, "host did not shut down cleanly")
            check(group_gone(child), "llama-server survived host SIGTERM")
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=15)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
            # При сбое теста завершаем только потомков из временного журнала и этой сессии.
            if record.exists():
                for line in record.read_text().splitlines():
                    pid = json.loads(line)["pid"]
                    try:
                        if pid > 1 and os.getsid(pid) == proc.pid and os.getpgid(pid) == pid:
                            os.killpg(pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("host", type=Path, help="locallm-host")
    parser.add_argument("fake", type=Path, help="fakeupstream")
    paths = parser.parse_args()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="locallm smoke ") as temp:
        smoke(paths.host.resolve(strict=True), paths.fake.resolve(strict=True), Path(temp).resolve())
    print("OK: panel, API, chat, unload, reload, SIGTERM, key reuse")
