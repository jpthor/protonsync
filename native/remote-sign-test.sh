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
    local dir=$1 days=${2:-2} cn=${3:-profile-sign.test}
    mkdir -p "$dir"
    openssl req -x509 -newkey rsa:2048 -nodes -days "$days" -keyout "$dir/sign.key" -out "$dir/sign.crt" \
        -subj "/CN=$cn" >/dev/null 2>&1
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

etc=$tmp/etc
install -d -m755 "$etc"
make_pair "$tmp/copied" 30
install -m644 "$tmp/copied/sign.crt" "$etc/profile-sign.crt"
install -m600 "$tmp/copied/sign.key" "$etc/profile-sign.key"
managed_profile_sign_copy "$etc/profile-sign.crt" "$etc/profile-sign.key"
if managed_profile_sign_copy "$tmp/copied/sign.crt" "$tmp/copied/sign.key"; then
    echo "Treated an unmanaged path as a copied signing pair" >&2
    exit 1
fi

store=$tmp/caddy/certificates/local/profile-sign.test
mkdir -p "$store"
make_pair "$tmp/renewed" 80
install -m644 "$tmp/renewed/sign.crt" "$store/profile-sign.test.crt"
install -m600 "$tmp/renewed/sign.key" "$store/profile-sign.test.key"
caddy_certificate_roots() { printf '%s\n' "$tmp/caddy/certificates"; }
found=$(find_caddy_profile_sign_pair "$etc/profile-sign.crt")
[[ ${found%%$'\n'*} == "$store/profile-sign.test.crt" ]]
resolved=$(resolve_profile_sign_pair "$etc/profile-sign.crt" "$etc/profile-sign.key")
[[ ${resolved%%$'\n'*} == "$store/profile-sign.test.crt" ]]

make_pair "$tmp/custom" 80 custom-sign.test
install -m644 "$tmp/custom/sign.crt" "$etc/profile-sign.crt"
install -m600 "$tmp/custom/sign.key" "$etc/profile-sign.key"
if find_caddy_profile_sign_pair "$etc/profile-sign.crt" >/dev/null; then
    echo "Matched a custom signing certificate to the proxy store" >&2
    exit 1
fi
resolved=$(resolve_profile_sign_pair "$etc/profile-sign.crt" "$etc/profile-sign.key")
[[ ${resolved%%$'\n'*} == "$etc/profile-sign.crt" ]]

echo 'Profile signing validation tests passed'
