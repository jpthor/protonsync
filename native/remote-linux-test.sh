#!/bin/bash
# Disposable GitHub runner only. Local HTTP, generated test key, no Proton login.
set -euo pipefail
[[ ${1:-} == --disposable-guest && $EUID == 0 && ! -e /etc/caddy && ! -e /opt/protonsync-remote && ! -e /usr/local/bin/caddy ]] || exit 2
suite=$PWD/protonsync-native
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
if [[ -n ${2:-} ]]; then
    dpkg-deb -x "$2" pkg
else
    apt-get download caddy
    dpkg-deb -x caddy_*.deb pkg
fi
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
    handle /compression-test {
        header Content-Type application/xml
        respond "DAV_FIXTURE" 207
    }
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
systemctl is-active --quiet psr-sync.path
systemctl stop psr-sync.timer psr-sync.service
cmp "$suite/LICENSE" /opt/protonsync-remote/licenses/ProtonSync-LICENSE
printf '<rows>%04096d</rows>' 1 > sample.xml
sed -i "s|DAV_FIXTURE|$(cat sample.xml)|" /etc/caddy/Caddyfile
systemctl start caddy
http() { curl -sS --retry 5 --retry-connrefused --max-time 10 -H "Host: $1.example.invalid" "http://127.0.0.1:18083/$2" "${@:3}"; }
http dav compression-test -X PROPFIND -H 'Accept-Encoding: gzip' -D headers > sample.gz
grep -iq '^Content-Encoding: gzip' headers
gzip -dc sample.gz | cmp - sample.xml
http auth agents > page
grep -q 'Join ProtonSync' page
printf '%s\n' 'outdated portal' >/opt/protonsync-remote/portal/index-join.html
printf '%s\n' 'outdated notice' >/opt/protonsync-remote/licenses/ProtonSync-NOTICE
# Simulate an older installation whose managed DAV snippet was only a comment.
echo '# Fallback stays in the parent DAV site' > /etc/protonsync-remote/dav/initial.caddy
"$suite/remote.sh" upgrade
[[ $(stat -c '%a:%U' /var/backups/protonsync) == 700:root ]]
[[ -f /var/backups/protonsync/remote-rollback && $(stat -c '%a:%U' /var/backups/protonsync/remote-rollback) == 600:root ]]
rollback_snapshot=$(tr -d '\n' < /var/backups/protonsync/remote-rollback)
[[ $rollback_snapshot == /var/backups/protonsync/remote-* && -d $rollback_snapshot/bin && -d $rollback_snapshot/auth ]]
cmp "$suite/NOTICE" /opt/protonsync-remote/licenses/ProtonSync-NOTICE
systemctl is-active --quiet psr-sync.path
systemctl stop psr-sync.timer psr-sync.service
cmp /etc/protonsync-remote/remote.yaml remote.yaml
http auth connect.txt > client
grep -Fq 'pair auth.example.invalid mcp.example.invalid' client
http auth protonsync-grok.mjs > helper
cmp "$suite/portal/protonsync-grok.mjs" helper
grep -Fq "$(sha256sum helper | cut -d' ' -f1)" client
http dav compression-test -X REPORT -H 'Accept-Encoding: gzip' -D headers > sample.gz
grep -iq '^Content-Encoding: gzip' headers
gzip -dc sample.gz | cmp - sample.xml
grep -Fq '@protonsyncDAVReads method PROPFIND REPORT' /etc/protonsync-remote/dav/initial.caddy
http dav compression-test -X PROPFIND -D headers > sample.plain
if grep -iq '^Content-Encoding:' headers; then exit 1; fi
cmp sample.plain sample.xml
http dav compression-test -X GET -H 'Accept-Encoding: gzip' -D headers > sample.plain
if grep -iq '^Content-Encoding:' headers; then exit 1; fi
# Sites that previously added the manual compression block remain valid.
cat > manual.caddy <<'CADDY'
    @davReads method PROPFIND REPORT
    encode @davReads zstd gzip {
        match {
            header Content-Type application/xml*
        }
    }
