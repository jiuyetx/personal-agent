#!/bin/bash
# Administrator bootstrap on an existing ARM64 VM. Pass only the public key.
set -euo pipefail
[[ $EUID == 0 && $(uname -m) == aarch64 ]]
[[ $(systemctl show personal-agent -p User --value) == personal-agent ]]
[[ $(systemctl show personal-agent -p Type --value) == notify ]]
[[ $(stat -c '%U:%a' /opt/personal-agent) == root:755 ]]
[[ -x /opt/personal-agent/agent ]]
cd "$(dirname "$0")"
read -r kind key _ < "$1"
[[ $kind == ssh-ed25519 && $key =~ ^[A-Za-z0-9+/=]+$ ]]
ssh-keygen -l -f "$1" >/dev/null
home=/var/lib/pa-deploy
if ! id pa-deploy >/dev/null 2>&1; then
    useradd --system --home-dir "$home" --no-create-home --shell /bin/sh pa-deploy
fi
[[ $(getent passwd pa-deploy | cut -d: -f6) == "$home" ]]
install -d -o root -g root -m 0755 "$home" "$home/.ssh"
install -o root -g root -m 0755 pa-release /usr/local/sbin/pa-release
rule=$(mktemp)
trap 'rm -f "$rule"' EXIT
echo 'pa-deploy ALL=(root) NOPASSWD: /usr/local/sbin/pa-release ""' >"$rule"
visudo -cf "$rule"
install -o root -g root -m 0440 "$rule" /etc/sudoers.d/pa-deploy
printf 'restrict,command="/usr/bin/sudo -n /usr/local/sbin/pa-release" %s %s\n' "$kind" "$key" >"$rule"
install -o root -g root -m 0644 "$rule" "$home/.ssh/authorized_keys"
