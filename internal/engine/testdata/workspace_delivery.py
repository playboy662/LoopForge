"""Seven-stage workspace adapter. Only a new, server-admitted snapshot uses it."""
import hashlib as _ws_hashlib
import json as _ws_json
import os as _ws_os
import re as _ws_re
import shutil as _ws_shutil
import stat as _ws_stat
import subprocess as _ws_subprocess
import tarfile as _ws_tarfile
import tempfile as _ws_tempfile
import uuid as _ws_uuid
import zipfile as _ws_zipfile
from pathlib import Path as _ws_Path

_WS_ROOT = _ws_Path('.loopforge-delivery')
_WS_LIMIT = 256 << 20
_WS_PART = 8 << 20
_WS_EXCLUDED = {'.git', '.agentflow', '.loopforge-delivery', '.ssh', '.aws', '.kube',
                'node_modules', '__pycache__', '.venv', 'venv', 'target', 'build', 'dist',
                '.runtime', '.data', '.cache', '.npm', '.gradle', '.m2', '.idea'}


def _ws_need(ok, message):
    if not ok:
        raise RuntimeError(message)


def _ws_digest(value):
    return _ws_hashlib.sha256(_ws_json.dumps(value, ensure_ascii=False, sort_keys=True,
                                            separators=(',', ':')).encode()).hexdigest()


def _ws_hash(path):
    with path.open('rb') as stream:
        return _ws_stream_hash(stream)


def _ws_stream_hash(stream):
    digest = _ws_hashlib.sha256()
    for block in iter(lambda: stream.read(1 << 20), b''):
        digest.update(block)
    return digest.hexdigest()


def _ws_read(path):
    path = _ws_Path(path)
    _ws_need(not path.is_symlink() and path.is_file(), '缺少可信工作区文件：' + str(path))
    return _ws_json.loads(path.read_bytes())


def _ws_write(name, value):
    path = _ws_owned_path(_WS_ROOT / name)
    path.parent.mkdir(parents=True, exist_ok=True)
    temp = path.with_name(path.name + '.tmp')
    _ws_need(not temp.is_symlink(), '工作区交付临时文件不能是符号链接')
    temp.write_text(_ws_json.dumps(value, ensure_ascii=False, indent=2) + '\n')
    temp.replace(path)


def _ws_owned_path(path):
    path = _ws_Path(path)
    _ws_need(not path.is_symlink() and not any(p.is_symlink() for p in path.parents) and
             path.resolve().is_relative_to(_ws_Path.cwd().resolve()), '工作区交付路径越界或涉及链接')
    return path


def _ws_input_root():
    return _ws_Path('.agentflow/inputs') / (_ws_os.environ['AGENTFLOW_RUN_ID'] + '--delivery-input')


def _ws_assigned(name):
    return _ws_read(_ws_input_root() / (name + '.json'))


def _ws_node(node, name):
    if 'stage_input' in globals():
        return stage_input(node, name)
    base = _ws_Path('.agentflow/inputs')
    run = _ws_os.environ['AGENTFLOW_RUN_ID']
    candidates = [base/(run+'--'+node)/(name+'.json'), base/node/(name+'.json')]
    for path in candidates:
        if path.is_file():
            return _ws_read(path)
    raise RuntimeError('当前轮次归档缺失：'+node+'/'+name)


def _ws_identity():
    c = _ws_node('development-ready', 'current')
    ref = _ws_assigned('technical-reference')
    flow = _ws_assigned('flow')
    _ws_need(c['flowId'] == flow['flowId'] and c['baseId'] == ref['runId'] and
             c['planDigest'] == ref['digest'], '工作区交付审批来源不一致')
    _ws_uuid.UUID(c['roundId'])
    return {key: c[key] for key in ('flowId', 'baseId', 'planDigest', 'roundId')}


def _ws_same(value, identity):
    _ws_need(all(value.get(k) == v for k, v in identity.items()), '工作区源码、方案或轮次不一致')