CADDY
awk 'FILENAME == "manual.caddy" { next }
$0 == "    import /etc/protonsync-remote/dav/*.caddy" { while ((getline line < "manual.caddy") > 0) print line }
{ print }' manual.caddy /etc/caddy/Caddyfile > caddy.next
cat caddy.next > /etc/caddy/Caddyfile
grep -Fq '@davReads method PROPFIND REPORT' /etc/caddy/Caddyfile
caddy validate --config /etc/caddy/Caddyfile >/dev/null
systemctl reload caddy
sleep 1
http dav compression-test -X REPORT -H 'Accept-Encoding: gzip' -D headers > sample.gz
grep -iq '^Content-Encoding: gzip' headers
gzip -dc sample.gz | cmp - sample.xml
http auth agents > page
grep -q 'Join ProtonSync' page
printf '["protonsync-agent-join-v2","https://auth.example.invalid","invites@example.invalid","test@example.invalid",%s]' "$(date +%s)" > claims
sig=$(openssl pkeyutl -sign -inkey test.key -rawin -in claims | hex)
label=family-$(printf test@example.invalid | sha256sum | cut -c1-16)
[[ $(http auth family/agents -H 'Content-Type: application/octet-stream' --data-binary "$(hex < claims).$sig") == "$label" ]]
# The periodic timer is stopped. The path unit must publish the permit.
for _ in $(seq 1 90); do
    [[ -f /var/lib/protonsync-remote/$label/permit && -f /etc/protonsync-remote/ready/$label ]] && break
    sleep 1
done
[[ -f /var/lib/protonsync-remote/$label/permit && -f /etc/protonsync-remote/ready/$label ]]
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
pending_auth="Basic $(printf '%s:pending' "$label" | base64 -w0)"
pending_email="Basic $(printf '%s:pending' test@example.invalid | base64 -w0)"
"$suite/remote.sh" status > status
grep -F "$label owner=pso-$label" status | grep -F 'enrollment=pending' | grep -F 'dav_socket=active'
grep -Fq "Basic $(printf '%s:' "$label" | base64 -w0)*" /etc/protonsync-remote/dav/$label.caddy
grep -Fq "Basic $(printf '%s:' test@example.invalid | base64 -w0)*" /etc/protonsync-remote/dav/$label.caddy
# Depth 0 PROPFIND is what phones send. Do not retry: a 502 must fail the test.
for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16; do
    code=$(curl -sS --retry 0 --max-time 10 -H "Host: dav.example.invalid" \
        -H "Authorization: $pending_auth" -H "Depth: 0" -X PROPFIND \
        -D headers -o /dev/null -w '%{http_code}' \
        "http://127.0.0.1:18083/protonsync/contacts/")
    [[ $code == 401 ]]
    grep -Fiq 'WWW-Authenticate: Basic realm="ProtonSync"' headers
    [[ -S /run/psdav-$label.sock ]]
    code=$(http dav .well-known/carddav -H "Authorization: $pending_email" -D headers -o /dev/null -w '%{http_code}')
    [[ $code == 401 ]]
    grep -Fiq 'WWW-Authenticate: Basic realm="ProtonSync"' headers
