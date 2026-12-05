#!/usr/bin/env python3
"""OIDC smoke for the local Keycloak realm.

Exercises the five flows Plan 2 Task 2 Step 4 names:
  1. Authorization Code + PKCE (S256)
  2. Refresh token
  3. RP-initiated Logout
  4. Client Credentials
  5. JWKS

Passwords are read from files so they never enter argv or the shell history.
Prints PASS/FAIL per check and exits nonzero if any check fails.
"""
import base64
import hashlib
import html.parser
import http.cookiejar
import json
import os
import secrets
import sys
import urllib.error
import urllib.parse
import urllib.request

ISSUER = "http://127.0.0.1:8080/realms/my-market"
CLIENT_ID = "commerce-edge"
REDIRECT = "http://127.0.0.1:5173/callback"
SERVICE_CLIENT = "commerce-edge-service"

failures = []


def check(name, ok, detail=""):
    print(f"{'PASS' if ok else 'FAIL'}  {name}" + (f"  ({detail})" if detail else ""))
    if not ok:
        failures.append(name)


class FormParser(html.parser.HTMLParser):
    """Collect <form action=...> inputs so we can drive the login page."""

    def __init__(self):
        super().__init__()
        self.action = None
        self.fields = {}

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        if tag == "form" and self.action is None and attrs.get("action"):
            self.action = attrs["action"]
        if tag == "input" and attrs.get("name"):
            self.fields[attrs["name"]] = attrs.get("value", "")


class LoopbackCookiePolicy(http.cookiejar.DefaultCookiePolicy):
    """Send Secure cookies back to loopback http, as browsers do.

    Keycloak treats 127.0.0.1 as a secure context (RFC 6265bis trustworthy
    origin) and marks its session cookies Secure. Python's default policy
    refuses to send those over plain http, so the login POST arrives without
    the session cookie and Keycloak answers cookie_not_found.
    """

    def return_ok_secure(self, cookie, request):
        host = urllib.parse.urlparse(request.get_full_url()).hostname or ""
        if host in ("127.0.0.1", "localhost", "::1"):
            return True
        return super().return_ok_secure(cookie, request)


def opener():
    jar = http.cookiejar.CookieJar(LoopbackCookiePolicy())
    return urllib.request.build_opener(
        urllib.request.HTTPCookieProcessor(jar),
        NoRedirect(),
    )


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def get(op, url, headers=None):
    req = urllib.request.Request(url, headers=headers or {})
    try:
        with op.open(req) as r:
            return r.status, r.headers, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.headers, e.read().decode()


def form_post(op, url, data, headers=None):
    body = urllib.parse.urlencode(data).encode()
    h = {"Content-Type": "application/x-www-form-urlencoded"}
    h.update(headers or {})
    req = urllib.request.Request(url, data=body, headers=h)
    try:
        with op.open(req) as r:
            return r.status, r.headers, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.headers, e.read().decode()


def token_request(payload):
    body = urllib.parse.urlencode(payload).encode()
    req = urllib.request.Request(
        ISSUER + "/protocol/openid-connect/token",
        data=body,
        headers={"Content-Type": "application/x-www-form-urlencoded"},
    )
    try:
        with urllib.request.urlopen(req) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"{}")


def b64url(raw):
    return base64.urlsafe_b64encode(raw).rstrip(b"=").decode()