def _ws_init():
    _ws_need(_ws_os.environ.get('AGENTFLOW_DELIVERY_MODE') == 'workspace_v1', '未获准使用无仓交付')
    _ws_need(not _ws_json.loads(_ws_os.environ.get('AGENTFLOW_RUN_REPOSITORIES_JSON', '[]')), '已有仓库不能降级交付')
    flow = _ws_read(_WS_ROOT / 'flow.json')
    _ws_need(flow.get('issueKey') == _ws_os.environ.get('AGENTFLOW_REQUIREMENT_KEY', ''), '工作区需求不一致')
    _ws_need(flow.get('deliveryMode') in (None, 'workspace_v1'), '交付模式发生变化')
    flow['deliveryMode'] = 'workspace_v1'
    flow['scope'] = 'workspace'
    _ws_write('flow.json', flow)
    app = _ws_Path('app')
    _ws_need(not app.is_symlink() and not (app / '.git').exists(), '无仓应用必须位于独立app目录')
    app.mkdir(exist_ok=True)


def _ws_materialize_flow():
    flow = _ws_assigned('flow')
    _ws_need(flow.get('deliveryMode') == 'workspace_v1', '产品原件不是工作区交付')
    path = _WS_ROOT/'flow.json'
    if path.exists():
        _ws_same(_ws_read(path),{k:flow[k] for k in ('flowId','workspaceRunId','issueKey','deliveryMode')})
    else:
        _ws_write('flow.json',flow)
    app = _ws_Path('app')
    _ws_need(not app.is_symlink(), 'app目录不能是链接')
    app.mkdir(exist_ok=True)


def _ws_safe_relative(value, dot=False, build=False):
    _ws_need(isinstance(value, str) and value and '\\' not in value, '工作区路径无效')
    p = _ws_Path(value)
    forbidden = {'.git','.agentflow','.ssh','.aws','.kube'} if build else _WS_EXCLUDED
    _ws_need(not p.is_absolute() and p.as_posix() == value and '..' not in p.parts and
             (dot or value != '.') and not any(x.startswith('.loopforge') or x in forbidden for x in p.parts), '工作区路径越界或涉及私密目录')
    return p


def _ws_private_name(name):
    low = name.lower()
    return (low.startswith('.env') or low in {'credentials', 'credentials.json', 'id_rsa', 'id_ed25519',
            '.netrc', '.npmrc', '.pypirc', 'settings-security.xml'} or
            low.endswith(('.pem', '.key', '.p12', '.pfx', '.jks', '.keystore')))


def _ws_validate_plan(t):
    _ws_need(t.get('deliveryMode') == 'workspace_v1' and t.get('repositories') == [] and
             t.get('deployables') == [] and t.get('deliveryPolicy', {}).get('scope') == 'workspace', '技术原件未授权无仓交付')
    workspace = t.get('workspace', {})
    roots = workspace.get('sourcePaths')
    _ws_need(workspace.get('root') == 'app' and isinstance(roots, list) and roots and
             len(roots) == len(set(roots)), '缺少明确的app源码归档白名单')
    for name in roots:
        _ws_safe_relative(name, dot=True)
        _ws_need(not any(_ws_private_name(x) for x in _ws_Path(name).parts), '源码白名单涉及私密文件')
    services = t.get('services')
    _ws_need(isinstance(services, list) and services, '缺少实际构建服务')
    ids = set()
    for service in services:
        sid = service.get('id')
        _ws_need(isinstance(sid, str) and sid and sid not in ids and
                 service.get('kind') in ('frontend','backend','fullstack','worker','library','shell','microfrontend') and
                 type(service.get('changeRequired')) is bool and not service.get('repoId') and
                 service.get('deployableIds') == [], '工作区服务范围不明确')
        ids.add(sid)
        _ws_safe_relative(service.get('path'), dot=True)
        for key in ('buildCommand', 'testCommand'):
            _ws_need(isinstance(service.get(key), str) and service[key].strip(), '缺少真实构建或测试命令')
        if service.get('packagePath'):
            _ws_safe_relative(service['packagePath'], build=True)