done
[[ $(http dav .well-known/carddav -H "Authorization: Basic !!!" -o /dev/null -w '%{http_code}') == 401 ]]
[[ $(http dav .well-known/carddav -H "Authorization: Basic $(printf '%s:pending' other@example.invalid | base64 -w0)" -o /dev/null -w '%{http_code}') == 401 ]]
systemctl is-active --quiet "psdav-$label.socket"
! systemctl is-failed --quiet "psdav-$label.socket"
! systemctl is-failed --quiet "psdav-$label.service"
[[ -S /run/psdav-$label.sock ]]
# Only this disposable host gets a synthetic phone. Exercise the same Caddy
# Basic routing, Unix listener and multi-calendar discovery used on iOS.
home="/home/$owner/.local/share/protonsync-auth"
install -d -m700 -o "$owner" "$home"
password=$(openssl rand -hex 32)
email_password=$(openssl rand -hex 32)
auth="Basic $(printf '%s:%s' "$label" "$password" | base64 -w0)"
email_auth="Basic $(printf '%s:%s' test@example.invalid "$email_password" | base64 -w0)"
grant=$(printf %s "$auth" | sha256sum | cut -d' ' -f1)
email_grant=$(printf %s "$email_auth" | sha256sum | cut -d' ' -f1)
first=$(openssl rand -hex 32)
other=$(openssl rand -hex 32)
cat > phone.json <<JSON
{"socket":"/var/lib/protonsync-remote/$label/adapter/adapter.sock","uid":$(id -u "$owner"),"token":"$(openssl rand -hex 32)",
"account_identity":"$(openssl rand -hex 32)","calendar_identity":"$first","address":"test@example.invalid",
"start":"20261201T000000Z","end":"20261224T000000Z",
"calendars":[{"alias":"default","identity":"$first","title":"(unnamed)","color":"5468B2"},{"alias":"calendar-2","identity":"$other","title":"Team","color":"8080FF"}],
"devices":[{"label":"iphone","authorization_sha256":"$grant","scope":"sync","calendar_identities":["$first","$other"]},{"label":"android","authorization_sha256":"$email_grant","scope":"sync","calendar_identities":["$first","$other"]}]}
JSON
printf '{"%s":{"title":"Personal","color":"#273EB2"}}' "$first" > labels.json
install -m600 -o "$owner" phone.json "$home/config.json"
install -m600 -o "$owner" labels.json "$home/calendar-labels.json"
"$suite/remote.sh" status > status
grep -F "$label owner=pso-$label" status | grep -F 'enrollment=ready'
[[ $(http dav .well-known/caldav -H "Authorization: $auth" -X PROPFIND -H 'Depth: 0' -o /dev/null -w '%{http_code}') == 307 ]]
[[ $(http dav protonsync/ -H "Authorization: $auth" -X PROPFIND -H 'Depth: 1' -o discovery -w '%{http_code}') == 207 ]]
[[ $(http dav .well-known/caldav -H "Authorization: $email_auth" -X PROPFIND -H 'Depth: 0' -o /dev/null -w '%{http_code}') == 307 ]]
[[ $(http dav protonsync/ -H "Authorization: $email_auth" -X PROPFIND -H 'Depth: 1' -o email-discovery -w '%{http_code}') == 207 ]]
[[ $(http dav protonsync/ -H "Authorization: Basic $(printf '%s:%s' other@example.invalid "$email_password" | base64 -w0)" -X PROPFIND -H 'Depth: 1' -o /dev/null -w '%{http_code}') == 401 ]]
for prop in 'calendar-home-set' 'Personal' 'Team' '#273EB2FF' '#8080FFFF' '/protonsync/calendar-2/'; do
    grep -Fq "$prop" discovery
    grep -Fq "$prop" email-discovery
done
install -d "/etc/systemd/system/psdav-$label.service.d"
printf '[Service]\nExecStart=\nExecStart=/bin/false\n' > "/etc/systemd/system/psdav-$label.service.d/fail.conf"
systemctl daemon-reload
systemctl stop "psdav-$label.service" || true
# Each probe deliberately targets a broken service. Retrying Caddy's 502
# would add 1+2+4+8+16 seconds per probe and mask the activation burst.
for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14; do
    http dav .well-known/carddav --retry 0 -H "Authorization: $auth" -o /dev/null -w '%{http_code}' >/dev/null || true
