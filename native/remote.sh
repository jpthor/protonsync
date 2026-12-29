#!/bin/bash
# Optional, separate systemd installation for the family MCP server.
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/bin LC_ALL=C
umask 022
base=/var/lib/protonsync-remote
bin=/opt/protonsync-remote
etc=/etc/protonsync-remote
units=/etc/systemd/system
die() { echo "$*" >&2; exit 1; }

# Flat YAML only. Never source config, expand substitutions or interpret tags.
load_config() {
    local path=${1:?expected a YAML file}
    [[ -f $path && ! -L $path && $(wc -c < "$path") -le 8192 ]] || die "Invalid remote configuration file"
    config=$(jq -Rec -s '
        def valid_host: length <= 253 and contains(".") and
            (split(".")|all(.[]; length<=63 and test("\\A[a-z0-9]([a-z0-9-]*[a-z0-9])?\\z")));
        def valid_path: test("\\A/[A-Za-z0-9._/-]{1,511}\\z") and (contains("..")|not) and (contains("//")|not);
        def number_in($min;$max):
            if test("\\A[1-9][0-9]{0,6}\\z") and (tonumber >= $min and tonumber <= $max)
            then tonumber else error("invalid numeric setting") end;
        reduce (split("\n")[] | sub("\\r$";"") | select(test("^ *(#.*)?$")|not)) as $line
        ({};
            ($line | [capture("^([ ]*)(?<key>[a-z_]+): +(?<value>[a-zA-Z0-9_.+@/-]+|\\\"[a-zA-Z0-9_.+@/-]+\\\")( +#.*)? *$")][0]) as $f |
            if $f==null or ($line|startswith(" ")) then error("expected a flat YAML scalar")
            elif has($f.key) then error("duplicate setting")
            else .[$f.key]=($f.value|gsub("\\\"";"")) end) |
        if ((keys - ["profile_sign_cert","profile_sign_key"]) != (["auth_host","mcp_host","dav_host","sender","issuer_public_key","receiver_port",
                     "connections_per_user","cpu_percent","memory_high_mib","memory_max_mib","sync_seconds"]|sort))
        then error("unknown or missing setting") else . end |
        if (has("profile_sign_cert") or has("profile_sign_key")) and
           ((has("profile_sign_cert") and has("profile_sign_key") and
             (.profile_sign_cert|valid_path) and (.profile_sign_key|valid_path))|not)
        then error("invalid profile signing paths") else . end |
        if ([.auth_host,.mcp_host,.dav_host]|unique|length)!=3 or
           ([.auth_host,.mcp_host,.dav_host]|all(.[]; valid_host)|not) or
           (.sender|length>254 or (test("\\A[a-zA-Z0-9._+-]+@[a-z0-9.-]+\\z")|not) or (split("@")[1]|valid_host|not)) or
           (.issuer_public_key|test("\\A(pending|[a-f0-9]{64})\\z")|not)
        then error("invalid host, sender or public key") else . end |
        .receiver_port |= number_in(1024;65535) |
        .connections_per_user |= number_in(1;32) |
        .sync_seconds |= number_in(10;3600) |
        .cpu_percent |= number_in(1;6400) |
        .memory_high_mib |= number_in(64;1048576) |
        .memory_max_mib |= number_in(64;1048576) |
        if .memory_high_mib > .memory_max_mib then error("memory limits reversed") else . end
    ' < "$path") || die "Rejected remote YAML"
}
setting() { jq -er --arg name "$1" '.[$name]' <<< "$config"; }
optional_setting() { jq -r --arg name "$1" '.[$name] // empty' <<< "$config"; }
sign_group=protonsync-sign
runtime_sign_cert=/run/protonsync-remote/profile-sign.crt
runtime_sign_key=/run/protonsync-remote/profile-sign.key
profile_sign_sources() {
    local cert key
    cert=${PROTONSYNC_PROFILE_SIGN_CERT:-$(optional_setting profile_sign_cert)}
    key=${PROTONSYNC_PROFILE_SIGN_KEY:-$(optional_setting profile_sign_key)}
    if [[ -z $cert && -z $key ]]; then return 1; fi
    [[ -n $cert && -n $key ]] || die "Configure both profile signing certificate and key"
    printf '%s\n%s\n' "$cert" "$key"
}
sync_profile_sign() {
    local cert key sources
    rm -f "$runtime_sign_cert" "$runtime_sign_key" "$runtime_sign_cert.extra"
    if ! sources=$(profile_sign_sources); then return 0; fi
    cert=${sources%%$'\n'*}
    key=${sources#*$'\n'}
    command -v openssl >/dev/null || die "Install openssl to sign iPhone profiles"
    [[ $cert == /* && $key == /* && $cert != *..* && $key != *..* ]] || die "Invalid profile signing paths"
    [[ -f $cert && ! -L $cert && -f $key && ! -L $key ]] || die "Profile signing files must be regular files"
    getent group "$sign_group" >/dev/null || groupadd --system "$sign_group"
    install -m644 -o root -g root "$cert" "$runtime_sign_cert.tmp"
    install -m640 -o root -g "$sign_group" "$key" "$runtime_sign_key.tmp"
    mv -fT "$runtime_sign_cert.tmp" "$runtime_sign_cert"
    mv -fT "$runtime_sign_key.tmp" "$runtime_sign_key"
    awk 'BEGIN{n=0} /BEGIN CERTIFICATE/{n++} n>1{print}' "$runtime_sign_cert" > "$runtime_sign_cert.extra.tmp"
    if [[ -s $runtime_sign_cert.extra.tmp ]]; then
        chmod 644 "$runtime_sign_cert.extra.tmp"
        mv -fT "$runtime_sign_cert.extra.tmp" "$runtime_sign_cert.extra"
    else
        rm -f "$runtime_sign_cert.extra.tmp"
    fi
}
allow_profile_sign() {
    local owner=$1
    getent group "$sign_group" >/dev/null || return 0
    id -nG "$owner" | grep -qw "$sign_group" || usermod -aG "$sign_group" "$owner"
}
append_profile_sign_env() {
    [[ -f $runtime_sign_cert && -f $runtime_sign_key ]] || return 0
    printf 'PROTONSYNC_PROFILE_SIGN_CERT=%s\nPROTONSYNC_PROFILE_SIGN_KEY=%s\n' "$runtime_sign_cert" "$runtime_sign_key"
}
require_key() {
    [[ $(setting issuer_public_key) != pending ]] || die "Pin the issuer public key first"
}
render() {
    case $1 in
        issuer) jq '{origin:("https://"+.auth_host),sender,agents:true}' <<< "$config" ;;
        browser) jq '{auth:("https://"+.auth_host),dav:("https://"+.dav_host),agents:true}' <<< "$config" ;;
        receiver) require_key
            jq '{origin:("https://"+.auth_host),sender,agents:true,port:.receiver_port,accounts:{},public_key:.issuer_public_key}' <<< "$config" ;;
        worker) printf 'PROTONSYNC_AUTH_HOST=%s\nPROTONSYNC_MCP_HOST=%s\nPROTONSYNC_DAV_HOST=%s\n' "$(setting auth_host)" "$(setting mcp_host)" "$(setting dav_host)" ;;
        caddy) cat <<SITES
$(setting auth_host) {
    import $etc/auth/*.caddy
    # Preserve existing phone routes here.
}
$(setting mcp_host) {
    import $etc/mcp/*.caddy
    handle {
        respond 404
    }
}
$(setting dav_host) {
    import $etc/dav/*.caddy
    # Keep the existing DAV server in the final fallback handle.
}
SITES
            ;;
        *) die "Expected issuer, browser, receiver, worker or caddy" ;;
    esac
}

# Never adopt existing logins. Registry entries are root-owned, outside
# account-controlled directories. A partial creation requires admin review.
new_user() {
    local name=$1
    shift
    if [[ -f $etc/users/$name ]]; then
        [[ $(id -u "$name") == "$(cat "$etc/users/$name")" && $(id -gn "$name") == "$name" ]] || die "UID or group changed for $name"
        return
    fi
    if getent passwd "$name" >/dev/null || getent group "$name" >/dev/null || [[ -e /home/$name || -L /home/$name ]]; then
        die "Refusing to adopt $name"
    fi
    useradd -U "$@" "$name"
    id -u "$name" > "$etc/users/$name"
}
service_user() {
    new_user "$1" --system --no-create-home --shell /usr/sbin/nologin
}
route() {
    local site=$1 path=$2 upstream=$3
    cat > "$etc/$site/$label.caddy.tmp" <<UNIT
handle $path {
    reverse_proxy unix/$upstream {
        header_up Host {http.request.host}
        transport http {
            versions 1.1
            keepalive off
            response_header_timeout 245s
        }
    }
}
UNIT
    mv -f "$etc/$site/$label.caddy.tmp" "$etc/$site/$label.caddy"
}
worker() {
    local label=$1 uid=$2 name=psr-$1 sock=/run/psr-$1.sock
    cat > "$units/$name.socket" <<UNIT
[Socket]
ListenStream=$sock
SocketGroup=caddy
SocketMode=0660
Accept=yes
MaxConnections=$(setting connections_per_user)
TriggerLimitIntervalSec=0
RemoveOnStop=yes
[Install]
WantedBy=sockets.target
UNIT
    cat > "$units/$name@.service" <<UNIT
[Unit]
Requires=psr-config.service
After=psr-config.service
[Service]
User=$name
Slice=protonsyncremote.slice
Environment=PROTONSYNC_REMOTE_LABEL=$label PROTONSYNC_REMOTE_UID=$uid
EnvironmentFile=/run/protonsync-remote/worker.env
ExecStart=$bin/protonsync-blood
StandardInput=socket
StandardOutput=inherit
StandardError=null
RuntimeMaxSec=240
ProtectHome=yes
ProtectSystem=strict
PrivateTmp=yes
PrivateDevices=yes
NoNewPrivileges=yes
RestrictAddressFamilies=AF_UNIX
LimitCORE=0
MemoryMax=192M
TasksMax=8
UNIT
    systemctl daemon-reload
    systemctl enable --now "$name.socket"
    route mcp "/mcp/$label" "$sock"
}
# These two listeners share only the individual owner's security boundary.
# Neither the agent nor another account can open either Unix socket.
member_units() {
    local label=$1 uid=$2 owner=pso-$1 home=/home/pso-$1 fp role name prefix
    fp=$(cat "$etc/users/$owner.fp")
    [[ $fp =~ ^[A-F0-9]{40}$ || $fp =~ ^[A-F0-9]{64}$ ]] || die "Missing service key"
    for role in join dav; do
        name=ps$role-$label
        cat > "$units/$name.socket" <<UNIT
[Socket]
ListenStream=/run/$name.sock
SocketGroup=caddy
SocketMode=0660
Backlog=8
RemoveOnStop=yes
[Install]
WantedBy=sockets.target
UNIT
        local join_err=null
        [[ $role == join ]] && join_err=journal
        cat > "$units/$name.service" <<UNIT
[Unit]
Requires=psr-config.service
After=psr-config.service user@$uid.service
Wants=user@$uid.service
StartLimitIntervalSec=60
StartLimitBurst=12
[Service]
User=$owner
Slice=protonsyncremote.slice
Environment=HOME=$home XDG_RUNTIME_DIR=/run/user/$uid PROTONSYNC_AUTH_DIR=$home/.local/share/protonsync-auth
EnvironmentFile=/run/protonsync-remote/worker.env
StandardOutput=null
StandardError=$join_err
NoNewPrivileges=yes
UMask=0077
LimitCORE=0
MemoryMax=384M
ProtectSystem=full
PrivateTmp=yes
UNIT
        if [[ $role == join ]]; then
            cat >> "$units/$name.service" <<UNIT
Environment=PROTONSYNC_REMOTE_LABEL=$label PROTONSYNC_JOIN_WORKER=$(id -u "psr-$label") PROTONSYNC_JOIN_FP=$fp
ExecStart=$bin/protonsync-auth --web-join
RuntimeMaxSec=1000
UNIT
            route auth "/join/$label" "/run/$name.sock"
        else
            cat >> "$units/$name.service" <<UNIT
Environment=PROTONSYNC_DAV_CONFIG_DIR=$home/.local/share/protonsync-auth PROTONSYNC_DAV_ACTIVATED=1
ExecStart=$bin/protonsync-dav-blood
UNIT
            # The fixed 23-byte login plus colon ends on a Base64 boundary.
            # Only the selected DAV service verifies the entire Basic header.
            prefix=$(printf '%s:' "$label" | base64)
            cat > "$etc/dav/$label.caddy.tmp" <<CADDY
@$name header Authorization "Basic $prefix*"
handle @$name {
    reverse_proxy unix//run/$name.sock {
        header_up Host {http.request.host}
        transport http {
            versions 1.1
            keepalive off
        }
    }
}
CADDY
            mv -f "$etc/dav/$label.caddy.tmp" "$etc/dav/$label.caddy"
        fi
    done
    systemctl daemon-reload
    systemctl enable --now "psjoin-$label.socket" "psdav-$label.socket"
}
member_key() {
    local owner=$1 uid=$2 home=/home/$1 fp
    [[ ! -f $etc/users/$owner.fp ]] || return 0
    fp=$(runuser -u "$owner" -- env -i PATH=/usr/bin:/bin HOME="$home" XDG_RUNTIME_DIR="/run/user/$uid" /bin/bash -ec '
        umask 077
        cd "$HOME"
        mkdir -p .local/share .gnupg
        chmod 0700 .gnupg
        # Wait for the socket before inspecting the keyring. Retry a readiness
        # probe only, never key creation or a failed keyring inspection.
        for attempt in 1 2 3 4 5; do
            if timeout 3s gpg-connect-agent /bye >/dev/null 2>&1; then break; fi
            [[ $attempt -lt 5 ]] || exit 1
            sleep 1
        done
        keys=$(gpg --no-options --batch --list-secret-keys --with-colons)
        if ! grep -q "^sec:" <<<"$keys"; then
            gpg --no-options --batch --pinentry-mode loopback --passphrase "" --quick-generate-key "ProtonSync service" default default never
        fi
        gpg --no-options --batch --list-secret-keys --with-colons
    ' 9>&- | awk -F: '$1=="sec" {n++; key=1} $1=="fpr" && key {print $10;key=0} END {if(n!=1) exit 1}')
    [[ $fp =~ ^[A-F0-9]{40}$ || $fp =~ ^[A-F0-9]{64}$ ]] || die "Cannot initialize service key"
    printf '%s\n' "$fp" > "$etc/users/$owner.fp"
}
provision() {
    local label=$1 owner=pso-$1 worker=psr-$1 dir=$base/$1 uid pin=$2 expires=$3
    [[ $label =~ ^family-[0-9a-f]{16}$ ]] || die "Invalid label"
    [[ $pin =~ ^[a-f0-9]{64}$ && $expires =~ ^[0-9]{10}$ ]] || die "Invalid enrollment permit"
    (( expires > $(date +%s) )) || return 0
    if [[ -f $etc/ready/$label && ! -f $etc/users/$owner.fp ]]; then
        # Old enrolled identities keep their existing owner and worker.
        # Only a locked, unused, installer-created slot may become web-only.
        [[ $(id -u "$owner") == "$(cat "$etc/users/$owner")" ]] || die "Legacy owner changed"
        if [[ -e /home/$owner/.local || -e /home/$owner/.ssh || -e /home/$owner/.gnupg ||
              -e $dir/access/current || -e $dir/access/worker.json ||
              $(passwd -S "$owner" | awk '{print $2}') != L ]]; then
            echo "Preserving existing legacy account $label. Web enrollment skipped." >&2
            return 0
        fi
        usermod --shell /usr/sbin/nologin "$owner"
        mv "$etc/ready/$label" "$etc/users/$owner.legacy"
    fi
    if [[ -f $etc/ready/$label ]]; then
        if [[ $(cat "$dir/permit") != "$pin|$expires" ]]; then
            printf '%s|%s\n' "$pin" "$expires" > "$dir/permit.tmp"
            chmod 440 "$dir/permit.tmp"
            chgrp "$owner" "$dir/permit.tmp"
            mv -fT "$dir/permit.tmp" "$dir/permit"
            systemctl stop "psjoin-$label.service"
        fi
        return 0
    fi
    local existing=("$etc"/users/pso-family-????????????????)
    [[ ! -e ${existing[0]} || -f $etc/users/$owner || ${#existing[@]} -lt 16 ]] || die "Family limit reached"
    new_user "$owner" -m -d "/home/$owner" --shell /usr/sbin/nologin
    service_user "$worker"
    uid=$(id -u "$owner")
    loginctl enable-linger "$owner"
    # enable-linger can return before the user manager has bound its sockets.
    systemctl start "user@$uid.service"
    member_key "$owner" "$uid"
    allow_profile_sign "$owner"
    install -d -m711 "$dir"
    printf '%s|%s\n' "$pin" "$expires" > "$dir/permit"
    chmod 440 "$dir/permit"
    chgrp "$owner" "$dir/permit"
    install -d -m711 -o "$owner" "$dir/adapter"
    install -d -m2750 -o "$owner" -g "$worker" "$dir/access"
    chmod 2750 "$dir/access"
    cat > "$units/$owner.service" <<UNIT
[Unit]
After=network-online.target user@$uid.service
Wants=user@$uid.service
ConditionPathExists=/home/$owner/.local/share/protonsync-auth/policy.json
[Service]
User=$owner
Slice=protonsyncremote.slice
Environment=HOME=/home/$owner XDG_RUNTIME_DIR=/run/user/$uid PROTONSYNC_AUTH_DIR=/home/$owner/.local/share/protonsync-auth
ExecStart=$bin/protonsync-auth --serve-agent
UMask=0077
LimitCORE=0
NoNewPrivileges=yes
StandardOutput=null
StandardError=null
MemoryMax=384M
[Install]
WantedBy=multi-user.target
UNIT
    cat > "$units/$owner.path" <<UNIT
[Path]
PathChanged=/home/$owner/.local/share
[Install]
WantedBy=multi-user.target
UNIT
    member_units "$label" "$uid"
    worker "$label" "$uid"
    systemctl enable --now "$owner.path"
    systemctl enable "$owner.service"
    touch "$etc/reload" "$etc/ready/$label"
}
reconcile() {
    local list label pin expires
    list=$(timeout 15s runuser -u psr-family -- env -i PROTONSYNC_DAV_FAMILY_DIR="$base/receiver" \
        "$bin/protonsync-auth" --family-tickets | head -c 2049)
    [[ ${#list} -le 2048 ]] || die "Oversize queue"
    list=$(jq -ers 'if length==1 and (.[0]|type=="array" and length<=16 and
        all(.[]; type=="string" and test("\\Afamily-[0-9a-f]{16}[|][a-f0-9]{64}[|][0-9]{10}\\z"))) then .[0]|join("\n") else error("invalid queue") end' <<<"$list")
    while IFS="|" read -r label pin expires; do
        if [[ -n $label ]]; then provision "$label" "$pin" "$expires"; fi
    done <<<"$list"
    if [[ -f $etc/reload ]]; then
        caddy validate --config /etc/caddy/Caddyfile >/dev/null
        systemctl reload caddy
        rm "$etc/reload"
    fi
}
# Upgrade only the remote extension. Local MCP, the phone gateway and all
# account state are separate. Never run an installed script as a package.
upgrade() {
    local backup name label record source previous
    cd "$(dirname "$0")"
    sha256sum --check --quiet SHA256SUMS
    for source in "$bin" "$etc" "$etc/users" "$etc/ready" "$etc/auth" "$etc/mcp" "$base"; do
        [[ -d $source && ! -L $source && $(stat -c %u "$source") == 0 ]] || die "Unexpected remote layout"
    done
    [[ -f $etc/remote.yaml && -f $etc/users/psr-family && -x $bin/remote.sh && -f $units/psr-config.service ]] ||
        die "Missing managed remote installation"
    [[ $(id -u psr-family) == "$(cat "$etc/users/psr-family")" ]] || die "Receiver UID changed"
    load_config "$etc/remote.yaml"
    require_key
    command -v gpg-connect-agent >/dev/null || die "Install GnuPG before upgrading"
    previous=$(sha256sum "$bin/remote.sh" | cut -d' ' -f1)
    if [[ $previous != 983152f7cad8fc70481bd07e035638c5ed4219ef8ceda1cc87b6de3a186fa67b &&
          ! -f $bin/portal/index-join.html ]]; then
        die "Unknown remote installer. Check the installed version."
    fi
    if cmp -s remote.sh "$bin/remote.sh" && cmp -s libexec/protonsync-auth "$bin/protonsync-auth" &&
        cmp -s libexec/protonsync-blood "$bin/protonsync-blood" && cmp -s libexec/protonsync-dav-blood "$bin/protonsync-dav-blood" &&
        [[ -d $bin/licenses ]] && diff -qr licenses "$bin/licenses" >/dev/null &&
        diff -qr -x connect.txt portal "$bin/portal" >/dev/null && [[ -s $bin/portal/connect.txt ]]; then
        status
        return
    fi
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    backup=$(mktemp -d /opt/.protonsync-remote-previous.XXXXXXXX)
    printf 'Remote executable and proxy snapshot: %s\n' "$backup"
    cp -a "$bin" "$backup/bin"
    cp -a "$etc/auth" "$backup/auth"
    systemctl stop psr-sync.timer psr-sync.service psr-family.service
    if [[ -f $units/psr-welcome.socket ]]; then
        systemctl disable --now psr-welcome.socket
    fi
    install -d -m755 "$etc/dav" "$bin/portal"
    echo '# Fallback stays in the parent DAV site' > "$etc/dav/initial.caddy"
    for name in protonsync-blood protonsync-auth protonsync-dav-blood remote.sh; do
        source=libexec/$name
        if [[ $name == remote.sh ]]; then source=$name; fi
        install -m755 "$source" "$bin/$name.next"
        mv -fT "$bin/$name.next" "$bin/$name"
    done
    install -d -m755 "$bin/licenses"
    install -m644 licenses/* "$bin/licenses/"
    for source in portal/*; do
        name=${source##*/}
        install -m644 "$source" "$bin/portal/$name.next"
        mv -fT "$bin/portal/$name.next" "$bin/portal/$name"
    done
    if [[ -f $etc/auth/welcome.caddy ]]; then
        mv "$etc/auth/welcome.caddy" "$backup/retired-welcome.caddy"
    fi
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        [[ $label =~ ^family-[0-9a-f]{16}$ ]] || die "Invalid label"
        if [[ ! -f $etc/users/pso-$label.fp && -f $etc/auth/$label.caddy ]]; then
            mv "$etc/auth/$label.caddy" "$backup/retired-$label.caddy"
        fi
    done
    systemctl restart psr-config.service
    systemctl start psr-family.service
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    systemctl reload caddy
    systemctl start psr-sync.timer
    status
}
setup() {
    local source
    source=$(realpath "$1")
    load_config "$source"
    require_key
    getent group caddy >/dev/null || die "Install Caddy first"
    local dependency
    for dependency in base64 awk jq gpg gpg-connect-agent loginctl runuser caddy systemctl useradd timeout; do
        command -v "$dependency" >/dev/null || die "Missing dependency: $dependency"
    done
    if profile_sign_sources >/dev/null; then
        command -v openssl >/dev/null || die "Missing dependency: openssl"
        command -v groupadd >/dev/null || die "Missing dependency: groupadd"
    fi
    cd "$(dirname "$0")"
    sha256sum --check --quiet SHA256SUMS
    if [[ -e $bin || -e $base || -e $etc || -e /usr/local/bin/protonsync-agent || -L /usr/local/bin/protonsync-agent ]]; then
        die "Existing remote install or conflicting paths. Inspect before changing."
    fi
    install -d -m755 "$bin" "$etc"/{auth,mcp,dav,users,ready} "$bin/portal"
    install -m600 "$source" "$etc/remote.yaml"
    install -d -m711 "$base"
    service_user psr-family
    install -d -m755 "$bin/licenses"
    install -m644 licenses/* "$bin/licenses/"
    install -m644 portal/* "$bin/portal/"
    install -m755 libexec/protonsync-{blood,auth,dav-blood} remote.sh "$bin/"
    ln -s "$bin/protonsync-blood" /usr/local/bin/protonsync-agent
    install -d -m700 -o psr-family "$base/receiver"
    cat > "$units/psr-config.service" <<UNIT
[Unit]
Before=caddy.service
[Service]
Type=oneshot
RemainAfterExit=yes
RuntimeDirectory=protonsync-remote
ExecStart=$bin/remote.sh startup
[Install]
WantedBy=multi-user.target
UNIT
    echo '# No paired users yet' > "$etc/mcp/initial.caddy"
    echo '# No enrolled devices yet' > "$etc/dav/initial.caddy"
    write_units
    systemctl daemon-reload
    systemctl enable --now psr-config.service psr-family.service psr-sync.timer
    systemctl is-active psr-family.service psr-sync.timer psr-config.service
}
startup() {
    load_config "$etc/remote.yaml"
    require_key
    local auth mcp digest
    auth=$(setting auth_host)
    mcp=$(setting mcp_host)
    digest=$(sha256sum "$bin/portal/protonsync-grok.mjs" | cut -d' ' -f1)
    cat > "$bin/portal/connect.txt.tmp" <<GUIDE
ProtonSync pairing for a member's own bot

Use only after the member requests this connection on their own private bot host.
Check for an existing working connection to this exact account before adding one.
Never request a Proton secret, invitation URL or login code.
Use only the one-time /connect.txt# link from their setup email or final page.

1. In a private directory on the member's host use the verified Node 20+ client from
https://$auth/protonsync-grok.mjs
Verify SHA-256 $digest against the approved deployment. Inspect the client before running.
Use the bot's unprivileged account and keep its home isolated from other users.
2. Pass the full pairing URL including the fragment via private stdin, then close stdin.
Do not put it in arguments, log it or repeat it. Run this command with the URL as input.
node protonsync-grok.mjs pair $auth $mcp
3. New links expire after 72 hours and pair immediately. Only if the client explicitly
requests a legacy confirmation, ask the member to tap Connect Grok in the original tab.
If pairing fails, keep the existing connection file and run the connection check.
4. Run node protonsync-grok.mjs check. Report a failure if it cannot connect.
After it succeeds register an MCP stdio server
named protonsync in this bot's own settings. Use the absolute Node executable and
arguments ["/absolute/path/to/protonsync-grok.mjs","stdio"]. Preserve existing servers.
Reload the connector and check capabilities. Never read or print the connection file.
If checks fail, preserve existing access and report the failed step.
GUIDE
    mv -f "$bin/portal/connect.txt.tmp" "$bin/portal/connect.txt"
    sync_profile_sign
    render worker > /run/protonsync-remote/worker.env
    append_profile_sign_env >> /run/protonsync-remote/worker.env
    render receiver | runuser -u psr-family -- /bin/bash -ec '
        umask 077
        cd "$1"
        tmp=$(mktemp .receiver.XXXXXXXX)
        cat > "$tmp"
        mv -fT "$tmp" family.json
    ' -- "$base/receiver"
    cat > "$etc/auth/receiver.caddy.tmp" <<CADDY
handle /family/agents {
    rewrite * /family/join
    reverse_proxy 127.0.0.1:$(setting receiver_port) {
        transport http {
            versions 1.1
            keepalive off
        }
    }
}
@vmjoinpage path /agents /join.js /join.css /connect.txt /protonsync-grok.mjs
handle @vmjoinpage {
    root * $bin/portal
    header {
        Cache-Control "no-store"
        Content-Security-Policy "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
        Referrer-Policy "no-referrer"
        X-Frame-Options "DENY"
        X-Content-Type-Options "nosniff"
    }
    rewrite /agents /index-join.html
    file_server
}
handle /join/* {
    respond 404
}
CADDY
    mv -f "$etc/auth/receiver.caddy.tmp" "$etc/auth/receiver.caddy"
}
write_units() {
    cat > "$units/protonsyncremote.slice" <<UNIT
[Slice]
CPUQuota=$(setting cpu_percent)%
MemoryHigh=$(setting memory_high_mib)M
MemoryMax=$(setting memory_max_mib)M
TasksMax=128
UNIT
    cat > "$units/psr-family.service" <<UNIT
[Unit]
Requires=psr-config.service
After=psr-config.service
[Service]
User=psr-family
Environment=PROTONSYNC_DAV_FAMILY_DIR=$base/receiver
ExecStart=$bin/protonsync-auth --family-join
Restart=on-failure
UMask=0077
NoNewPrivileges=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=$base/receiver
PrivateTmp=yes
LimitCORE=0
MemoryMax=128M
[Install]
WantedBy=multi-user.target
UNIT
    cat > "$units/psr-sync.service" <<UNIT
[Unit]
Requires=psr-config.service
After=psr-config.service
[Service]
Type=oneshot
ExecStart=$bin/remote.sh reconcile
UNIT
    cat > "$units/psr-sync.timer" <<UNIT
[Timer]
OnBootSec=30s
OnUnitActiveSec=$(setting sync_seconds)s
AccuracySec=5s
[Install]
WantedBy=timers.target
UNIT
}
apply() {
    local record label
    load_config "$etc/remote.yaml"
    require_key
    write_units
    systemctl daemon-reload
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        [[ $label =~ ^family-[0-9a-f]{16}$ ]] || die "Invalid label"
        [[ -f $etc/users/pso-$label.fp ]] || continue
        allow_profile_sign "pso-$label"
        member_units "$label" "$(id -u "pso-$label")"
        worker "$label" "$(id -u "pso-$label")"
    done
    systemctl restart psr-config.service
    systemctl start psr-family.service
    systemctl restart psr-sync.timer
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        systemctl restart "psr-${record##*/}.socket"
    done
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    systemctl reload caddy
}
status() {
    systemctl is-active psr-family.service psr-sync.timer psr-config.service
    local record label
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        printf '%s owner=pso-%s worker_uid=%s adapter=%s\n' "$label" "$label" "$(id -u "psr-$label")" "$(systemctl is-active "pso-$label.service")"
    done
}
case ${1:-} in
    check) load_config "${2:-}"; require_key; exit 0 ;;
    render) load_config "${3:-}"; render "${2:-}"; exit 0 ;;
esac
[[ $EUID == 0 && -d /run/systemd/system ]] || die "Requires Linux systemd and root"
if [[ ${1:-} == startup ]]; then startup; exit 0; fi
exec 9>/run/protonsync-remote.lock
flock -w 30 9
case ${1:-} in
    upgrade) upgrade ;;
    install) setup "${2:-}" ;;
    reconcile) load_config "$etc/remote.yaml"; require_key; reconcile ;;
    apply) apply ;;
    status) status ;;
    *) die "Usage: remote.sh install FILE.yaml | upgrade | check FILE.yaml | render TARGET FILE.yaml | apply | status | reconcile" ;;
esac