def _ws_source_files(app):
    t = _ws_assigned('technical-evidence')
    _ws_validate_plan(t)
    _ws_need(not app.is_symlink() and not any(p.is_symlink() for p in app.parents), '源码目录不能是链接')
    app = app.resolve()
    _ws_need(app.is_dir() and not (app / '.git').exists(), '源码目录不是无Git的app')
    paths = {}
    for selected in t['workspace']['sourcePaths']:
        start = app / selected
        _ws_need(start.exists() and not start.is_symlink(), '白名单源码缺失或是链接：' + selected)
        candidates = [start]
        if start.is_dir():
            candidates = []
            for parent, dirs, files in _ws_os.walk(start, followlinks=False):
                dirs[:] = sorted(d for d in dirs if d not in _WS_EXCLUDED)
                for d in dirs:
                    _ws_need(not (_ws_Path(parent)/d).is_symlink(), '源码不能含目录符号链接')
                candidates.extend(_ws_Path(parent)/name for name in sorted(files))
        for path in candidates:
            rel = path.relative_to(app)
            if any(p in _WS_EXCLUDED for p in rel.parts):
                continue
            _ws_need(not path.is_symlink() and path.is_file() and path.resolve().is_relative_to(app), '源码不能含链接或特殊文件')
            _ws_need(not any(_ws_private_name(p) for p in rel.parts), '源码白名单含私密文件：' + rel.as_posix())
            _ws_need(path.stat().st_size <= 64 << 20, '源码单文件超过64MiB')
            with path.open('rb') as stream:
                header = stream.read(8192)
            _ws_need(not _ws_re.search(rb'-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----', header), '源码中发现私钥')
            paths[rel.as_posix()] = {'path':rel.as_posix(), 'sha256':_ws_hash(path),
                                    'size':path.stat().st_size, 'mode':_ws_stat.S_IMODE(path.stat().st_mode)}
    _ws_need(paths and len(paths) <= 10000 and sum(x['size'] for x in paths.values()) <= _WS_LIMIT, '源码为空或超过归档上限')
    return [paths[name] for name in sorted(paths)]


def _ws_add_file(archive, path, name):
    info = archive.gettarinfo(str(path), arcname=name)
    _ws_need(info.isfile() and info.size <= _WS_LIMIT, '不能归档链接或特殊文件')
    info.uid = info.gid = info.mtime = 0
    info.uname = info.gname = ''
    info.mode &= 0o777
    with path.open('rb') as body:
        archive.addfile(info, body)


def _ws_verify_tar(path, rows):
    expected, seen = {row['path']:row for row in rows}, set()
    with _ws_tarfile.open(path, 'r:gz') as archive:
        for member in archive:
            row = expected.get(member.name)
            _ws_need(row is not None and member.name not in seen and member.isfile() and
                     member.size == row['size'] and member.mode & 0o7777 == row['mode'], '归档源码或制品的路径、大小或模式漂移')
            seen.add(member.name)
            with archive.extractfile(member) as stream:
                _ws_need(_ws_stream_hash(stream) == row['sha256'], '归档源码或制品字节漂移')
    _ws_need(seen == set(expected), '归档源码或制品缺失')


def _ws_submit():
    identity = _ws_identity()
    d = _ws_node('development-stage', 'development-evidence')
    _ws_same(d, identity)
    _ws_need(d.get('scopeChangeRequired') is False and d.get('status') == 'passed', '开发尚未完成，不能冻结源码')
    files = _ws_source_files(_ws_Path('app'))
    digest = _ws_digest(files)
    source = _ws_owned_path(_WS_ROOT / 'source' / identity['roundId'])
    source.mkdir(parents=True, exist_ok=True)
    path = source / ('source-' + digest + '.tar.gz')
    _ws_need(not path.is_symlink(), '源码归档不能是链接')
    with _ws_tarfile.open(path, 'w:gz') as archive:
        for row in files:
            _ws_add_file(archive, _ws_Path('app')/row['path'], 'app/'+row['path'])
    _ws_need(_ws_source_files(_ws_Path('app')) == files, '冻结时源码发生变化')
    d.update(deliveryMode='workspace_v1', sourceDigest=digest, sourceFiles=files,
             sourceArchive=path.as_posix(), sourceArchiveSHA256=_ws_hash(path), commits={})
    _ws_write('development.json', d)
    _ws_write('git-receipt.json', {**identity, 'deliveryMode':'workspace_v1', 'sourceDigest':digest,
                                  'commits':{}, 'repositories':[], 'status':'workspace_submitted'})


