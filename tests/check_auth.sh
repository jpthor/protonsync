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
(cd proton/crypto && GOWORK=off go test -tags vmfixture -count=1 -skip '^Test(CalendarOverride|DAVBootstrap)$' .)
PROTONSYNC_DAV_BLOOD_BIN="$PWD/dav-blood/davpilot" go test -count=1 dav-blood/gateway_test.go
PROTONSYNC_DAV_BLOOD_BIN="$PWD/dav-blood/davpilot" go -C proton/crypto test -tags vmfixture -mod=readonly -count=1 -run '^Test(CalendarOverride|DAVBootstrap)$' .
proton/transport/build.sh
