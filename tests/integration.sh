#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
container_name="matrix-identity-test-${RANDOM}-${RANDOM}"
cleanup() { docker rm -f "$container_name" >/dev/null 2>&1 || true; }
trap cleanup EXIT
# This port is deliberately bound only on loopback. A conflict fails the test.
docker run -d --name "$container_name" \
  -p 127.0.0.1:18009:18009 \
  --tmpfs /data:uid=991,gid=991,mode=0700 \
  -v "$PWD/tests/synapse.yaml:/config/homeserver.yaml:ro" \
  -v "$PWD/tests/appservice.yaml:/config/appservice.yaml:ro" \
  -e SYNAPSE_CONFIG_PATH=/config/homeserver.yaml \
  oci.element.io/synapse:v1.167.1@sha256:7349ce7195d8154b9aa1ba683cbae695d94b8eae172819bd3b372b94f2eb0550 >/dev/null
for attempt in $(seq 1 30); do
  if curl -fsS http://127.0.0.1:18009/_matrix/client/versions >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
curl -fsS http://127.0.0.1:18009/_matrix/client/versions >/dev/null
if [[ -z "${KUBEBUILDER_ASSETS:-}" ]]; then
  KUBEBUILDER_ASSETS="$(go run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.3 use 1.37.0 -p path)"
fi
export KUBEBUILDER_ASSETS
export MATRIX_TEST_URL=http://127.0.0.1:18009
go test -race -count=1 ./...
