#!/bin/bash
# Render and match family DAV Basic Auth prefixes without installing services.
set -euo pipefail
cd "$(dirname "$0")"
# shellcheck source=remote.sh
source ./remote.sh

fail() { echo "$*" >&2; exit 1; }

expect_prefix() {
    local user=$1 password=$2 prefix header
    prefix=$(dav_basic_prefix "$user") || fail "prefix failed for $user"
    [[ $prefix =~ ^[A-Za-z0-9+/=]+$ ]] || fail "unsafe prefix for $user"
    header="Basic $(printf '%s:%s' "$user" "$password" | base64 -w0)"
    [[ $header == "Basic ${prefix}"* ]] || fail "prefix missed $user password length ${#password}"
}

reject_user() {
    if dav_basic_prefix "$1" >/dev/null; then
        fail "accepted unsafe DAV username $1"
    fi
}

for user in family-0123456789abcdef alex@example.invalid kim@example.invalid \
    abcd@e.fg member+tag@example.invalid a@b.c; do
    dav_route_address "$user" || [[ $user == family-* ]] || fail "rejected $user"
    expect_prefix "$user" 'short'
    expect_prefix "$user" "$(printf 'p%.0s' {1..64})"
done

[[ $(dav_basic_prefix family-0123456789abcdef) == "$(printf '%s:' family-0123456789abcdef | base64 -w0)" ]] ||
    fail "legacy family prefix changed"
[[ $(dav_basic_prefix alex@example.invalid) == "$(printf '%s:' alex@example.invalid | base64 -w0)" ]] ||
    fail "aligned email prefix changed"

dav_route_address alex@example.invalid || fail "canonical address rejected"
if dav_route_address 'Alex@example.invalid'; then fail "accepted mixed-case route address"; fi
if dav_route_address $'alex@example.invalid\n'; then fail "accepted newline address"; fi
if dav_route_address 'alex@example.invalid"'; then fail "accepted quoted address"; fi
if dav_route_address 'alex example@example.invalid'; then fail "accepted spaced address"; fi
reject_user $'alex@example.invalid\n'
reject_user 'alex@example.invalid:extra'

hash_prefix=$(dav_basic_prefix family-0123456789abcdef)
email_prefix=$(dav_basic_prefix alex@example.invalid)
other_prefix=$(dav_basic_prefix kim@example.invalid)
hash_auth="Basic $(printf '%s:%s' family-0123456789abcdef 'legacy-secret' | base64 -w0)"
email_auth="Basic $(printf '%s:%s' alex@example.invalid 'email-secret' | base64 -w0)"
mixed_auth="Basic $(printf '%s:%s' Alex@Example.Invalid 'email-secret' | base64 -w0)"
other_auth="Basic $(printf '%s:%s' kim@example.invalid 'email-secret' | base64 -w0)"
[[ $hash_auth == "Basic ${hash_prefix}"* ]] || fail "legacy header missed"
[[ $email_auth == "Basic ${email_prefix}"* ]] || fail "email header missed"
[[ $other_auth != "Basic ${email_prefix}"* && $email_auth != "Basic ${other_prefix}"* ]] ||
    fail "cross-member prefix collision"
[[ $mixed_auth != "Basic ${email_prefix}"* ]] || fail "mixed-case unexpectedly shared the lowercase prefix"

if command -v caddy >/dev/null; then
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    cat > "$tmp/Caddyfile" <<CADDY
http://127.0.0.1:18084 {
    @member {
        header Authorization "Basic ${hash_prefix}*"
        header Authorization "Basic ${email_prefix}*"
    }
    handle @member {
        respond "member" 200
    }
    handle {
        respond "other" 401
    }
}
CADDY
    caddy validate --config "$tmp/Caddyfile" --adapter caddyfile >/dev/null 2>&1
    caddy run --config "$tmp/Caddyfile" --adapter caddyfile >"$tmp/caddy.log" 2>&1 &
    pid=$!
    trap 'kill "$pid" >/dev/null 2>&1 || true; rm -rf "$tmp"' EXIT
    ready=0
    for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
        if curl -sS -o /dev/null http://127.0.0.1:18084/ 2>/dev/null; then ready=1; break; fi
        sleep 0.1
    done
    (( ready )) || fail "caddy did not start"
    [[ $(curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: $hash_auth" http://127.0.0.1:18084/) == 200 ]] ||
        fail "legacy username did not match"
    [[ $(curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: $email_auth" http://127.0.0.1:18084/) == 200 ]] ||
        fail "email username did not match"
    [[ $(curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: $other_auth" http://127.0.0.1:18084/) == 401 ]] ||
        fail "other member matched"
    [[ $(curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:18084/) == 401 ]] ||
        fail "missing Authorization matched"
    [[ $(curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: Basic !!!" http://127.0.0.1:18084/) == 401 ]] ||
        fail "malformed Authorization matched"
    kill "$pid" >/dev/null 2>&1 || true
    wait "$pid" 2>/dev/null || true
fi

# Managed compression upgrades the old placeholder without touching member routes.
(
    compression_tmp=$(mktemp -d)
    trap 'rm -rf "$compression_tmp"' EXIT
    etc="$compression_tmp"
    mkdir "$etc/dav"
    echo '# Fallback stays in the parent DAV site' > "$etc/dav/initial.caddy"
    echo '# existing member route' > "$etc/dav/family-0123456789abcdef.caddy"
    cp "$etc/dav/family-0123456789abcdef.caddy" "$compression_tmp/member.before"
    write_dav_initial
    cmp "$etc/dav/family-0123456789abcdef.caddy" "$compression_tmp/member.before"
    [[ $(stat -c %a "$etc/dav/initial.caddy") == 644 ]]
    grep -Fxq '@protonsyncDAVReads method PROPFIND REPORT' "$etc/dav/initial.caddy"
    grep -Fxq 'header Content-Type application/xml*' <(sed 's/^ *//' "$etc/dav/initial.caddy")
    cp "$etc/dav/initial.caddy" "$compression_tmp/generated"
    inode=$(stat -c %i "$etc/dav/initial.caddy")
    write_dav_initial
    cmp "$etc/dav/initial.caddy" "$compression_tmp/generated"
    [[ $(stat -c %i "$etc/dav/initial.caddy") == "$inode" ]]

    if command -v caddy >/dev/null; then
        for manual in no yes; do
            {
                echo 'http://127.0.0.1:18086 {'
                if [[ $manual == yes ]]; then
                    cat <<'CADDY'
    @davReads method PROPFIND REPORT
    encode @davReads zstd gzip {
        match {
            header Content-Type application/xml*
        }
    }
CADDY
                fi
                echo "import $etc/dav/*.caddy"
                echo 'handle { respond "other" 401'
                echo '}'
                echo '}'
            } > "$compression_tmp/Caddyfile"
            caddy adapt --config "$compression_tmp/Caddyfile" --adapter caddyfile > "$compression_tmp/adapted.json" 2>/dev/null
            grep -q '"handler":"encode"' "$compression_tmp/adapted.json"
            caddy validate --config "$compression_tmp/Caddyfile" --adapter caddyfile >/dev/null 2>&1 ||
                fail "managed compression invalid with manual block=$manual"
        done
    fi

    rm "$etc/dav/initial.caddy"
    ln -s "$compression_tmp/member.before" "$etc/dav/initial.caddy"
    if (write_dav_initial) 2>/dev/null; then fail "followed DAV compression symlink"; fi
    cmp "$etc/dav/family-0123456789abcdef.caddy" "$compression_tmp/member.before"
)

echo 'Family DAV email and legacy username routing tests passed'
