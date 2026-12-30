"""Local bare repositories only; prepare the frozen delivery script's inputs."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys

root, case, count = Path(sys.argv[1]), sys.argv[2], int(sys.argv[3])
workspace = root / 'lab'
workspace.mkdir()
inputs = workspace / '.agentflow/inputs'
originals = inputs / 'lab--delivery-input'
delivery = workspace / '.loopforge-delivery'

def git(directory, *args):
    return subprocess.run(['git', '-C', str(directory), *args], check=True,
                          capture_output=True, text=True).stdout.strip()

def save(file, value):
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_text(value if isinstance(value, str) else json.dumps(value))

save(delivery / 'flow.json', dict(flowId='F', workspaceRunId='lab', issueKey='Q-1'))
if case != 'no-decision':
    save(inputs / 'lab--product-acceptance/decision.md', 'Isolated test decision')
bindings, targets, commits, repositories, remotes = [], [], {}, [], []
target_branch = 'release/integration' if case == 'alternate-target' else 'test'
for index in range(count):
    rid, path = 'local' + str(index), workspace / ('local' + str(index))
    remote = root / (rid + '.git')
    git(root, 'init', '--bare', '-b', target_branch, str(remote))
    git(workspace, 'init', '-b', target_branch, rid)
    git(path, 'remote', 'add', 'origin', str(remote))
    save(path / 'demo', 'base ' + rid)
    git(path, 'add', 'demo')
    git(path, 'commit', '-m', '初始化隔离仓库，记录合并前基线')
    git(path, 'push', 'origin', target_branch)
    base = git(path, 'rev-parse', 'HEAD')
    git(path, 'switch', '-c', 'work')
    save(path / 'demo', 'new ' + rid)
    git(path, 'add', 'demo')
    git(path, 'commit', '-m', '记录隔离改动，验证已审提交精确合并')
    git(path, 'push', 'origin', 'work')
    commit = git(path, 'rev-parse', 'HEAD')
    design_id = 'design' + str(index)
    commits[design_id] = commit
    repositories.append(dict(id=design_id, repoPath=rid, access='change'))
    bindings.append(dict(repositoryId=rid, cloneUrl=str(remote), defaultBranch=target_branch,
                         workBranch='work', workspaceDir=rid, baseBranch=target_branch))
    targets.append(dict(repoId=design_id, repoPath=rid, branch='work', commit=commit,
                        targetBranch=target_branch, targetCommit=base))
    remotes.append(dict(path=str(remote), branch=target_branch, before=base, source=commit))
if case == 'remote-reject-second':
    hook = Path(remotes[1]['path']) / 'hooks/pre-receive'
    save(hook, '#!/bin/sh\nexit 1\n')
    hook.chmod(0o755)
if case in ('readonly', 'second-readonly'): bindings[-1]['readOnly'] = True
if case == 'wrong-branch': bindings[0]['baseBranch'] = 'other-target'
if case == 'no-binding': bindings = None
if case == 'stale-target': targets[0]['targetCommit'] = '1' * 40
if case == 'stale-source': targets[0]['commit'] = '2' * 40
if case == 'package-mismatch': commits['design0'] = '3' * 40
if case == 'empty-target': targets = []
if case == 'partial': targets = targets[:1]
if case == 'extra': targets.append({**targets[0], 'repoId':'extra', 'repoPath':'extra'})
if case == 'duplicate': targets[-1] = targets[0]
if case == 'outside': targets[0]['repoPath'] = '../local0'
if case == 'duplicate-binding': bindings.append(bindings[0])
if case == 'wrong-design-id': targets[0]['repoId'] = 'local0'
if case == 'swapped-design-id': targets[0]['repoId'], targets[1]['repoId'] = targets[1]['repoId'], targets[0]['repoId']
if case == 'swapped-design-commit': targets[0]['commit'], targets[1]['commit'] = targets[1]['commit'], targets[0]['commit']
if case == 'ambiguous-design-path': repositories.append({**repositories[0], 'id': 'other'})
if case == 'conflicting-design-path':
    repositories.append({**repositories[0], 'id': 'other'})
    commits['other'] = '4' * 40
if case == 'ambiguous-design-id': repositories.append({**repositories[0], 'repoPath': 'other'})
if case == 'wrong-design-path': targets[0]['repoPath'] = 'local1'
if case == 'escaped-design-path': repositories[0]['repoPath'] = '../local0'
if case == 'noncanonical-design': repositories[0]['repoPath'] = 'other/../local0'
if case == 'noncanonical-receipt': targets[0]['repoPath'] = 'other/../local0'
ref = dict(runId='b', digest='a' * 64)
identity = dict(flowId='F', baseId='b', planDigest=ref['digest'], roundId='round', commits=commits)
save(originals / 'technical-reference.json', ref)
save(originals / 'technical-evidence.json', dict(repositories=repositories))
packages = []
for sid in ('svc1', 'svc2'):
    relative = '.loopforge-delivery/packages/' + sid + '.bin'
    save(workspace / relative, 'isolated tested package ' + sid)
    packages.append(dict(serviceId=sid, path=relative, sha256=hashlib.sha256((workspace / relative).read_bytes()).hexdigest()))
save(originals / 'test-packages.json', dict(**identity, technicalReference=ref, packages=packages))
save(originals / 'cases-reference.json', ref)
save(originals / 'product-reference.json', ref)
save(originals / 'test-plan.md', 'Approved isolated test plan')
save(inputs / 'lab--qa-route/qa-routing.json', dict(**identity, readyForDelivery=True, casesReference=ref, productReference=ref,
     caseDocumentSHA256=hashlib.sha256(b'Approved isolated test plan').hexdigest()))
save(originals / 'database-evidence.json', dict(changesRequired=False))
save(originals / 'technical-design.md', 'doc2' if case == 'stale-doc' else 'doc')
receipt = dict(**identity, runId='lab', repositories=targets,
               originalHashes={'technical-design.md':hashlib.sha256(b'doc').hexdigest()},
               packageHashes={p['serviceId']:p['sha256'] for p in packages})
save(inputs / 'lab--acceptance-ready/acceptance-receipt.json', receipt)
print(json.dumps(dict(bindings=bindings, remotes=remotes)))
