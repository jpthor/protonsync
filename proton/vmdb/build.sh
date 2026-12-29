#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
export BLOOD_CPU=generic
mkdir -p ../build
# Concurrent owner and fixture builds share this archive.
exec 9>"../build/vmdb.lock"
flock 9
blood pkg fetch
blood check
if [[ " $* " == *" --check "* && ${PROTONSYNC_SKIP_LIB_RECHECK:-} != 1 ]]; then
    blood test --frozen
    blood test --asan
    blood test --release
fi
blood build vmdb --emit staticlib --rt-prefix vmdb --release --opt z \
    --emit-header ../build/vmdb.h -o ../build/libvmdb.a
