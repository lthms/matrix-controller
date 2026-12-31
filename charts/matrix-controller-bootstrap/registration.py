"""Create stable application-service inputs before Synapse starts or updates."""
import json
import os
from pathlib import Path
import re
import secrets
import ssl
import sys

from bootstrap import API, Failure, Store, lease


REGISTRATION_SECRET = "matrix-workload-registration"


def registration(server, as_token, hs_token):
    return {
        "id": "workload-identities", "url": None,
        "as_token": as_token, "hs_token": hs_token,
        "sender_localpart": "bot_controller", "rate_limited": True,
        "namespaces": {
            "users": [{"exclusive": True, "regex": "^@bot_.*:" + re.escape(server) + "$"}],
            "rooms": [],
            "aliases": [{"exclusive": False, "regex": "^#.*:" + re.escape(server) + "$"}],
        },
    }


class Registration:
    def __init__(self, store):
        self.store = store

    def run(self):
        store = self.store
        canonical = store.read(store.namespace, REGISTRATION_SECRET)
        if canonical is not None and store.read(store.namespace, store.journal) is None:
            raise Failure("Registration journal missing; restore it before retrying")
        state = store.load()
        document = state.get("registration")
        if document is None:
            if canonical is not None or store.read(store.output_namespace, store.output) is not None:
                raise Failure("Registration journal incomplete; restore it before retrying")
            document = registration(store.server, secrets.token_urlsafe(48), secrets.token_urlsafe(48))
            store.save({"registration": document})  # Before publishing either consumer's Secret.
        try:
            as_token, hs_token = document["as_token"], document["hs_token"]
            valid_tokens = all(isinstance(token, str) and len(token) >= 32 for token in (as_token, hs_token))
            expected = registration(store.server, as_token, hs_token)
        except (KeyError, TypeError):
            raise Failure("Invalid registration journal") from None
        if not valid_tokens or as_token == hs_token or document != expected:
            raise Failure("Registration journal does not match configuration; do not regenerate credentials")
        store.publish_value(store.namespace, REGISTRATION_SECRET, "registration.yaml", json.dumps(document))
        store.publish(as_token)


def main():
    service = Path("/var/run/secrets/kubernetes.io/serviceaccount")
    namespace = os.environ["POD_NAMESPACE"]
    api = API("https://kubernetes.default.svc", (service / "token").read_text().strip(),
              ssl.create_default_context(cafile=str(service / "ca.crt")))
    store = Store(api, namespace, os.environ["OUTPUT_NAMESPACE"], os.environ["MATRIX_SERVER_NAME"],
                  owner="registration", journal="matrix-controller-registration",
                  output="matrix-identity-appservice", key="as-token")
    with lease(api, namespace, os.environ["POD_UID"], "matrix-controller-registration"):
        Registration(store).run()
    print("Matrix application-service credentials are ready")


if __name__ == "__main__":
    try:
        main()
    except Failure as error:
        sys.exit(str(error))
    except Exception:
        sys.exit("Registration setup failed; inspect configuration and Kubernetes availability")
