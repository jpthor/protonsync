#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
export BLOOD_CPU=generic
mkdir -p ../build
# Concurrent owner and fixture builds share this archive.
exec 9>"../build/vmdb.lock"
flock 9
# Only the packaging pipeline sets this after both checked builds succeed.
if [[ ${PROTONSYNC_VERIFIED_LIB_DIR:-} == "$(cd ../build && pwd)" ]]; then
    [[ -s ../build/libvmdb.a && -s ../build/vmdb.h ]] || exit 1
    exit 0
fi
blood pkg fetch
blood check
if [[ " $* " == *" --check "* ]]; then
    blood test --frozen
    blood test --asan
    blood test --release
fi
blood build vmdb --emit staticlib --rt-prefix vmdb --release --opt z \
    --emit-header ../build/vmdb.h -o ../build/libvmdb.a
