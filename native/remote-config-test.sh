#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
yaml=$tmp/remote.yaml
invalid() {
    if ./remote.sh check "$yaml" >/dev/null 2>&1; then
        echo "Accepted invalid settings at ${BASH_LINENO[0]}" >&2
        exit 1
    fi
}
cp remote.example.yaml "$yaml"
invalid
./remote.sh render issuer "$yaml" | jq -e '.agents and .sender=="bot@example.invalid"' >/dev/null
key=$(printf '%064d' 7)
sed -e "s/pending/$key/" -e 's/example.invalid/group.example/g' -e 's/bot@/team+invite@/' \
    -e 's/5242/18255 # custom port/' remote.example.yaml > "$tmp/good"
cp "$tmp/good" "$yaml"
./remote.sh check "$yaml"
./remote.sh render receiver "$yaml" | jq -e --arg key "$key" '.origin=="https://auth.group.example" and .sender=="team+invite@group.example" and .public_key==$key and .port==18255' >/dev/null
./remote.sh render browser "$yaml" | jq -e '.auth=="https://auth.group.example" and .dav=="https://dav.group.example"' >/dev/null
./remote.sh render caddy "$yaml" | grep -Fq 'mcp.group.example'
./remote.sh render worker "$yaml" | grep -Fq 'PROTONSYNC_MCP_HOST=mcp.group.example'
{ cat "$tmp/good"; printf '%s\n' 'profile_sign_cert: /etc/protonsync-remote/profile-sign.crt' 'profile_sign_key: /etc/protonsync-remote/profile-sign.key'; } > "$yaml"
./remote.sh check "$yaml"
{ cat "$tmp/good"; echo 'profile_sign_cert: /etc/protonsync-remote/profile-sign.crt'; } > "$yaml"
invalid
{ cat "$tmp/good"; printf '%s\n' 'profile_sign_cert: /etc/protonsync-remote/../secret.crt' 'profile_sign_key: /etc/protonsync-remote/profile-sign.key'; } > "$yaml"
invalid
{ cat "$tmp/good"; printf '%s\n' 'profile_sign_cert: relative.crt' 'profile_sign_key: /etc/protonsync-remote/profile-sign.key'; } > "$yaml"
invalid
for pattern in 's/mcp.group/auth.group/' 's/18255/0/' 's/18255/65536/' 's/18255/1000/' \
    's/18255/10e4/' 's/18255/$(uptime)/' 's/896/128/' 's/group.example/gr..oup/' \
    's/team+invite@/invalid%address@/' 's/auth_host/unknown/' '/^sender/d' 's/https/https/;s/auth.group/https:\/\/auth.group/'; do
    sed "$pattern" "$tmp/good" > "$yaml"
    invalid
done
for line in 'sender: other@example.invalid' 'secret: value' '---' '  child: value'; do
    { cat "$tmp/good"; echo "$line"; } > "$yaml"
    invalid
done
echo 'YAML startup and rendering tests passed'
