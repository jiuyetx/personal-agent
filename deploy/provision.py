"""One-time setup from the operator's Mac. Send secrets only via SSH stdin."""
import os, pathlib, json, secrets, subprocess, shlex
import re

def required(name):
    value = os.environ.get(name, "").strip()
    if not value or value.startswith("-") or not re.fullmatch(r"[a-zA-Z0-9_./:@-]+", value):
        raise SystemExit(f"Missing or invalid environment variable: {name}")
    return value

os.umask(0o077)
base=pathlib.Path.home()/'.config/personal-agent'
base.mkdir(mode=0o700, parents=True, exist_ok=True)
ssh=['ssh','-oBatchMode=yes','-oStrictHostKeyChecking=yes','-F',str(base/'ssh.conf')]
if not os.getenv("PA_DB_SSH_HOST") and (base/"db-host").is_file():
    os.environ["PA_DB_SSH_HOST"]=(base/"db-host").read_text().strip()
redis_file=required("PA_REDIS_CONFIG")
if not re.fullmatch(r"/etc/redis/[a-zA-Z0-9_-]+[.]conf", redis_file):
    raise SystemExit("Expected a Redis configuration file")
db=ssh+[required("PA_DB_SSH_HOST")]
mq=ssh.copy()
if os.getenv("PA_MQ_HOST_KEY_ALIAS"):
    mq.append("-oHostKeyAlias="+required("PA_MQ_HOST_KEY_ALIAS"))
mq.append(required("PA_MQ_SSH_HOST"))
def run(host,command,data=''):
    subprocess.run(host+[command],input=data.encode(),check=True)
p=base/'cloud.json'
if not p.exists():
    config=dict(Redis=secrets.token_hex(32),Rabbit=secrets.token_hex(32),
                Broker=required("PA_BROKER"),URL=required("PA_BRIDGE_URL"))
    with p.open("x") as f:
        json.dump(config,f)
cfg=json.loads(p.read_text())
run(mq,"""set -eu
read -r pass
if ! sudo rabbitmqctl -q list_vhosts | grep -qx personal_agent; then sudo rabbitmqctl -q add_vhost personal_agent; fi
if ! sudo rabbitmqctl -q list_users | cut -f1 |grep -qx personal_agent; then sudo rabbitmqctl -q add_user personal_agent "$pass"; fi
sudo rabbitmqctl -q set_permissions -p personal_agent personal_agent '^pa_chat$' '^(pa_chat|amq.default)$' '^pa_chat$'
""",cfg['Rabbit']+'\n')
setup=r'''
import shlex,subprocess,os,pathlib,hashlib,sys,json,pwd
data=json.load(sys.stdin)
d=pathlib.Path('/var/lib/personal-agent/.config/personal-agent')
os.umask(0o077)
u=pwd.getpwnam('personal-agent')
for name in ['cloud','postgres']:
    f=d/(name+'.json')
    f.write_text(json.dumps(data[name]))
    os.chown(f,u.pw_uid,u.pw_gid)
conf=pathlib.Path(data['redis_file'])
password=next(shlex.split(s)[1] for s in conf.read_text().splitlines() if s.startswith('requirepass '))
h=hashlib.sha256(data['cloud']['Redis'].encode()).hexdigest()
rules=['on','#'+h,'~pa:*','+get','+set','+del','+expire','+ping','+eval']
def redis(*args):
    return subprocess.check_output(['redis-cli','--raw',*args],env=dict(os.environ,REDISCLI_AUTH=password),text=True).strip()
line='user personal_agent '+' '.join(rules)
if line not in conf.read_text().splitlines():
    if redis('ACL','GETUSER','personal_agent'):raise SystemExit('Redis username taken')
    if redis('ACL','SETUSER','personal_agent',*rules)!='OK':raise SystemExit('ACL failed')
    with conf.open('a') as f:f.write('\n'+line+'\n')
'''
pg=json.loads((base/'postgres.json').read_text())
run(db,'sudo python3 -c '+shlex.quote(setup),json.dumps(dict(redis_file=redis_file,cloud=cfg,postgres={**{k:v for k,v in pg.items() if k.lower() in ('user','password','database')},'local':True})))
