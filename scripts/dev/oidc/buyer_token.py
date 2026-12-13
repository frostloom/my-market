#!/usr/bin/env python3
"""Mint a buyer token for the local commerce stack, through the browser flow.

The realm's customer client is a public PKCE client with the password grant
switched off on purpose, so a token is obtained the way the browser obtains one:
authorize, sign in on the form, exchange the code with the verifier.

Credentials come from environment variables and are never printed:

    E2E_USER           the test buyer's username
    E2E_PASSWORD       the test buyer's password
    E2E_ISSUER         default http://127.0.0.1:8080/realms/my-market
    E2E_CLIENT_ID      default commerce-edge
    E2E_REDIRECT       default http://127.0.0.1:5173/callback

Prints the access token on stdout, nothing else.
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

ISSUER = os.environ.get("E2E_ISSUER", "http://127.0.0.1:8080/realms/my-market")
CLIENT_ID = os.environ.get("E2E_CLIENT_ID", "commerce-edge")
REDIRECT = os.environ.get("E2E_REDIRECT", "http://127.0.0.1:5173/callback")


class FormParser(html.parser.HTMLParser):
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
    """Send Secure cookies back to loopback http, as browsers do."""

    def return_ok_secure(self, cookie, request):
        return True


def opener():
    jar = http.cookiejar.CookieJar(LoopbackCookiePolicy())
    return urllib.request.build_opener(
        urllib.request.HTTPCookieProcessor(jar),
        NoRedirect(),
    )


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def get(op, url):
    try:
        with op.open(url, timeout=15) as r:
            return r.status, r.headers, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.headers, e.read().decode()


def form_post(op, url, fields):
    data = urllib.parse.urlencode(fields).encode()
    req = urllib.request.Request(url, data=data, method="POST")
    req.add_header("Content-Type", "application/x-www-form-urlencoded")
    try:
        with op.open(req, timeout=15) as r:
            return r.status, r.headers, r.read().decode()
    except urllib.error.HTTPError as e:
        return e.code, e.headers, e.read().decode()


def b64url(raw):
    return base64.urlsafe_b64encode(raw).rstrip(b"=").decode()


def rebase_action(action, issuer):
    """Keep Keycloak's form path/query but use the caller-reachable issuer host."""
    resolved = urllib.parse.urlsplit(
        urllib.parse.urljoin(issuer.rstrip("/") + "/", action.replace("&amp;", "&"))
    )
    origin = urllib.parse.urlsplit(issuer)
    return urllib.parse.urlunsplit(
        (origin.scheme, origin.netloc, resolved.path, resolved.query, resolved.fragment)
    )


def main():
    username = os.environ["E2E_USER"]
    password = os.environ["E2E_PASSWORD"]

    verifier = b64url(secrets.token_bytes(32))
    challenge = b64url(hashlib.sha256(verifier.encode()).digest())
    query = urllib.parse.urlencode({
        "client_id": CLIENT_ID,
        "response_type": "code",
        "scope": "openid profile email",
        "redirect_uri": REDIRECT,
        "state": secrets.token_urlsafe(16),
        "code_challenge": challenge,
        "code_challenge_method": "S256",
    })
    op = opener()
    status, _, page = get(op, ISSUER + "/protocol/openid-connect/auth?" + query)
    if status != 200:
        sys.exit(f"authorize failed: HTTP {status}")

    parser = FormParser()
    parser.feed(page)
    if not parser.action:
        sys.exit("authorize returned no login form")
    action = rebase_action(parser.action, ISSUER)
    fields = dict(parser.fields)
    fields["username"] = username
    fields["password"] = password
    status, headers, _ = form_post(op, action, fields)
    location = headers.get("Location", "")
    code = urllib.parse.parse_qs(urllib.parse.urlparse(location).query).get("code", [""])[0]
    if not code:
        sys.exit(f"login did not return a code: HTTP {status}")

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
    try:
        with urllib.request.urlopen(req, timeout=15) as r:
            body = json.loads(r.read())
    except urllib.error.HTTPError as e:
        sys.exit(f"code exchange failed: HTTP {e.code}")
    token = body.get("access_token")
    if not token:
        sys.exit("code exchange returned no access token")
    sys.stdout.write(token)


if __name__ == "__main__":
    main()