def _ws_command(directory, command, timeout):
    result = _ws_subprocess.run(['bash','-eo','pipefail','-c',command], cwd=directory,
                               stdout=_ws_subprocess.PIPE, stderr=_ws_subprocess.STDOUT,
                               text=True, errors='replace', timeout=timeout)
    _ws_need(result.returncode == 0, '工作区真实构建/测试失败：'+command+'\n'+result.stdout[-4000:])
    return {'command':command, 'exitCode':result.returncode, 'output':result.stdout[-12000:]}


def _ws_inside(root, relative):
    rel = _ws_safe_relative(relative, dot=True, build=True)
    path = root / rel
    _ws_need(path.resolve().is_relative_to(root.resolve()) and not path.is_symlink(), '工作区构建路径越界')
    return path


def _ws_collect_package(service, directory, dest):
    kind = service['kind']
    configured = service.get('packagePath')
    if kind == 'backend':
        candidates = [_ws_inside(directory, configured)] if configured else list(directory.glob('**/target/*.jar'))
        jars = []
        for candidate in candidates:
            if not candidate.is_file() or candidate.is_symlink():
                continue
            try:
                with _ws_zipfile.ZipFile(candidate) as archive:
                    if _ws_re.search(rb'^Main-Class:\s*\S', archive.read('META-INF/MANIFEST.MF'), _ws_re.M):
                        jars.append(candidate)
            except (KeyError, _ws_zipfile.BadZipFile):
                pass
        _ws_need(len(jars) == 1, '应产出唯一可启动JAR；可用packagePath明确')
        output = dest / 'app.jar'
        _ws_shutil.copyfile(jars[0], output)
        return 'jar', output
    dist = _ws_inside(directory, configured or 'dist')
    _ws_need((dist/'index.html').is_file(), '缺少实际构建后的index.html')
    output = dest / 'dist.zip'
    with _ws_zipfile.ZipFile(output, 'w', compression=_ws_zipfile.ZIP_DEFLATED) as archive:
        for path in sorted(dist.rglob('*')):
            _ws_need(not path.is_symlink(), '构建制品含符号链接')
            if path.is_file():
                archive.write(path, path.relative_to(dist).as_posix())
    return 'dist', output


def _ws_package():
    # The original stage_input helper is retained in the snapshot by Go.
    identity = _ws_identity()
    d = _ws_node('development-submit','development-handoff')
    receipt = _ws_node('development-submit','git-receipt')
    for value in (d, receipt):
        _ws_same(value, identity)
        _ws_need(value.get('deliveryMode') == 'workspace_v1' and value.get('commits') == {}, '不能以Git失败降级打包')
    _ws_need(receipt.get('status') == 'workspace_submitted' and receipt.get('sourceDigest') == d.get('sourceDigest') and
             _ws_source_files(_ws_Path('app')) == d['sourceFiles'], '源码与已冻结版本不符')
    archive = _ws_Path(d['sourceArchive'])
    _ws_need(archive.resolve().is_relative_to((_WS_ROOT/'source').resolve()) and not archive.is_symlink() and
             _ws_hash(archive) == d['sourceArchiveSHA256'], '冻结源码归档发生变化')
    parent = _ws_owned_path(_WS_ROOT / 'packages')
    parent.mkdir(exist_ok=True)
    round_folder = _ws_owned_path(parent / identity['roundId'])
    round_folder.mkdir(exist_ok=True)
    published = round_folder / str(_ws_uuid.uuid4())
    packages, checks = [], []
    try:
        with _ws_tempfile.TemporaryDirectory(prefix='workspace-build-', dir=parent) as temp:
            temp = _ws_Path(temp)
            checkout = temp / 'checkout'
            checkout.mkdir()
            # Source archives are produced by the server script, still extract
            # manually and verify exact bytes/modes before executing commands.
            expected = {'app/'+x['path']:x for x in d['sourceFiles']}
            with _ws_tarfile.open(archive, 'r:gz') as source:
                seen = set()
                for member in source:
                    row = expected.get(member.name)
                    _ws_need(row and member.isfile() and member.name not in seen and member.size == row['size'], '冻结源码归档成员无效')
                    seen.add(member.name)
                    target = checkout / member.name
                    target.parent.mkdir(parents=True, exist_ok=True)
                    with source.extractfile(member) as body, target.open('xb') as output:
                        _ws_shutil.copyfileobj(body, output)
                    target.chmod(row['mode'])
                    _ws_need(_ws_hash(target) == row['sha256'], '冻结源码字节不符')
                _ws_need(seen == set(expected), '冻结源码归档缺文件')
            _ws_need(_ws_source_files(checkout/'app') == d['sourceFiles'], '全新工作目录源码版本不符')
            staging = temp/'output'
            staging.mkdir()
            for index, service in enumerate(_ws_assigned('technical-evidence')['services']):
                directory = _ws_inside(checkout/'app', service['path'])
                _ws_need(directory.is_dir(), '服务源码目录不存在')
                for key in ('installCommand','buildCommand','testCommand'):
                    command = service.get(key)
                    if command:
                        checks.append({'serviceId':service['id'], 'kind':key,
                                       **_ws_command(directory,command,900 if key != 'testCommand' else 600)})
                _ws_need(_ws_source_files(checkout/'app') == d['sourceFiles'], '构建或测试修改了冻结源码')
                if service['kind'] in ('backend','frontend','shell','microfrontend'):
                    dest = staging/str(index)
                    dest.mkdir()
                    kind, path = _ws_collect_package(service,directory,dest)
                    packages.append({'serviceId':service['id'], 'kind':kind,
                                     'path':(published/path.relative_to(staging)).as_posix(),
                                     'sha256':_ws_hash(path), 'sourceDigest':d['sourceDigest']})
            _ws_need(packages, '没有可启动的提测制品')
            staging.rename(published)
        build = {**identity, 'deliveryMode':'workspace_v1', 'sourceDigest':d['sourceDigest'],
                 'sourceFiles':d['sourceFiles'], 'commits':{}, 'packages':packages, 'checks':checks,
                 'productReference':_ws_assigned('product-reference'),
                 'technicalReference':_ws_assigned('technical-reference')}
        _ws_write('test-packages.json',build)
        _ws_make_release(build)
    except Exception as exc:
        _ws_write('feedback.json',{**identity,'kind':'test-package-build','details':{'reason':str(exc)[-4800:]}})
        raise


