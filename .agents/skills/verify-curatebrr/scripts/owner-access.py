# SPDX-License-Identifier: GPL-2.0-or-later

"""Upgrade an isolated owner database, then restart and check both sign-in paths."""

import base64
import http.client
import json
import os
import signal
import ssl
import subprocess
import sys
import time
from contextlib import closing
from pathlib import Path
from urllib.parse import urlsplit


def verify(*args):
    subprocess.run(["node", Path(__file__).with_name("verify.mjs"), *args], check=True)


def wait_for_health(app, run):
    for _ in range(100):
        if app.poll() is not None:
            raise RuntimeError("Server exited during startup")
        try:
            with closing(http.client.HTTPConnection(urlsplit(run["origin"]).netloc, timeout=2)) as probe:
                probe.request("GET", run["prefix"] + "/health")
                if probe.getresponse().status == 200:
                    break
        except ConnectionRefusedError:
            pass
        time.sleep(0.05)
    else:
        raise RuntimeError("Server did not start")


def exercise(base, head, *options):
    verify("start", "--no-build", "--empty", "--plex-tv", "--binary", base, *options)
    try:
        run = json.loads(Path(".evidence/verify/instance.json").read_text())
        scratch = Path(run["scratch"])
        origin = urlsplit(run["publicOrigin"])
        headers = {"Origin": run["publicOrigin"], "Content-Type": "application/json"}
        if run.get("proxy"):
            tls = ssl.create_default_context(cafile=scratch / "proxy.crt")
            client = http.client.HTTPSConnection(origin.netloc, context=tls, timeout=10)
            auth = base64.b64encode(b"dev:fixture-browser-password").decode()
            headers["Authorization"] = "Basic " + auth
        else:
            client = http.client.HTTPConnection(origin.netloc, timeout=10)

        def call(method, path, expected, credentials, body=None):
            client.request(method, run["prefix"] + path, body, headers | credentials)
            response = client.getresponse()
            payload = response.read()
            assert response.status == expected, (path, response.status, expected)
            if cookie := response.getheader("Set-Cookie"):
                credentials["Cookie"] = cookie.split(";")[0]
            return json.loads(payload) if payload else None

        session = {}
        call("POST", "/auth/setup", 201, session, json.dumps(run["credentials"]))
        key = {"X-API-Key": call("POST", "/api/auth/api-key", 200, session)["key"]}
        verify("route", "GET /plextv/api/v2/pins/4242", "200",
               json.dumps({"id": 4242, "code": "VERIFYPIN", "authToken": "verify-user-token"}))
        call("POST", "/api/auth/accounts/plex", 201, session)
        call("POST", "/api/auth/accounts/plex/poll", 200, session)
        client.close()

        pid = run["app"]["pid"]
        proc = Path(f"/proc/{pid}")
        if not (proc / "exe").samefile(scratch / "curatebrr"):
            raise RuntimeError("Baseline process no longer belongs to this run")
        env = dict(item.split(b"=", 1) for item in (proc / "environ").read_bytes().split(b"\0") if item)
        os.kill(pid, signal.SIGTERM)
        for _ in range(100):
            if not (proc / "exe").exists():
                break
            time.sleep(0.05)
        else:
            raise RuntimeError("Baseline did not exit")

        plex = {}
        for phase in ("upgrade", "restart"):
            with subprocess.Popen([head, "--config-dir", scratch, "serve"], env=env,
                                  stdout=subprocess.DEVNULL) as app:
                try:
                    wait_for_health(app, run)
                    call("POST", "/auth/setup", 409, {})
                    for credential in (session, key):
                        me = call("GET", "/api/auth/me", 200, credential)
                        assert me == {"username": "owner", "apiKeySet": True}
                    call("GET", "/api/auth/accounts", 403, key)
                    if not plex:
                        call("POST", "/auth/sign-in/plex", 201, plex)
                        call("POST", "/auth/sign-in/plex/poll", 200, plex)
                    assert call("GET", "/api/auth/me", 200, plex) == me
                    print(run["prefix"] + "/", phase, "PASS: setup closed, session, key, browser-only links, Plex")
                finally:
                    client.close()
                    app.terminate()
    finally:
        verify("stop")


if __name__ == "__main__":
    if not __debug__:
        raise RuntimeError("Run with assertions enabled")
    baseline, candidate = sys.argv[1:]
    exercise(baseline, candidate)
    exercise(baseline, candidate, "--base-url", "/curatebrr/", "--swizzin")