done
systemctl is-failed --quiet "psdav-$label.socket" || systemctl is-failed --quiet "psdav-$label.service"
rm -f "/etc/systemd/system/psdav-$label.service.d/fail.conf"
rmdir "/etc/systemd/system/psdav-$label.service.d"
systemctl daemon-reload
"$suite/remote.sh" reconcile
systemctl is-active --quiet "psdav-$label.socket"
[[ $(http dav .well-known/caldav -H "Authorization: $auth" -X PROPFIND -H 'Depth: 0' -o /dev/null -w '%{http_code}') == 307 ]]
systemctl stop "psdav-$label.socket" "psdav-$label.service"
"$suite/remote.sh" reconcile
! systemctl is-active --quiet "psdav-$label.socket"
systemctl start "psdav-$label.socket"
[[ $(http dav .well-known/caldav -H "Authorization: $auth" -X PROPFIND -H 'Depth: 0' -o /dev/null -w '%{http_code}') == 307 ]]
systemctl stop "psdav-$label.socket" "psdav-$label.service"
status_out=$(/opt/protonsync-remote/remote.sh status || true)
grep -Fxq 'profile_sign=off' <<<"$status_out"
grep -Eq '^root_disk used=[0-9]+% free_bytes=[0-9]+ backups=[0-9]+$' <<<"$status_out"
! getent group protonsync-sign >/dev/null
# First-time signing must grant existing join users on a single apply, then
# pick up a later renewed pair without exposing key material.
install -d -m755 /etc/protonsync-remote
openssl req -x509 -newkey rsa:2048 -nodes -days 90 -keyout /etc/protonsync-remote/profile-sign.key \
    -out /etc/protonsync-remote/profile-sign.crt -subj "/CN=profile-sign.test" >/dev/null 2>&1
chmod 600 /etc/protonsync-remote/profile-sign.key
{ cat remote.yaml; printf '%s\n' 'profile_sign_cert: /etc/protonsync-remote/profile-sign.crt' \
    'profile_sign_key: /etc/protonsync-remote/profile-sign.key'; } > signed.yaml
"$suite/remote.sh" check "$PWD/signed.yaml"
install -m600 signed.yaml /etc/protonsync-remote/remote.yaml
if getent group protonsync-sign >/dev/null && id -nG "$owner" | grep -qw protonsync-sign; then
    echo 'Join user already belonged to the signing group' >&2
    exit 1
fi
/opt/protonsync-remote/remote.sh apply
getent group protonsync-sign >/dev/null
id -nG "$owner" | grep -qw protonsync-sign
[[ $(stat -c '%a:%U:%G' /run/protonsync-remote/profile-sign.key) == '640:root:protonsync-sign' ]]
[[ $(stat -c '%a:%U:%G' /run/protonsync-remote/profile-sign.crt) == '644:root:root' ]]
[[ -f /run/protonsync-remote/profile-sign.generation && ! -L /run/protonsync-remote/profile-sign.generation ]]
runuser -u "$owner" -- test -r /run/protonsync-remote/profile-sign.key
runuser -u "$owner" -- test -r /run/protonsync-remote/profile-sign.crt
before=$(sha256sum /run/protonsync-remote/profile-sign.crt | cut -d' ' -f1)
status_out=$(/opt/protonsync-remote/remote.sh status || true)
grep -Eq '^profile_sign=ready expires=' <<<"$status_out"
openssl req -x509 -newkey rsa:2048 -nodes -days 91 -keyout /etc/protonsync-remote/profile-sign.key \
    -out /etc/protonsync-remote/profile-sign.crt -subj "/CN=profile-sign.test" >/dev/null 2>&1
chmod 600 /etc/protonsync-remote/profile-sign.key
/opt/protonsync-remote/remote.sh reconcile
after=$(sha256sum /run/protonsync-remote/profile-sign.crt | cut -d' ' -f1)
[[ $before != "$after" ]]
[[ $(sha256sum /etc/protonsync-remote/profile-sign.crt | cut -d' ' -f1) == "$after" ]]
gen=$(tr -d ' \n' < /run/protonsync-remote/profile-sign.generation)
[[ $(sha256sum "/run/protonsync-remote/sign/$gen/profile-sign.crt" | cut -d' ' -f1) == "$after" ]]
[[ $(stat -c '%a:%U:%G' "/run/protonsync-remote/sign/$gen/profile-sign.key") == '640:root:protonsync-sign' ]]
openssl req -x509 -newkey rsa:2048 -nodes -days 91 -keyout "$tmp/mismatch.key" \
    -out "$tmp/mismatch.crt" -subj "/CN=profile-sign.test" >/dev/null 2>&1