def _ws_stamp(name, build):
    value = _ws_read(_WS_ROOT/name)
    value.update(deliveryMode='workspace_v1',sourceDigest=build['sourceDigest'])
    _ws_write(name,value)


def _ws_make_release(build):
    folder = _ws_owned_path(_WS_ROOT/'release')
    rows = []
    for row in build['sourceFiles']:
        rows.append({**row,'path':'app/'+row['path']})
    names = [p['path'] for p in build['packages']]
    names += [str(_WS_ROOT/name) for name in ('flow.json','current.json','development.json','git-receipt.json','test-packages.json')]
    for name in names:
        path = _ws_Path(name)
        _ws_need(path.is_file() and not path.is_symlink() and path.resolve().is_relative_to(_ws_Path.cwd()), '交付文件缺失或越界')
        rows.append({'path':path.as_posix(),'sha256':_ws_hash(path),'size':path.stat().st_size,
                     'mode':_ws_stat.S_IMODE(path.stat().st_mode)})
    _ws_need(len(rows) <= 10000 and sum(x['size'] for x in rows) <= _WS_LIMIT, '源码与制品超过10000文件或256MiB归档上限')
    with _ws_tempfile.TemporaryDirectory(prefix='release-', dir=_WS_ROOT) as temp:
        temp = _ws_Path(temp)
        archive = temp/'release.tar.gz'
        with _ws_tarfile.open(archive,'w:gz') as tar:
            for row in rows:
                _ws_need(_ws_hash(_ws_Path(row['path'])) == row['sha256'], '归档时版本漂移')
                _ws_add_file(tar,_ws_Path(row['path']),row['path'])
        _ws_verify_tar(archive, rows)
        _ws_need(archive.stat().st_size <= _WS_LIMIT, '压缩归档超过256MiB')
        output = temp/'output'
        output.mkdir()
        parts = []
        with archive.open('rb') as stream:
            for index in range(32):
                body = stream.read(_WS_PART)
                if not body:
                    break
                name = 'release-part-%02d.bin' % index
                (output/name).write_bytes(body)
                parts.append({'name':name,'size':len(body),'sha256':_ws_hashlib.sha256(body).hexdigest()})
            _ws_need(not stream.read(1), '归档分块超过32份')
        manifest = {**{k:build[k] for k in ('flowId','baseId','planDigest','roundId','sourceDigest')},
                    'version':'workspace_v1','archiveSHA256':_ws_hash(archive), 'archiveSize':archive.stat().st_size,
                    'sourceFiles':build['sourceFiles'],'files':rows,'parts':parts,
                    'packageHashes':{p['serviceId']:p['sha256'] for p in build['packages']}}
        (output/'release-manifest.json').write_text(_ws_json.dumps(manifest,ensure_ascii=False,indent=2)+'\n')
        (output/'restore.py').write_text(_WS_RESTORE_PROGRAM)
        build['releaseManifestSHA256'] = _ws_hash(output/'release-manifest.json')
        if folder.exists():
            history = _ws_owned_path(_WS_ROOT/'release-history')
            history.mkdir(exist_ok=True)
            folder.rename(history/str(_ws_uuid.uuid4()))
        output.rename(folder)
    _ws_write('test-packages.json',build)