def main():
    username = os.environ["SMOKE_USER"]
    password = open(os.environ["SMOKE_PW_FILE"], encoding="utf-8").read()
    client_secret = open(os.environ["SMOKE_CLIENT_SECRET_FILE"], encoding="utf-8").read()

    # ---- discovery + JWKS ------------------------------------------------
    status, _, body = get(opener(), ISSUER + "/.well-known/openid-configuration")
    disco = json.loads(body) if status == 200 else {}
    check("discovery reachable", status == 200)
    check(
        "discovery advertises PKCE S256",
        "S256" in disco.get("code_challenge_methods_supported", []),
        str(disco.get("code_challenge_methods_supported")),
    )
    jwks_uri = disco.get("jwks_uri", "")
    status, _, body = get(opener(), jwks_uri) if jwks_uri else (0, {}, "{}")
    jwks = json.loads(body) if status == 200 else {}
    keys = jwks.get("keys", [])
    check("jwks has an RS256 signing key",
          any(k.get("kty") == "RSA" and k.get("use") == "sig" for k in keys),
          f"{len(keys)} key(s)")

    # ---- Authorization Code + PKCE ---------------------------------------
    verifier = b64url(secrets.token_bytes(32))
    challenge = b64url(hashlib.sha256(verifier.encode()).digest())
    op = opener()
    query = urllib.parse.urlencode({
        "client_id": CLIENT_ID,
        "response_type": "code",
        "scope": "openid profile email",
        "redirect_uri": REDIRECT,
        "state": secrets.token_urlsafe(16),
        "code_challenge": challenge,
        "code_challenge_method": "S256",
    })
    status, headers, page = get(op, ISSUER + "/protocol/openid-connect/auth?" + query)
    check("authorize returns a login form", status == 200 and "<form" in page, f"HTTP {status}")

    parser = FormParser()
    parser.feed(page)
    if not parser.action:
        check("login form action found", False, "no <form action> in the page")
        return finish()
    action = urllib.parse.urljoin(ISSUER + "/", parser.action.replace("&amp;", "&"))
    fields = dict(parser.fields)
    fields["username"] = username
    fields["password"] = password
    status, headers, page = form_post(op, action, fields)
    location = headers.get("Location", "")
    check("login redirects back with a code",
          status in (302, 303) and "code=" in location, f"HTTP {status}")

    code = urllib.parse.parse_qs(urllib.parse.urlparse(location).query).get("code", [""])[0]
    if not code:
        check("authorization code present", False, location[:120])
        return finish()

    status, tok = token_request({
        "grant_type": "authorization_code",
        "client_id": CLIENT_ID,
        "code": code,
        "redirect_uri": REDIRECT,
        "code_verifier": verifier,
    })
    check("code exchange succeeds", status == 200 and "access_token" in tok, f"HTTP {status}")
    if "access_token" not in tok:
        return finish()

    claims = json.loads(base64.urlsafe_b64decode(
        tok["access_token"].split(".")[1] + "=="))
    check("access token carries sub", bool(claims.get("sub")), claims.get("sub", "")[:8] + "…")
    check("access token carries audience my-market-api",
          "my-market-api" in (claims.get("aud") or []), str(claims.get("aud")))
    check("access token carries the default customer role",
          "customer" in (claims.get("realm_access", {}).get("roles") or []),
          str(claims.get("realm_access", {}).get("roles")))
    check("access token does not carry shop roles",
          not any(r in (claims.get("realm_access", {}).get("roles") or [])
                  for r in ("OWNER", "STAFF")),
          "no OWNER/STAFF in realm roles")

    # ---- PKCE downgrade: no verifier must fail ---------------------------
    verifier2 = b64url(secrets.token_bytes(32))
    challenge2 = b64url(hashlib.sha256(verifier2.encode()).digest())
    downgrade = opener()
    query = urllib.parse.urlencode({
        "client_id": CLIENT_ID, "response_type": "code", "scope": "openid",
        "redirect_uri": REDIRECT, "state": "s2",
        "code_challenge": challenge2, "code_challenge_method": "S256",
    })
    status, headers, page = get(downgrade, ISSUER + "/protocol/openid-connect/auth?" + query)
    parser = FormParser()
    parser.feed(page)
    action = urllib.parse.urljoin(ISSUER + "/", parser.action.replace("&amp;", "&"))
    fields = dict(parser.fields)
    fields.update(username=username, password=password)
    status, headers, page = form_post(downgrade, action, fields)
    code2 = urllib.parse.parse_qs(
        urllib.parse.urlparse(headers.get("Location", "")).query).get("code", [""])[0]
    status, bad = token_request({
        "grant_type": "authorization_code", "client_id": CLIENT_ID,
        "code": code2, "redirect_uri": REDIRECT,
    })
    check("code without PKCE verifier is rejected",
          status == 400 and bad.get("error") == "invalid_grant", f"HTTP {status} {bad.get('error')}")

    # ---- Refresh ---------------------------------------------------------
    status, refreshed = token_request({
        "grant_type": "refresh_token",
        "client_id": CLIENT_ID,
        "refresh_token": tok.get("refresh_token", ""),
    })
    check("refresh returns a new access token",
          status == 200 and refreshed.get("access_token") != tok["access_token"],
          f"HTTP {status}")

    # ---- Logout ----------------------------------------------------------
    # RP-initiated logout must run in the same browser session: without the
    # session cookie Keycloak renders a "do you want to log out?" page (HTTP
    # 200) instead of redirecting, which is correct behaviour, not a failure.
    status, headers, _ = get(op, disco.get("end_session_endpoint", "") + "?" + urllib.parse.urlencode({
        "id_token_hint": tok.get("id_token", ""),
        "post_logout_redirect_uri": "http://127.0.0.1:5173/",
        "client_id": CLIENT_ID,
    }))
    check("logout redirects to the post-logout URI",
          status in (302, 303) and headers.get("Location", "").startswith("http://127.0.0.1:5173"),
          f"HTTP {status}")

    # ---- Client Credentials ---------------------------------------------
    status, svc = token_request({
        "grant_type": "client_credentials",
        "client_id": SERVICE_CLIENT,
        "client_secret": client_secret,
    })
    check("client credentials succeed", status == 200 and "access_token" in svc, f"HTTP {status}")
    if "access_token" in svc:
        svc_claims = json.loads(base64.urlsafe_b64decode(
            svc["access_token"].split(".")[1] + "=="))
        # Keycloak gives a service account a real `sub` (its own user), so the
        # signal that this is not an end user is the username and the absence
        # of a profile claim, not an empty sub.
        check("service token identifies a service account, not a person",
              svc_claims.get("preferred_username", "").startswith("service-account-")
              and not svc_claims.get("email"),
              f"username={svc_claims.get('preferred_username','')}")
        check("service token carries audience my-market-api",
              "my-market-api" in (svc_claims.get("aud") or []), str(svc_claims.get("aud")))

    # ---- PKCE client must not allow the password grant -------------------
    status, pw_grant = token_request({
        "grant_type": "password", "client_id": CLIENT_ID,
        "username": username, "password": password,
    })
    check("commerce-edge refuses the password grant",
          status == 400 and pw_grant.get("error") == "unauthorized_client",
          f"HTTP {status} {pw_grant.get('error')}")

    return finish()


def finish():
    if failures:
        print(f"\n{len(failures)} check(s) failed: {', '.join(failures)}")
        return 1
    print("\nall checks passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())
