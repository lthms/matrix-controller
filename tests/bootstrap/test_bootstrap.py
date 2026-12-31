import base64
import copy
import importlib.util
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("bootstrap", Path(__file__).parents[2] / "charts/matrix-controller-bootstrap/bootstrap.py")
b = importlib.util.module_from_spec(spec)
sys.modules["bootstrap"] = b
spec.loader.exec_module(b)
registration_spec = importlib.util.spec_from_file_location("registration", Path(__file__).parents[2] / "charts/matrix-controller-bootstrap/registration.py")
r = importlib.util.module_from_spec(registration_spec)
registration_spec.loader.exec_module(r)


class MemoryStore:
    def __init__(self):
        self.state = {"attempts": []}
        self.token = None
        self.fail_publish = False
        self.lose_token = False

    def load(self):
        return copy.deepcopy(self.state)

    def save(self, state):
        if self.lose_token and state.get("token") != self.state.get("token"):
            self.lose_token = False
            raise b.Failure("Simulated lost token response")
        self.state = copy.deepcopy(state)

    def publish(self, token):
        if self.fail_publish:
            raise b.Failure("Simulated publication failure")
        self.token = token


class KubernetesAPI:
    def __init__(self):
        self.docs = {}

    def call(self, method, path, body=None):
        if method == "GET":
            if path not in self.docs:
                raise b.HTTPFailure(404)
            return copy.deepcopy(self.docs[path])
        if method == "POST":
            path += "/" + body["metadata"]["name"]
            if path in self.docs:
                raise b.HTTPFailure(409)
        elif path not in self.docs or body["metadata"]["resourceVersion"] != self.docs[path]["metadata"]["resourceVersion"]:
            raise b.HTTPFailure(409)
        doc = copy.deepcopy(body)
        doc["metadata"]["resourceVersion"] = str(int(self.docs.get(path, {}).get("metadata", {}).get("resourceVersion", "0")) + 1)
        self.docs[path] = doc
        return copy.deepcopy(doc)


class StoreTests(unittest.TestCase):
    def test_journal_ownership_and_stale_writes(self):
        api = KubernetesAPI()
        store = b.Store(api, "matrix", "matrix-workloads", "identity.test")
        self.assertEqual(store.load(), {"attempts": []})
        store.save({"attempts": [], "token": "test-secret"})
        store.publish("test-secret")
        self.assertEqual(store.load()["token"], "test-secret")
        second = b.Store(api, "matrix", "matrix-workloads", "identity.test")
        second.load()
        store.save({"attempts": []})
        with self.assertRaises(b.HTTPFailure):
            second.save({"attempts": []})
        token_path = store.path("matrix-workloads", "matrix-controller-admin")
        original = copy.deepcopy(api.docs[token_path])
        api.docs[token_path]["metadata"]["labels"] = {}
        with self.assertRaises(b.Failure):
            store.publish("changed")
        self.assertEqual(api.docs[token_path]["data"], original["data"])
        del api.docs[store.path("matrix", "matrix-controller-bootstrap")]
        with self.assertRaises(b.Failure):
            store.load()

    def test_lease_is_exclusive(self):
        api = KubernetesAPI()
        with b.lease(api, "matrix", "first"):
            with patch.object(b.time, "monotonic", side_effect=[0, 181]), patch.object(b.time, "sleep"):
                with self.assertRaises(b.Failure):
                    with b.lease(api, "matrix", "second"):
                        self.fail("Concurrent Lease holder")


class RegistrationTests(unittest.TestCase):
    def make(self):
        api = KubernetesAPI()
        store = b.Store(api, "matrix", "matrix-workloads", "identity.test",
                        owner="registration", journal="matrix-controller-registration",
                        output="matrix-identity-appservice", key="as-token")
        return api, store, r.Registration(store)

    def test_partial_publication_retries_and_recovery(self):
        api, store, task = self.make()
        with patch.object(store, "publish", side_effect=b.Failure("Interrupted output write")):
            with self.assertRaises(b.Failure):
                task.run()
        original = store.load()["registration"]
        task.run()
        canonical = store.path("matrix", r.REGISTRATION_SECRET)
        output = store.path("matrix-workloads", store.output)
        journal = store.path("matrix", store.journal)
        self.assertEqual(base64.b64decode(api.docs[output]["data"]["as-token"]).decode(), original["as_token"])
        self.assertEqual(original["sender_localpart"], "bot_controller")
        self.assertFalse(original["namespaces"]["aliases"][0]["exclusive"])
        versions = {path: doc["metadata"]["resourceVersion"] for path, doc in api.docs.items()}
        task.run()
        self.assertEqual(versions, {path: doc["metadata"]["resourceVersion"] for path, doc in api.docs.items()})
        del api.docs[canonical]
        del api.docs[output]
        task.run()
        self.assertEqual(store.load()["registration"], original)
        self.assertEqual(base64.b64decode(api.docs[output]["data"]["as-token"]).decode(), original["as_token"])
        del api.docs[journal]
        with self.assertRaises(b.Failure):
            task.run()

    def test_lost_journal_write_response_and_foreign_secret(self):
        api, store, task = self.make()
        save = store.save
        def lost(state):
            save(state)
            raise b.Failure("Lost response")
        with patch.object(store, "save", side_effect=lost):
            with self.assertRaises(b.Failure):
                task.run()
        original = store.load()["registration"]
        task.run()
        self.assertEqual(store.load()["registration"], original)
        path = store.path("matrix", r.REGISTRATION_SECRET)
        api.docs[path]["metadata"]["labels"] = {}
        before = copy.deepcopy(api.docs[path])
        with self.assertRaises(b.Failure):
            task.run()
        self.assertEqual(api.docs[path], before)


@unittest.skipUnless(os.environ.get("MATRIX_TEST_URL"), "requires disposable Synapse")
class SynapseTests(unittest.TestCase):
    def test_bootstrap_rotation_and_failure_recovery(self):
        store = MemoryStore()
        task = b.Bootstrap(os.environ["MATRIX_TEST_URL"], "identity.test",
                           "disposable-test-registration-secret", "1", store)
        task.run()
        first = store.load()
        task.run()
        self.assertEqual(store.token, first["token"])
        task.revision = "2"
        store.fail_publish = True
        with self.assertRaises(b.Failure):
            task.run()
        second = store.load()
        store.fail_publish = False
        task.run()
        self.assertEqual(store.token, second["token"])

        def retired(name, token=None):
            api = b.API(task.url, store.token)
            account = api.call("GET", "/_synapse/admin/v2/users/" + b.encoded(task.user(name)))
            self.assertFalse(account["admin"])
            self.assertTrue(account["deactivated"])
            if token:
                with self.assertRaises(b.HTTPFailure):
                    b.API(task.url, token).call("GET", "/_matrix/client/v3/account/whoami")

        retired(first["user"], first["token"])
        task.revision = "3"
        store.lose_token = True
        with self.assertRaises(b.Failure):
            task.run()
        orphan = store.state["attempts"][-1]
        task.run()
        retired(orphan)
        retired(second["user"], second["token"])
        self.assertEqual(store.state["attempts"], [])
        old = store.load()
        b.API(task.url, store.token).call("POST", "/_matrix/client/v3/logout/all", {})
        task.run()
        retired(old["user"])
        flows = b.API(task.url).call("GET", "/_matrix/client/v3/login")["flows"]
        self.assertNotIn("m.login.password", [flow["type"] for flow in flows])
        # A foreign account in the journal must not be modified.
        store.state["attempts"] = ["alice"]
        with self.assertRaises(b.Failure):
            task.run()


if __name__ == "__main__":
    unittest.main()