def _ws_manifest_path():
    assigned = _ws_input_root()/'release-manifest.json'
    return assigned if assigned.is_file() else _WS_ROOT/'release/release-manifest.json'


def _ws_verify_release(build):
    _ws_need(build.get('deliveryMode') == 'workspace_v1' and build.get('commits') == {}, '交付模式不一致')
    path = _ws_manifest_path()
    _ws_need(_ws_hash(path) == build.get('releaseManifestSHA256'), '正式归档清单与提测版本不符')
    manifest = _ws_read(path)
    _ws_same(manifest,{k:build[k] for k in ('flowId','baseId','planDigest','roundId','sourceDigest')})
    _ws_need(_ws_digest(manifest['sourceFiles']) == build['sourceDigest'] and
             _ws_source_files(_ws_Path('app')) == manifest['sourceFiles'], '实际源码与已测版本不符')
    _ws_need(manifest['packageHashes'] == {p['serviceId']:p['sha256'] for p in build['packages']}, '制品清单与已测版本不符')
    for pkg in build['packages']:
        target = _ws_Path(pkg['path'])
        _ws_need(target.resolve().is_relative_to((_WS_ROOT/'packages').resolve()) and
                 target.is_file() and not target.is_symlink() and _ws_hash(target) == pkg['sha256'], '已测试制品缺失或变化')
    return manifest


