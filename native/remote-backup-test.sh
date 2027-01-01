#!/bin/bash
# Retention order and upgrade preflight checks. No services, accounts or mail.
set -euo pipefail
export LC_ALL=C
cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=remote.sh
source ./remote.sh

fail() { echo "$*" >&2; exit 1; }

export PROTONSYNC_BACKUP_DIR=$tmp/backups
mkdir -m700 "$PROTONSYNC_BACKUP_DIR"

make_backup() {
    local name=$1 stamp=$2
    mkdir -m700 "$PROTONSYNC_BACKUP_DIR/$name"
    touch -d "$stamp" "$PROTONSYNC_BACKUP_DIR/$name"
}

# Newest first: e d c b a. Default keep is 3, so a and b would drop unless protected.
make_backup remote-20260101T000001Z-aaaaaaaa '2026-01-01 00:00:01 UTC'
make_backup remote-20260101T000002Z-bbbbbbbb '2026-01-01 00:00:02 UTC'
make_backup remote-20260101T000003Z-cccccccc '2026-01-01 00:00:03 UTC'
make_backup remote-20260101T000004Z-dddddddd '2026-01-01 00:00:04 UTC'
make_backup remote-20260101T000005Z-eeeeeeee '2026-01-01 00:00:05 UTC'
write_rollback_target "$PROTONSYNC_BACKUP_DIR" remote "$PROTONSYNC_BACKUP_DIR/remote-20260101T000001Z-aaaaaaaa"
prune_remote_backups
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000005Z-eeeeeeee ]] || fail 'newest backup missing'
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000004Z-dddddddd ]] || fail 'second backup missing'
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000003Z-cccccccc ]] || fail 'third backup missing'
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000001Z-aaaaaaaa ]] || fail 'rollback target was pruned'
[[ ! -e $PROTONSYNC_BACKUP_DIR/remote-20260101T000002Z-bbbbbbbb ]] || fail 'unprotected older backup remained'
[[ $(read_rollback_target "$PROTONSYNC_BACKUP_DIR" remote) == "$PROTONSYNC_BACKUP_DIR/remote-20260101T000001Z-aaaaaaaa" ]]

# When the rollback target is already among the newest N, keep exactly N.
rm -rf "$PROTONSYNC_BACKUP_DIR"
mkdir -m700 "$PROTONSYNC_BACKUP_DIR"
make_backup remote-20260101T000001Z-aaaaaaaa '2026-01-01 00:00:01 UTC'
make_backup remote-20260101T000002Z-bbbbbbbb '2026-01-01 00:00:02 UTC'
make_backup remote-20260101T000003Z-cccccccc '2026-01-01 00:00:03 UTC'
make_backup remote-20260101T000004Z-dddddddd '2026-01-01 00:00:04 UTC'
make_backup remote-20260101T000005Z-eeeeeeee '2026-01-01 00:00:05 UTC'
write_rollback_target "$PROTONSYNC_BACKUP_DIR" remote "$PROTONSYNC_BACKUP_DIR/remote-20260101T000005Z-eeeeeeee"
PROTONSYNC_BACKUP_KEEP=3 prune_remote_backups
[[ ! -e $PROTONSYNC_BACKUP_DIR/remote-20260101T000001Z-aaaaaaaa ]] || fail 'oldest backup remained'
[[ ! -e $PROTONSYNC_BACKUP_DIR/remote-20260101T000002Z-bbbbbbbb ]] || fail 'second oldest backup remained'
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000003Z-cccccccc ]]
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000004Z-dddddddd ]]
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000005Z-eeeeeeee ]]

# Configurable keep count.
PROTONSYNC_BACKUP_KEEP=2 prune_remote_backups
[[ ! -e $PROTONSYNC_BACKUP_DIR/remote-20260101T000003Z-cccccccc ]] || fail 'keep=2 left a third backup'
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000004Z-dddddddd ]]
[[ -d $PROTONSYNC_BACKUP_DIR/remote-20260101T000005Z-eeeeeeee ]]

[[ $(backup_keep_count) == 3 ]]
[[ $(PROTONSYNC_BACKUP_KEEP=4 backup_keep_count) == 4 ]]
[[ $(PROTONSYNC_BACKUP_KEEP=0 backup_keep_count) == 3 ]]
[[ $(PROTONSYNC_BACKUP_KEEP=03 backup_keep_count) == 3 ]]

