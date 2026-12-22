#!/usr/bin/env python3
"""Prepare a rendered manifest for production acceptance.

Runs the digest-pinning check and then validates the production topology:
required application workloads with at least two replicas, no local smoke
dependencies, digest-pinned migration Job matching commerce-edge, mTLS wiring,
and an enabled MySQL backup component with external credentials.
"""

from __future__ import annotations

import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DIGEST_SCRIPT = ROOT / "scripts" / "verify-image-digests.sh"

REQUIRED_DEPLOYMENTS = {
    "agent",
    "behavior-collector",
    "billing",
    "commerce-core",
    "commerce-edge",
    "customer-web",
    "gateway",
    "mall-bff",
    "mall-goods",
    "mall-order",
    "mall-seckill",
    "mall-seckill-consumer",
    "operations-web",
    "query-api",
    "reconciler",
    "router",
    "subagents",
    "trade-service",
}
OPTIONAL_DEPLOYMENTS = {"mall-order-worker"}
REQUIRED_CERTIFICATES = {
    "trade-service",
    "commerce-edge",
    "commerce-core",
    "mall-goods",
    "mall-bff",
    "mall-seckill",
}
PLACEHOLDER_PATTERN = re.compile(r"CHANGEME|dev-only|example\.com/my-market", re.IGNORECASE)
DIGEST_IMAGE = re.compile(r"^[^\s:@]+(?:/[^\s:@]+)*@sha256:[0-9a-f]{64}$")


def split_documents(text: str) -> list[str]:
    return [doc for doc in re.split(r"(?m)^---\s*$", text) if doc.strip()]


def top_level_value(document: str, key: str) -> str | None:
    match = re.search(rf"(?m)^{re.escape(key)}:\s*(\S+)\s*$", document)
    return match.group(1) if match else None


def metadata_name(document: str) -> str | None:
    lines = document.splitlines()
    in_metadata = False
    for line in lines:
        if not line.startswith(" "):
            in_metadata = line.strip() == "metadata:"
            continue
        if in_metadata:
            match = re.match(r"^\s{2}name:\s*(\S+)\s*$", line)
            if match:
                return match.group(1)
    return None


def images_in(document: str) -> list[str]:
    return [
        match.group(1).strip("\"'")
        for match in re.finditer(r"(?m)^\s*(?:-\s*)?image:\s*(\S+)\s*$", document)
    ]


def deployment_replicas(document: str) -> int | None:
    match = re.search(r"(?m)^\s{2}replicas:\s*(\d+)\s*$", document)
    return int(match.group(1)) if match else None


def validate(text: str, manifest_path: Path) -> list[str]:
    errors: list[str] = []
    if not text.strip():
        return [f"{manifest_path}: manifest is empty"]
    for match in PLACEHOLDER_PATTERN.finditer(text):
        errors.append(
            f"{manifest_path}: placeholder value {match.group(0)!r} remains in the production manifest"
        )
        break

    documents = split_documents(text)
    deployments: dict[str, str] = {}
    jobs: dict[str, str] = {}
    cronjobs: dict[str, str] = {}
    certificates: set[str] = set()
    has_internal_issuer = False
    has_backup_pvc = False

    for document in documents:
        kind = top_level_value(document, "kind")
        name = metadata_name(document)
        if kind == "Deployment" and name:
            deployments[name] = document
            for image in images_in(document):
                if not DIGEST_IMAGE.match(image):
                    errors.append(f"Deployment {name}: image {image!r} is not a full sha256 digest")
        elif kind == "Job" and name:
            jobs[name] = document
        elif kind == "CronJob" and name:
            cronjobs[name] = document
        elif kind == "Certificate" and name:
            certificates.add(name)
        elif kind == "Issuer" and name == "my-market-internal":
            has_internal_issuer = True
        elif kind == "PersistentVolumeClaim" and name == "mysql-backup":
            has_backup_pvc = True

    for name in sorted(REQUIRED_DEPLOYMENTS):
        if name not in deployments:
            errors.append(f"missing required Deployment {name}")
    for name in sorted(deployments):
        if name not in REQUIRED_DEPLOYMENTS and name not in OPTIONAL_DEPLOYMENTS:
            errors.append(f"unexpected Deployment {name}: production uses managed dependencies")
        replicas = deployment_replicas(deployments[name])
        if name != "mall-order-worker" and (replicas is None or replicas < 2):
            errors.append(f"Deployment {name}: replicas must be at least 2 for production availability")

    edge = deployments.get("commerce-edge")
    migrate = jobs.get("commerce-migrate")
    if edge is None or migrate is None:
        errors.append("missing commerce-edge Deployment or commerce-migrate Job")
    else:
        edge_images = images_in(edge)
        migrate_images = images_in(migrate)
        if not edge_images or migrate_images != edge_images[:1]:
            errors.append(
                "commerce-migrate Job image must equal the commerce-edge Deployment digest"
            )

    backup = cronjobs.get("mysql-backup")
    if backup is None:
        errors.append("mysql-backup CronJob is missing: enable components/mysql-backup")
    else:
        for needle in (
            "name: mysql-backup",
            "key: host",
            "key: username",
            "key: password",
            "claimName: mysql-backup",
        ):
            if needle not in backup:
                errors.append(f"mysql-backup CronJob does not reference {needle!r}")
        for image in images_in(backup):
            if not DIGEST_IMAGE.match(image):
                errors.append(f"mysql-backup CronJob image {image!r} is not a full sha256 digest")
    if not has_backup_pvc:
        errors.append("mysql-backup PersistentVolumeClaim is missing")

    if not has_internal_issuer:
        errors.append("internal Issuer my-market-internal is missing: enable components/mtls")
    for name in sorted(REQUIRED_CERTIFICATES):
        if name not in certificates:
            errors.append(f"Certificate {name} is missing from the mTLS component")

    return errors


def main(argv: list[str]) -> int:
    if len(argv) != 2:
        print(f"usage: {argv[0]} <rendered-prod-manifest.yaml>", file=sys.stderr)
        return 64
    manifest = Path(argv[1])
    if not manifest.is_file() or manifest.stat().st_size == 0:
        print(f"rendered manifest is missing or empty: {manifest}", file=sys.stderr)
        return 65
    digest_check = subprocess.run(
        ["bash", str(DIGEST_SCRIPT), str(manifest)],
        capture_output=True,
        text=True,
        check=False,
    )
    if digest_check.returncode != 0:
        sys.stderr.write(digest_check.stderr)
        return digest_check.returncode
    errors = validate(manifest.read_text(encoding="utf-8"), manifest)
    if errors:
        for error in errors:
            print(f"prod preflight: {error}", file=sys.stderr)
        return 1
    print("production manifest preflight passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