def _ws_restore_inputs():
    _ws_materialize_flow()
    build = _ws_assigned('test-packages')
    manifest_path = _ws_manifest_path()
    _ws_need(_ws_hash(manifest_path) == build.get('releaseManifestSHA256'), '恢复清单不是当前已测版本')
    manifest = _ws_read(manifest_path)
    _ws_same(manifest,{k:build[k] for k in ('flowId','baseId','planDigest','roundId','sourceDigest')})
    with _ws_tempfile.TemporaryDirectory(prefix='workspace-restore-') as temp:
        temp = _ws_Path(temp)
        downloaded = temp/'download'
        downloaded.mkdir()
        _ws_shutil.copyfile(manifest_path, downloaded/'release-manifest.json')
        for index, part in enumerate(manifest['parts']):
            source = _ws_input_root()/('release-part-%02d.txt' % index)
            if not source.is_file():
                source = _WS_ROOT/'release'/part['name']
            _ws_shutil.copyfile(source,downloaded/part['name'])
        program = downloaded/'restore.py'
        program.write_text(_WS_RESTORE_PROGRAM)
        restored = temp/'restored'
        _ws_subprocess.run(['python3',str(program),str(restored)],check=True,timeout=120)
        for row in manifest['files']:
            source, target = restored/row['path'], _ws_Path(row['path'])
            _ws_owned_path(target)
            if target.exists():
                if row['path'].startswith('app/'):
                    _ws_need(not target.is_symlink() and _ws_hash(target) == row['sha256'] and
                             _ws_stat.S_IMODE(target.stat().st_mode) == row['mode'], '恢复将覆盖已修改源码，已停止')
                elif '/packages/' in row['path']:
                    _ws_need(not target.is_symlink() and _ws_hash(target) == row['sha256'], '恢复将覆盖不同制品，已停止')
                elif row['path'].endswith('flow.json'):
                    old = _ws_read(target)
                    _ws_same(old,{k:_ws_read(source)[k] for k in ('flowId','workspaceRunId','issueKey','deliveryMode')})
                else:
                    _ws_need(not target.is_symlink(), '恢复目标不能是链接')
                    _ws_shutil.copyfile(source,target)
            else:
                _ws_need(not any(p.is_symlink() for p in target.parents), '恢复目录不能是链接')
                target.parent.mkdir(parents=True,exist_ok=True)
                _ws_shutil.copyfile(source,target)
                target.chmod(row['mode'])
    _ws_write('test-packages.json',build)
    for name, target in (('workspace-qa-checkout','qa-checkout.json'),('workspace-qa-routing','qa-routing.json'),
                         ('workspace-acceptance-runtime','acceptance-runtime.json')):
        path = _ws_input_root()/(name+'.json')
        if path.is_file():
            value = _ws_read(path)
            _ws_same(value,{k:build[k] for k in ('flowId','baseId','planDigest','roundId','sourceDigest')})
            if target == 'acceptance-runtime.json' and (_WS_ROOT/target).exists():
                _ws_same(_ws_read(_WS_ROOT/target),{k:build[k] for k in ('flowId','baseId','planDigest','roundId','sourceDigest')})
            else:
                if target == 'acceptance-runtime.json':
                    value.update(runId='',processes=[])
                _ws_write(target,value)
    restore = _ws_input_root()/'workspace-restore-runtime.txt'
    if restore.is_file():
        _ws_need(not restore.is_symlink(), '测试恢复脚本不能是链接')
        _ws_shutil.copyfile(restore,_ws_owned_path(_WS_ROOT/'restore-runtime.py'))
    _ws_verify_release(build)


def _ws_confirm():
    build = _ws_assigned('test-packages')
    _ws_verify_release(build)
    receipt = _ws_node('acceptance-ready','acceptance-receipt')
    _ws_same(receipt,{k:build[k] for k in ('flowId','baseId','planDigest','roundId','sourceDigest')})
    _ws_need(receipt.get('deliveryMode') == 'workspace_v1' and receipt.get('repositories') == [] and
             receipt.get('commits') == {} and receipt.get('packageHashes') == {p['serviceId']:p['sha256'] for p in build['packages']}, '验收版本或范围不一致')
    run = _ws_os.environ['AGENTFLOW_RUN_ID']
    inputs = _ws_Path('.agentflow/inputs')
    _ws_need(any(p.is_file() for p in (inputs/(run+'--product-acceptance')/'decision.md',
                                     inputs/'product-acceptance'/'decision.md')), '产品验收审批记录缺失')
    receipt.update(status='workspace_confirmed',merges=[])
    _ws_write('acceptance-merge.json',receipt)


def _ws_export_release():
    build = _ws_assigned('test-packages')
    manifest = _ws_verify_release(build)
    folder = _ws_owned_path(_WS_ROOT/'release')
    folder.mkdir(exist_ok=True)
    src = _ws_manifest_path()
    _ws_owned_path(folder/'release-manifest.json')
    if src.resolve() != (folder/'release-manifest.json').resolve():
        _ws_shutil.copyfile(src,folder/'release-manifest.json')
    for index, part in enumerate(manifest['parts']):
        target = _ws_owned_path(folder/part['name'])
        if not target.exists():
            _ws_shutil.copyfile(_ws_input_root()/('release-part-%02d.txt' % index),target)
        _ws_need(_ws_hash(target) == part['sha256'] and target.stat().st_size == part['size'], '正式交付分块缺失或变化')
    _ws_owned_path(folder/'restore.py').write_text(_WS_RESTORE_PROGRAM)
    receipt = _ws_read(_WS_ROOT/'delivery-receipt.json')
    receipt.update(deliveryMode='workspace_v1',sourceDigest=build['sourceDigest'],
                   releaseManifestSHA256=build['releaseManifestSHA256'])
    _ws_write('delivery-receipt.json',receipt)
    path = _WS_ROOT/'final/交付.md'
    with path.open('a') as stream:
        stream.write('\n## 已测试工作区版本\n\n源码SHA-256：`'+build['sourceDigest']+'`。\n'
                     '下载release-manifest.json、全部release-part分块和restore.py到同一目录，'
                     '执行 `python3 restore.py 新目录`，校验后恢复源码、已测制品和版本信息。\n')