# Preflight refuses low free space or high usage, and accepts the boundary.
root_disk_stats() { printf '85 1073741824\n'; }
preflight_upgrade_space
root_disk_stats() { printf '10 2147483648\n'; }
preflight_upgrade_space
root_disk_stats() { printf '86 2147483648\n'; }
if (preflight_upgrade_space) >/dev/null 2>"$tmp/used.err"; then
    fail 'preflight accepted 86% usage'
fi
grep -Fq 'Refusing upgrade: root filesystem is 86% used' "$tmp/used.err"
root_disk_stats() { printf '50 1073741823\n'; }
if (preflight_upgrade_space) >/dev/null 2>"$tmp/free.err"; then
    fail 'preflight accepted less than 1 GiB free'
fi
grep -Fq 'Need at least 1 GiB free and at most 85% used.' "$tmp/free.err"

# Status helper reports usage and the remaining backup count.
root_disk_stats() { printf '12 9000000000\n'; }
status_line=$(report_root_disk_status)
[[ $status_line == 'root_disk used=12% free_bytes=9000000000 backups=2' ]] || fail "unexpected status: $status_line"

# Home cleanup removes only checksum-verified archives and a verified staging tree.
home=$tmp/home
mkdir -m700 "$home"
printf 'payload\n' > "$tmp/payload"
tar -czf "$home/protonsync-native-linux-x86_64.tar.gz" -C "$tmp" payload
(cd "$home" && sha256sum protonsync-native-linux-x86_64.tar.gz > protonsync-native-linux-x86_64.tar.gz.sha256)
mkdir "$home/protonsync-native"
printf '#!/bin/sh\n' > "$home/protonsync-native/install"
chmod 755 "$home/protonsync-native/install"
printf 'remote\n' > "$home/protonsync-native/remote.sh"
(cd "$home/protonsync-native" && sha256sum install remote.sh > SHA256SUMS)
HOME=$home SUDO_USER= cleanup_home_release_artifacts
[[ ! -e $home/protonsync-native-linux-x86_64.tar.gz ]] || fail 'verified archive remained'
[[ ! -e $home/protonsync-native ]] || fail 'verified staging tree remained'

# A mismatched checksum leaves the archive in place.
printf 'payload\n' > "$tmp/payload"
tar -czf "$home/protonsync-suite-linux-x86_64.tar.gz" -C "$tmp" payload
printf '%064d  protonsync-suite-linux-x86_64.tar.gz\n' 0 > "$home/protonsync-suite-linux-x86_64.tar.gz.sha256"
HOME=$home SUDO_USER= cleanup_home_release_artifacts
[[ -f $home/protonsync-suite-linux-x86_64.tar.gz ]] || fail 'unverified archive was removed'

# A sidecar that names a different file must not authorize deleting this archive.
printf 'other\n' > "$home/other.bin"
tar -czf "$home/protonsync-native-linux-x86_64.tar.gz" -C "$tmp" payload
(cd "$home" && sha256sum other.bin > protonsync-native-linux-x86_64.tar.gz.sha256)
HOME=$home SUDO_USER= cleanup_home_release_artifacts
[[ -f $home/protonsync-native-linux-x86_64.tar.gz ]] || fail 'archive deleted from a mismatched sidecar name'

# Extra files outside the manifest keep the staging tree.
mkdir "$home/protonsync-native"
printf '#!/bin/sh\n' > "$home/protonsync-native/install"
chmod 755 "$home/protonsync-native/install"
printf 'remote\n' > "$home/protonsync-native/remote.sh"
(cd "$home/protonsync-native" && sha256sum install remote.sh > SHA256SUMS)
printf 'notes\n' > "$home/protonsync-native/operator-notes.txt"
HOME=$home SUDO_USER= cleanup_home_release_artifacts
[[ -f $home/protonsync-native/operator-notes.txt ]] || fail 'staging tree with extra files was removed'

# An interrupted upgrade keeps its original rollback target until recovery.
touch "$PROTONSYNC_BACKUP_DIR/remote-upgrade-pending"
if (require_no_pending_remote_upgrade) >/dev/null 2>"$tmp/pending.err"; then
    fail 'pending upgrade marker was ignored'
fi
grep -Fq 'Interrupted remote upgrade' "$tmp/pending.err"

echo 'Backup retention, preflight threshold and home cleanup tests passed'
