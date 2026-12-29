#!/bin/bash
# Two synthetic accounts, no sockets or mail access.
set -euo pipefail
export LC_ALL=C
exe=${1:?worker}
tmp=$(mktemp -d /tmp/psr-test.XXXXXXXX)
trap 'rm -rf "$tmp"' EXIT
uid=$(id -u)
[[ $uid != 0 ]]
digest() { sha256sum | cut -d' ' -f1; }
request() {
    local body=${5-}
    printf '%s %s HTTP/1.1\r\nHost: %s.example.org\r\nContent-Length: %s\r\n%b\r\n%s' "$2" "$4" "$3" "${#body}" "${6-}" "$body" |
        env -i PROTONSYNC_REMOTE_UID="$uid" PROTONSYNC_REMOTE_LABEL="$1" PROTONSYNC_REMOTE_FIXTURE="$tmp" \
            PROTONSYNC_AUTH_HOST=auth.example.org PROTONSYNC_MCP_HOST=mcp.example.org "$exe" > "$tmp/out"
}
expect() { grep -Fq "$1" "$tmp/out" || { echo "expected $1 at line ${BASH_LINENO[0]}" >&2; head -c 180 "$tmp/out" >&2; exit 1; }; }
form='Origin: https://auth.example.org\r\nContent-Type: application/x-www-form-urlencoded\r\n'
request welcome GET auth /agents
expect 'Join ProtonSync'
request welcome POST auth /agents 'address=Test%40example.org' "$form"
expect "Location: /agents/family-$(printf test@example.org | digest | cut -c1-16)"
init='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}'
rpc() {
    request "$1" POST mcp "/mcp/$1" "${3-$init}" "Content-Type: application/json\r\nAuthorization: Bearer $2\r\n${4-}"
}
for user in alex kim; do
    dir="$tmp/$user/access"
    mkdir -p "$dir"
    printf '{"backend":"protonlite","protonlite":{"uid":%s,"token":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","services":[]}}' "$uid" > "$dir/worker.json"
    request "$user" POST auth "/agents/$user" step=start "$form"
    expect 'Secure; HttpOnly; SameSite=Strict'
    token=$(sed -n 's/^Set-Cookie: __Host-protonsync-agent=\(vm1_[a-f0-9]*\);.*/\1/p' "$tmp/out")
    [[ ${#token} == 68 ]]
    proof=$(printf 'protonsync-agent-v1|%s|auth.example.org|mcp.example.org|%s' "$user" "$token" | digest)
    expect "<code>$proof</code>"
    cookie="${form}Cookie: __Host-protonsync-agent=$token\r\n"
    request "$user" POST auth "/agents/$user" step=finish "$cookie"
    expect 'Waiting for approval'
    printf 'v1|%s|%s|%s\n' "$(($(date +%s)+3600))" "$(digest < "$dir/worker.json")" "$proof" > "$dir/current"
    request "$user" POST auth "/agents/$user" step=finish "$cookie"
    expect "https://mcp.example.org/mcp/$user"
    expect "<code>$token</code>"
    expect 'Max-Age=0'
    rpc "$user" "$token"
    expect '"protocolVersion":"2025-06-18"'
    rpc "$user" "$token" '{"jsonrpc":"2.0","method":"notifications/initialized"}'
    expect '202 Accepted'
    rpc "$user" "$token" '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
    expect '"tools":'
    rpc "$user" "$token" "$init" 'Origin: https://untrusted.example.org\r\n'
    expect '403 Forbidden'
    rpc "$user" "vm1_$proof"
    expect '401 Unauthorized'
    if [[ $user == alex ]]; then alex=$token; fi
done
rpc kim "$alex"
expect '401 Unauthorized'
rpc alex "$token"
expect '401 Unauthorized'
request kim GET mcp /mcp/kim
expect '405 Method Not Allowed'
request kim POST auth /mcp/kim "$init"
expect '404 Not Found'
printf '\n' >> "$dir/worker.json"
rpc kim "$token"
expect '401 Unauthorized'
rm "$tmp/alex/access/current"
rpc alex "$alex"
expect '401 Unauthorized'
echo 'Remote pairing, MCP protocol and isolation passed'
