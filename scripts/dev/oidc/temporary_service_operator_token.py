#!/usr/bin/env python3
"""Temporarily grant platform-operator to the local service account and mint its JWT."""
import json
import os
import sys
import urllib.parse
import urllib.request

KEYCLOAK = os.environ.get("E2E_KEYCLOAK_URL", "http://127.0.0.1:8080")
REALM = os.environ.get("E2E_REALM", "my-market")
ADMIN_USER = os.environ.get("E2E_ADMIN_USER", "admin")
ADMIN_PASSWORD = os.environ.get("E2E_ADMIN_PASSWORD", "")
CLIENT_ID = os.environ.get("E2E_SERVICE_CLIENT_ID", "commerce-edge-service")
ROLE = os.environ.get("E2E_OPERATOR_ROLE", "platform-operator")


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
        data={"grant_type": "password", "client_id": "admin-cli",
              "username": ADMIN_USER, "password": ADMIN_PASSWORD},
    )
    admin = master["access_token"]
    base = KEYCLOAK + "/admin/realms/" + REALM
    _, clients = request(base + "/clients?clientId=" + urllib.parse.quote(CLIENT_ID), token=admin)
    client = clients[0]
    _, account = request(base + "/clients/" + client["id"] + "/service-account-user", token=admin)
    _, role = request(base + "/roles/" + urllib.parse.quote(ROLE), token=admin)
    mapping = base + "/users/" + account["id"] + "/role-mappings/realm"
    request(mapping, method="POST", token=admin,
            data=[{"id": role["id"], "name": role["name"]}])
    try:
        _, secret = request(base + "/clients/" + client["id"] + "/client-secret", token=admin)
        _, token = request(
            KEYCLOAK + "/realms/" + REALM + "/protocol/openid-connect/token",
            method="POST",
            form=True,
            data={"grant_type": "client_credentials", "client_id": CLIENT_ID,
                  "client_secret": secret["value"]},
        )
        sys.stdout.write(token["access_token"])
    finally:
        try:
            request(mapping, method="DELETE", token=admin,
                    data=[{"id": role["id"], "name": role["name"]}])
        except Exception:
            pass


if __name__ == "__main__":
    main()
