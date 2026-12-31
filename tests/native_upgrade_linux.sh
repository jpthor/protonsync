#!/bin/bash
# Run only after the fresh or migration test in a disposable systemd guest.
# Does not activate units, log in, use real policy data or perform a network operation.
set -euo pipefail
[[ $EUID == 0 && ${1:-} == --disposable-guest && $# == 2 ]] || exit 2
cd "$2"
base=/opt/protonsync-native
admin=$base/install
family=/etc/systemd/user/protonsync-auth@.service
[[ -x $admin && -x ./install && ! -e $base/pending-release && ! -e /run/protonsync.sock ]]
marker=$(cat "$base/installation")
uid=${marker% *}
name=${marker#* }
[[ $uid =~ ^[1-9][0-9]*$ && ( $name == protonsync || $name == protonsync-native ) ]]
[[ ! -e /etc/$name/config.json.previous ]]
# Independently preserve all synthetic policy and installation metadata.
state() {
    sha256sum "$base/installation"
    if [[ -e /etc/$name/config.json ]]; then sha256sum "/etc/$name/config.json"; fi
    if [[ $name == protonsync-native ]]; then
        sha256sum /etc/protonsync/config.json /usr/local/bin/protonsync-mcp /etc/systemd/system/protonsync{.socket,@.service}
    fi
}
before=$(state)
deny() {
    if "$@"; then echo "Unexpected success on $1 $2" >&2; exit 1; fi
}
deny "$admin" --rollback-upgrade
deny "$admin" --commit-upgrade
# Simulate the older deployment that lacked the per-label service. Distinguish
# prior binaries and units from this release even when rebuilding the same source.
temp=$(mktemp -d)
if [[ -f $family ]]; then mv "$family" "$temp/prior-family"; fi
if [[ -f $base/libexec/protonsync-tools ]]; then mv "$base/libexec/protonsync-tools" "$temp/prior-tools"; fi
printf '\n# synthetic previous release\n' >>/etc/systemd/user/protonsync-auth.service
printf 'old release' >>"$base/libexec/protonsync-blood"
previous() {
    sha256sum "$admin" "$base"/libexec/* "/etc/systemd/system/$name"{.socket,@.service} /etc/systemd/user/protonsync-auth.service
}
prior=$(previous)
# Refuse a substituted path, including a dangling link.
ln -s "$temp/absent" "$family"
deny ./install --upgrade
unlink "$family"
[[ $(previous) == "$prior" && ! -e $base/pending-release && ! -e $temp/absent ]]
./install --upgrade
[[ -f $base/pending-release && $(stat -c '%a:%U' "$base/pending-release") == 600:root ]]
[[ $(stat -c '%a:%U' /var/backups/protonsync) == 700:root ]]
pending_snapshot=$(awk '{print $3}' "$base/pending-release")
[[ $pending_snapshot == /var/backups/protonsync/release-* && -d $pending_snapshot && $(stat -c '%a:%U' "$pending_snapshot") == 700:root ]]
[[ $(state) == "$before" ]]
grep -Fxq "ConditionUser=$uid" "$family"
grep -Fxq "LoadCredential=config.json:/etc/$name/config.json" "/etc/systemd/system/$name@.service"
cmp libexec/protonsync-blood "$base/libexec/protonsync-blood"
cmp libexec/protonsync-tools "$base/libexec/protonsync-tools"
deny ./install --upgrade
# Refuse to erase an intervening administrator edit on rollback.
cp "$family" "$temp/staged"
echo '# changed during review' >> "$family"
deny "$admin" --rollback-upgrade
deny "$admin" --commit-upgrade
cp "$temp/staged" "$family"
"$admin" --rollback-upgrade
[[ ! -e $family && ! -e $base/libexec/protonsync-tools && ! -e $base/pending-release && $(previous) == "$prior" && $(state) == "$before" ]]
./install --upgrade
"$admin" --commit-upgrade
[[ ! -e $base/pending-release && $(state) == "$before" ]]
deny "$admin" --rollback-upgrade
native_backups=$(find /var/backups/protonsync -mindepth 1 -maxdepth 1 -type d -name 'release-*' | wc -l)
(( native_backups >= 1 && native_backups <= 3 ))
# systemd provides its own activation and credential delivery. The standalone
# supervisor is installed only by --migrate-container.
for binary in libexec/*; do
    if [[ $binary == libexec/protonsync-container ]]; then
        [[ ! -e $base/$binary && ! -L $base/$binary ]]
    else
        cmp "$binary" "$base/$binary"
    fi
done
systemd-analyze verify "/etc/systemd/system/$name"{.socket,@.service}
if systemctl is-active --quiet "$name.socket"; then exit 1; fi
echo 'Native upgrade, owner restrictions, configuration preservation, rollback and commit passed.'
