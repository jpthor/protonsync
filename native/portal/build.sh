#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
target=${1:?absolute portal output directory}
[[ $target == /* ]]
mkdir -p "$target"
install -m644 index.html "$target/index-join.html"
install -m644 join.css "$target/"
node --check protonsync-grok.mjs
install -m644 protonsync-grok.mjs "$target/"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
node --check join-flow.js
node --check davx5-qr.js
node join.test.mjs
cp package*.json join.js join-flow.js davx5-qr.js human-verify.js "$tmp/"
cd "$tmp"
npm ci --no-audit --no-fund --ignore-scripts
./node_modules/.bin/esbuild join.js --bundle --platform=browser --target=es2022 --format=esm --minify --legal-comments=inline --outfile="$target/join.js"
for pkg in node_modules/{@noble/hashes,@openpgp/web-stream-tools,bcryptjs,comlink,core-js,openpgp}; do
    for license in "$pkg"/{LICENSE,LICENSE.txt,LICENSE.md,COPYING}; do
        [[ -f $license ]] || continue
        install -m644 "$license" "$target/${pkg##*/}-LICENSE.txt"
        break
    done
done
