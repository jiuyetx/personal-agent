#!/bin/zsh
set -eu
if [[ -f "$HOME/.config/personal-agent/cloud.active" ]]; then
  echo "当前微信服务由 Oracle Cloud 托管，正在检查服务状态"
  exec ssh -F "$HOME/.config/personal-agent/ssh.conf" "${PA_DB_SSH_HOST:-$(cat "$HOME/.config/personal-agent/db-host")}" 'systemctl is-active personal-agent; systemctl show personal-agent -p WatchdogTimestamp -p NRestarts'
fi
cd "$(dirname "$0")"
export PATH="$HOME/.local/bin:/opt/homebrew/bin:$PATH"
if [[ ! -x bin/personal-agent ]]; then
  go build -o bin/personal-agent ./cmd/personal-agent
fi
if [[ ! -f "$HOME/.config/personal-agent/wechat.json" ]]; then
  ./bin/personal-agent wechat login
fi
exec ./bin/personal-agent wechat serve
