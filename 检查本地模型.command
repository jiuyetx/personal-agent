#!/bin/zsh
set -eu
ssh -F "$HOME/.config/personal-agent/ssh.conf" "${PA_DB_SSH_HOST:-$(cat "$HOME/.config/personal-agent/db-host")}" 'sudo -H -u personal-agent python3 -' <<'PY'
from pathlib import Path
import urllib.request as u, json
folder=Path.home()/'.config/personal-agent'
url=json.loads((folder/'cloud.json').read_text())['URL']
key=(folder/'bridge.key').read_text().strip()
req=u.Request(url+'/chat',json.dumps(dict(question='请只回复 OK')).encode(),{'Authorization':'Bearer '+key,'Content-Type':'application/json'})
try:
    print('云端调用 Mac 返回',u.build_opener(u.ProxyHandler({})).open(req,timeout=90).read().decode()[:100])
except u.HTTPError as e:
    print('模型尚未下载完成' if e.code==424 else '网关状态码 '+str(e.code))
    raise SystemExit(1)
PY