install -m600 "$tmp/mismatch.key" /etc/protonsync-remote/profile-sign.key
/opt/protonsync-remote/remote.sh reconcile >/dev/null
[[ $(sha256sum /run/protonsync-remote/profile-sign.crt | cut -d' ' -f1) == "$after" ]]
# Leave the copied pair stale and publish a newer proxy certificate with the same identity.
stale_cert=$(sha256sum /etc/protonsync-remote/profile-sign.crt | cut -d' ' -f1)
caddy_home=$(getent passwd caddy | cut -d: -f6)
store=$caddy_home/.local/share/caddy/certificates/local/profile-sign.test
install -d -m755 "$store"
openssl req -x509 -newkey rsa:2048 -nodes -days 120 -keyout "$store/profile-sign.test.key" \
    -out "$store/profile-sign.test.crt" -subj "/CN=profile-sign.test" >/dev/null 2>&1
chmod 600 "$store/profile-sign.test.key"
/opt/protonsync-remote/remote.sh reconcile
renewed=$(sha256sum /run/protonsync-remote/profile-sign.crt | cut -d' ' -f1)
[[ $renewed != "$after" && $renewed != "$stale_cert" ]]
[[ $(sha256sum "$store/profile-sign.test.crt" | cut -d' ' -f1) == "$renewed" ]]
[[ $(sha256sum /etc/protonsync-remote/profile-sign.crt | cut -d' ' -f1) == "$renewed" ]]
# A custom administrator certificate must not be replaced by the proxy store.
openssl req -x509 -newkey rsa:2048 -nodes -days 100 -keyout /etc/protonsync-remote/profile-sign.key \
    -out /etc/protonsync-remote/profile-sign.crt -subj "/CN=custom-sign.test" >/dev/null 2>&1
chmod 600 /etc/protonsync-remote/profile-sign.key
/opt/protonsync-remote/remote.sh reconcile
custom=$(sha256sum /run/protonsync-remote/profile-sign.crt | cut -d' ' -f1)
[[ $custom != "$renewed" ]]
[[ $(sha256sum /etc/protonsync-remote/profile-sign.crt | cut -d' ' -f1) == "$custom" ]]
openssl req -x509 -newkey rsa:2048 -nodes -days 130 -keyout "$store/profile-sign.test.key" \
    -out "$store/profile-sign.test.crt" -subj "/CN=profile-sign.test" >/dev/null 2>&1
chmod 600 "$store/profile-sign.test.key"
/opt/protonsync-remote/remote.sh reconcile
[[ $(sha256sum /run/protonsync-remote/profile-sign.crt | cut -d' ' -f1) == "$custom" ]]
[[ $(sha256sum /etc/protonsync-remote/profile-sign.crt | cut -d' ' -f1) == "$custom" ]]
# Re-issued tickets must refresh the permit without waiting for the timer.
old_permit=$(cat "/var/lib/protonsync-remote/$label/permit")
sleep 1
printf '["protonsync-agent-join-v2","https://auth.example.invalid","invites@example.invalid","test@example.invalid",%s]' "$(date +%s)" > claims
sig=$(openssl pkeyutl -sign -inkey test.key -rawin -in claims | hex)
[[ $(http auth family/agents -H 'Content-Type: application/octet-stream' --data-binary "$(hex < claims).$sig") == "$label" ]]
for _ in $(seq 1 90); do
    [[ $(cat "/var/lib/protonsync-remote/$label/permit") != "$old_permit" ]] && break
    sleep 1
done
[[ $(cat "/var/lib/protonsync-remote/$label/permit") != "$old_permit" ]]
systemctl stop psr-sync.path psr-family.service "psjoin-$label.socket" "psjoin-$label.service" "psdav-$label.socket" "psr-$label.socket" caddy.service
echo 'Signed invite, systemd provisioning and Caddy routing passed'
