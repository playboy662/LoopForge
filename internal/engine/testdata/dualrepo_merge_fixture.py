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
for index in range(count):
    rid, path = 'local' + str(index), workspace / ('local' + str(index))
    remote = root / (rid + '.git')
    git(root, 'init', '--bare', '-b', 'test', str(remote))
    git(workspace, 'init', '-b', 'test', rid)
    git(path, 'remote', 'add', 'origin', str(remote))
    save(path / 'demo', 'base')
    git(path, 'add', 'demo')
    git(path, 'commit', '-m', '初始化隔离仓库，记录合并前基线')
    git(path, 'push', 'origin', 'test')
    base = git(path, 'rev-parse', 'HEAD')
    git(path, 'switch', '-c', 'work')
    save(path / 'demo', 'new')
    git(path, 'add', 'demo')
    git(path, 'commit', '-m', '记录隔离改动，验证已审提交精确合并')
    git(path, 'push', 'origin', 'work')
    commit = git(path, 'rev-parse', 'HEAD')
    design_id = 'design' + str(index)
    commits[design_id] = commit
    repositories.append(dict(id=design_id, repoPath=rid, access='change'))
    bindings.append(dict(repositoryId=rid, cloneUrl=str(remote), defaultBranch='test',
                         workBranch='work', workspaceDir=rid, baseBranch='test'))
    targets.append(dict(repoId=rid, repoPath=rid, branch='work', commit=commit,
                        targetBranch='test', targetCommit=base))
    remotes.append(dict(path=str(remote), before=base))
if case in ('readonly', 'second-readonly'): bindings[-1]['readOnly'] = True
if case == 'wrong-branch': bindings[0]['defaultBranch'] = 'main'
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
ref = dict(runId='b', digest='a' * 64)
identity = dict(flowId='F', baseId='b', planDigest=ref['digest'], roundId='round', commits=commits)
save(originals / 'technical-reference.json', ref)
save(originals / 'technical-evidence.json', dict(repositories=repositories))
save(originals / 'test-packages.json', dict(**identity, technicalReference=ref, packages=[dict(serviceId='svc1', sha256='b'*64), dict(serviceId='svc2', sha256='c'*64)]))
save(originals / 'database-evidence.json', dict(changesRequired=False))
save(originals / 'technical-design.md', 'doc2' if case == 'stale-doc' else 'doc')
receipt = dict(**identity, runId='lab', repositories=targets,
               originalHashes={'technical-design.md':hashlib.sha256(b'doc').hexdigest()},
               packageHashes={'svc1':'b'*64, 'svc2':'c'*64})
save(inputs / 'lab--acceptance-ready/acceptance-receipt.json', receipt)
print(json.dumps(dict(bindings=bindings, remotes=remotes)))
