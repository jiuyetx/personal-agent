"""Drive pa-release control flow with an isolated DB and simulated systemd."""
import hashlib
from importlib.machinery import SourceFileLoader
from importlib.util import module_from_spec, spec_from_loader
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
from unittest.mock import Mock, patch

stage = Path(os.environ['PA_RELEASE_CHECK_STAGE'])
repo = Path(os.environ['PA_RELEASE_CHECK_REPO'])
dbname = os.environ.get('PA_RELEASE_CHECK_DB', 'pa_webchat_test')
port = os.environ.get('PA_RELEASE_CHECK_PORT', '55182')
loader = SourceFileLoader('receiver_isolated', str(repo / 'deploy/pa-release'))
receiver = module_from_spec(spec_from_loader(loader.name, loader))
loader.exec_module(receiver)
exe = stage / 'runtime/webchat'
status = {'running': True, 'stops': 0, 'starts': 0, 'fail_health': False}
candidate = stage / 'current-webchat'

def systemctl(*args, service=None):
    if args[:2] == ('show', '-p'):
        if args[2] == 'User': return 'pa_webchat'
        if args[2] == 'Type': return 'simple'
    if args[:2] == ('is-active', '--quiet'):
        if not status['running']: raise RuntimeError('stopped')
        return ''
    if args == ('stop',):
        status['running'] = False
        status['stops'] += 1
        return ''
    raise AssertionError(args)

def migrate(target):
    assert target == (dbname, port), target
    assert not status['running'], 'migration while service running'
    subprocess.run([str(exe), 'migrate', '--db', dbname, '--socket', str(stage), '--port', port],
                   check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

def compatible(path):
    result = subprocess.run([str(path), 'release-compatibility'], capture_output=True, text=True)
    return result.returncode == 0 and result.stdout.strip() == receiver.WEBCHAT_COMPAT

def restart():
    assert not status['running'], 'already running before restart'
    status['running'] = True
    status['starts'] += 1
    if status['fail_health']:
        status['fail_health'] = False
        raise RuntimeError('injected health failure')

def receive(_stream, output):
    data = candidate.read_bytes()
    output.write(data)
    output.flush()
    return 'deploy-webchat', hashlib.sha256(data).hexdigest()

def deploy(expect_failure=False, expect_stopped=False):
    with (patch.multiple(receiver, ROOT=stage/'runtime', WEBCHAT=exe, systemctl=systemctl,
                         compatible_webchat=compatible, webchat_target=lambda: (dbname, port), migrate_webchat=migrate, restart_webchat=restart, receive=receive),
          patch.object(receiver.sys, 'stdin', Mock(buffer=io.BytesIO())),
          patch.object(receiver, 'signal'), patch.object(receiver, 'os', wraps=receiver.os) as ops):
        ops.umask = Mock()
        try: receiver.release()
        except Exception:
            if not expect_failure: raise
        else:
            if expect_failure: raise AssertionError('expected deployment failure')
    if expect_stopped:
        assert not status['running'], 'incompatible first release left service running'
    else:
        assert status['running'], 'compatible previous service was not restored'

def sql(query):
    return subprocess.check_output(['psql', '-X', '-v', 'ON_ERROR_STOP=1', '-qAt', '-h', str(stage), '-p', port,
                                    '-U', 'postgres', dbname, '-c', query], text=True).strip()

def seed_witness():
    sql("INSERT INTO webchat.scheduled(owner_id,id,kind,spec,conversation_id,next_run_at,status,payload,brief_progress) VALUES(98202,repeat('a',32),'gmail_brief','0 9,18 * * *',repeat('b',32),now()-interval '1 hour','active',decode('010203','hex'),decode('040506','hex'))")

def check():
    assert sql("SELECT position('d.kind<>''interest_brief''' in pg_get_functiondef('webchat.claim_scheduled(integer)'::regprocedure)) > 0") == 't'
    assert sql("SELECT position('d.kind=''interest_brief''' in pg_get_functiondef('webchat.claim_interest_scheduled(integer)'::regprocedure)) > 0") == 't'
    assert sql("SELECT encode(payload,'hex')||':'||encode(brief_progress,'hex')||':'||status FROM webchat.scheduled WHERE id=repeat('a',32)") == '010203:040506:active'

def place(path):
    shutil.copyfile(path, exe)
    exe.chmod(0o755)

if sys.argv[1] == 'fresh':
    deploy()
    assert sql("SELECT count(*) FROM webchat.scheduled WHERE kind='interest_brief'") == '0'
    print('fresh upgrade passed; no interest tasks')
elif sys.argv[1] == 'first':
    # First upgrade from the pre-interest binary fails after the candidate is
    # installed. Its backup is intentionally incompatible, so the receiver must
    # leave the service stopped; an admin then places the reviewed compatible
    # build, migrates forward and restarts. No downgrade or privilege widening.
    place(stage / 'old-webchat')
    subprocess.run([str(exe), 'migrate', '--db', dbname, '--socket', str(stage), '--port', port], check=True,
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    seed_witness()
    candidate = stage / 'bad-webchat'
    deploy(expect_failure=True, expect_stopped=True)
    assert not compatible(exe.with_suffix('.previous')), 'first-release backup should be incompatible'
    place(stage / 'current-webchat')
    subprocess.run([str(exe), 'migrate', '--db', dbname, '--socket', str(stage), '--port', port], check=True,
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    restart()
    candidate = stage / 'current-webchat'
    check()
    print('first-release failure forward recovery passed')
else:
    for _ in range(2):
        deploy()
        check()
    candidate = stage / 'bad-webchat'
    deploy(expect_failure=True)
    check()
    candidate = stage / 'current-webchat'
    status['fail_health'] = True
    deploy(expect_failure=True)
    check()
    # Gmail remains claimable by the runtime role after the failed migration.
    assert sql("SET ROLE pa_webchat; SELECT id FROM webchat.claim_scheduled(4)") == 'a' * 32
    print('two compatible upgrades and injected migration and health failures passed; Gmail claimable')
