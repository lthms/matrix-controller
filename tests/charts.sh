#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
helm lint charts/matrix-controller-bootstrap --strict --set serverName=identity.test
helm template bootstrap charts/matrix-controller-bootstrap --namespace matrix \
  --set serverName=identity.test >/dev/null
values=(--set serverName=identity.test --set publicURL=https://identity.test \
  --set homeserverURL=http://synapse:8008 --set image=matrix-controller:test)
helm lint charts/matrix-controller --strict "${values[@]}"
helm template controller charts/matrix-controller --namespace matrix-workloads \
  --include-crds "${values[@]}" >/dev/null
helm lint charts/matrix-controller-bootstrap --strict --set serverName=identity.test --set mode=registration
helm template registration charts/matrix-controller-bootstrap --namespace matrix \
  --set serverName=identity.test --set mode=registration >/dev/null

# Render distinct workload namespaces; credentials and leader election stay local.
helm template controller charts/matrix-controller --namespace matrix-controller \
  --set 'watchNamespaces={team-a,team-b}' "${values[@]}" >/dev/null
