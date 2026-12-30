"""Run the frozen acceptance script with real Linux /proc and a local test page."""
import functools
import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import threading

root, script = Path(sys.argv[1]), sys.argv[2]
delivery = root / '.loopforge-delivery'
inputs = root / '.agentflow/inputs/lab--delivery-input'
packages = json.loads((inputs / 'test-packages.json').read_bytes())
identity = {key: packages[key] for key in ('flowId', 'baseId', 'planDigest', 'roundId', 'commits')}
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=str(root))
with http.server.ThreadingHTTPServer(('127.0.0.1', 0), handler) as server:
    worker = threading.Thread(target=server.serve_forever, daemon=True)
    worker.start()
    try:
        stat = Path('/proc/self/stat').read_text()
        start = stat[stat.rfind(')') + 2:].split()[19]
        runtime = dict(identity, runId='lab', packageHashes={p['serviceId']: p['sha256'] for p in packages['packages']},
                       processes=[dict(pid=os.getpid(), startTime=start)],
                       entries=[dict(kind='frontend', port=server.server_port, path='/')])
        (delivery / 'acceptance-runtime.json').write_text(json.dumps(runtime))
        (delivery / 'acceptance-receipt.json').unlink(missing_ok=True)
        subprocess.run(['sh', script], cwd=root, check=True)
    finally:
        server.shutdown()
        worker.join()
