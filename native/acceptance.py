"""CI-only systemd acceptance, run on an ephemeral GitHub Ubuntu VM."""
import hashlib,json,os,socket,subprocess,time,zipfile
from pathlib import Path

def run(*args,**kw):return subprocess.check_output(args,text=True,**kw).strip()
def inside(*args):
    pid=run('systemctl','show','linketic.service','-p','MainPID','--value')
    return run('sudo','nsenter','--target',pid,'--mount','--root','--wd','--',*args)
def legacy_ports_free():
    # The released panel.4 preflight does not use SO_REUSEADDR, so allow
    # connections from the previous native acceptance to leave TIME_WAIT.
    for port in (18080,33306,36379,8080,8081,9089,9170,9443):
        with socket.socket() as probe:
            try:probe.bind(('127.0.0.1',port))
            except OSError:return False
    return True
def wait(check,seconds=180):
    end=time.monotonic()+seconds
    while time.monotonic()<end:
        try:
            if check():return
        except subprocess.CalledProcessError:pass
        time.sleep(2)
    raise RuntimeError('Native startup timed out')
root=Path('/opt/linketic-native/runtime')
package=Path(os.environ['RUNNER_TEMP'])/'linketic-native-delivery/native'
artifact=Path('artifacts/panel');saved={f.name:f.read_bytes() for f in artifact.glob('*') if f.is_file()}
upgrade=os.environ.get('NATIVE_UPGRADE')=='1'
old=package
if upgrade:
    # Exercise the actual released panel.4 native installation and the new in-place update.
    old=Path(os.environ['RUNNER_TEMP'])/'native-panel4'
    name='Linketic-Native-10.0.0-rc.2-panel.4-linux-amd64.zip'
    # Downloaded before any host-network fixtures start; always verify the pinned release.
    with (old/name).open('rb') as f:assert hashlib.file_digest(f,'sha256').hexdigest()=='65b21618db44e8315df8016d9fd62ad03a23238cd82fc50eb6ce6c88e4e2c1f1'
    with zipfile.ZipFile(old/name) as z:
        for entry in z.namelist():
            assert '/' not in entry and '..' not in entry
        z.extractall(old)
fixture_pid=None
def start_fixtures():
    global fixture_pid
    fixture_pid=inside('/usr/bin/python3','-c',"import subprocess;print(subprocess.Popen(['/usr/bin/python3','/test/fixtures.py'],stdin=subprocess.DEVNULL,stdout=open('/tmp/fixtures.log','w'),stderr=subprocess.STDOUT,start_new_session=True).pid)")
    wait(lambda:run('curl','--noproxy','*','-kfsS','--resolve','www.linketic.test:11443:127.0.0.1','https://www.linketic.test:11443/',stderr=subprocess.DEVNULL))
def stop_fixtures():
    global fixture_pid
    if fixture_pid is None:return
    # nsenter children belong to the CI runner, not the service cgroup.
    try:inside('/usr/sbin/nginx','-c','/tmp/fixture-proxy.conf','-p','/tmp','-s','quit')
    except subprocess.CalledProcessError:pass
    subprocess.run(['sudo','kill','-TERM','--','-'+fixture_pid],check=False)
    fixture_pid=None
try:
    run('docker','stop','linketic-ci')
    run('sudo','systemctl','stop','docker.service','docker.socket')
    assert subprocess.run(['systemctl','is-active','--quiet','docker.service']).returncode!=0
    if upgrade:wait(legacy_ports_free,seconds=100)
    run('sudo','env','INSTALL_ACCESS_CODE=CiNativeAccessCode1234567890','python3',str(old/'install.py'),'--site-url','https://www.linketic.test:11443')
    wait(lambda:'RUNNING' in inside('/usr/bin/supervisorctl','status','wizard'))
    # Fail before browser initialization when a foundational service cannot start.
    wait(lambda:all(any(row.startswith(name+' ') and 'RUNNING' in row for row in inside('/usr/bin/supervisorctl','status',name).splitlines()) for name in ['mysql','redis']),seconds=45)
    wait(lambda:inside('/usr/bin/python3','-c',"import sys;sys.path.insert(0,'/opt/linketic');from worker import database_ready;print(database_ready())")=='True',seconds=30)
    run('sudo','cp','-r','panel/tests',str(root/'test'))
    inside('/usr/bin/python3','-c',"from pathlib import Path;p=Path('/etc/hosts');p.write_text(p.read_text()+'\\n127.0.0.1 webrisk.googleapis.com challenges.cloudflare.com mail.fixture\\n')")
    inside('/usr/bin/cp','/test/cert.pem','/usr/local/share/ca-certificates/panel-ci.crt');inside('/usr/sbin/update-ca-certificates')
    # A supervised fixture keeps its lifetime independent of the command shell.
    start_fixtures()
    wait(lambda:run('curl','--noproxy','*','-kfsS','--resolve','www.linketic.test:11443:127.0.0.1','https://www.linketic.test:11443/install/',stderr=subprocess.DEVNULL))
    for script in ['browser.mjs','customer.mjs']:subprocess.run(['node','panel/tests/'+script],env={**os.environ,'NATIVE_TEST':'1'},check=True)
    if upgrade:
        stop_fixtures()
        run('sudo','python3',str(package/'upgrade.py'))
        run('sudo','python3',str(package/'upgrade.py')) # a repeat is a no-op
        start_fixtures()
    subprocess.run(['node','panel/tests/links.mjs'],env={**os.environ,'NATIVE_TEST':'1'},check=True)
    stop_fixtures()
    run('sudo','systemctl','restart','linketic.service')
    names=['platformapi','redirectengine','analyticsworker','analyticsreconciler','mailworker','fileworker','operationsmonitor','logreceiver','webrisk']
    wait(lambda:all(any(r.startswith(n+' ') and 'RUNNING' in r for r in inside('/usr/bin/supervisorctl','status').splitlines()) for n in names))
    assert subprocess.run(['systemctl','is-active','--quiet','docker.service']).returncode!=0
    assert json.loads(inside('/usr/bin/cat','/var/lib/linketic/private/installed.json'))['schema']=='gojet.panel-install.v1'
    (artifact/'native-acceptance.json').write_text(json.dumps({'passed':True,'host':'Ubuntu 24.04 x86_64','manager':'systemd','docker_service_stopped':True,'browser_installation':True,'customer_flows':True,'upgrade_from':'10.0.0-rc.2-panel.4' if upgrade else None,'application_upgrade':upgrade,'link_business_flows':True,'restart_persistence':True,'services':names},indent=2)+'\n')
finally:
    stop_fixtures()
    for f in list(artifact.glob('*')):
        if f.name in saved and (f.name in ('browser.json','customer-full.json','links.json') or f.read_bytes()!=saved[f.name]):f.rename(artifact/(('native-upgrade-' if upgrade else 'native-')+f.name))
    for name,data in saved.items():(artifact/name).write_bytes(data)
    subprocess.run(['sudo','systemctl','stop','linketic.service'],check=False)
    subprocess.run(['sudo','systemctl','start','docker.service'],check=False)
