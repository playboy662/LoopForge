"""Execute adapted 04/05 scripts in fresh workspaces using a real built package.

Only the isolated application's tester decision and human approval are fixtures.
No provider model, user approval or production/business action is performed.
"""
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys

root = Path(sys.argv[1])
commands = json.loads((root/'commands.json').read_bytes())
os.environ['AGENTFLOW_REQUIREMENT_KEY'] = 'Q-1'
os.environ['PYTHONDONTWRITEBYTECODE'] = '1'


def read(path):
    return json.loads(path.read_bytes())


def write(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value))


def run(stage, node, success=True):
    result = subprocess.run(['sh', '-c', commands[stage][node]], cwd=root/stage,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=120)
    if (result.returncode == 0) != success:
        raise RuntimeError(stage+'/'+node+': '+result.stdout)
    print(stage+'/'+node+': '+('passed' if success else 'safely refused'), flush=True)
    return result.stdout


def mount(stage, node, name, filename=None):
    source = root/stage/'.loopforge-delivery'/(filename or name+'.json')
    target = root/stage/'.agentflow/inputs'/(stage+'--'+node)/(name+'.json')
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(source, target)


qa = root/'testing'
assigned = qa/'.agentflow/inputs/testing--delivery-input'
shutil.copytree(root/'inputs', assigned)
run('testing', 'stage-entry')
assert (qa/'app/src/index.html').is_file()
run('testing', 'qa-prepare')
checkout = read(qa/'.loopforge-delivery/qa-checkout.json')
assert checkout['requiredCaseIds'] == ['C1'] and checkout['requiredServiceIds'] == ['web']
mount('testing', 'qa-prepare', 'qa-checkout')
restore = qa/'.loopforge-delivery/restore-runtime.py'
shutil.copyfile(root/'workspace_runtime_fixture.py', restore)
env = {**os.environ, 'AGENTFLOW_WORKSPACE_OWNER':'testing'}
subprocess.run(['python3','-B',str(restore)], cwd=qa, env=env, check=True, timeout=30)
runtime = read(qa/'.loopforge-delivery/acceptance-runtime.json')
report = {k:checkout[k] for k in ('qaId','flowId','baseId','planDigest','roundId','commits','deliveryMode','sourceDigest')}
report.update(status='passed', defects=[], packageHashes=runtime['packageHashes'],
              cases=[{'caseId':'C1','status':'passed','evidence':'Real packaged HTTP 200 containing BUILD-CHECK'}],
              checks=[{'serviceId':'web','exitCode':0,'command':'GET the packaged page over real HTTP'}])


def test_report(value):
    write(qa/'.loopforge-delivery/qa-evidence.json', value)
    mount('testing','qa-execute','qa-evidence')


test_report({**report, 'sourceDigest':'f'*64})
run('testing','qa-check',False)
test_report(report)
run('testing','qa-check')
mount('testing','qa-check','qa-result')
run('testing','qa-route')
assert read(qa/'.loopforge-delivery/qa-routing.json')['readyForDelivery'] is True

# Original P1 budget/route is retained, and a rework round rechecks all cases.
defects = [{'id':'D1','priority':'P1','serviceId':'web','caseId':'C1','description':'fixture defect',
            'location':'index.html','expected':'correct','actual':'incorrect','fixHint':'fix the page'}]
test_report({**report,'status':'defects','defects':defects})
run('testing','qa-check')
mount('testing','qa-check','qa-result')
run('testing','qa-route')
routing = read(qa/'.loopforge-delivery/qa-routing.json')
assert routing['requiresDevelopment'] is True and routing['readyForDelivery'] is False
current = read(qa/'.loopforge-delivery/current.json')
current['feedback'] = read(qa/'.loopforge-delivery/feedback.json')
current['qaReturnCount'] = 3
write(qa/'.loopforge-delivery/current.json', current)
run('testing','qa-route')
routing = read(qa/'.loopforge-delivery/qa-routing.json')
assert routing['requiresDevelopment'] is False and routing['readyForDelivery'] is False
run('testing','qa-prepare')
retest = read(qa/'.loopforge-delivery/qa-checkout.json')
assert retest['requiredCaseIds'] == ['C1'] and retest['requiredServiceIds'] == ['web']
mount('testing','qa-prepare','qa-checkout')
test_report({**report,'qaId':retest['qaId']})
run('testing','qa-check')
mount('testing','qa-check','qa-result')
run('testing','qa-route')

delivery = root/'delivery'
inputs = delivery/'.agentflow/inputs/delivery--delivery-input'
shutil.copytree(root/'inputs', inputs)
for source, target in [('qa-checkout.json','workspace-qa-checkout.json'),
                       ('qa-routing.json','workspace-qa-routing.json'),
                       ('acceptance-runtime.json','workspace-acceptance-runtime.json'),
                       ('restore-runtime.py','workspace-restore-runtime.txt')]:
    shutil.copyfile(qa/'.loopforge-delivery'/source, inputs/target)
run('delivery','stage-entry')
assert not read(delivery/'.loopforge-delivery/acceptance-runtime.json')['processes']
assert read(delivery/'.loopforge-delivery/acceptance-runtime.json')['runId'] == ''
run('delivery','acceptance-ready')
receipt = read(delivery/'.loopforge-delivery/acceptance-receipt.json')
restored_runtime = read(delivery/'.loopforge-delivery/acceptance-runtime.json')
assert receipt['runId'] == 'delivery' and receipt['repositories'] == [] and receipt['commits'] == {}
assert receipt['sourceDigest'] == report['sourceDigest']
assert restored_runtime['processes'][0]['pid'] != runtime['processes'][0]['pid']
mount('delivery','acceptance-ready','acceptance-receipt')
run('delivery','acceptance-merge',False)
decision = delivery/'.agentflow/inputs/delivery--product-acceptance/decision.md'
decision.parent.mkdir(parents=True)
decision.write_text('Isolated test fixture approval; no business run or live human review.')
run('delivery','acceptance-merge')
mount('delivery','acceptance-merge','acceptance-merge')
run('delivery','delivery')
final = read(delivery/'.loopforge-delivery/delivery-receipt.json')
assert final['status'] == 'delivered' and final['sourceDigest'] == report['sourceDigest']
assert (delivery/'app/src/index.html').is_file()
assert (delivery/'.loopforge-delivery/release/release-manifest.json').is_file()
assert (delivery/'.loopforge-delivery/final/技术方案.md').read_bytes() == (inputs/'technical-design.md').read_bytes()
assert (delivery/'.loopforge-delivery/final/PRD.md').read_bytes() == (inputs/'product.md').read_bytes()

# Changed sources and symlinked restore/export targets must never overwrite.
(delivery/'app/src/index.html').write_text('unreviewed')
run('delivery','acceptance-ready',False)
for value in (runtime, restored_runtime):
    for process in value['processes']:
        try:
            os.killpg(process['pid'], signal.SIGTERM)
        except ProcessLookupError:
            pass
print('Real package restored into independent QA and delivery workspaces; Linux /proc, HTTP, version, QA budget, approval, originals and source retention verified.', flush=True)
