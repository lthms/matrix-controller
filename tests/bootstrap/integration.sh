#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
fixture="$PWD/tests"
container_name="matrix-bootstrap-test-${RANDOM}-${RANDOM}"
registration_dir=$(mktemp -d)
trap 'docker rm -f "$container_name" >/dev/null 2>&1 || true; rm -rf "$registration_dir"' EXIT
PYTHONDONTWRITEBYTECODE=1 python3 - <<'PYGEN' > "$registration_dir/appservice.yaml"
import json
import sys
sys.path.insert(0, "charts/matrix-controller-bootstrap")
from registration import registration
print(json.dumps(registration("identity.test", "disposable-appservice-token", "disposable-homeserver-token")))
PYGEN
chmod 755 "$registration_dir"
chmod 644 "$registration_dir/appservice.yaml"
# Use the same pinned runtime image as the production Job.
image=$(yq -r '.image' \
  charts/matrix-controller-bootstrap/values.yaml)
docker run -d --name "$container_name" \
  -p 127.0.0.1::18009 \
  --tmpfs /data:uid=991,gid=991,mode=0700 \
  -v "$fixture/synapse.yaml:/config/homeserver.yaml:ro" \
  -v "$registration_dir/appservice.yaml:/config/appservice.yaml:ro" \
  -e SYNAPSE_CONFIG_PATH=/config/homeserver.yaml "$image" >/dev/null
port=$(docker port "$container_name" 18009/tcp | cut -d: -f2)
export MATRIX_TEST_URL="http://127.0.0.1:$port"
for attempt in $(seq 1 30); do
  if curl -fsS "$MATRIX_TEST_URL/_matrix/client/versions" >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
curl -fsS "$MATRIX_TEST_URL/_matrix/client/versions" >/dev/null
python3 tests/bootstrap/test_bootstrap.py
