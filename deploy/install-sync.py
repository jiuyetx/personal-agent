"""Install the curated index uploader for the signed-in macOS user."""
import os,pathlib,plistlib,shutil,subprocess
home=pathlib.Path.home()
root=home/'.config/personal-agent'
label='local.personal-agent.index'
script=root/'sync-index.sh'
shutil.copy2(pathlib.Path(__file__).with_name('sync-index.sh'),script)
config=home/'Library/LaunchAgents'/(label+'.plist')
config.write_bytes(plistlib.dumps(dict(Label=label,ProgramArguments=['/bin/zsh',str(script)],RunAtLoad=True,StartInterval=3600,WatchPaths=[str(home/'wiki/.knowledge/index.jsonl')],StandardErrorPath=str(root/'sync-errors.log'),StandardOutPath=str(root/'sync-index.log'))))
domain='gui/'+str(os.getuid())
subprocess.run(['launchctl','bootout',domain+'/'+label],capture_output=True)
subprocess.run(['launchctl','bootstrap',domain,config],check=True)
