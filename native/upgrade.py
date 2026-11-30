#!/usr/bin/env python3
"""Upgrade the panel.4 systemd edition's application files, preserving its runtime and data."""
import fcntl,hashlib,json,os,shutil,subprocess,tarfile,tempfile,time,urllib.request,urllib.error
from pathlib import Path
ROOT=Path('/opt/linketic-native')
DATA=Path('/var/lib/linketic-native')
PATHS=('opt/gojet/panel/bin','opt/gojet/current/static','opt/gojet/current/static-apps.conf','opt/linketic/launch.py')
SERVICES=('platformapi','redirectengine','analyticsworker','analyticsreconciler','mailworker','fileworker','operationsmonitor','logreceiver','webrisk')

def sha(p):
    with p.open('rb') as f:return hashlib.file_digest(f,'sha256').hexdigest()
def run(*args):return subprocess.check_output(args,text=True,stderr=subprocess.STDOUT).strip()
def atomic(path,data):
    temp=path.with_suffix('.tmp');temp.write_text(json.dumps(data,ensure_ascii=False,indent=2)+'\n');temp.chmod(0o600);temp.replace(path)
def inside(*args):
    pid=run('systemctl','show','linketic.service','-p','MainPID','--value')
    if not pid.isdigit() or int(pid)<=0:raise RuntimeError('服务没有运行')
    return run('nsenter','--target',pid,'--mount','--root','--wd','--',*args)
def identity():
    return {name:sha(DATA/'app/private'/name) for name in ('installed.json','services.json','mysql.json')}
def ready(source):
    end=time.monotonic()+120
    while time.monotonic()<end:
        try:
            rows=inside('/usr/bin/supervisorctl','status').splitlines()
            if all(any(row.startswith(n+' ') and 'RUNNING' in row for row in rows) for n in SERVICES):
                for name in ('platformapi','mailworker','operationsmonitor'):
                    if json.loads(inside('/opt/gojet/panel/bin/'+name,'--version'))['commit']!=source:raise RuntimeError('程序版本不一致')
                return
        except (subprocess.CalledProcessError,RuntimeError,ValueError,KeyError):pass
        time.sleep(2)
    raise RuntimeError('更新后的服务未能通过启动检查')
def main():
    if os.geteuid()!=0:raise SystemExit('请使用 root 运行 python3 upgrade.py。')
    os.umask(0o077)
    if not (ROOT/'runtime/opt/linketic/native-mode').is_file() or not (DATA/'deployment.json').is_file():raise SystemExit('未发现原生安装。本脚本不操作 Docker 或其他网站。')
    with (DATA/'upgrade.lock').open('a') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        journal=DATA/'application-upgrade.json'
        if journal.exists() and json.loads(journal.read_text()).get('phase') not in ('complete','rolled_back'):
            raise SystemExit('发现未完成的更新记录，已停止。请保留记录和备份，不要重新安装。')
        old=json.loads((DATA/'deployment.json').read_text())
        package=Path(__file__).resolve().parent
        manifest=json.loads((package/'native-release.json').read_text())
        if old['source']==manifest['source']:print('已是本次更新版本，无需重复更新。');return
        if old.get('version')!='10.0.0-rc.2-panel.4' or old.get('source')!='27b8b67cf521e74d93097854225eb74f4681bbfd' or manifest.get('version')!='10.0.0-rc.2-panel.5':
            raise SystemExit('本更新仅支持官方 panel.4 原生安装升级至 panel.5，未修改程序或数据。')
        archive=package/'linketic-runtime.tar.gz'
        if sha(archive)!=manifest['runtime_sha256']:raise SystemExit('安装包完整性校验失败，未作修改。')
        if shutil.disk_usage(ROOT).free<2*1024**3:raise SystemExit('更新需要至少 2 GiB 可用空间。')
        before=identity()
        backup=ROOT/('backup-panel4-'+time.strftime('%Y%m%dT%H%M%S',time.gmtime()))
        state={'phase':'prepared','backup':str(backup),'from':old['source'],'to':manifest['source'],'moved':[],'installed':[]}
        with tempfile.TemporaryDirectory(prefix='.application-stage-',dir=ROOT) as tmp:
            stage=Path(tmp)
            with tarfile.open(archive,'r:gz') as tar:
                for m in tar:
                    name=m.name.removeprefix('./')
                    if not any(name==p or name.startswith(p+'/') for p in PATHS):continue
                    if '..' in Path(name).parts or name.startswith('/') or not (m.isfile() or m.isdir()):raise RuntimeError('程序包包含不支持的文件')
                    dest=stage/name
                    if m.isdir():dest.mkdir(parents=True,exist_ok=True);dest.chmod(0o755)
                    else:
                        dest.parent.mkdir(parents=True,exist_ok=True)
                        with tar.extractfile(m) as source,dest.open('wb') as target:shutil.copyfileobj(source,target)
                        dest.chmod(m.mode & 0o755)
            for p in PATHS:
                if not (stage/p).exists() or not (ROOT/'runtime'/p).exists():raise RuntimeError('程序目录不完整，未停服务')
            for name in ('platformapi','mailworker','operationsmonitor'):
                if json.loads(run(str(stage/'opt/gojet/panel/bin'/name),'--version'))['commit']!=manifest['source']:raise RuntimeError('候选程序来源不一致，未停服务')
            # No database migrations, credential changes or runtime replacement.
            backup.mkdir(mode=0o700);atomic(backup/'deployment.json',old);atomic(journal,state)
            run('systemctl','stop','linketic.service')
            try:
                state['phase']='switching';atomic(journal,state)
                for p in PATHS:
                    dest=ROOT/'runtime'/p;save=backup/p;save.parent.mkdir(parents=True,exist_ok=True)
                    dest.rename(save);state['moved'].append(p);atomic(journal,state)
                    (stage/p).rename(dest);state['installed'].append(p);atomic(journal,state)
                run('systemctl','start','linketic.service');ready(manifest['source'])
                if identity()!=before:raise RuntimeError('安装身份或连接配置发生意外变化')
                atomic(DATA/'deployment.json',{**old,'version':manifest['version'],'source':manifest['source'],'application_runtime_sha256':manifest['runtime_sha256']})
                state['phase']='complete';atomic(journal,state)
            except BaseException:
                run('systemctl','stop','linketic.service')
                for p in reversed(PATHS):
                    save=backup/p;dest=ROOT/'runtime'/p
                    if save.exists():
                        if dest.is_dir():shutil.rmtree(dest)
                        elif dest.exists():dest.unlink()
                        save.rename(dest)
                atomic(DATA/'deployment.json',old)
                run('systemctl','start','linketic.service')
                state['phase']='rolled_back';atomic(journal,state)
                raise SystemExit('更新未通过，已恢复原程序并启动原服务。请保留更新记录；账号、数据库和配置未被替换。')
        print(json.dumps({'upgrade_complete':True,'source':manifest['source'],'data_preserved':True,'backup':str(backup)},ensure_ascii=False))
if __name__=='__main__':main()
