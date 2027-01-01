#!/bin/bash
# Build all three components together, using synthetic accounts only.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ $EUID != 0 && $(blood --version) == 'blood 0.0.27 '* ]] ||
    { echo 'Use an unprivileged account with Blood 0.0.27 on PATH.' >&2; exit 1; }
export BLOOD_CPU=generic GOWORK=off
umask 077
d=$(mktemp -d /tmp/ps-features.XXXXXXXX)
trap 'rm -rf -- "$d"' EXIT
export PROTONSYNC_BLOOD_BIN="$d/worker" PROTONSYNC_DAV_BLOOD_BIN="$d/davpilot"
export PROTONSYNC_AUTH_MOCK_BIN="$PWD/proton/build/protonsync-auth-mock"
(cd blood && blood check && blood test && blood build --release -o "$PROTONSYNC_BLOOD_BIN")
(cd dav-blood && blood pkg fetch && blood check && blood test --release && blood build --release -o "$PROTONSYNC_DAV_BLOOD_BIN")
proton/transport/build.sh --mock
tests/check_native_mcp.sh
native/remote-test.sh "$PROTONSYNC_BLOOD_BIN"
go -C proton/crypto test -tags vmfixture -mod=readonly -count=1 -v .
go test -count=1 -v dav-blood/gateway_test.go
