#!/usr/bin/env python3
"""Create, sign in, and delete one temporary local buyer; print only its JWT."""
import json
import os
import secrets
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request

KEYCLOAK = os.environ.get("E2E_KEYCLOAK_URL", "http://127.0.0.1:8080")
REALM = os.environ.get("E2E_REALM", "my-market")
ADMIN_USER = os.environ.get("E2E_ADMIN_USER", "admin")
ADMIN_PASSWORD = os.environ.get("E2E_ADMIN_PASSWORD", "")
ISSUER = os.environ.get("E2E_ISSUER", KEYCLOAK + "/realms/" + REALM)


def request(url, method="GET", data=None, token=None, form=False):
    headers = {}
    body = None
    if data is not None:
        if form:
            body = urllib.parse.urlencode(data).encode()
            headers["Content-Type"] = "application/x-www-form-urlencoded"
        else:
            body = json.dumps(data).encode()
            headers["Content-Type"] = "application/json"
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(url, data=body, headers=headers, method=method)
    with urllib.request.urlopen(req, timeout=20) as response:
        raw = response.read()
        return response.headers, json.loads(raw) if raw else None


def main():
    if not ADMIN_PASSWORD:
        sys.exit("E2E_ADMIN_PASSWORD is required")
    _, master = request(
        KEYCLOAK + "/realms/master/protocol/openid-connect/token",
        method="POST",
        form=True,
        data={
            "grant_type": "password",
            "client_id": "admin-cli",
            "username": ADMIN_USER,
            "password": ADMIN_PASSWORD,
        },
    )
    admin = master["access_token"]
    base = KEYCLOAK + "/admin/realms/" + REALM
    username = "parity_" + secrets.token_hex(8)
    password = secrets.token_urlsafe(24)
    user_id = None
    try:
        headers, _ = request(
            base + "/users",
            method="POST",
            token=admin,
            data={
                "username": username,
                "enabled": True,
                "email": username + "@example.invalid",
                "emailVerified": True,
                "requiredActions": [],
                "credentials": [
                    {"type": "password", "value": password, "temporary": False}
                ],
            },
        )
        user_id = headers.get("Location", "").rstrip("/").split("/")[-1]
        if not user_id:
            _, users = request(
                base + "/users?username=" + urllib.parse.quote(username), token=admin
            )
            user_id = users[0]["id"]
        _, role = request(base + "/roles/customer", token=admin)
        request(
            base + "/users/" + user_id + "/role-mappings/realm",
            method="POST",
            token=admin,
            data=[{"id": role["id"], "name": role["name"]}],
        )
        script = os.path.join(os.path.dirname(__file__), "buyer_token.py")
        env = os.environ.copy()
        env.update(E2E_USER=username, E2E_PASSWORD=password, E2E_ISSUER=ISSUER)
        token = subprocess.check_output([sys.executable, script], env=env, text=True)
        sys.stdout.write(token)
    finally:
        if user_id:
            try:
                request(base + "/users/" + user_id, method="DELETE", token=admin)
            except (urllib.error.URLError, KeyError, IndexError):
                pass


if __name__ == "__main__":
    main()
