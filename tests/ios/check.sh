#!/bin/bash
# Run the offline phone fixture on a new, disposable simulator only.
set -euo pipefail
cd "$(dirname "$0")/../.."
: "${PROTONSYNC_AUTH_MOCK_BIN:?absolute path to mock owner required}"
: "${PROTONSYNC_DAV_BLOOD_BIN:?absolute path to davpilot required}"
for file in "$PROTONSYNC_AUTH_MOCK_BIN" "$PROTONSYNC_DAV_BLOOD_BIN"; do
    [[ $file == /* && -x $file ]] || exit 1
done
work=$(mktemp -d)
id=
cleanup() {
    if [[ -n $id ]]; then
        xcrun simctl shutdown "$id" || true
        xcrun simctl delete "$id"
    fi
    rm -rf "$work"
}
trap cleanup EXIT
xcrun --sdk iphonesimulator swiftc -parse-as-library -sdk "$(xcrun --sdk iphonesimulator --show-sdk-path)" \
    -target "$(uname -m)-apple-ios17.0-simulator" tests/ios/DAVProbe.swift -o "$work/probe"
id=$(xcrun simctl create "ProtonSync offline QA" "${1:-com.apple.CoreSimulator.SimDeviceType.iPhone-17}" "${2:-com.apple.CoreSimulator.SimRuntime.iOS-27-2}")
xcrun simctl bootstatus "$id" -b
PROTONSYNC_TEST_IOS_ID="$id" PROTONSYNC_TEST_IOS_BIN="$work/probe" GOWORK=off \
    go -C proton/crypto test -mod=readonly -tags vmfixture -count=1 -v -run '^TestFamilyPhoneSync$' .
