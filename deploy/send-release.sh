#!/usr/bin/env bash
# Run from the verified artifacts directory, using the script checked out at GITHUB_SHA.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${GITHUB_REF:-} == refs/heads/main ]] || exit 1
case "$GITHUB_EVENT_NAME:$TARGET:$MODE" in
  push:all:deploy) ;;
  workflow_dispatch:agent:verify|workflow_dispatch:agent:deploy) ;;
  workflow_dispatch:webchat:verify|workflow_dispatch:webchat:deploy) ;;
  *) exit 1 ;;
esac
[[ "$SSH_HOST" =~ ^[0-9.]+$ && -n "$SSH_KEY" && "$HOST_KEY" == ssh-ed25519\ * ]] || exit 1
umask 077
dir=$(mktemp -d)
trap 'rm -rf -- "$dir"' EXIT
printf '%s\n' "$SSH_KEY" > "$dir/key"
printf 'oracle-cloud %s\n' "$HOST_KEY" > "$dir/hosts"
github_token=$GH_TOKEN
unset SSH_KEY HOST_KEY GH_TOKEN

transfer() {
  local binary=$1 operation=$2 sha current
  if [[ $binary == webchat ]]; then operation+=-webchat; fi
  current=$(GH_TOKEN="$github_token" gh api "repos/$GITHUB_REPOSITORY/git/ref/heads/main" --jq .object.sha)
  if [[ $current != "$GITHUB_SHA" ]]; then
    echo "Superseded main release" >&2
    exit 1
  fi
  sha=$(sha256sum "$binary" | cut -d' ' -f1)
  { printf '%s %s\n' "$operation" "$sha"; cat "$binary"; } |
    ssh -T -F /dev/null -o BatchMode=yes -o LogLevel=ERROR -o IdentitiesOnly=yes \
      -o ConnectTimeout=20 -o ServerAliveInterval=15 -o ServerAliveCountMax=6 \
      -o UserKnownHostsFile="$dir/hosts" -o HostKeyAlias=oracle-cloud \
      -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519 \
      -i "$dir/key" "pa-deploy@$SSH_HOST" 2>/dev/null | grep -Fx "$operation $sha OK"
}

if [[ "$TARGET" == all ]]; then
  # The receiver holds one release lock. Check both targets before any restart.
  transfer agent verify
  transfer webchat verify
  transfer webchat deploy
  transfer agent deploy
else
  transfer "$TARGET" "$MODE"
fi
