#!/bin/bash
# Validate profile-signing helpers without installing services or printing keys.
set -euo pipefail
export LC_ALL=C
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=remote.sh
source ./remote.sh

make_pair() {
    local dir=$1 days=${2:-2}
    mkdir -p "$dir"
    openssl req -x509 -newkey rsa:2048 -nodes -days "$days" -keyout "$dir/sign.key" -out "$dir/sign.crt" \
        -subj "/CN=profile-sign.test" >/dev/null 2>&1
    chmod 600 "$dir/sign.key"
}
make_expired_pair() {
    local dir=$1
    mkdir -p "$dir/demo"
    openssl req -x509 -newkey rsa:2048 -nodes -days 2 -keyout "$dir/ca.key" -out "$dir/ca.crt" \
        -subj "/CN=profile-sign-ca.test" >/dev/null 2>&1
    openssl req -newkey rsa:2048 -nodes -keyout "$dir/sign.key" -out "$dir/sign.csr" \
        -subj "/CN=profile-sign.test" >/dev/null 2>&1
    chmod 600 "$dir/sign.key"
    : > "$dir/index"
    echo 01 > "$dir/serial"
    cat > "$dir/ca.cnf" <<EOF
[ca]
default_ca=CA_default
[CA_default]
database=$dir/index
serial=$dir/serial
new_certs_dir=$dir/demo
certificate=$dir/ca.crt
private_key=$dir/ca.key
default_md=sha256
policy=policy
[policy]
commonName=supplied
EOF
    openssl ca -config "$dir/ca.cnf" -batch -in "$dir/sign.csr" -out "$dir/sign.crt" \
        -startdate 200101000000Z -enddate 200102000000Z >/dev/null 2>&1
}

make_pair "$tmp/good" 90
validate_profile_sign_pair "$tmp/good/sign.crt" "$tmp/good/sign.key"

make_pair "$tmp/other" 90
if validate_profile_sign_pair "$tmp/good/sign.crt" "$tmp/other/sign.key"; then
    echo "Accepted a certificate with a mismatched key" >&2
    exit 1
fi

make_expired_pair "$tmp/expired"
if validate_profile_sign_pair "$tmp/expired/sign.crt" "$tmp/expired/sign.key"; then
    echo "Accepted an expired signing certificate" >&2
    exit 1
fi
expired_warn=$(warn_profile_sign_expiry "$tmp/expired/sign.crt" 2>&1 || true)
[[ $expired_warn == 'Profile signing certificate has expired' ]]
if printf '%s\n' "$expired_warn" | grep -Fq 'PRIVATE KEY'; then
    echo "Expiry warning included key material" >&2
    exit 1
fi

ln -s "$tmp/good/sign.crt" "$tmp/link.crt"
if validate_profile_sign_pair "$tmp/link.crt" "$tmp/good/sign.key"; then
    echo "Accepted a symlink signing certificate" >&2
    exit 1
fi

left=$(profile_sign_seconds_left "$tmp/good/sign.crt")
[[ $left -gt 0 ]]
warn=$(warn_profile_sign_expiry "$tmp/good/sign.crt" 2>&1 || true)
[[ -z $warn ]]

make_pair "$tmp/soon" 2
soon_warn=$(warn_profile_sign_expiry "$tmp/soon/sign.crt" 2>&1 || true)
[[ $soon_warn == 'Profile signing certificate expires in 2 days' ]]

out=$(validate_profile_sign_pair "$tmp/good/sign.crt" "$tmp/good/sign.key" && echo ok)
[[ $out == ok ]]
if printf '%s\n' "$out" | grep -Fq 'PRIVATE KEY'; then
    echo "Validation output included key material" >&2
    exit 1
fi

echo 'Profile signing validation tests passed'
