#!/bin/bash
# Disposable GitHub runner only. Local HTTP, generated test key, no Proton login.
set -euo pipefail
[[ ${1:-} == --disposable-guest && $EUID == 0 && ! -e /etc/caddy && ! -e /opt/protonsync-remote && ! -e /usr/local/bin/caddy ]] || exit 2
suite=$PWD/protonsync-native
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
apt-get download caddy
dpkg-deb -x caddy_*.deb pkg
install -m755 pkg/usr/bin/caddy /usr/local/bin/caddy
useradd --system -U -m -s /usr/sbin/nologin caddy
mkdir /etc/caddy
cat > /etc/caddy/Caddyfile <<'CADDY'
{
    admin unix//run/caddy-admin/admin.sock
}
http://auth.example.invalid:18083 {
    bind 127.0.0.1
    import /etc/protonsync-remote/auth/*.caddy
}
http://dav.example.invalid:18083 {
    bind 127.0.0.1
    import /etc/protonsync-remote/dav/*.caddy
    handle {
        respond 401
    }
}
http://mcp.example.invalid:18083 {
    bind 127.0.0.1
    import /etc/protonsync-remote/mcp/*.caddy
    handle {
        respond 404
    }
}
CADDY
cat >/etc/systemd/system/caddy.service <<'UNIT'
[Service]
User=caddy
RuntimeDirectory=caddy-admin
RuntimeDirectoryMode=0700
ExecStart=/usr/local/bin/caddy run --config /etc/caddy/Caddyfile
ExecReload=/usr/local/bin/caddy reload --config /etc/caddy/Caddyfile --address unix//run/caddy-admin/admin.sock
UNIT
openssl genpkey -algorithm ed25519 -out test.key
hex() { od -An -v -tx1 | tr -d ' \n'; }
key=$(openssl pkey -in test.key -pubout -outform DER | tail -c 32 | hex)
sed -e "s|pending|$key|" -e "s|bot@|invites@|" -e "s|5242|15242|" "$suite/remote.example.yaml" > remote.yaml
"$suite/remote.sh" install "$PWD/remote.yaml"
systemctl stop psr-sync.timer psr-sync.service
cmp "$suite/LICENSE" /opt/protonsync-remote/licenses/ProtonSync-LICENSE
systemctl start caddy
http() { curl -sS --retry 5 --retry-connrefused --max-time 10 -H "Host: $1.example.invalid" "http://127.0.0.1:18083/$2" "${@:3}"; }
http auth agents > page
grep -q 'Join ProtonSync' page
printf '%s\n' 'outdated portal' >/opt/protonsync-remote/portal/index-join.html
printf '%s\n' 'outdated notice' >/opt/protonsync-remote/licenses/ProtonSync-NOTICE
"$suite/remote.sh" upgrade
cmp "$suite/NOTICE" /opt/protonsync-remote/licenses/ProtonSync-NOTICE
systemctl stop psr-sync.timer psr-sync.service
cmp /etc/protonsync-remote/remote.yaml remote.yaml
http auth connect.txt > client
grep -Fq 'pair auth.example.invalid mcp.example.invalid' client
http auth protonsync-grok.mjs > helper
cmp "$suite/portal/protonsync-grok.mjs" helper
grep -Fq "$(sha256sum helper | cut -d' ' -f1)" client
http auth agents > page
grep -q 'Join ProtonSync' page
printf '["protonsync-agent-join-v2","https://auth.example.invalid","invites@example.invalid","test@example.invalid",%s]' "$(date +%s)" > claims
sig=$(openssl pkeyutl -sign -inkey test.key -rawin -in claims | hex)
label=family-$(printf test@example.invalid | sha256sum | cut -c1-16)
[[ $(http auth family/agents -H 'Content-Type: application/octet-stream' --data-binary "$(hex < claims).$sig") == "$label" ]]
"$suite/remote.sh" reconcile
"$suite/remote.sh" reconcile
http auth join.js > js
[[ -s js ]]
[[ $(http auth "join/$label" -H 'Content-Type: application/json' -H 'Origin: https://auth.example.invalid' -d '{}' -o /dev/null -w '%{http_code}') == 403 ]]
[[ $(http dav .well-known/carddav -o /dev/null -w '%{http_code}') == 401 ]]
[[ $(http mcp "mcp/$label" -d '{}' -o /dev/null -w '%{http_code}') == 401 ]]
owner=pso-$label
dir=/var/lib/protonsync-remote/$label/access
[[ $(stat -c '%a:%U:%G' "$dir") == "2750:$owner:psr-$label" ]]
[[ $(getent passwd "$owner" | cut -d: -f7) == /usr/sbin/nologin ]]
if runuser -u psr-family -- test -r "$dir"; then exit 1; fi
! systemctl is-active --quiet "$owner.service"
# Only this disposable host gets a synthetic phone. Exercise the same Caddy
# Basic routing, Unix listener and multi-calendar discovery used on iOS.
home="/home/$owner/.local/share/protonsync-auth"
install -d -m700 -o "$owner" "$home"
password=$(openssl rand -hex 32)
auth="Basic $(printf '%s:%s' "$label" "$password" | base64 -w0)"
grant=$(printf %s "$auth" | sha256sum | cut -d' ' -f1)
first=$(openssl rand -hex 32)
other=$(openssl rand -hex 32)
cat > phone.json <<JSON
{"socket":"/var/lib/protonsync-remote/$label/adapter/adapter.sock","uid":$(id -u "$owner"),"token":"$(openssl rand -hex 32)",
"account_identity":"$(openssl rand -hex 32)","calendar_identity":"$first","address":"test@example.invalid",
"start":"20261201T000000Z","end":"20261224T000000Z",
"calendars":[{"alias":"default","identity":"$first","title":"(unnamed)","color":"5468B2"},{"alias":"calendar-2","identity":"$other","title":"Team","color":"8080FF"}],
"devices":[{"label":"iphone","authorization_sha256":"$grant","scope":"sync","calendar_identities":["$first","$other"]}]}
JSON
printf '{"%s":{"title":"Personal","color":"#273EB2"}}' "$first" > labels.json
install -m600 -o "$owner" phone.json "$home/config.json"
install -m600 -o "$owner" labels.json "$home/calendar-labels.json"
[[ $(http dav .well-known/caldav -H "Authorization: $auth" -X PROPFIND -H 'Depth: 0' -o /dev/null -w '%{http_code}') == 307 ]]
[[ $(http dav protonsync/ -H "Authorization: $auth" -X PROPFIND -H 'Depth: 1' -o discovery -w '%{http_code}') == 207 ]]
for prop in 'calendar-home-set' 'Personal' 'Team' '#273EB2FF' '#8080FFFF' '/protonsync/calendar-2/'; do
    grep -Fq "$prop" discovery
done
systemctl stop "psdav-$label.socket" "psdav-$label.service"
systemctl stop psr-family.service "psjoin-$label.socket" "psjoin-$label.service" "psdav-$label.socket" "psr-$label.socket" caddy.service
echo 'Signed invite, systemd provisioning and Caddy routing passed'
