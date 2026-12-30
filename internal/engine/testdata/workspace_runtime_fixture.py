"""Synthetic application's real package restore, Linux process and HTTP fixture."""
import functools
import hashlib
import http.server
import json
import os
from pathlib import Path
import socket
import subprocess
import time
import urllib.request
import uuid
import zipfile

delivery = Path('.loopforge-delivery')
build = json.loads((delivery/'test-packages.json').read_bytes())
package = build['packages'][0]
assert hashlib.sha256(Path(package['path']).read_bytes()).hexdigest() == package['sha256']
runtime_root = delivery/'qa-work'/str(uuid.uuid4())
runtime_root.mkdir(parents=True)
with zipfile.ZipFile(package['path']) as archive:
    for name in archive.namelist():
        assert not Path(name).is_absolute() and '..' not in Path(name).parts
    archive.extractall(runtime_root)
with socket.socket() as probe:
    probe.bind(('127.0.0.1', 0))
    port = probe.getsockname()[1]
process = subprocess.Popen(['python3', '-B', '-m', 'http.server', str(port), '--bind', '127.0.0.1',
                            '--directory', str(runtime_root)], start_new_session=True,
                           stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
try:
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    for attempt in range(80):
        try:
            with opener.open('http://127.0.0.1:%s/' % port, timeout=1) as response:
                body = response.read()
                assert response.status == 200 and b'BUILD-CHECK' in body
                assert body == (runtime_root/'index.html').read_bytes()
                break
        except OSError:
            time.sleep(.05)
    else:
        raise RuntimeError('real packaged HTTP did not start')
    raw = Path('/proc/%s/stat' % process.pid).read_text()
    start = raw[raw.rfind(')')+2:].split()[19]
    runtime = {k:build[k] for k in ('flowId','baseId','planDigest','roundId','commits','deliveryMode','sourceDigest')}
    runtime.update(runId=os.environ['AGENTFLOW_WORKSPACE_OWNER'],
                   packageHashes={p['serviceId']:p['sha256'] for p in build['packages']},
                   processes=[{'pid':process.pid,'startTime':start}],
                   entries=[{'kind':'frontend','port':port,'path':'/'}],
                   restoreScript='.loopforge-delivery/restore-runtime.py')
    (delivery/'acceptance-runtime.json').write_text(json.dumps(runtime))
except BaseException:
    process.terminate()
    process.wait(timeout=5)
    raise
