#!/bin/bash
# Populate the Blood package cache before concurrent builds start.
set -euo pipefail
cd "$(dirname "$0")/.."
export LC_ALL=C BLOOD_CPU=generic
[[ $(blood --version) == 'blood 0.0.27 '* ]] ||
    { echo 'Put the verified Blood 0.0.27 compiler on PATH.' >&2; exit 1; }
while IFS= read -r lock; do
    dir=${lock%/package.lock}
    (cd "$dir" && blood pkg fetch)
done < <(find blood dav-blood native proton \( -name .blood -o -name build \) -prune -o -name package.lock -print | sort)
