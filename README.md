# Matrix controller

## Purpose

Manage Matrix workload accounts and rooms through Kubernetes resources.
The controller is written in Go with controller-runtime and mautrix-go.

- `MatrixIdentity` creates an account and a Secret containing its access token.
- `MatrixRoom` creates a private room, manages named members and roles, and
  supports closing or deleting the room.

An application service handles accounts and room actions. A separate Synapse
administrator token enables email lookup and room deletion.

## Declare accounts and rooms

```yaml
apiVersion: matrix.platform.soap.coffee/v1alpha1
kind: MatrixIdentity
metadata:
  name: triage
  namespace: matrix-workloads
spec:
  displayName: Triage agent
  secretName: triage-matrix
---
apiVersion: matrix.platform.soap.coffee/v1alpha1
kind: MatrixRoom
metadata:
  name: engineering
  namespace: matrix-workloads
spec:
  displayName: Engineering
  members:
    - identityRef: triage
      role: member
    - email: alice@example.com
      role: moderator
```

The identity Secret contains `HOMESERVER_URL`, `USER_ID`, and `ACCESS_TOKEN`.
Mount it in the workload that uses the account. Do not share the controller's
application-service or administrator credentials with workloads.

Members are a minimum set. People invited outside the declaration stay in the
room. Removing a declared member revokes its managed membership. Roles are
`member` (power level 0) and `moderator` (50). Email lookup requires an existing
human account with the configured Synapse authentication provider. It sends an
invitation; it does not create the human account or force it to join.

Rooms are private, unencrypted, invite-only, and non-federated. Set
`spec.closed: true` to make a room read-only and append ` (closed)` to its name.
Set it back to `false` to reopen the room.

**Deleting a MatrixRoom removes everyone and purges the room from Synapse.**
Backups and client copies are not erased. Deleting a MatrixIdentity revokes
its sessions and removes managed memberships; its account and history remain.
Finalizers keep failed cleanup pending. Do not remove them to skip cleanup.

## Install

`charts/matrix-controller/` contains the CRDs, RBAC, settings, and Deployment.
Set `image` to a published digest reference, `serverName`, `publicURL`, and
`homeserverURL`. Install it in the namespace that contains the workloads.
The image is published at `ghcr.io/lthms/matrix-controller` with a
`sha-<commit>` tag. The workflow summary records its digest.

The controller watches its release namespace. Supply these Secrets there:

| Resource | Required data |
| --- | --- |
| Secret `matrix-identity-appservice` | `as-token` |
| Secret `matrix-controller-admin` | `admin-token`, needed for email members and room deletion |

`serverName` is the permanent Matrix server name, without a scheme.
`publicURL` and `homeserverURL` are client API URLs. The latter must be reachable from
inside the cluster; the public URL is written to workload Secrets.

Register an application service with Synapse before starting the controller.
Use `bot_controller` as its sender and exclusive namespaces
`^@bot_.*:<escaped-server-name>$` for users and
`^#bot_room_.*:<escaped-server-name>$` for aliases. Its URL can be null:
the controller does not receive pushed events. Generate independent random
`as_token` and `hs_token` values. Load the registration in Synapse and put the
matching `as_token` in the controller Secret. `tests/appservice.yaml` illustrates
the format with dummy credentials; never use those credentials in production.

Kubernetes namespace boundaries and Matrix application-service namespaces are
separate. The `bot_` registration limits which account names the application
service can manage. It does not scope Synapse administrator access.

The administrator token has full Synapse administrator access even though the
controller uses it only for email lookup and room deletion. Supply an existing token or use the separate
`charts/matrix-controller-bootstrap/` chart. Set `adminRequired: true` when
using email members or room deletion. The token Secret's name is configurable
through `adminSecret`. Its key is `admin-token`.

Install bootstrap in the Synapse namespace, separately from the controller.
Set `serverName`, `homeserverURL`, `outputNamespace`, and `registrationSecret`
to reference Synapse's shared registration credential. The output namespace
must already exist and must differ from the bootstrap release namespace.
Bootstrap writes `matrix-controller-admin` there. It does not enable password
login. It creates a runtime journal Secret and a Lease in its own namespace.
Use one bootstrap release per Synapse namespace.

The shared registration secret authorizes creating administrators for the whole
Synapse server. The bootstrap Job mounts it; its Kubernetes ServiceAccount does
not need API read permission on that source Secret. Its Roles allow reading
and updating the named journal, output Secret, and Lease, and creating Secrets
in the two configured namespaces and Leases in the bootstrap namespace.
Kubernetes RBAC cannot limit `create` permission by object name. These Roles
do not grant access to other namespaces or Kubernetes cluster administration.
Anyone allowed to create Pods or Jobs in the Synapse namespace may be able to
mount the same registration secret, so that namespace is privileged.

Wait for bootstrap to succeed before installing or upgrading the controller.
With Flux, give both releases the same `credentialRevision` and require that
bootstrap is ready at that revision. Increase the revision to replace the
administrator account and token. The controller's Pod annotation changes with
the revision, so it restarts to read the new token. For externally supplied
credentials, restart the controller after rotation too.

Bootstrap records attempts before creating accounts, and disables superseded
accounts after replacement. Retries reuse a valid token. Lost responses and
failed Secret writes recover through the journal. Keep the journal and token
with matching Synapse and Kubernetes backups. If the journal is missing but
the output token exists, restore the journal before retrying. Do not remove
it to clear an error. Eight incomplete registrations stop further attempts.

Email lookup defaults to the Synapse provider `oidc-keycloak`. Change
`humanAuthProvider` in chart values to use your human provider.
Other command-line options are listed by `/manager --help` in the image.

## Operation

Inspect `Ready` conditions on both resource types and controller logs.
Readiness probes only report process health. A room's readiness covers its
settings and references; check each identity for token and membership readiness.

Accounts and room aliases include Kubernetes resource UIDs. Keep resources and
status when restoring the cluster. Recreating a resource creates a new account
or room. A different resource's token Secret or room is never adopted.

Increase `MatrixIdentity.spec.credentialRevision` to revoke existing sessions
and issue a new token. Workloads must reload the Secret or restart. Tokens
represent the whole account: room declarations are not token scopes.

Back up Synapse and the Kubernetes resources, status, and Secrets together.
The controller needs no persistent volume. Use one controller owner for each
managed identity and room. Its install bundle enables leader election.

## Develop and test

With the Go version in `go.mod`, run:

```sh
go test ./...
go vet ./...
mise exec -- bash tests/charts.sh
mise exec -- bash tests/bootstrap/integration.sh
bash tests/integration.sh
docker build -t matrix-controller:dev .
```

Integration tests need Docker, curl, and free loopback port 18009. They start
disposable Kubernetes and Synapse instances with dummy credentials. They do
not use a production kubeconfig. Container cleanup runs when the script exits.

## Image publication

GitHub Actions tests changes and publishes an image on pushes to `main`.
Publication uses the workflow's `GITHUB_TOKEN` with `packages: write`.
PR workflows cannot publish images or access deployment credentials.

After the first publication, the repository owner must open the package's
settings and change its visibility to Public. GitHub creates container
packages as private even when the source repository is public. Verify an
anonymous pull before deploying without a registry credential.
