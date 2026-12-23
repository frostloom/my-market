import subprocess
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("kind-live-acceptance.sh")


class KindLiveAcceptanceScriptTest(unittest.TestCase):
    def test_builds_edge_with_its_real_gradle_module_path(self):
        body = SCRIPT.read_text()
        self.assertIn('module="services:commerce:edge"', body)
        self.assertIn('module="services:commerce:$image"', body)
        self.assertIn("--build-arg SVC=\"$module\"", body)

    def test_uses_minimal_overlay_and_runs_live_gap_suite(self):
        body = SCRIPT.read_text()
        for want in (
            "deploy/kustomize/overlays/kind-live",
            "TestLocalAcceptanceGapsLive",
            "deploy/docker/java-service.Dockerfile",
            "e2e_local_gaps",
            "require_free_port",
        ):
            self.assertIn(want, body)

    def test_keycloak_theme_configmap_uses_server_side_apply(self):
        body = SCRIPT.read_text()
        block = body[body.index("create configmap keycloak-theme"):body.index("MANIFEST=")]
        self.assertIn("apply --server-side", block)

    def test_shell_syntax_is_valid(self):
        result = subprocess.run(
            ["bash", "-n", str(SCRIPT)], capture_output=True, text=True, check=False
        )
        self.assertEqual(0, result.returncode, result.stderr)


if __name__ == "__main__":
    unittest.main()
