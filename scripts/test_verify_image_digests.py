import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("verify-image-digests.sh")


class VerifyImageDigestsTest(unittest.TestCase):
    def run_script(self, content):
        with tempfile.NamedTemporaryFile("w", suffix=".yaml", delete=False) as handle:
            handle.write(content)
            name = handle.name
        try:
            return subprocess.run(
                ["bash", str(SCRIPT), name],
                capture_output=True,
                text=True,
                check=False,
            )
        finally:
            os.unlink(name)

    def test_accepts_digest_pinned_images(self):
        result = self.run_script(
            "spec:\n  containers:\n    - image: registry.example/a@sha256:abc\n"
        )
        self.assertEqual(0, result.returncode, result.stderr)

    def test_rejects_mutable_tag_and_empty_manifest(self):
        mutable = self.run_script(
            "spec:\n  containers:\n    - image: my-market/a:dev\n"
        )
        self.assertNotEqual(0, mutable.returncode)
        self.assertIn("mutable image reference", mutable.stderr)

        empty = self.run_script("apiVersion: v1\nkind: ConfigMap\n")
        self.assertNotEqual(0, empty.returncode)
        self.assertIn("no image references", empty.stderr)


if __name__ == "__main__":
    unittest.main()
