"""Flux Job entry point. Credentials and journal remain in Kubernetes Secrets."""
import base64
import contextlib
import datetime
import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import secrets
import ssl
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request


class Failure(Exception):
    pass


class HTTPFailure(Failure):
    def __init__(self, status):
        self.status = status
        super().__init__(f"HTTP {status}")


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


class API:
    def __init__(self, url, token="", context=None):
        self.url = url.rstrip("/")
        self.token = token
        self.opener = urllib.request.build_opener(
            NoRedirect(), urllib.request.HTTPSHandler(context=context))

    def call(self, method, path, body=None):
        headers = {"Content-Type": "application/json"}
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        request = urllib.request.Request(
            self.url + path, data=json.dumps(body).encode() if body is not None else None,
            headers=headers, method=method)
        try:
            with self.opener.open(request, timeout=15) as response:
                return json.load(response)
        except urllib.error.HTTPError as error:
            # Never include bodies, URLs, request arguments, or tokens in errors.
            status = error.code
            error.close()
            raise HTTPFailure(status) from None
        except (OSError, ValueError):
            raise Failure("API request failed") from None


def encoded(value):
    return urllib.parse.quote(value, safe="")


OWNER = "matrix.platform.soap.coffee/credential-owner"
SERVER = "matrix.platform.soap.coffee/server"
NAME = re.compile(r"platform_controller_admin_[0-9a-f]{32}")


class Store:
    def __init__(self, api, namespace, output_namespace, server, *,
                 owner="bootstrap", journal="matrix-controller-bootstrap",
                 output="matrix-controller-admin", key="admin-token"):
        self.api = api
        self.namespace = namespace
        self.output_namespace = output_namespace
        self.server = server
        self.document = None
        self.owner, self.journal, self.output, self.key = owner, journal, output, key

    def path(self, namespace, name=""):
        return f"/api/v1/namespaces/{encoded(namespace)}/secrets" + ("/" + name if name else "")

    def read(self, namespace, name):
        try:
            return self.api.call("GET", self.path(namespace, name))
        except HTTPFailure as error:
            if error.status != 404:
                raise
            return None

    def new(self, namespace, name):
        return {"apiVersion": "v1", "kind": "Secret", "type": "Opaque", "data": {},
                "metadata": {"name": name, "namespace": namespace,
                             "labels": {OWNER: self.owner}, "annotations": {SERVER: self.server}}}

    def check(self, doc):
        meta = doc["metadata"]
        if (meta.get("labels", {}).get(OWNER) != self.owner
                or meta.get("annotations", {}).get(SERVER) != self.server
                or meta.get("ownerReferences")):
            raise Failure("Secret ownership mismatch")

    def load(self):
        self.document = self.read(self.namespace, self.journal)
        if self.document is None:
            if self.read(self.output_namespace, self.output) is not None:
                raise Failure("Bootstrap journal missing; restore it before retrying")
            self.document = self.api.call("POST", self.path(self.namespace),
                                          self.new(self.namespace, self.journal))
        self.check(self.document)
        raw = self.document.get("data", {}).get("state.json")
        try:
            return json.loads(base64.b64decode(raw)) if raw else {"attempts": []}
        except (ValueError, TypeError):
            raise Failure("Invalid bootstrap journal") from None

    def save(self, state):
        self.document.setdefault("data", {})["state.json"] = base64.b64encode(json.dumps(state).encode()).decode()
        # resourceVersion rejects stale writes after loss of the Lease.
        self.document = self.api.call("PUT", self.path(self.namespace, self.journal), self.document)

    def publish(self, token):
        self.publish_value(self.output_namespace, self.output, self.key, token)

    def publish_value(self, namespace, name, key, token):
        doc = self.read(namespace, name)
        if doc is None:
            doc = self.new(namespace, name)
            method, path = "POST", self.path(namespace)
        else:
            self.check(doc)
            method, path = "PUT", self.path(namespace, name)
        value = base64.b64encode(token.encode()).decode()
        if doc.get("data", {}).get(key) == value:
            return
        doc.setdefault("data", {})[key] = value
        self.api.call(method, path, doc)


