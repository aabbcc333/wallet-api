#!/usr/bin/env python3
"""Exercise the running local API without printing credentials."""
import json
import os
import pathlib
import urllib.error
import urllib.parse
import urllib.request
import uuid

auth_file = pathlib.Path(os.environ.get("WALLET_DEMO_AUTH", ".local/clients.json"))
clients = {c["id"]: c for c in json.loads(auth_file.read_text())}
base = os.environ.get("WALLET_DEMO_URL", "http://127.0.0.1:8080").rstrip("/")
parsed = urllib.parse.urlsplit(base)
if parsed.username or parsed.password or not (
    parsed.scheme == "https"
    or (parsed.scheme == "http" and parsed.hostname in {"127.0.0.1", "::1", "localhost"})
):
    raise ValueError("Use HTTPS for a remote API, or HTTP on loopback only.")


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        # Never forward bearer credentials to a redirect destination.
        return None


opener = urllib.request.build_opener(NoRedirect)


def call(client, method, path, body=None, key=None):
    headers = {"Authorization": "Bearer " + clients[client]["token"]}
    if body is not None:
        headers["Content-Type"] = "application/json"
        headers["Idempotency-Key"] = key or uuid.uuid4().hex
    request = urllib.request.Request(
        base + path, data=json.dumps(body).encode() if body is not None else None,
        headers=headers, method=method,
    )
    try:
        with opener.open(request, timeout=10) as response:
            return response.status, json.load(response), response.headers.get("Idempotency-Replayed")
    except urllib.error.HTTPError as error:
        return error.code, json.load(error), None


_, alice, _ = call("alice", "POST", "/accounts", {})
_, bob, _ = call("bob", "POST", "/accounts", {})
assert call("cashier", "POST", f"/accounts/{alice['id']}/deposits", {"amount_paise": 10000})[0] == 201
transfer = {"from_account_id": alice["id"], "to_account_id": bob["id"], "amount_paise": 2500}
key = uuid.uuid4().hex
first = call("alice", "POST", "/transfers", transfer, key)
second = call("alice", "POST", "/transfers", transfer, key)
assert first[0] == second[0] == 201 and first[1] == second[1] and second[2] == "true"
refused = call("alice", "POST", "/transfers", {**transfer, "amount_paise": 99999})
assert refused[0] == 409 and refused[1]["error"]["code"] == "insufficient_funds"
assert call("bob", "GET", f"/accounts/{alice['id']}/balance")[0] == 404
assert call("alice", "POST", f"/accounts/{alice['id']}/deposits", {"amount_paise": 1})[0] == 403
for who, account, expected in [("alice", alice, 7500), ("bob", bob, 2500)]:
    status, balance, _ = call(who, "GET", f"/accounts/{account['id']}/balance")
    assert status == 200 and balance["balance_paise"] == expected
    print(f"{who}: {expected} paise")
print("Passed: transfer, exact replay, insufficient funds, ownership and deposit permissions.")
