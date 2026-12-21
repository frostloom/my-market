#!/usr/bin/env python3
"""Create one temporary human platform-operator, enroll TOTP, mint PKCE JWT, delete user.

The realm requires a conditional OTP action for platform-operator. The hidden
`totpSecret` field is the raw ASCII secret; HMAC-SHA256 over it with a 30s step
produces the six-digit code accepted by Keycloak's enrollment form.

Environment variables mirror temporary_buyer_token.py:

    E2E_ADMIN_PASSWORD  required Keycloak master admin password
    E2E_KEYCLOAK_URL    default http://127.0.0.1:8080
    E2E_REALM           default my-market
    E2E_ADMIN_USER      default admin
    E2E_ISSUER          default <E2E_KEYCLOAK_URL>/realms/<E2E_REALM>
    E2E_CLIENT_ID       default commerce-edge
    E2E_REDIRECT        default http://127.0.0.1:5173/callback

Removes the temporary user before printing the access token on stdout.
"""
import hashlib
import hmac
import json
import os
import secrets
import struct
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

sys.path.insert(0, os.path.dirname(__file__))
import buyer_token as bt  # noqa: E402

KEYCLOAK = os.environ.get("E2E_KEYCLOAK_URL", "http://127.0.0.1:8080")
REALM = os.environ.get("E2E_REALM", "my-market")
ADMIN_USER = os.environ.get("E2E_ADMIN_USER", "admin")
ADMIN_PASSWORD = os.environ.get("E2E_ADMIN_PASSWORD", "")
ISSUER = os.environ.get("E2E_ISSUER", KEYCLOAK + "/realms/" + REALM)
CLIENT_ID = os.environ.get("E2E_CLIENT_ID", "commerce-edge")
REDIRECT = os.environ.get("E2E_REDIRECT", "http://127.0.0.1:5173/callback")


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


def totp(secret):
    key = secret.encode("ascii")
    counter = int(time.time()) // 30
    digest = hmac.new(key, struct.pack(">Q", counter), hashlib.sha256).digest()
    offset = digest[-1] & 0x0F
    value = (struct.unpack(">I", digest[offset:offset + 4])[0] & 0x7FFFFFFF) % 1000000
    return f"{value:06d}"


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
    username = "ops_human_" + secrets.token_hex(6)
    password = secrets.token_urlsafe(24)
    user_id = None
    deleted = False

    def delete_user():
        nonlocal deleted
        if user_id and not deleted:
            request(base + "/users/" + user_id, method="DELETE", token=admin)
            deleted = True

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
            _, users = request(base + "/users?username=" + urllib.parse.quote(username), token=admin)
            user_id = users[0]["id"]
        _, role = request(base + "/roles/platform-operator", token=admin)
        request(
            base + "/users/" + user_id + "/role-mappings/realm",
            method="POST",
            token=admin,
            data=[{"id": role["id"], "name": role["name"]}],
        )

        bt.ISSUER = ISSUER
        bt.CLIENT_ID = CLIENT_ID
        bt.REDIRECT = REDIRECT
        verifier = bt.b64url(secrets.token_bytes(32))
        challenge = bt.b64url(hashlib.sha256(verifier.encode()).digest())
        query = urllib.parse.urlencode({
            "client_id": CLIENT_ID,
            "response_type": "code",
            "scope": "openid profile email",
            "redirect_uri": REDIRECT,
            "state": secrets.token_urlsafe(16),
            "code_challenge": challenge,
            "code_challenge_method": "S256",
        })
        op = bt.opener()
        status, _, page = bt.get(op, ISSUER + "/protocol/openid-connect/auth?" + query)
        parser = bt.FormParser()
        parser.feed(page)
        action = bt.rebase_action(parser.action, ISSUER)
        fields = dict(parser.fields)
        fields["username"] = username
        fields["password"] = password
        status, headers, _ = bt.form_post(op, action, fields)
        location = headers.get("Location", "")
        if "execution=CONFIGURE_TOTP" not in location:
            sys.exit(f"expected TOTP enrollment, got HTTP {status}: {location[:200]}")
        status, _, page = bt.get(op, bt.rebase_action(location, ISSUER))
        parser = bt.FormParser()
        parser.feed(page)
        if not parser.action or "totpSecret" not in parser.fields:
            sys.exit("TOTP enrollment form lacks totpSecret")
        fields = dict(parser.fields)
        fields["totp"] = totp(fields["totpSecret"])
        fields["userLabel"] = "live-acceptance"
        status, headers, _ = bt.form_post(op, bt.rebase_action(parser.action, ISSUER), fields)
        location = headers.get("Location", "")
        code = urllib.parse.parse_qs(urllib.parse.urlparse(location).query).get("code", [""])[0]
        if not code:
            sys.exit(f"TOTP enrollment did not return a code: HTTP {status}: {location[:200]}")
        data = urllib.parse.urlencode({
            "grant_type": "authorization_code",
            "client_id": CLIENT_ID,
            "code": code,
            "redirect_uri": REDIRECT,
            "code_verifier": verifier,
        }).encode()
        req = urllib.request.Request(ISSUER + "/protocol/openid-connect/token", data=data,
                                     method="POST")
        req.add_header("Content-Type", "application/x-www-form-urlencoded")
        with urllib.request.urlopen(req, timeout=20) as response:
            body = json.loads(response.read())
        token = body.get("access_token")
        if not token:
            sys.exit("code exchange returned no access token")
        # Success means cleanup succeeded too: delete the privileged temporary
        # user before emitting the token, and fail the run if deletion fails.
        delete_user()
        sys.stdout.write(token)
    finally:
        if user_id and not deleted:
            try:
                request(base + "/users/" + user_id, method="DELETE", token=admin)
            except (urllib.error.URLError, KeyError, IndexError):
                pass


if __name__ == "__main__":
    main()
