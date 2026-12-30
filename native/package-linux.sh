#!/bin/bash
# Builds from source without Python or a configured account. Never activates services.
set -euo pipefail
cd "$(dirname "$0")/.."
export LC_ALL=C BLOOD_CPU=generic
case "$(uname -sm)" in
    'Linux x86_64') arch=x86_64; machine=3e00 ;;
    'Linux aarch64') arch=arm64; machine=b700 ;;
    *) exit 2 ;;
esac
# Also check extracted source releases with no Git metadata. Generated headers
# and dependency caches belong to the toolchains, outside the application.
find blood dav-blood native proton tests -type d \( -name .blood -o -path proton/build \) -prune \
    -o \( -type f -o -type l \) -print0 | native/check-sources.sh
# This package exists solely to expose the upstream APIs through cgo.
# The owner must not start compiling fixture or provider logic into it.
bridge_sources=$(GOWORK=off go -C proton/crypto list -mod=readonly \
    -f '{{range .GoFiles}}{{println .}}{{end}}{{range .CgoFiles}}{{println .}}{{end}}' .)
if [[ $bridge_sources != binding.go ]]; then
    echo 'Unexpected production Go source in the Proton library binding.' >&2
    exit 1
fi
production_packages=$(GOWORK=off go -C proton/crypto list -mod=readonly -deps .)
# Keep network, process, filesystem and provider policy out of the adapter.
imports=$(GOWORK=off go -C proton/crypto list -mod=readonly -f '{{range .Imports}}{{println .}}{{end}}' .)
while IFS= read -r module; do
    case "$module" in
        C|bytes|crypto/rand|encoding/base64|encoding/json|io|runtime/cgo|sync|unicode/utf8|unsafe|\
        github.com/ProtonMail/go-crypto/openpgp/packet|github.com/ProtonMail/go-srp|\
        github.com/ProtonMail/gopenpgp/v2/crypto) ;;
        *) printf 'Unexpected direct dependency of Proton binding %q\n' "$module" >&2; exit 1 ;;
    esac
done <<<"$imports"
if grep -Fxq 'protonsync.local/proton/crypto/internal/interop' <<<"$production_packages"; then
    echo 'The production crypto bridge includes the SQLite test adapter.' >&2
    exit 1
fi
mkdir -p dist
stage=$(mktemp -d dist/.native.XXXXXXXX)
job_log_dir=$(mktemp -d dist/.native-jobs.XXXXXXXX)
trap 'rm -rf -- "$stage" "$job_log_dir"' EXIT
export VM_STATIC_LIBS="$PWD/$stage/static"
mkdir "$VM_STATIC_LIBS"
root="$stage/protonsync-native"
mkdir -p "$root"/{libexec,systemd/user,systemd/system,licenses}

# Independent native programs compile together. Shared archives take a lock.
# shellcheck source=native/job-pool.sh
source native/job-pool.sh
native/prefetch-blood.sh
native/static-libs.sh "$VM_STATIC_LIBS"

