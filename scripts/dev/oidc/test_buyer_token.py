import importlib.util
import pathlib
import unittest


MODULE_PATH = pathlib.Path(__file__).with_name("buyer_token.py")
SPEC = importlib.util.spec_from_file_location("buyer_token", MODULE_PATH)
buyer_token = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(buyer_token)


class BuyerTokenActionTest(unittest.TestCase):
    def test_absolute_login_action_is_rebound_to_issuer_origin(self):
        got = buyer_token.rebase_action(
            "https://keycloak:8080/realms/my-market/login-actions/authenticate?session_code=x",
            "http://127.0.0.1:8080/realms/my-market",
        )

        self.assertEqual(
            "http://127.0.0.1:8080/realms/my-market/login-actions/authenticate?session_code=x",
            got,
        )

    def test_relative_login_action_uses_issuer_origin(self):
        got = buyer_token.rebase_action(
            "/realms/my-market/login-actions/authenticate",
            "http://localhost:8080/realms/my-market",
        )

        self.assertEqual(
            "http://localhost:8080/realms/my-market/login-actions/authenticate",
            got,
        )


if __name__ == "__main__":
    unittest.main()
