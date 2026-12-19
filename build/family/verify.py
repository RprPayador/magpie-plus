import hashlib
import hmac
import http.client
import json
import os
import pathlib
import platform
import socket
import subprocess
import tempfile
import time


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def request(method, path, key, expected, payload=None):
    connection = http.client.HTTPConnection("127.0.0.1", 3496, timeout=6)
    try:
        headers = {"Authorization": "Bearer " + key} if key else {}
        headers["Content-Type"] = "application/json"
        connection.request(method, "/v1/" + path, json.dumps(payload) if payload else None, headers)
        response = connection.getresponse()
        body = response.read()
        require(response.status == expected, f"{path}: {response.status}, expected {expected}")
        return json.loads(body) if body else None
    finally:
        connection.close()


def run(root):
    arch = "arm64" if platform.machine().lower() in ("aarch64", "arm64") else "amd64"
    name = "family-usage-windows-amd64.exe" if os.name == "nt" else "family-usage-linux-" + arch
    binary = pathlib.Path(__file__).resolve().with_name(name)
    options = dict(creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0))
    command = [binary, "serve", root]
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 3496))
    keys = []
    for phase in range(2):
        server = subprocess.Popen(command, **options)
        try:
            for attempt in range(60):
                time.sleep(0.1)
                require(server.poll() is None, "test server failed to start")
                try:
                    with socket.create_connection(("127.0.0.1", 3496), timeout=0.3):
                        break
                except OSError:
                    continue
            admin = (root / "admin.key").read_text()
            viewer = hashlib.sha256(("family-view:" + admin).encode()).hexdigest()
            request("POST", "admin", viewer, 403, dict(action="list"))
            request("POST", "admin", "", 403, dict(action="list"))
            if phase == 0:
                book = request("POST","admin",admin,200,dict(action="create",name="home"))
                reset = int(time.time() * 1000) + 86400000
                for member, amount in [("first", 6.84), ("second", 3.42)]:
                    email = member + "@example.invalid"
                    customer = dict(action="add",email=email,source="store",intent="pending",revision=book["revision"],
                                    term=dict(start="2026-12-01",end="2027-01-01",fen=9990))
                    book = request("POST","admin",admin,200,customer)
                    customer.update(revision=book["revision"],email=email.upper())
                    request("POST","admin",admin,409,customer)
                    ticket = request("POST","admin",admin,200,dict(action="invite",email=email,revision=book["revision"]))
                    secret = ticket["invite"][:64].encode()
                    proof = hmac.new(secret, b"family-agy\x00" + email.encode(), hashlib.sha256).hexdigest()
                    grant = request("POST", "redeem", proof, 200)
                    request("POST", "redeem", proof, 401)
                    key = grant["upload"]
                    keys.append(key)
                    request("POST", "admin", key, 403, dict(action="list"))
                    request("GET", "report", key, 403)
                    now = int(time.time() * 1000)
                    window = dict(pool="Gemini", codes=[grant["permit"]["code"]], read=now, reset=reset,
                                  used=60, last=now, atRead=amount, input=amount, incomplete=True)
                    snapshot = dict(basis="agy-bound-week-usd-v3", at=now, windows=[window])
                    for repeat in range(2):
                        request("POST", "usage", key, 204, snapshot)
            request("GET", "report", "", 401)
            report = request("GET", "report", viewer, 200)
            require("store" not in json.dumps(report), "private fields in report")
            pool = report["pools"][0]
            require(len(pool["members"]) == 2 and abs(pool["total"]["input"] - 10.26) < 1e-6, "wrong weekly total")
            if phase == 1:
                book = request("POST","admin",admin,200,dict(action="list"))
                require(abs(sum(book["usage"].values())-10.26)<1e-6, "incorrect email totals")
                request("POST","admin",admin,200,dict(action="revoke",email="first@example.invalid",revision=book["revision"]))
                request("POST", "check", keys[0], 401)
                request("POST", "check", keys[1], 200)
        finally:
            server.terminate()
            server.wait(timeout=10)
    print("PASS: 2 members, duplicate reports and restart $10.26, invitation replay, read isolation and revocation")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temporary:
        run(pathlib.Path(temporary) / "sandbox")
