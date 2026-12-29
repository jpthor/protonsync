#!/bin/bash
# Run only as root inside a new disposable systemd guest with no account data.
# This test creates users and installs the package. It never starts a service.
set -euo pipefail
[[ ${1:-} == --disposable-guest && $EUID == 0 && ! -e /etc/protonsync && ! -e /opt/protonsync-native ]] || exit 2
cd "$(dirname "$0")/.."
useradd --create-home vmtestbot
useradd --create-home vmtestowner
if ./install.sh vmtestbot --owner vmtestbot; then exit 1; fi
if ./install.sh vmtestbot --owner root; then exit 1; fi
[[ ! -e /opt/protonsync-native ]]
./install.sh vmtestbot --owner vmtestowner
[[ $(stat -c '%a:%U' /etc/protonsync) == 700:root ]]
[[ ! -e /etc/protonsync/config.json ]]
for dir in /var/lib/protonsync-{protonlite,simplelogin}; do
    [[ $(stat -c '%a:%U' "$dir") == 711:vmtestowner ]]
done
for bin in /opt/protonsync-native/libexec/* /usr/local/bin/protonsync-mcp; do
    [[ $(stat -c '%a:%U' "$bin") == 755:root ]]
done
for unit in /etc/systemd/user/protonsync-*; do
    grep -Fxq "ConditionUser=$(id -u vmtestowner)" "$unit"
    if grep -q '%h/.local/libexec' "$unit"; then exit 1; fi
done
id -Gn vmtestbot | tr ' ' '\n' | grep -Fxq protonsync-clients
[[ $(id -u protonsync-worker) != 0 ]]
systemd-analyze verify /etc/systemd/system/protonsync{.socket,@.service}
if systemctl is-active --quiet protonsync.socket; then exit 1; fi
if ./install.sh vmtestbot --owner vmtestowner; then exit 1; fi
echo 'Fresh install, account separation and overwrite refusal passed.'
