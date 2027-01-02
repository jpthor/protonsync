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

# Deploy snapshots live in one private directory. Retention never removes the
# designated rollback target, member homes, credentials or pairing state.
backup_keep_default=3
backup_min_free_bytes=$((1024 * 1024 * 1024))
backup_max_used_percent=85
deploy_backup_root() {
    printf '%s\n' "${PROTONSYNC_BACKUP_DIR:-/var/backups/protonsync}"
}
backup_keep_count() {
    local n=${PROTONSYNC_BACKUP_KEEP:-$backup_keep_default}
    if [[ $n =~ ^[1-9][0-9]{0,3}$ ]]; then
        printf '%s\n' "$n"
    else
        printf '%s\n' "$backup_keep_default"
    fi
}
ensure_deploy_backup_root() {
    local root
    root=$(deploy_backup_root)
    [[ ! -L $root ]] || die "Backup directory must not be a symlink"
    [[ ! -e $root || -d $root ]] || die "Backup path is not a directory"
    install -d -m700 "$root"
    [[ -d $root && ! -L $root && $(stat -c '%u' "$root") == "$EUID" ]] ||
        die "Backup directory has unexpected owner"
    chmod 700 "$root"
}
root_disk_stats() {
    local used avail
    read -r used avail < <(df -P -B1 / | awk 'NR==2 { gsub(/%/, "", $5); print $5, $4 }')
    [[ $used =~ ^[0-9]+$ && $avail =~ ^[0-9]+$ ]] || die "Could not read root filesystem usage"
    printf '%s %s\n' "$used" "$avail"
}
preflight_upgrade_space() {
    local used avail
    read -r used avail < <(root_disk_stats)
    if (( avail < backup_min_free_bytes || used > backup_max_used_percent )); then
        die "Refusing upgrade: root filesystem is ${used}% used with ${avail} bytes free. Need at least 1 GiB free and at most ${backup_max_used_percent}% used."
    fi
}
remote_backup_name_ok() {
    [[ $1 =~ ^remote-[0-9]{8}T[0-9]{6}Z-[A-Za-z0-9]+$ ]]
}
native_backup_name_ok() {
    [[ $1 =~ ^release-[A-Za-z0-9]{10}$ ]]
}
list_named_backups() {
    local root=$1 pattern=$2 path name
    [[ -d $root && ! -L $root ]] || return 0
    find "$root" -mindepth 1 -maxdepth 1 -type d -name "$pattern" -printf '%T@ %p\n' |
        sort -nr |
        while read -r _ path; do
            name=${path##*/}
            if [[ $pattern == remote-* ]]; then
                remote_backup_name_ok "$name" && printf '%s\n' "$path"
            elif native_backup_name_ok "$name"; then
                printf '%s\n' "$path"
            fi
        done
}
read_rollback_target() {
    local root file target prefix=$2
    root=$1
    file=$root/$prefix-rollback
    [[ -f $file && ! -L $file ]] || return 0
    target=$(tr -d '\n' < "$file")
    [[ $target == "$root"/$prefix-* && -d $target && ! -L $target ]] || return 0
    printf '%s\n' "$target"
}
write_rollback_target() {
    local root=$1 prefix=$2 target=$3
    printf '%s\n' "$target" > "$root/$prefix-rollback.tmp"
    chmod 600 "$root/$prefix-rollback.tmp"
    mv -fT "$root/$prefix-rollback.tmp" "$root/$prefix-rollback"
}
count_deploy_backups() {
    local root n=0 path
    root=$(deploy_backup_root)
    [[ -d $root && ! -L $root ]] || { printf '0\n'; return; }
    while IFS= read -r path; do
        [[ -n $path ]] && n=$((n + 1))
    done < <(find "$root" -mindepth 1 -maxdepth 1 -type d \( -name 'remote-*' -o -name 'release-*' \) -print)
    printf '%s\n' "$n"
}
prune_named_backups() {
    local root=$1 pattern=$2 prefix=$3 keep target path i=0
    keep=$(backup_keep_count)
    target=$(read_rollback_target "$root" "$prefix" || true)
    while IFS= read -r path; do
        [[ -n $path ]] || continue
        if (( i < keep )) || [[ -n $target && $path == "$target" ]]; then
            i=$((i + 1))
            continue
        fi
        rm -rf -- "$path"
        i=$((i + 1))
    done < <(list_named_backups "$root" "$pattern")
}
prune_remote_backups() {
    prune_named_backups "$(deploy_backup_root)" 'remote-*' remote
}
report_root_disk_status() {
    local used avail backups
    read -r used avail < <(root_disk_stats)
    backups=$(count_deploy_backups)
    printf 'root_disk used=%s%% free_bytes=%s backups=%s\n' "$used" "$avail" "$backups"
}
operator_home() {
    local home
    if [[ -n ${SUDO_USER:-} && $SUDO_USER != root ]]; then
        home=$(getent passwd "$SUDO_USER" | cut -d: -f6)
        if [[ -n $home ]]; then
            printf '%s\n' "$home"
            return
        fi
    fi
    printf '%s\n' "${HOME:-/root}"
}
verified_release_tree() {
    local dir=$1
    [[ -d $dir && ! -L $dir && -f $dir/SHA256SUMS && -x $dir/install && -f $dir/remote.sh ]] || return 1
    [[ ! -e $dir/.git && ! -d $dir/native/installer ]] || return 1
    (cd "$dir" && sha256sum --check --quiet --status SHA256SUMS) || return 1
    (cd "$dir" && find . -type f ! -path ./SHA256SUMS -print | sed 's|^./||' | sort |
        diff -u - <(cut -c67- SHA256SUMS | sort) >/dev/null)
}
verified_archive() {
    local home=$1 name=$2 digest listed actual
    [[ -f $home/$name && ! -L $home/$name && -f $home/$name.sha256 && ! -L $home/$name.sha256 ]] || return 1
    read -r digest listed < "$home/$name.sha256" || return 1
    listed=${listed#\*}
    [[ $digest =~ ^[0-9a-f]{64}$ && $listed == "$name" ]] || return 1
    actual=$(sha256sum "$home/$name" | cut -d' ' -f1)
    [[ $actual == "$digest" ]]
}
cleanup_home_release_artifacts() {
    local home tarball staging
    home=$(operator_home)
    [[ -d $home && ! -L $home ]] || return 0
    shopt -s nullglob
    for tarball in "$home"/protonsync-native-linux-*.tar.gz "$home"/protonsync-suite-linux-*.tar.gz; do
        verified_archive "$home" "${tarball##*/}" || continue
        rm -f -- "$tarball" "$tarball.sha256"
    done
    staging=$home/protonsync-native
    if verified_release_tree "$staging"; then
        if [[ $(pwd -P) == "$(realpath "$staging")" ]]; then
            cd /
        fi
        rm -rf -- "$staging"
    fi
    shopt -u nullglob
}
remote_upgrade_pending() {
    printf '%s\n' "$(deploy_backup_root)/remote-upgrade-pending"
}
require_no_pending_remote_upgrade() {
    local pending
    pending=$(remote_upgrade_pending)
    [[ ! -e $pending ]] || die "Interrupted remote upgrade. Run remote.sh rollback before retrying."
}
mark_remote_upgrade_pending() {
    local pending
    pending=$(remote_upgrade_pending)
    printf '%s\n' "$1" > "$pending"
    chmod 600 "$pending"
}
clear_remote_upgrade_pending() {
    rm -f -- "$(remote_upgrade_pending)"
}
restore_remote_bin() {
    local backup=$1 name source
    for name in protonsync-blood protonsync-auth protonsync-dav-blood remote.sh; do
        [[ -f $backup/bin/$name && ! -L $backup/bin/$name ]] || return 1
        install -m755 "$backup/bin/$name" "$bin/$name.next"
        mv -fT "$bin/$name.next" "$bin/$name"
    done
    if [[ -d $backup/bin/licenses && ! -L $backup/bin/licenses ]]; then
        install -d -m755 "$bin/licenses"
        cp -a "$backup/bin/licenses/." "$bin/licenses/"
    fi
    if [[ -d $backup/bin/portal && ! -L $backup/bin/portal ]]; then
        install -d -m755 "$bin/portal"
        shopt -s nullglob
        for source in "$backup/bin/portal/"*; do
            [[ -f $source && ! -L $source ]] || continue
            name=${source##*/}
            install -m644 "$source" "$bin/portal/$name.next"
            mv -fT "$bin/portal/$name.next" "$bin/portal/$name"
        done
        shopt -u nullglob
    fi
}
migrate_legacy_remote_backups() {
    local root old stamp dest suffix
    root=$(deploy_backup_root)
    shopt -s nullglob
    for old in /opt/.protonsync-remote-previous.*; do
        [[ -d $old && ! -L $old && $(stat -c '%u' "$old") == 0 ]] || continue
        stamp=$(date -u -r "$old" +%Y%m%dT%H%M%SZ)
        suffix=${old##*.}
        dest=$root/remote-$stamp-legacy$suffix
        [[ -e $dest ]] && dest=$root/remote-$stamp-legacy${suffix}x
        mv -- "$old" "$dest"
        chmod 700 "$dest"
    done
    shopt -u nullglob
}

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
runtime_dir=/run/protonsync-remote
runtime_sign_cert=$runtime_dir/profile-sign.crt
runtime_sign_key=$runtime_dir/profile-sign.key
runtime_sign_extra=$runtime_sign_cert.extra
runtime_sign_gen=$runtime_dir/profile-sign.generation
runtime_sign_store=$runtime_dir/sign
runtime_sign_lock=$runtime_dir/profile-sign.lock
sign_warn_seconds=$((21 * 24 * 3600))
sign_member_changed=0
profile_sign_sources() {
    local cert key
    cert=${PROTONSYNC_PROFILE_SIGN_CERT:-$(optional_setting profile_sign_cert)}
    key=${PROTONSYNC_PROFILE_SIGN_KEY:-$(optional_setting profile_sign_key)}
    if [[ -z $cert && -z $key ]]; then return 1; fi
    [[ -n $cert && -n $key ]] || die "Configure both profile signing certificate and key"
    printf '%s\n%s\n' "$cert" "$key"
}
profile_sign_configured() { profile_sign_sources >/dev/null; }
ensure_profile_sign_group() {
    profile_sign_configured || return 0
    getent group "$sign_group" >/dev/null || groupadd --system "$sign_group"
}
profile_sign_digest() { sha256sum "$1" | cut -d' ' -f1; }
profile_sign_epoch() {
    local end
    end=$(openssl x509 -in "$1" -noout -enddate 2>/dev/null | sed 's/^notAfter=//') || return 1
    [[ -n $end ]] || return 1
    date -u -d "$end" +%s 2>/dev/null
}
profile_sign_dns_names() {
    local cert=$1
    {
        openssl x509 -in "$cert" -noout -ext subjectAltName 2>/dev/null |
            tr ',' '\n' | sed -n 's/^[[:space:]]*DNS://p'
        openssl x509 -in "$cert" -noout -subject -nameopt multiline 2>/dev/null |
            sed -n 's/^[[:space:]]*commonName[[:space:]]*=[[:space:]]*//p'
    } | tr 'A-Z' 'a-z' | sed '/^$/d' | sort -u
}
profile_sign_names_overlap() {
    local left=$1 right=$2 name
    [[ -n $left && -n $right ]] || return 1
    while IFS= read -r name; do
        [[ -n $name ]] || continue
        grep -Fxq "$name" <<< "$right" && return 0
    done <<< "$left"
    return 1
}
managed_profile_sign_copy() {
    [[ $1 == "$etc"/* && $2 == "$etc"/* ]]
}
caddy_certificate_roots() {
    local home
    printf '%s\n' /var/lib/caddy/.local/share/caddy/certificates
    home=$(getent passwd caddy 2>/dev/null | cut -d: -f6 || true)
    if [[ -n $home && $home != /var/lib/caddy ]]; then
        printf '%s\n' "$home/.local/share/caddy/certificates"
    fi
}
find_caddy_profile_sign_pair() {
    local cert=$1 names root candidate key cand_names best_cert= best_key= best_epoch=0 epoch
    names=$(profile_sign_dns_names "$cert")
    [[ -n $names ]] || return 1
    command -v find >/dev/null || return 1
    while IFS= read -r root; do
        [[ -d $root && ! -L $root ]] || continue
        while IFS= read -r -d '' candidate; do
            [[ -f $candidate && ! -L $candidate ]] || continue
            key=${candidate%.crt}.key
            validate_profile_sign_pair "$candidate" "$key" || continue
            cand_names=$(profile_sign_dns_names "$candidate")
            profile_sign_names_overlap "$names" "$cand_names" || continue
            epoch=$(profile_sign_epoch "$candidate") || continue
            if (( epoch > best_epoch )); then
                best_epoch=$epoch
                best_cert=$candidate
                best_key=$key
            fi
        done < <(find -P "$root" -type f -name '*.crt' -print0 2>/dev/null)
    done < <(caddy_certificate_roots)
    [[ -n $best_cert && -n $best_key ]] || return 1
    printf '%s\n%s\n' "$best_cert" "$best_key"
}
sync_managed_profile_sign_copies() {
    local src_cert=$1 src_key=$2 dst_cert=$3 dst_key=$4 cert_mode key_mode
    managed_profile_sign_copy "$dst_cert" "$dst_key" || return 0
    [[ -f $dst_cert && ! -L $dst_cert && -f $dst_key && ! -L $dst_key ]] || return 0
    [[ $(profile_sign_digest "$src_cert") == $(profile_sign_digest "$dst_cert") &&
       $(profile_sign_digest "$src_key") == $(profile_sign_digest "$dst_key") ]] && return 0
    cert_mode=$(stat -c %a "$dst_cert")
    key_mode=$(stat -c %a "$dst_key")
    install -m "$cert_mode" -o root -g root "$src_cert" "$dst_cert.tmp"
    install -m "$key_mode" -o root -g root "$src_key" "$dst_key.tmp"
    mv -fT "$dst_cert.tmp" "$dst_cert"
    mv -fT "$dst_key.tmp" "$dst_key"
}
resolve_profile_sign_pair() {
    local cert=$1 key=$2 discovered disc_cert disc_key conf_epoch=0 disc_epoch=0
    if managed_profile_sign_copy "$cert" "$key" && discovered=$(find_caddy_profile_sign_pair "$cert"); then
        disc_cert=${discovered%%$'\n'*}
        disc_key=${discovered#*$'\n'}
        disc_epoch=$(profile_sign_epoch "$disc_cert" || echo 0)
        if [[ -f $cert && ! -L $cert ]]; then
            conf_epoch=$(profile_sign_epoch "$cert" || echo 0)
        fi
        if (( disc_epoch > conf_epoch )) && validate_profile_sign_pair "$disc_cert" "$disc_key"; then
            printf '%s\n%s\n' "$disc_cert" "$disc_key"
            return 0
        fi
    fi
    printf '%s\n%s\n' "$cert" "$key"
}
validate_profile_sign_pair() {
    local cert=$1 key=$2 cert_pub key_pub
    [[ $cert == /* && $key == /* && $cert != *..* && $key != *..* ]] || return 1
    [[ -f $cert && ! -L $cert && -f $key && ! -L $key ]] || return 1
    command -v openssl >/dev/null || return 1
    openssl x509 -in "$cert" -noout -checkend 0 >/dev/null 2>&1 || return 1
    cert_pub=$(openssl x509 -in "$cert" -noout -pubkey 2>/dev/null | openssl pkey -pubin -outform DER 2>/dev/null | sha256sum | cut -d' ' -f1) || return 1
    key_pub=$(openssl pkey -in "$key" -pubout -outform DER 2>/dev/null | sha256sum | cut -d' ' -f1) || return 1
    [[ -n $cert_pub && $cert_pub == "$key_pub" ]]
}
profile_sign_seconds_left() {
    local end epoch
    end=$(openssl x509 -in "$1" -noout -enddate 2>/dev/null | sed 's/^notAfter=//') || return 1
    [[ -n $end ]] || return 1
    epoch=$(date -u -d "$end" +%s 2>/dev/null) || return 1
    printf '%s\n' "$((epoch - $(date +%s)))"
}
warn_profile_sign_expiry() {
    local cert=$1 left days
    [[ -f $cert && ! -L $cert ]] || return 0
    left=$(profile_sign_seconds_left "$cert") || return 0
    if (( left <= 0 )); then
        echo "Profile signing certificate has expired" >&2
    elif (( left < sign_warn_seconds )); then
        days=$(( (left + 86399) / 86400 ))
        echo "Profile signing certificate expires in ${days} days" >&2
    fi
}
remove_profile_sign_runtime() {
    rm -f "$runtime_sign_cert" "$runtime_sign_key" "$runtime_sign_extra" "$runtime_sign_gen" \
        "$runtime_sign_cert.tmp" "$runtime_sign_key.tmp" "$runtime_sign_extra.tmp" "$runtime_sign_gen.tmp"
    rm -rf "$runtime_sign_store"
}
current_profile_sign_generation() {
    local gen
    [[ -f $runtime_sign_gen && ! -L $runtime_sign_gen ]] || return 1
    gen=$(tr -d ' \n' < "$runtime_sign_gen")
    [[ $gen =~ ^[1-9][0-9]{0,8}$ ]] || return 1
    printf '%s\n' "$gen"
}
install_profile_sign_generation() {
    local cert=$1 key=$2 gen=$3 dest=$runtime_sign_store/$3
    install -d -m755 "$runtime_sign_store" "$dest"
    install -m644 -o root -g root "$cert" "$dest/profile-sign.crt.tmp"
    install -m640 -o root -g "$sign_group" "$key" "$dest/profile-sign.key.tmp"
    mv -fT "$dest/profile-sign.crt.tmp" "$dest/profile-sign.crt"
    mv -fT "$dest/profile-sign.key.tmp" "$dest/profile-sign.key"
    awk 'BEGIN{n=0} /BEGIN CERTIFICATE/{n++} n>1{print}' "$dest/profile-sign.crt" > "$dest/profile-sign.crt.extra.tmp"
    if [[ -s $dest/profile-sign.crt.extra.tmp ]]; then
        chmod 644 "$dest/profile-sign.crt.extra.tmp"
        mv -fT "$dest/profile-sign.crt.extra.tmp" "$dest/profile-sign.crt.extra"
    else
        rm -f "$dest/profile-sign.crt.extra.tmp" "$dest/profile-sign.crt.extra"
    fi
}
publish_profile_sign_legacy() {
    local gen=$1
    install -m644 -o root -g root "$runtime_sign_store/$gen/profile-sign.crt" "$runtime_sign_cert.tmp"
    install -m640 -o root -g "$sign_group" "$runtime_sign_store/$gen/profile-sign.key" "$runtime_sign_key.tmp"
    mv -fT "$runtime_sign_cert.tmp" "$runtime_sign_cert"
    mv -fT "$runtime_sign_key.tmp" "$runtime_sign_key"
    if [[ -f $runtime_sign_store/$gen/profile-sign.crt.extra && ! -L $runtime_sign_store/$gen/profile-sign.crt.extra ]]; then
        install -m644 -o root -g root "$runtime_sign_store/$gen/profile-sign.crt.extra" "$runtime_sign_extra.tmp"
        mv -fT "$runtime_sign_extra.tmp" "$runtime_sign_extra"
    else
        rm -f "$runtime_sign_extra" "$runtime_sign_extra.tmp"
    fi
}
prune_profile_sign_generations() {
    local keep=$1 dir name
    [[ -d $runtime_sign_store && ! -L $runtime_sign_store ]] || return 0
    for dir in "$runtime_sign_store"/*; do
        [[ -d $dir && ! -L $dir ]] || continue
        name=${dir##*/}
        [[ $name =~ ^[1-9][0-9]{0,8}$ ]] || continue
        if (( name + 2 < keep )); then rm -rf "$dir"; fi
    done
}
refresh_profile_sign() {
    local mode=${1:-refresh} sources cert key current next resolved
    if ! sources=$(profile_sign_sources); then
        if [[ $mode == startup ]]; then remove_profile_sign_runtime; fi
        return 0
    fi
    cert=${sources%%$'\n'*}
    key=${sources#*$'\n'}
    [[ $cert == /* && $key == /* && $cert != *..* && $key != *..* ]] || {
        [[ $mode == startup ]] && die "Invalid profile signing paths"
        echo "Profile signing refresh skipped: certificate or key is invalid" >&2
        return 0
    }
    if [[ ! -d $runtime_dir ]]; then
        [[ $mode == startup ]] && die "Missing runtime directory"
        return 0
    fi
    command -v openssl >/dev/null || {
        [[ $mode == startup ]] && die "Install openssl to sign iPhone profiles"
        echo "Profile signing refresh skipped: openssl is unavailable" >&2
        return 0
    }
    ensure_profile_sign_group
    exec 8>"$runtime_sign_lock"
    flock -w 30 8
    resolved=$(resolve_profile_sign_pair "$cert" "$key")
    if [[ $resolved != "$cert"$'\n'"$key" ]]; then
        sync_managed_profile_sign_copies "${resolved%%$'\n'*}" "${resolved#*$'\n'}" "$cert" "$key"
        cert=${resolved%%$'\n'*}
        key=${resolved#*$'\n'}
    fi
    if ! validate_profile_sign_pair "$cert" "$key"; then
        if [[ $mode == startup ]] && [[ ! -f $runtime_sign_cert || -L $runtime_sign_cert ]]; then
            exec 8>&-
            die "Profile signing certificate or key is invalid"
        fi
        echo "Profile signing refresh skipped: certificate or key is invalid" >&2
        warn_profile_sign_expiry "$runtime_sign_cert"
        exec 8>&-
        return 0
    fi
    if [[ -f $runtime_sign_cert && -f $runtime_sign_key && ! -L $runtime_sign_cert && ! -L $runtime_sign_key ]] &&
        [[ $(profile_sign_digest "$cert") == $(profile_sign_digest "$runtime_sign_cert") ]] &&
        [[ $(profile_sign_digest "$key") == $(profile_sign_digest "$runtime_sign_key") ]]; then
        warn_profile_sign_expiry "$runtime_sign_cert"
        exec 8>&-
        return 0
    fi
    current=$(current_profile_sign_generation || true)
    [[ $current =~ ^[1-9][0-9]{0,8}$ ]] || current=0
    next=$((current + 1))
    install_profile_sign_generation "$cert" "$key" "$next"
    printf '%s\n' "$next" > "$runtime_sign_gen.tmp"
    chmod 644 "$runtime_sign_gen.tmp"
    mv -fT "$runtime_sign_gen.tmp" "$runtime_sign_gen"
    publish_profile_sign_legacy "$next"
    prune_profile_sign_generations "$next"
    warn_profile_sign_expiry "$runtime_sign_cert"
    exec 8>&-
}
sync_profile_sign() { refresh_profile_sign startup; }
allow_profile_sign() {
    local owner=$1
    sign_member_changed=0
    getent group "$sign_group" >/dev/null || return 0
    if ! id -nG "$owner" | grep -qw "$sign_group"; then
        usermod -aG "$sign_group" "$owner"
        sign_member_changed=1
    fi
}
reconcile_profile_sign_members() {
    local restart=${1:-} record label owner
    profile_sign_configured || return 0
    ensure_profile_sign_group
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        [[ $label =~ ^family-[0-9a-f]{16}$ ]] || continue
        owner=pso-$label
        id "$owner" >/dev/null 2>&1 || continue
        allow_profile_sign "$owner"
        if (( sign_member_changed )) && [[ $restart == restart ]] &&
            systemctl is-active --quiet "psjoin-$label.service"; then
            systemctl try-restart "psjoin-$label.service"
        fi
    done
}
restart_profile_sign_joins() {
    local record label
    profile_sign_configured || return 0
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        [[ $label =~ ^family-[0-9a-f]{16}$ ]] || continue
        if systemctl is-active --quiet "psjoin-$label.service"; then
            systemctl try-restart "psjoin-$label.service"
        fi
    done
}
append_profile_sign_env() {
    [[ -f $runtime_sign_cert && -f $runtime_sign_key ]] || return 0
    printf 'PROTONSYNC_PROFILE_SIGN_CERT=%s\nPROTONSYNC_PROFILE_SIGN_KEY=%s\n' "$runtime_sign_cert" "$runtime_sign_key"
}
report_profile_sign_status() {
    local left end state
    if [[ -z ${config:-} && -f $etc/remote.yaml ]]; then
        load_config "$etc/remote.yaml"
    fi
    if [[ -z ${config:-} ]] || ! profile_sign_configured; then
        echo "profile_sign=off"
        return 0
    fi
    if [[ ! -f $runtime_sign_cert || -L $runtime_sign_cert || ! -f $runtime_sign_key || -L $runtime_sign_key ]]; then
        echo "profile_sign=unavailable"
        return 0
    fi
    left=$(profile_sign_seconds_left "$runtime_sign_cert" || true)
    end=$(openssl x509 -in "$runtime_sign_cert" -noout -enddate 2>/dev/null | sed 's/^notAfter=//')
    if [[ -z $left || -z $end ]]; then
        echo "profile_sign=unavailable"
        return 0
    fi
    if (( left <= 0 )); then state=expired
    elif (( left < sign_warn_seconds )); then state=expiring
    else state=ready
    fi
    printf 'profile_sign=%s expires=%s\n' "$state" "$end"
    warn_profile_sign_expiry "$runtime_sign_cert"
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
    @davReads method PROPFIND REPORT
    encode @davReads zstd gzip {
        match {
            header Content-Type application/xml*
        }
    }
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
# Stable Base64 prefix of "username:" so Caddy can route Basic Auth without
# decoding the password. Remainder 1 keeps one Base64 character; remainder 2
# keeps two. GNU base64 -w0 avoids wrapped prefixes for long addresses.
dav_basic_prefix() {
    local user=$1 raw n r full encoded extra leftover
    [[ -n $user && ${#user} -le 254 && $user != *[$'\n\r\t :']* ]] || return 1
    raw="${user}:"
    n=${#raw}
    r=$((n % 3))
    full=$((n - r))
    if (( r == 0 )); then
        printf '%s' "$raw" | base64 -w0
        return
    fi
    encoded=""
    if (( full > 0 )); then
        encoded=$(printf '%s' "${raw:0:full}" | base64 -w0)
    fi
    leftover=${raw:full}
    if (( r == 1 )); then
        extra=$(printf '%s\0\0' "$leftover" | base64 -w0)
        printf '%s' "${encoded}${extra:0:1}"
    else
        extra=$(printf '%s\0' "$leftover" | base64 -w0)
        printf '%s' "${encoded}${extra:0:2}"
    fi
}
dav_route_address() {
    local address=$1
    [[ $address =~ ^[a-z0-9._+-]+@[a-z0-9.-]+$ && ${#address} -le 254 ]] || return 1
    [[ $address != .* && $address != *. && $address != *@.* && $address != *..* ]] || return 1
}
family_routes_loaded=0
family_routes=""
load_family_routes() {
    local list
    if (( family_routes_loaded )); then return 0; fi
    family_routes_loaded=1
    family_routes=""
    [[ -x $bin/protonsync-auth ]] || return 0
    list=$(timeout 15s runuser -u psr-family -- env -i PROTONSYNC_DAV_FAMILY_DIR="$base/receiver" \
        "$bin/protonsync-auth" --family-routes 2>/dev/null | head -c 8193) || return 0
    [[ ${#list} -le 8192 ]] || return 0
    family_routes=$(jq -ers 'if length==1 and (.[0]|type=="array" and length<=16 and
        all(.[]; type=="string" and test("\\Afamily-[0-9a-f]{16}[|][a-z0-9._+-]+@[a-z0-9.-]+\\z"))) then .[0]|join("\n") else empty end' <<<"$list" 2>/dev/null || true)
}
dav_member_address() {
    local label=$1 line address
    load_family_routes
    while IFS= read -r line; do
        [[ $line == "$label|"* ]] || continue
        address=${line#*|}
        dav_route_address "$address" || return 1
        [[ $label == "family-$(printf %s "$address" | sha256sum | cut -c1-16)" ]] || return 1
        printf '%s' "$address"
        return 0
    done <<<"$family_routes"
    return 1
}
# These two listeners share only the individual owner's security boundary.
# Neither the agent nor another account can open either Unix socket.
member_units() {
    local label=$1 uid=$2 start=${3:-start} owner=pso-$1 home=/home/pso-$1 fp role name prefix address email_prefix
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
        if [[ $role == dav ]]; then
            # Phone poll bursts must not fail the listener and drop the path
            # while enrollment is still pending.
            sed -i '/^Backlog=8$/a TriggerLimitIntervalSec=0' "$units/$name.socket"
        fi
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
StandardError=journal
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
Environment=PROTONSYNC_DAV_CONFIG_DIR=$home/.local/share/protonsync-auth PROTONSYNC_DAV_ACTIVATED=1 PROTONSYNC_DAV_FAMILY=1
ExecStart=$bin/protonsync-dav-blood
UNIT
            # Route the legacy family-<hash> login and the member email.
            # Only the selected DAV service verifies the entire Basic header.
            prefix=$(dav_basic_prefix "$label") || die "Invalid DAV login"
            [[ $prefix =~ ^[A-Za-z0-9+/=]+$ ]] || die "Invalid DAV route prefix"
            email_prefix=""
            if address=$(dav_member_address "$label"); then
                email_prefix=$(dav_basic_prefix "$address") || die "Invalid DAV email login"
                [[ $email_prefix =~ ^[A-Za-z0-9+/=]+$ ]] || die "Invalid DAV email prefix"
            fi
            cat > "$etc/dav/$label.caddy.tmp" <<CADDY
@$name {
    header Authorization "Basic $prefix*"
$(if [[ -n $email_prefix ]]; then printf '    header Authorization "Basic %s*"\n' "$email_prefix"; fi)
}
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
    systemctl enable "psjoin-$label.socket" "psdav-$label.socket"
    if [[ $start == start ]]; then
        systemctl start "psjoin-$label.socket" "psdav-$label.socket"
    fi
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
    refresh_profile_sign refresh
    reconcile_profile_sign_members restart
    list=$(timeout 15s runuser -u psr-family -- env -i PROTONSYNC_DAV_FAMILY_DIR="$base/receiver" \
        "$bin/protonsync-auth" --family-tickets | head -c 2049)
    [[ ${#list} -le 2048 ]] || die "Oversize queue"
    list=$(jq -ers 'if length==1 and (.[0]|type=="array" and length<=16 and
        all(.[]; type=="string" and test("\\Afamily-[0-9a-f]{16}[|][a-f0-9]{64}[|][0-9]{10}\\z"))) then .[0]|join("\n") else error("invalid queue") end' <<<"$list")
    while IFS="|" read -r label pin expires; do
        if [[ -n $label ]]; then provision "$label" "$pin" "$expires"; fi
    done <<<"$list"
    recover_members
    if [[ -f $etc/reload ]]; then
        caddy validate --config /etc/caddy/Caddyfile >/dev/null
        systemctl reload caddy
        rm "$etc/reload"
    fi
}
# The DAV site imports this managed file. Installing compression here
# reaches existing sites without rewriting the administrator's Caddyfile.
# A distinct matcher keeps the previously documented manual block compatible.
write_dav_initial() {
    local target="$etc/dav/initial.caddy" staged
    [[ -d $etc/dav && ! -L $etc/dav && ! -L $target && ( ! -e $target || -f $target ) ]] ||
        die "Unexpected DAV proxy layout"
    staged=$(mktemp "$etc/dav/.initial.XXXXXXXX")
    cat > "$staged" <<'CADDY'
# Fallback stays in the parent DAV site
@protonsyncDAVReads method PROPFIND REPORT
encode @protonsyncDAVReads zstd gzip {
    match {
        header Content-Type application/xml*
    }
}
CADDY
    if [[ -f $target ]] && cmp -s "$staged" "$target"; then
        rm -f "$staged"
        return
    fi
    chmod 644 "$staged"
    mv -fT "$staged" "$target"
}
# Upgrade only the remote extension. Local MCP, the phone gateway and all
# account state are separate. Never run an installed script as a package.
upgrade() {
    local backup name label record source previous root stamp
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
    require_no_pending_remote_upgrade
    previous=$(sha256sum "$bin/remote.sh" | cut -d' ' -f1)
    if [[ $previous != 983152f7cad8fc70481bd07e035638c5ed4219ef8ceda1cc87b6de3a186fa67b &&
          ! -f $bin/portal/index-join.html ]]; then
        die "Unknown remote installer. Check the installed version."
    fi
    if cmp -s remote.sh "$bin/remote.sh" && cmp -s libexec/protonsync-auth "$bin/protonsync-auth" &&
        cmp -s libexec/protonsync-blood "$bin/protonsync-blood" && cmp -s libexec/protonsync-dav-blood "$bin/protonsync-dav-blood" &&
        [[ -d $bin/licenses ]] && diff -qr licenses "$bin/licenses" >/dev/null &&
        diff -qr -x connect.txt portal "$bin/portal" >/dev/null && [[ -s $bin/portal/connect.txt ]]; then
        recover_members
        migrate_member_units
        recover_members
        install -d -m755 "$etc/dav"
        write_dav_initial
        caddy validate --config /etc/caddy/Caddyfile >/dev/null
        systemctl reload caddy
        status
        cleanup_home_release_artifacts
        return
    fi
    preflight_upgrade_space
    ensure_deploy_backup_root
    migrate_legacy_remote_backups
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    root=$(deploy_backup_root)
    stamp=$(date -u +%Y%m%dT%H%M%SZ)
    backup=$(mktemp -d "$root/remote-${stamp}-XXXXXXXX")
    chmod 700 "$backup"
    printf 'Remote executable and proxy snapshot: %s\n' "$backup"
    cp -a "$bin" "$backup/bin"
    cp -a "$etc/auth" "$backup/auth"
    if [[ -f $etc/dav/initial.caddy && ! -L $etc/dav/initial.caddy ]]; then
        cp -a "$etc/dav/initial.caddy" "$backup/dav-initial.caddy"
    else
        : > "$backup/dav-initial.absent"
    fi
    write_rollback_target "$root" remote "$backup"
    mark_remote_upgrade_pending "$backup"
    if [[ -f $units/psr-sync.path ]]; then
        systemctl stop psr-sync.path
    fi
    systemctl stop psr-sync.timer psr-sync.service psr-family.service
    if [[ -f $units/psr-welcome.socket ]]; then
        systemctl disable --now psr-welcome.socket
    fi
    install -d -m755 "$etc/dav" "$bin/portal"
    write_dav_initial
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
    reconcile_profile_sign_members restart
    write_units
    systemctl daemon-reload
    systemctl start psr-family.service
    migrate_member_units
    recover_members
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    systemctl reload caddy
    systemctl enable --now psr-sync.path
    systemctl start psr-sync.timer
    prune_remote_backups
    clear_remote_upgrade_pending
    status
    cleanup_home_release_artifacts
}
rollback_remote() {
    local backup root
    for root in "$bin" "$etc" "$etc/auth"; do
        [[ -d $root && ! -L $root && $(stat -c %u "$root") == 0 ]] || die "Unexpected remote layout"
    done
    [[ -x $bin/remote.sh && -f $etc/remote.yaml ]] || die "Missing managed remote installation"
    load_config "$etc/remote.yaml"
    ensure_deploy_backup_root
    backup=$(read_rollback_target "$(deploy_backup_root)" remote || true)
    [[ -n $backup && -d $backup/bin && ! -L $backup/bin && -d $backup/auth && ! -L $backup/auth ]] ||
        die "No designated remote rollback snapshot"
    if [[ -f $units/psr-sync.path ]]; then
        systemctl stop psr-sync.path
    fi
    systemctl stop psr-sync.timer psr-sync.service psr-family.service
    # Restore only managed executables and proxy snippets. Leave YAML, member
    # homes, credentials, pairings and receiver state untouched.
    # Rename staged copies so a still-running member process cannot make the
    # replacement fail with ETXTBSY and leave the stopped services down.
    if ! restore_remote_bin "$backup"; then
        systemctl start psr-family.service || true
        systemctl enable --now psr-sync.path || true
        systemctl start psr-sync.timer || true
        die "Rollback could not restore managed executables"
    fi
    find "$etc/auth" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +
    cp -a "$backup/auth/." "$etc/auth/"
    # Restore the managed DAV compression snippet captured with the snapshot.
    # Snapshots taken before the snippet was captured leave it unchanged.
    if [[ -f $backup/dav-initial.caddy && ! -L $backup/dav-initial.caddy && -d $etc/dav && ! -L $etc/dav ]]; then
        install -m644 "$backup/dav-initial.caddy" "$etc/dav/initial.caddy.next"
        mv -fT "$etc/dav/initial.caddy.next" "$etc/dav/initial.caddy"
    elif [[ -f $backup/dav-initial.absent && ! -L $etc/dav/initial.caddy ]]; then
        rm -f -- "$etc/dav/initial.caddy"
    fi
    systemctl restart psr-config.service
    reconcile_profile_sign_members restart
    write_units
    systemctl daemon-reload
    systemctl start psr-family.service
    migrate_member_units
    recover_members
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    systemctl reload caddy
    systemctl enable --now psr-sync.path
    systemctl start psr-sync.timer
    prune_remote_backups
    clear_remote_upgrade_pending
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
    write_dav_initial
    write_units
    systemctl daemon-reload
    systemctl enable --now psr-config.service psr-family.service psr-sync.timer psr-sync.path
    systemctl is-active psr-family.service psr-sync.timer psr-sync.path psr-config.service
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
    reconcile_profile_sign_members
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
    cat > "$units/psr-sync.path" <<UNIT
[Unit]
Requires=psr-config.service
After=psr-config.service
[Path]
PathModified=$base/receiver/.tickets
Unit=psr-sync.service
[Install]
WantedBy=multi-user.target
UNIT
}
apply() {
    local record label
    load_config "$etc/remote.yaml"
    require_key
    write_units
    systemctl daemon-reload
    ensure_profile_sign_group
    reconcile_profile_sign_members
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
    reconcile_profile_sign_members
    restart_profile_sign_joins
    systemctl start psr-family.service
    systemctl restart psr-sync.timer
    systemctl enable --now psr-sync.path
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        systemctl restart "psr-${record##*/}.socket"
    done
    recover_members
    if [[ -d $etc/dav ]]; then write_dav_initial; fi
    caddy validate --config /etc/caddy/Caddyfile >/dev/null
    systemctl reload caddy
}
unit_state() {
    local state
    state=$(systemctl is-active "$1" 2>/dev/null || true)
    [[ -n $state ]] || state=unknown
    printf '%s' "$state"
}
enrollment_state() {
    local home=$1 mode uid size
    if [[ -L $home || ( -e $home && ! -d $home ) ]]; then
        printf 'invalid'
        return
    fi
    if [[ ! -e $home && ! -L $home ]]; then
        printf 'pending'
        return
    fi
    [[ $(stat -c '%a' "$home") == 700 ]] || { printf 'invalid'; return; }
    uid=$(stat -c '%u' "$home")
    if [[ -L $home/config.json || ( -e $home/config.json && ! -f $home/config.json ) ]]; then
        printf 'invalid'
        return
    fi
    if [[ ! -e $home/config.json ]]; then
        printf 'pending'
        return
    fi
    mode=$(stat -c '%a' "$home/config.json")
    size=$(stat -c '%s' "$home/config.json")
    if [[ $mode != 600 && $mode != 400 ]] || [[ $(stat -c '%u' "$home/config.json") != "$uid" ]] ||
       [[ $(stat -c '%h' "$home/config.json") != 1 ]] || (( size < 1 || size > 65536 )); then
        printf 'invalid'
        return
    fi
    jq -e 'type=="object"' "$home/config.json" >/dev/null 2>&1 || { printf 'invalid'; return; }
    printf 'ready'
}
recover_socket() {
    local socket=$1 service=${1%.socket}.service
    if systemctl is-failed --quiet "$socket" || systemctl is-failed --quiet "$service"; then
        systemctl reset-failed "$socket" "$service" >/dev/null 2>&1 || true
        if ! systemctl is-active --quiet "$socket"; then
            systemctl start "$socket" >/dev/null 2>&1 || true
        fi
    fi
}
recover_member() {
    local label=$1
    recover_socket "psdav-$label.socket"
    recover_socket "psjoin-$label.socket"
}
recover_members() {
    local record label
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        [[ $label =~ ^family-[0-9a-f]{16}$ ]] || die "Invalid label"
        [[ -f $etc/users/pso-$label.fp ]] || continue
        recover_member "$label"
    done
}
migrate_member_units() {
    local record label
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        [[ $label =~ ^family-[0-9a-f]{16}$ ]] || die "Invalid label"
        [[ -f $etc/users/pso-$label.fp ]] || continue
        member_units "$label" "$(id -u "pso-$label")" nostart
    done
}
status() {
    systemctl is-active psr-family.service psr-sync.timer psr-sync.path psr-config.service
    local record label home
    for record in "$etc"/ready/family-*; do
        [[ -f $record ]] || continue
        label=${record##*/}
        home=/home/pso-$label/.local/share/protonsync-auth
        printf '%s owner=pso-%s worker_uid=%s adapter=%s dav_socket=%s dav_service=%s join_socket=%s join_service=%s enrollment=%s\n' \
            "$label" "$label" "$(id -u "psr-$label")" "$(unit_state "pso-$label.service")" \
            "$(unit_state "psdav-$label.socket")" "$(unit_state "psdav-$label.service")" \
            "$(unit_state "psjoin-$label.socket")" "$(unit_state "psjoin-$label.service")" \
            "$(enrollment_state "$home")"
    done
    report_profile_sign_status
    report_root_disk_status
}
reissue_member() {
    local address=$1 device=$2 label owner home auth out
    load_config "$etc/remote.yaml"
    require_key
    dav_route_address "$address" || die "Invalid member address"
    [[ $device == iphone || $device == android ]] || die "Device must be iphone or android"
    label="family-$(printf %s "$address" | sha256sum | cut -c1-16)"
    owner=pso-$label
    home=/home/$owner/.local/share/protonsync-auth
    [[ -f $etc/ready/$label && -d $home && ! -L $home ]] || die "Member is not enrolled"
    [[ $(enrollment_state "$home") == ready ]] || die "Member enrollment is not ready"
    auth=$(setting auth_host)
    out=$(runuser -u "$owner" -- env -i PATH=/usr/bin:/bin HOME="/home/$owner" \
        PROTONSYNC_AUTH_DIR="$home" PROTONSYNC_AUTH_HOST="$auth" \
        "$bin/protonsync-auth" --family-reissue "$address" "$device") ||
        die "Could not create a reissue link"
    printf '%s\n' "$out"
    printf '%s\n' "Deliver this URL privately to the member. It works once, expires in 15 minutes, and still requires Proton sign-in and confirmation before the $device password is replaced. An old invitation cannot recover credentials."
}

pair_device() {
    local label=$1 device=$2 kind=$3 owner home address dav
    [[ $label =~ ^family-[0-9a-f]{16}$ ]] || die "Invalid member label"
    [[ $device =~ ^[a-z][a-z0-9_-]{0,47}$ ]] || die "Invalid device label"
    [[ $kind == --android || $kind == --iphone ]] || die "Choose --android or --iphone"
    owner=pso-$label
    home=/home/$owner/.local/share/protonsync-auth
    [[ $(enrollment_state "$home") == ready ]] || die "Member is not enrolled"
    address=$(dav_member_address "$label") || die "Member address is unavailable"
    dav=https://$(setting dav_host)
    [[ -x $bin/protonsync-dav-blood ]] || die "Missing DAV gateway"
    # Secrets are written only to the administrator terminal. Do not capture
    # this command, log its output or pass the password on the command line.
    runuser -u "$owner" -- env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME="/home/$owner" \
        PROTONSYNC_DAV_CONFIG_DIR="$home" \
        "$bin/protonsync-dav-blood" add-device "$device" --url "$dav" --account "$address" "$kind" ||
        die "Device pairing failed"
}
remote_main() {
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
        rollback) rollback_remote ;;
        install) setup "${2:-}" ;;
        reconcile) load_config "$etc/remote.yaml"; require_key; reconcile ;;
        apply) apply ;;
        status) status ;;
        reissue) reissue_member "${2:-}" "${3:-}" ;;
        pair-device) load_config "$etc/remote.yaml"; pair_device "${2:-}" "${3:-}" "${4:---android}" ;;
        *) die "Usage: remote.sh install FILE.yaml | upgrade | rollback | check FILE.yaml | render TARGET FILE.yaml | apply | status | reconcile | reissue ADDRESS DEVICE | pair-device LABEL DEVICE [--android|--iphone]" ;;
    esac
}
if [[ ${BASH_SOURCE[0]-} == "$0" ]]; then
    remote_main "$@"
fi
