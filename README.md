# Matrix controller

## Purpose

Manage Matrix workload accounts and rooms through Kubernetes resources.
The controller is written in Go with controller-runtime and mautrix-go.

- `MatrixIdentity` creates an account and a Secret containing its access token.
- `MatrixRoom` creates a room, manages named members and roles, and
  supports closing or deleting the room.

An application service handles accounts and room actions. A separate Synapse
administrator token enables email lookup and room deletion.

## Declare accounts and rooms

```yaml
apiVersion: matrix.platform.soap.coffee/v1alpha1
kind: MatrixIdentity
metadata:
  name: triage
  namespace: example-workload
spec:
  displayName: Triage agent
  secretName: triage-matrix
---
apiVersion: matrix.platform.soap.coffee/v1alpha1
kind: MatrixRoom
metadata:
  name: engineering
  namespace: example-workload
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

A room named `engineering` gets the alias `#engineering:<server-name>`.
The alias uses `metadata.name` without a prefix. Synapse assigns the internal
room ID. An existing alias owned by another resource causes an error.

Rooms default to `spec.visibility: private`: invite-only and unlisted. Set
`spec.visibility: public` to list a room and allow signed-in local users to
join without an invitation. Switching back to private stops new joins but
keeps existing members. Both modes are unencrypted and non-federated, forbid
guest access, and show history only from when a member joined. Set
`spec.closed: true` to make a room read-only and append ` (closed)` to its name.
Set it back to `false` to reopen the room.

Synapse must allow the controller sender to publish rooms. Add this to its
configuration, replacing the server name:

```yaml
room_list_publication_rules:
  - user_id: "@bot_controller:matrix.example.com"
    action: allow
```

This grants directory publication to that sender; normal room permissions still
apply. Other accounts follow the remaining rules in the homeserver config.

**Deleting a MatrixRoom removes everyone and purges the room from Synapse.**
Backups and client copies are not erased. Deleting a MatrixIdentity revokes
its sessions and removes managed memberships; its account and history remain.
Finalizers keep failed cleanup pending. Do not remove them to skip cleanup.

## Install

`charts/matrix-controller/` contains the CRDs, RBAC, settings, and Deployment.
Set `image` to a published digest reference, `serverName`, `publicURL`, and
`homeserverURL`. Install it in a dedicated namespace with no workload Pods.
The image is published at `ghcr.io/lthms/matrix-controller` with a
`sha-<commit>` tag. The workflow summary records its digest.

Set `watchNamespaces` to the workload namespaces to reconcile. The chart grants
namespaced Roles only in that list; it does not grant cluster-wide Secret
access. Create those namespaces before installing the chart. An empty list
preserves release-namespace scope. Leader election stays in the release
namespace. Each output Secret and identity reference stays in its resource's
namespace. Room aliases are server-wide, so room names must be unique.

The controller reads output Secrets individually. It does not list, watch, or
cache Secret contents. Its one-minute reconciliation cycle repairs missing or
changed tokens. Keep workload Pods and their authors out of the controller
namespace: permission to create Pods there can expose its mounted credentials.
Workload tokens are ordinary Matrix account tokens, never server-admin tokens.
The resource API accepts only member and moderator room roles.

Supply these Secrets in the controller's release namespace:

| Resource | Required data |
| --- | --- |
| Secret `matrix-identity-appservice` | `as-token` |
| Secret `matrix-controller-admin` | `admin-token`, needed for email members and room deletion |

`serverName` is the permanent Matrix server name, without a scheme.
`publicURL` and `homeserverURL` are client API URLs. The latter must be
reachable from inside the cluster; the public URL is written to workload Secrets.

## Provision credentials in the cluster

The bootstrap chart has two modes. Each runs a Job after its Helm release is
installed or upgraded. Use two releases in the Synapse namespace and a
separate namespace for the controller. Create that output namespace first.

1. Install `charts/matrix-controller-bootstrap` with `mode: registration`,
   `serverName`, and `outputNamespace`. It creates `matrix-workload-registration`
   in the release namespace and `matrix-identity-appservice` in the output
   namespace. It needs no Synapse credential or connection.
2. Configure Synapse to load key `registration.yaml` from the generated
   registration Secret, then wait for Synapse to become ready.
3. Install another release of the bootstrap chart with `mode: admin`,
   `serverName`, `homeserverURL`, `outputNamespace`, and `registrationSecret`
   pointing to Synapse's shared registration credential.
4. Install the controller chart after admin bootstrap succeeds.

Registration creates independent random tokens once and journals them in
`matrix-controller-registration` before writing either consumer Secret.
Retries and upgrades keep the same tokens. Missing consumer Secrets can be
recreated from the journal. A missing journal with surviving consumer Secrets
stops the Job; restore the journal instead of regenerating credentials.

The application service uses sender `bot_controller` and an exclusive `bot_`
user namespace. Room aliases are not exclusively reserved: people can create
aliases normally. Resource UIDs in room creation events protect ownership.
The application-service namespace restriction does not scope Synapse admin
access. Existing externally provisioned registrations can also be used instead
of registration mode, provided their sender and namespaces match.

The administrator token has full Synapse administrator access even though the
controller uses it only for email lookup and room deletion. Supply an existing
token or use the separate
`charts/matrix-controller-bootstrap/` chart. Set `adminRequired: true` when
using email members or room deletion. The token Secret's name is configurable
through `adminSecret`. Its key is `admin-token`.

Install bootstrap in the Synapse namespace, separately from the controller.
Set `serverName`, `homeserverURL`, `outputNamespace`, and `registrationSecret`
to reference Synapse's shared registration credential. The output namespace
must already exist and must differ from the bootstrap release namespace.
Bootstrap writes `matrix-controller-admin` there. It does not enable password
login. It creates a runtime journal Secret and a Lease in its own namespace.
Use one release of each bootstrap mode per Synapse namespace.

In admin mode, the shared registration secret authorizes creating administrators for the whole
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

Accounts include Kubernetes resource UIDs; rooms store their owner UID in the
creation event. Keep resources and status when restoring the cluster. A
different resource's token Secret or room is never adopted. Room alias
collisions stop reconciliation, including a recreated resource whose old room
still exists.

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