_WS_RESTORE_PROGRAM = r'''"""Restore a formally downloaded LoopForge workspace release into a new directory."""
import hashlib, json, os, pathlib, shutil, stat, sys, tarfile, tempfile
root=pathlib.Path(__file__).resolve().parent
target=pathlib.Path(os.path.abspath(sys.argv[1])) if len(sys.argv)==2 else None
def need(ok,message):
    if not ok: raise RuntimeError(message)
def sha(path):
    digest=hashlib.sha256()
    with path.open('rb') as stream:
        for block in iter(lambda: stream.read(1<<20),b''): digest.update(block)
    return digest.hexdigest()
def digest(value):
    return hashlib.sha256(json.dumps(value,ensure_ascii=False,sort_keys=True,separators=(',',':')).encode()).hexdigest()
need(target is not None,'请指定不存在的新恢复目录')
need(not target.is_symlink() and not any(p.is_symlink() for p in target.parents),'恢复目标及父目录不能是链接，请使用真实目录')
need(not target.exists(),'请指定不存在的新恢复目录')
m=json.loads((root/'release-manifest.json').read_bytes())
need(m['version']=='workspace_v1' and 0<len(m['parts'])<=32,'交付分块清单无效')
need(digest(m['sourceFiles'])==m['sourceDigest'],'源码清单摘要不符')
files={row['path']:row for row in m['files']}
need(0<len(files)<=10000 and len(files)==len(m['files']) and sum(x['size'] for x in files.values())<=256<<20,'恢复文件清单过大或重复')
for name,row in files.items():
    p=pathlib.PurePosixPath(name)
    need(name==p.as_posix() and not p.is_absolute() and '..' not in p.parts and
         (name.startswith('app/') or name.startswith('.loopforge-delivery/')) and
         not any(x in ('.git','.agentflow','.ssh','.aws','.kube') for x in p.parts) and
         type(row['size']) is int and 0<=row['size']<=256<<20 and type(row['mode']) is int and 0<=row['mode']<=0o777,'恢复路径、大小或模式无效')
for row in m['sourceFiles']:
    need(files.get('app/'+row['path'])=={**row,'path':'app/'+row['path']},'源码与恢复清单不一致')
target.parent.mkdir(parents=True,exist_ok=True)
with tempfile.TemporaryDirectory(prefix='.loopforge-restore-',dir=target.parent) as tmp:
    tmp=pathlib.Path(tmp)
    archive=tmp/'release.tar.gz'
    total=0
    with archive.open('xb') as out:
        for i,part in enumerate(m['parts']):
            need(part['name']=='release-part-%02d.bin'%i and 0<part['size']<=8<<20,'分块名称或大小无效')
            path=root/part['name']
            need(path.is_file() and not path.is_symlink() and path.stat().st_size==part['size'] and sha(path)==part['sha256'],'分块缺失或摘要不符')
            total+=part['size']
            need(total<=256<<20,'压缩归档过大')
            with path.open('rb') as stream: shutil.copyfileobj(stream,out)
    need(total==m['archiveSize'] and sha(archive)==m['archiveSHA256'],'完整归档摘要不符')
    staging=tmp/'restored'
    staging.mkdir()
    seen=set()
    with tarfile.open(archive,'r:gz') as tar:
        for member in tar:
            row=files.get(member.name)
            need(row is not None and member.name not in seen and member.isfile() and member.size==row['size'] and member.mode&0o7777==row['mode'],'归档成员越界、重复、缺失或模式不符')
            seen.add(member.name)
            path=staging/member.name
            path.parent.mkdir(parents=True,exist_ok=True)
            with tar.extractfile(member) as source,path.open('xb') as dest: shutil.copyfileobj(source,dest)
            path.chmod(row['mode'])
            need(sha(path)==row['sha256'],'恢复文件字节不符')
    need(seen==set(files),'归档缺少清单文件')
    staging.rename(target)
print('已校验并恢复源码、已测试制品及版本信息：'+m['sourceDigest'])
'''