build_alias_fixture() {
    (cd native/alias-fixture && blood check && blood test && blood build --release -o ../../dist/test-alias-peer)
}
build_worker() {
    blood/build-linux.sh
    blood/verify-linux.sh
}
build_dav() {
    (cd dav-blood && blood pkg fetch && blood check && blood test && blood test --seeds 2000 && blood test --asan && blood test --release && blood build --release -o davpilot)
    PROTONSYNC_DAV_BLOOD_BIN="$PWD/dav-blood/davpilot" go test -count=1 dav-blood/gateway_test.go
}
build_tools() {
    native/build-tools.sh --mock "$PWD/$stage/protonsync-tools-mock"
    local suite
    for suite in native/tools/*_test.go; do
        PROTONSYNC_TOOLS_MOCK_BIN="$PWD/$stage/protonsync-tools-mock" go test -count=1 "$suite"
    done
    native/build-tools.sh "$PWD/$root/libexec/protonsync-tools"
    if grep -aq PROTONSYNC_TOOLS_RELAY "$root/libexec/protonsync-tools"; then exit 1; fi
}
build_auth() {
    proton/transport/build.sh --mock --check
    export PROTONSYNC_AUTH_MOCK_BIN="$PWD/proton/build/protonsync-auth-mock"
    export PROTONSYNC_BLOOD_BIN="$PWD/dist/protonsync-blood-linux-$arch"
    tests/check_enrollment.sh
    tests/check_native_mcp.sh
    proton/transport/build.sh
}
build_aliases() {
    proton/aliases/build.sh --mock
    tests/check_aliases.sh
    proton/aliases/build.sh
}

# Check the shared static libraries first. Their sanitizer suites contend for
# CPU and memory, and later owner builds reuse the verified archives.
unset PROTONSYNC_VERIFIED_LIB_DIR
start_job vmdb proton/vmdb/build.sh --check
start_job vmhttp proton/vmhttp/build.sh --check
wait_jobs
export PROTONSYNC_VERIFIED_LIB_DIR="$PWD/proton/build"

start_job worker build_worker
pid_worker=$job_last_pid
start_job dav build_dav
# Start the longest pipeline as soon as its worker is verified. The other
# slot can drain the shorter builds while the mock and release owners build.
wait_pids "$pid_worker"
start_job auth build_auth
start_job aliases build_aliases
start_job container native/build-container.sh "$PWD/$root/libexec/protonsync-container"
start_job installer native/build-installer.sh "$PWD/$root/install"
start_job alias-fixture build_alias_fixture
start_job verify-worker tests/verify_worker.sh
start_job tools build_tools
start_job relay native/build-relay.sh "$PWD/$root/protonsync-mcp"
start_job portal native/portal/build.sh "$PWD/$root/portal"

wait_jobs

# DAV crypto fixtures need the mock owner and the gateway binary.
export PROTONSYNC_AUTH_MOCK_BIN="$PWD/proton/build/protonsync-auth-mock"
PROTONSYNC_DAV_BLOOD_BIN="$PWD/dav-blood/davpilot" GOWORK=off go -C proton/crypto test -tags vmfixture -mod=readonly -count=1 .

install -m755 "dist/protonsync-blood-linux-$arch" "$root/libexec/protonsync-blood"
install -m755 proton/build/protonsync-{auth,aliases} "$root/libexec/"
install -m755 dav-blood/davpilot "$root/libexec/protonsync-dav-blood"
for file in "$root/install" "$root/protonsync-mcp" "$root"/libexec/*; do
    [[ $(od -An -tx1 -j18 -N2 "$file" | tr -d ' \n') == "$machine" ]]
    readelf -d "$file" > "$stage/linked"
    if grep '(NEEDED)' "$stage/linked" | grep -Ev '\[(lib(c|m|dl|pthread|rt|gcc_s|resolv)|ld-linux[-a-z0-9_]+)\.so\.[0-9]+\]'; then
        echo "Unexpected shared dependency in $file" >&2
        exit 1
    fi
done
install -m644 proton/deploy/protonsync-{auth.service,auth@.service,aliases.socket,aliases@.service} dav-blood/deploy/protonsync-dav-blood.service "$root/systemd/user/"
install -m644 native/system/* "$root/systemd/system/"
install -m755 native/stage.sh native/offline.sh native/remote.sh "$root/"
install -m644 native/remote.example.yaml "$root/"
native/package-guides.sh "$root"
install -m644 native/portal/NOTICE "$root/licenses/Portal-NOTICE"
install -m644 native/portal/LICENSE "$root/licenses/Portal-GPL-3"
# The installed suite retains licenses/. Its existing LICENSE is ProtonLite's MIT text.
install -m644 LICENSE NOTICE "$root/"
install -m644 LICENSE "$root/licenses/ProtonSync-LICENSE"
install -m644 NOTICE "$root/licenses/ProtonSync-NOTICE"
install -m644 "$VM_STATIC_LIBS"/licenses/* "$root/licenses/"
install -m644 proton/vmdb/Blood-LICENSE proton/LICENSE proton/crypto/GO-SRP-LICENSE.txt deploy/PROTONLITE-NOTICES.md "$root/licenses/"
(cd proton/crypto && GOWORK=off go list -mod=readonly -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' . | sort -u) > "$stage/modules"
while read -r module version directory; do
    [[ -n $module ]] || continue
    printf '%s %s\n' "$module" "$version" >> "$root/licenses/modules.txt"
    for license in "$directory"/{LICENSE*,COPYING*,NOTICE*}; do
        [[ -f $license ]] || continue
        install -m644 "$license" "$root/licenses/${module//\//_}-${license##*/}"
    done
done < "$stage/modules"
install -m644 "$(go env GOROOT)/LICENSE" "$root/licenses/Go-LICENSE"
(cd "$root" && sha256sum LICENSE NOTICE install stage.sh offline.sh remote.sh remote.example.yaml portal/* protonsync-mcp libexec/* systemd/system/* systemd/user/* licenses/* *.md Caddyfile mcp.example.json native/*.md dav-blood/{README.md,deploy/*} proton/{*.md,aliases/*.md,deploy/*,transport/*.md} > SHA256SUMS)
native/check-package.sh "$root"
dest="$PWD/$stage/check"
(cd "$root" && ./install --stage "$dest" fixture)
[[ -x $stage/check/home/fixture/.local/libexec/protonsync-auth ]]
cmp "$root/libexec/protonsync-container" "$dest/opt/protonsync-native/libexec/protonsync-container"
[[ -x $stage/check/opt/protonsync-native/libexec/protonsync-blood && -x $stage/check/opt/protonsync-native/libexec/protonsync-tools ]]
for file in ProtonSync-LICENSE ProtonSync-NOTICE LICENSE Portal-GPL-3 Portal-NOTICE; do
    cmp "$root/licenses/$file" "$dest/opt/protonsync-native/licenses/$file"
done
archive="dist/protonsync-native-linux-$arch.tar.gz"
tar --owner=0 --group=0 --numeric-owner --sort=name --mtime=@0 -C "$stage" -cf - protonsync-native | gzip -9n > "$stage/package"
mkdir "$stage/extracted"
tar -xzf "$stage/package" -C "$stage/extracted"
native/check-package.sh "$stage/extracted/protonsync-native"
mv -fT "$stage/package" "$archive"
sha256sum "$archive" | tee "$archive.sha256"