class Bootstrap:
    def __init__(self, url, server, shared, revision, store):
        self.url, self.server, self.shared = url, server, shared
        self.revision, self.store = revision, store

    def user(self, name):
        return "@" + name + ":" + self.server

    def valid(self, state):
        if not state.get("token"):
            return False
        api = API(self.url, state["token"])
        try:
            who = api.call("GET", "/_matrix/client/v3/account/whoami")
        except HTTPFailure as error:
            if error.status == 401:
                return False
            raise
        if who["user_id"] != self.user(state["user"]):
            raise Failure("Admin session identity mismatch")
        info = api.call("GET", "/_synapse/admin/v1/users/" + encoded(who["user_id"]) + "/admin")
        if not info["admin"]:
            raise Failure("Bootstrap account lost admin permission")
        return True

    def register(self, name):
        api = API(self.url)
        path = "/_synapse/admin/v1/register"
        nonce = api.call("GET", path)["nonce"]
        password = secrets.token_urlsafe(32)  # Discarded; password login stays off.
        mac = hmac.new(self.shared.encode(), "\0".join([nonce, name, password, "admin"]).encode(), hashlib.sha1).hexdigest()
        response = api.call("POST", path, {"nonce": nonce, "username": name,
                            "password": password, "admin": True, "mac": mac})
        if response.get("user_id") != self.user(name) or not response.get("access_token"):
            raise Failure("Invalid admin registration response")
        return response["access_token"]

    def retire(self, token, name):
        api = API(self.url, token)
        user = encoded(self.user(name))
        try:
            account = api.call("GET", "/_synapse/admin/v2/users/" + user)
        except HTTPFailure as error:
            if error.status == 404:
                return
            raise
        if account.get("appservice_id") or account.get("external_ids"):
            raise Failure("Refusing to retire a linked account")
        api.call("PUT", "/_synapse/admin/v1/users/" + user + "/admin", {"admin": False})
        if not account["deactivated"]:
            api.call("POST", "/_synapse/admin/v1/deactivate/" + user, {"erase": False})

    def run(self):
        state = self.store.load()
        for name in state["attempts"] + ([state["user"]] if state.get("user") else []):
            if not NAME.fullmatch(name):
                raise Failure("Unexpected account in bootstrap journal")
        if not self.valid(state) or state.get("revision") != self.revision:
            if len(state["attempts"]) >= 8:
                raise Failure("Too many incomplete registrations; investigate bootstrap storage and connectivity")
            name = "platform_controller_admin_" + secrets.token_hex(16)
            state["attempts"].append(name)
            self.store.save(state)  # Before registration, including a lost response.
            token = self.register(name)
            if state.get("user"):
                state["attempts"].append(state["user"])
            state.update(user=name, token=token, revision=self.revision)
            self.store.save(state)  # Before publishing or retiring old accounts.
        self.store.publish(state["token"])
        while state["attempts"]:
            name = state["attempts"][0]
            if name != state["user"]:
                self.retire(state["token"], name)
            state["attempts"].pop(0)
            self.store.save(state)


@contextlib.contextmanager
def lease(api, namespace, identity, name="matrix-controller-bootstrap"):
    """Serialize hooks, including retries while an older Pod is terminating."""
    path = f"/apis/coordination.k8s.io/v1/namespaces/{encoded(namespace)}/leases"
    def claim():
        now = datetime.datetime.now(datetime.timezone.utc)
        try:
            doc = api.call("GET", path + "/" + name)
        except HTTPFailure as error:
            if error.status != 404:
                raise
            doc = {"apiVersion": "coordination.k8s.io/v1", "kind": "Lease",
                   "metadata": {"name": name}, "spec": {}}
        spec = doc["spec"]
        if spec.get("holderIdentity") not in (None, "", identity):
            renewed = datetime.datetime.fromisoformat(spec["renewTime"].replace("Z", "+00:00"))
            if (now - renewed).total_seconds() < spec["leaseDurationSeconds"]:
                return False
        spec.update(holderIdentity=identity, leaseDurationSeconds=60,
                    renewTime=now.isoformat(timespec="microseconds").replace("+00:00", "Z"))
        if "resourceVersion" in doc["metadata"]:
            api.call("PUT", path + "/" + name, doc)
        else:
            api.call("POST", path, doc)
        return True
    deadline = time.monotonic() + 180
    while True:
        try:
            if claim():
                break
        except HTTPFailure as error:
            if error.status != 409:
                raise
        if time.monotonic() >= deadline:
            raise Failure("Bootstrap Lease acquisition timed out")
        time.sleep(5)
    stop = threading.Event()
    def renew():
        while not stop.wait(10):
            try:
                if claim():
                    continue
            except Exception:
                pass
            # Stop all API activity immediately if ownership cannot be confirmed.
            print("Bootstrap Lease renewal failed", file=sys.stderr, flush=True)
            os._exit(1)
    thread = threading.Thread(target=renew, daemon=True)
    thread.start()
    try:
        yield
    finally:
        stop.set()
        thread.join()
        # Let the Lease expire rather than racing another writer on release.


def main():
    service = Path("/var/run/secrets/kubernetes.io/serviceaccount")
    namespace = os.environ["POD_NAMESPACE"]
    server = os.environ["MATRIX_SERVER_NAME"]
    api = API("https://kubernetes.default.svc", (service / "token").read_text().strip(),
              ssl.create_default_context(cafile=str(service / "ca.crt")))
    store = Store(api, namespace, os.environ["OUTPUT_NAMESPACE"], server)
    with lease(api, namespace, os.environ["POD_UID"]):
        Bootstrap(os.environ["MATRIX_SERVICE_URL"], server,
                  Path("/registration/secret").read_text().strip(),
                  os.environ["CREDENTIAL_REVISION"], store).run()
    print("Matrix controller credential is ready")


if __name__ == "__main__":
    try:
        main()
    except Failure as error:
        sys.exit(str(error))
    except Exception:
        sys.exit("Bootstrap failed; inspect configuration and service availability")
