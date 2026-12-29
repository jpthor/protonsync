#!/bin/bash
# Optional, separate systemd installation for the family MCP server.
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/bin LC_ALL=C
umask 022
base=/var/lib/vultimail-remote
bin=/opt/vultimail-remote
etc=/etc/vultimail-remote
units=/etc/systemd/system
die() { echo "$*" >&2; exit 1; }

# Flat YAML only. Never source config, expand substitutions or interpret tags.
load_config() {
    local path=${1:?expected a YAML file}
    [[ -f $path && ! -L $path && $(wc -c < "$path") -le 8192 ]] || die "Invalid remote configuration file"
    config=$(jq -Rec -s '
        def valid_host: length <= 253 and contains(".") and
            (split(".")|all(.[]; length<=63 and test("\\A[a-z0-9]([a-z0-9-]*[a-z0-9])?\\z")));
        def number_in($min;$max):
            if test("\\A[1-9][0-9]{0,6}\\z") and (tonumber >= $min and tonumber <= $max)
            then tonumber else error("invalid numeric setting") end;
        reduce (split("\n")[] | sub("\\r$";"") | select(test("^ *(#.*)?$")|not)) as $line
        ({};
            ($line | [capture("^([ ]*)(?<key>[a-z_]+): +(?<value>[a-zA-Z0-9_.+@-]+|\\\"[a-zA-Z0-9_.+@-]+\\\")( +#.*)? *$")][0]) as $f |
            if $f==null or ($line|startswith(" ")) then error("expected a flat YAML scalar")
            elif has($f.key) then error("duplicate setting")
            else .[$f.key]=($f.value|gsub("\\\"";"")) end) |
        if keys != (["auth_host","mcp_host","dav_host","sender","issuer_public_key","receiver_port",
                     "connections_per_user","cpu_percent","memory_high_mib","memory_max_mib","sync_seconds"]|sort)
        then error("unknown or missing setting") else . end |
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
require_key() {
    [[ $(setting issuer_public_key) != pending ]] || die "Pin the issuer public key first"
}
render() {
    case $1 in
        issuer) jq '{origin:("https://"+.auth_host),sender,agents:true}' <<< "$config" ;;
        browser) jq '{auth:("https://"+.auth_host),dav:("https://"+.dav_host),agents:true}' <<< "$config" ;;
        receiver) require_key
            jq '{origin:("https://"+.auth_host),sender,agents:true,port:.receiver_port,accounts:{},public_key:.issuer_public_key}' <<< "$config" ;;
        worker) printf 'VULTIMAIL_AUTH_HOST=%s\nVULTIMAIL_MCP_HOST=%s\nVULTIMAIL_DAV_HOST=%s\n' "$(setting auth_host)" "$(setting mcp_host)" "$(setting dav_host)" ;;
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
    local label=$1 uid=$2 name=vmr-$1 sock=/run/vmr-$1.sock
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
Requires=vmr-config.service
After=vmr-config.service
[Service]
User=$name
Slice=vultimailremote.slice
Environment=VULTIMAIL_REMOTE_LABEL=$label VULTIMAIL_REMOTE_UID=$uid
EnvironmentFile=/run/vultimail-remote/worker.env
ExecStart=$bin/vultimail-blood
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
    local label=$1 uid=$2 owner=vmo-$1 home=/home/vmo-$1 fp role name prefix
    fp=$(cat "$etc/users/$owner.fp")
    [[ $fp =~ ^[A-F0-9]{40}$ || $fp =~ ^[A-F0-9]{64}$ ]] || die "Missing service key"
    for role in join dav; do
        name=vm$role-$label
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
        cat > "$units/$name.service" <<UNIT
