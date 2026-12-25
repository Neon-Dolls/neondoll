#!/usr/bin/env bash
set -euo pipefail

body_source=${1:?Set SHELLBODY_SOURCE to the pinned Shell Body checkout}
expected_revision=${2:?Set SHELLBODY_REVISION to the pinned Shell Body revision}
go_cmd=${GO:-go}

if [[ $(uname -s) != Linux ]]; then
    echo 'Shell Body combined acceptance requires Linux' >&2
    exit 1
fi
body_root=$(cd -- "$body_source" && pwd -P)
body_revision=$(git -C "$body_root" rev-parse HEAD)
if [[ "$body_revision" != "$expected_revision" ]]; then
    echo "Shell Body revision mismatch: got $body_revision, expected $expected_revision" >&2
    exit 1
fi
core_revision=$(git rev-parse HEAD)
core_status=$(git status --porcelain)
body_status=$(git -C "$body_root" status --porcelain)
if [[ -n "$core_status" || -n "$body_status" ]]; then
    echo 'Shell Body combined acceptance requires clean Core and Shell Body checkouts' >&2
    exit 1
fi
printf 'Core: %s\nShell Body: %s\n' "$core_revision" "$body_revision"

# Core and the harness create Unix sockets under TMPDIR. Keep this path short.
export TMPDIR=${TMPDIR:-/tmp}
bin=$(mktemp -d "$TMPDIR/nd-combined.XXXXXX")
trap 'rm -rf -- "$bin"' EXIT
export NEONDOLLD="$bin/neondolld" NEONDOLLCTL="$bin/neondollctl"
export NEONDOLL_SHELLBODY="$bin/neondoll-shellbody"

# The pinned standalone harness hard-codes its original Core revision. Bind
# that one constant to this checkout without changing the harness assertions
# or modifying the Shell Body checkout. The test still checks both binaries'
# build metadata for the expected revision and clean sources.
python3 - "$body_root" "$bin" "$core_revision" <<'PY'
import json
from pathlib import Path
import sys

body, artifacts = map(Path, sys.argv[1:3])
source = body / "test/deploy/combined/daemon_test.go"
original = source.read_bytes()
old = b'\nconst daemonCoreRevision = "5825d34a33c7756e7a8c8361effc6977d9469419"\n'
if original.count(old) != 1:
    sys.exit("Expected exactly one standalone Core revision constant in the pinned harness")
replacement = artifacts / source.name
replacement.write_bytes(original.replace(old, f'\nconst daemonCoreRevision = "{sys.argv[3]}"\n'.encode()))
(artifacts / "overlay.json").write_text(json.dumps({"Replace": {str(source): str(replacement)}}))
PY

"$go_cmd" build -tags=acceptance -o "$NEONDOLLD" ./cmd/neondolld
"$go_cmd" build -o "$NEONDOLLCTL" ./cmd/neondollctl

combined=TestCombinedTerminalExecutionRecovery
daemon=TestDaemonLocalChatDetachesAndResumes
restart=TestDaemonChatAcrossProcessRestart
(
    cd -- "$body_root"
    "$go_cmd" build -o "$NEONDOLL_SHELLBODY" ./cmd/neondoll-shellbody
    "$go_cmd" test -overlay "$bin/overlay.json" -v -tags=integration -count=1 \
        -run "^($combined|$daemon|$restart)$" ./test/deploy/combined
) | tee "$bin/tests.log"

# go test can exit zero when -run matches nothing or a test skips.
for scenario in "$combined" "$daemon" "$restart" "$restart/resume" "$restart/refusal_then_replacement"; do
    if ! grep -qE "^[[:blank:]]*--- PASS: $scenario[[:blank:]]" "$bin/tests.log"; then
        echo "Required Shell Body scenario did not pass: $scenario" >&2
        exit 1
    fi
done