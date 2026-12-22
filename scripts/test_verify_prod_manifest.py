import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("verify-prod-manifest.py")
DIGEST = "sha256:" + "a" * 64
DEPLOYMENTS = [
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
]


def manifest(*, edge_digest=DIGEST, replicas=2, include_backup=True, include_mtls=True, extra=""):
    docs = []
    for name in DEPLOYMENTS:
        image_digest = edge_digest if name == "commerce-edge" else DIGEST
        docs.append(
            f"""apiVersion: apps/v1
kind: Deployment
metadata:
  name: {name}
spec:
  replicas: {replicas}
  template:
    spec:
      containers:
        - name: app
          image: registry.internal/my-market/{name}@{image_digest}
"""
        )
    docs.append(
        f"""apiVersion: batch/v1
kind: Job
metadata:
  name: commerce-migrate
spec:
  template:
    spec:
      containers:
        - name: migrate
          image: registry.internal/my-market/commerce-edge@{edge_digest}
"""
    )
    if include_backup:
        docs.append(
            f"""apiVersion: batch/v1
kind: CronJob
metadata:
  name: mysql-backup
spec:
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: backup
              image: registry.internal/library/mysql@{DIGEST}
              env:
                - name: MYSQL_HOST
                  valueFrom:
                    secretKeyRef:
                      name: mysql-backup
                      key: host
                - name: MYSQL_USER
                  valueFrom:
                    secretKeyRef:
                      name: mysql-backup
                      key: username
                - name: MYSQL_PASSWORD
                  valueFrom:
                    secretKeyRef:
                      name: mysql-backup
                      key: password
              volumeMounts:
                - name: backup
                  mountPath: /backup
          volumes:
            - name: backup
              persistentVolumeClaim:
                claimName: mysql-backup
"""
        )
        docs.append(
            """apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: mysql-backup
"""
        )
    if include_mtls:
        docs.append(
            """apiVersion: cert-manager.io/v1
kind: Issuer
metadata:
  name: my-market-internal
"""
        )
        for name in [
            "trade-service",
            "commerce-edge",
            "commerce-core",
            "mall-goods",
            "mall-bff",
            "mall-seckill",
        ]:
            docs.append(
                f"""apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: {name}
"""
            )
    return "\n---\n".join(docs) + extra


class VerifyProdManifestTest(unittest.TestCase):
    def run_script(self, content):
        with tempfile.NamedTemporaryFile("w", suffix=".yaml", delete=False) as handle:
            handle.write(content)
            name = handle.name
        try:
            return subprocess.run(
                ["python3", str(SCRIPT), name],
                capture_output=True,
                text=True,
                check=False,
            )
        finally:
            os.unlink(name)

    def test_accepts_complete_digest_pinned_production_manifest(self):
        result = self.run_script(manifest())
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertIn("preflight passed", result.stdout)

    def test_rejects_placeholders_only_one_replica_and_smoke_dependencies(self):
        placeholder = self.run_script(manifest(extra="\n# CHANGEME-prod\n"))
        self.assertNotEqual(0, placeholder.returncode)
        self.assertIn("placeholder value", placeholder.stderr)

        single = self.run_script(manifest(replicas=1))
        self.assertNotEqual(0, single.returncode)
        self.assertIn("replicas must be at least 2", single.stderr)

        smoke = self.run_script(
            manifest(
                extra="""
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: mysql
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: mysql
          image: registry.internal/library/mysql@sha256:"""
                + "b" * 64
                + "\n"
            )
        )
        self.assertNotEqual(0, smoke.returncode)
        self.assertIn("unexpected Deployment mysql", smoke.stderr)

    def test_rejects_mismatched_migration_digest_missing_backup_and_mtls(self):
        bad_job = manifest().replace(
            f"""kind: Job
metadata:
  name: commerce-migrate
spec:
  template:
    spec:
      containers:
        - name: migrate
          image: registry.internal/my-market/commerce-edge@{DIGEST}""",
            f"""kind: Job
metadata:
  name: commerce-migrate
spec:
  template:
    spec:
      containers:
        - name: migrate
          image: registry.internal/my-market/commerce-edge@sha256:{'d' * 64}""",
        )
        mismatch = self.run_script(bad_job)
        self.assertNotEqual(0, mismatch.returncode)
        self.assertIn("must equal the commerce-edge Deployment digest", mismatch.stderr)

        no_backup = self.run_script(manifest(include_backup=False))
        self.assertNotEqual(0, no_backup.returncode)
        self.assertIn("mysql-backup CronJob is missing", no_backup.stderr)

        no_mtls = self.run_script(manifest(include_mtls=False))
        self.assertNotEqual(0, no_mtls.returncode)
        self.assertIn("internal Issuer my-market-internal is missing", no_mtls.stderr)


if __name__ == "__main__":
    unittest.main()