[Unit]
Requires=vmr-config.service
After=vmr-config.service user@$uid.service
Wants=user@$uid.service
StartLimitIntervalSec=60
StartLimitBurst=12
[Service]
User=$owner
Slice=vultimailremote.slice
Environment=HOME=$home XDG_RUNTIME_DIR=/run/user/$uid VULTIMAIL_AUTH_DIR=$home/.local/share/vultimail-auth
EnvironmentFile=/run/vultimail-remote/worker.env
StandardOutput=null
StandardError=null
NoNewPrivileges=yes
UMask=0077
LimitCORE=0
MemoryMax=384M
ProtectSystem=full
PrivateTmp=yes
UNIT
        if [[ $role == join ]]; then
            cat >> "$units/$name.service" <<UNIT
Environment=VULTIMAIL_REMOTE_LABEL=$label VULTIMAIL_JOIN_WORKER=$(id -u "vmr-$label") VULTIMAIL_JOIN_FP=$fp
ExecStart=$bin/vultimail-auth --web-join
RuntimeMaxSec=1000
UNIT
            route auth "/join/$label" "/run/$name.sock"
        else
            cat >> "$units/$name.service" <<UNIT
Environment=VULTIDAV_CONFIG_DIR=$home/.local/share/vultimail-auth VULTIDAV_ACTIVATED=1
ExecStart=$bin/vultimail-dav-blood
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
    systemctl enable --now "vmjoin-$label.socket" "vmdav-$label.socket"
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
            gpg --no-options --batch --pinentry-mode loopback --passphrase "" --quick-generate-key "VultiMail service" default default never
        fi
        gpg --no-options --batch --list-secret-keys --with-colons
    ' 9>&- | awk -F: '$1=="sec" {n++; key=1} $1=="fpr" && key {print $10;key=0} END {if(n!=1) exit 1}')
    [[ $fp =~ ^[A-F0-9]{40}$ || $fp =~ ^[A-F0-9]{64}$ ]] || die "Cannot initialize service key"
    printf '%s\n' "$fp" > "$etc/users/$owner.fp"
}
provision() {
    local label=$1 owner=vmo-$1 worker=vmr-$1 dir=$base/$1 uid pin=$2 expires=$3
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
            systemctl stop "vmjoin-$label.service"
        fi
        return 0
    fi
    local existing=("$etc"/users/vmo-family-????????????????)
    [[ ! -e ${existing[0]} || -f $etc/users/$owner || ${#existing[@]} -lt 16 ]] || die "Family limit reached"
    new_user "$owner" -m -d "/home/$owner" --shell /usr/sbin/nologin
    service_user "$worker"
    uid=$(id -u "$owner")
    loginctl enable-linger "$owner"
    # enable-linger can return before the user manager has bound its sockets.
    systemctl start "user@$uid.service"
    member_key "$owner" "$uid"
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
ConditionPathExists=/home/$owner/.local/share/vultimail-auth/policy.json
[Service]
User=$owner
Slice=vultimailremote.slice
Environment=HOME=/home/$owner XDG_RUNTIME_DIR=/run/user/$uid VULTIMAIL_AUTH_DIR=/home/$owner/.local/share/vultimail-auth
ExecStart=$bin/vultimail-auth --serve-agent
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
    list=$(timeout 15s runuser -u vmr-family -- env -i VULTIDAV_FAMILY_DIR="$base/receiver" \
        "$bin/vultimail-auth" --family-tickets | head -c 2049)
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
    [[ -f $etc/remote.yaml && -f $etc/users/vmr-family && -x $bin/remote.sh && -f $units/vmr-config.service ]] ||
        die "Missing managed remote installation"
    [[ $(id -u vmr-family) == "$(cat "$etc/users/vmr-family")" ]] || die "Receiver UID changed"
    load_config "$etc/remote.yaml"
    require_key
    command -v gpg-connect-agent >/dev/null || die "Install GnuPG before upgrading"
    previous=$(sha256sum "$bin/remote.sh" | cut -d' ' -f1)
    if [[ $previous != 983152f7cad8fc70481bd07e035638c5ed4219ef8ceda1cc87b6de3a186fa67b &&
          ! -f $bin/portal/index-join.html ]]; then
        die "Unknown remote installer. Check the installed version."
    fi
    if cmp -s remote.sh "$bin/remote.sh" && cmp -s libexec/vultimail-auth "$bin/vultimail-auth" &&
        cmp -s libexec/vultimail-blood "$bin/vultimail-blood" && cmp -s libexec/vultimail-dav-blood "$bin/vultimail-dav-blood" &&
        [[ -d $bin/licenses ]] && diff -qr licenses "$bin/licenses" >/dev/null &&
        diff -qr -x connect.txt portal "$bin/portal" >/dev/null && [[ -s $bin/portal/connect.txt ]]; then
        status
        return
    fi
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    backup=$(mktemp -d /opt/.vultimail-remote-previous.XXXXXXXX)
    printf 'Remote executable and proxy snapshot: %s\n' "$backup"
    cp -a "$bin" "$backup/bin"
    cp -a "$etc/auth" "$backup/auth"
    systemctl stop vmr-sync.timer vmr-sync.service vmr-family.service
    if [[ -f $units/vmr-welcome.socket ]]; then
        systemctl disable --now vmr-welcome.socket
    fi
    install -d -m755 "$etc/dav" "$bin/portal"
    echo '# Fallback stays in the parent DAV site' > "$etc/dav/initial.caddy"
    for name in vultimail-blood vultimail-auth vultimail-dav-blood remote.sh; do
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
        if [[ ! -f $etc/users/vmo-$label.fp && -f $etc/auth/$label.caddy ]]; then
            mv "$etc/auth/$label.caddy" "$backup/retired-$label.caddy"
        fi
    done
    systemctl restart vmr-config.service
    systemctl start vmr-family.service
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    systemctl reload caddy
    systemctl start vmr-sync.timer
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
    cd "$(dirname "$0")"
    sha256sum --check --quiet SHA256SUMS
    if [[ -e $bin || -e $base || -e $etc || -e /usr/local/bin/vultimail-agent || -L /usr/local/bin/vultimail-agent ]]; then
        die "Existing remote install or conflicting paths. Inspect before changing."
    fi
    install -d -m755 "$bin" "$etc"/{auth,mcp,dav,users,ready} "$bin/portal"
    install -m600 "$source" "$etc/remote.yaml"
    install -d -m711 "$base"
    service_user vmr-family
    install -d -m755 "$bin/licenses"
    install -m644 licenses/* "$bin/licenses/"
    install -m644 portal/* "$bin/portal/"
    install -m755 libexec/vultimail-{blood,auth,dav-blood} remote.sh "$bin/"
    ln -s "$bin/vultimail-blood" /usr/local/bin/vultimail-agent
    install -d -m700 -o vmr-family "$base/receiver"
    cat > "$units/vmr-config.service" <<UNIT
[Unit]
Before=caddy.service
[Service]
Type=oneshot
RemainAfterExit=yes
RuntimeDirectory=vultimail-remote
ExecStart=$bin/remote.sh startup
[Install]
WantedBy=multi-user.target
UNIT
    echo '# No paired users yet' > "$etc/mcp/initial.caddy"
    echo '# No enrolled devices yet' > "$etc/dav/initial.caddy"
    write_units
    systemctl daemon-reload
    systemctl enable --now vmr-config.service vmr-family.service vmr-sync.timer
    systemctl is-active vmr-family.service vmr-sync.timer vmr-config.service
}
startup() {
    load_config "$etc/remote.yaml"
    require_key
    local auth mcp digest
    auth=$(setting auth_host)
    mcp=$(setting mcp_host)
    digest=$(sha256sum "$bin/portal/vultimail-grok.mjs" | cut -d' ' -f1)
    cat > "$bin/portal/connect.txt.tmp" <<GUIDE
VultiMail pairing for a member's own bot

Use only after the member requests this connection on their own private bot host.
Check for an existing working connection to this exact account before adding one.
Never request a Proton secret, invitation URL or login code.
Use only the one-time /connect.txt# link from their setup email or final page.

1. In a private directory on the member's host use the verified Node 20+ client from
https://$auth/vultimail-grok.mjs
Verify SHA-256 $digest against the approved deployment. Inspect the client before running.
Use the bot's unprivileged account and keep its home isolated from other users.
2. Pass the full pairing URL including the fragment via private stdin, then close stdin.
Do not put it in arguments, log it or repeat it. Run this command with the URL as input.
node vultimail-grok.mjs pair $auth $mcp
3. New links expire after 72 hours and pair immediately. Only if the client explicitly
requests a legacy confirmation, ask the member to tap Connect Grok in the original tab.
If pairing fails, keep the existing connection file and run the connection check.
4. Run node vultimail-grok.mjs check. Report a failure if it cannot connect.
After it succeeds register an MCP stdio server
named vultimail in this bot's own settings. Use the absolute Node executable and
arguments ["/absolute/path/to/vultimail-grok.mjs","stdio"]. Preserve existing servers.
Reload the connector and check capabilities. Never read or print the connection file.
If checks fail, preserve existing access and report the failed step.
GUIDE
    mv -f "$bin/portal/connect.txt.tmp" "$bin/portal/connect.txt"
    render worker > /run/vultimail-remote/worker.env
    render receiver | runuser -u vmr-family -- /bin/bash -ec '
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
@vmjoinpage path /agents /join.js /join.css /connect.txt /vultimail-grok.mjs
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
    cat > "$units/vultimailremote.slice" <<UNIT
[Slice]
CPUQuota=$(setting cpu_percent)%
MemoryHigh=$(setting memory_high_mib)M
MemoryMax=$(setting memory_max_mib)M
TasksMax=128
UNIT
    cat > "$units/vmr-family.service" <<UNIT
[Unit]
Requires=vmr-config.service
After=vmr-config.service
[Service]
User=vmr-family
Environment=VULTIDAV_FAMILY_DIR=$base/receiver
ExecStart=$bin/vultimail-auth --family-join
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
    cat > "$units/vmr-sync.service" <<UNIT
[Unit]
Requires=vmr-config.service
After=vmr-config.service
[Service]
Type=oneshot
ExecStart=$bin/remote.sh reconcile
UNIT
    cat > "$units/vmr-sync.timer" <<UNIT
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
        [[ -f $etc/users/vmo-$label.fp ]] || continue
        member_units "$label" "$(id -u "vmo-$label")"
        worker "$label" "$(id -u "vmo-$label")"
    done
    systemctl restart vmr-config.service
    systemctl start vmr-family.service
    systemctl restart vmr-sync.timer
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        systemctl restart "vmr-${record##*/}.socket"
    done
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    systemctl reload caddy
}
status() {
    systemctl is-active vmr-family.service vmr-sync.timer vmr-config.service
    local record label
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        printf '%s owner=vmo-%s worker_uid=%s adapter=%s\n' "$label" "$label" "$(id -u "vmr-$label")" "$(systemctl is-active "vmo-$label.service")"
    done
}
case ${1:-} in
    check) load_config "${2:-}"; require_key; exit 0 ;;
    render) load_config "${3:-}"; render "${2:-}"; exit 0 ;;
esac
[[ $EUID == 0 && -d /run/systemd/system ]] || die "Requires Linux systemd and root"
if [[ ${1:-} == startup ]]; then startup; exit 0; fi
exec 9>/run/vultimail-remote.lock
flock -w 30 9
case ${1:-} in
    upgrade) upgrade ;;
    install) setup "${2:-}" ;;
    reconcile) load_config "$etc/remote.yaml"; require_key; reconcile ;;
    apply) apply ;;
    status) status ;;
    *) die "Usage: remote.sh install FILE.yaml | upgrade | check FILE.yaml | render TARGET FILE.yaml | apply | status | reconcile" ;;
esac
