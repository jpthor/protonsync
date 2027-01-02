#!/bin/bash
# Offline only. The production-linked owner is compiled but never invoked.
set -euo pipefail
cd "$(dirname "$0")/.."
proton/transport/build.sh --mock --check
tests/check_portal.sh
export PROTONSYNC_AUTH_MOCK_BIN="$PWD/proton/build/protonsync-auth-mock"
export PROTONSYNC_BLOOD_BIN="${PROTONSYNC_BLOOD_BIN:-$PWD/blood/protonsync}"
tests/check_enrollment.sh
tests/check_native_mcp.sh
export PROTONSYNC_DAV_BLOOD_BIN="${PROTONSYNC_DAV_BLOOD_BIN:-$PWD/dav-blood/davpilot}"
[[ -x "$PROTONSYNC_DAV_BLOOD_BIN" ]]
GOWORK=off go -C proton/crypto test -tags vmfixture -mod=readonly -count=1 .
go test -count=1 dav-blood/gateway_test.go dav-blood/memory_test.go
proton/transport/build.sh
