package engine

import (
	"fmt"
	"strings"

	"agentflow/internal/domain"
)

// A product node materializes the approved bundle only. Existing verification,
// approval and Git publishing nodes retain responsibility for their own gates.
func productDeliveryCommand(m *domain.BusinessModule, repos []domain.RepositoryContext) (string, error) {
	if m == nil || m.ProductRepositoryID == "" || !domain.ValidProductDir(m.ProductDir) {
		return "", fmt.Errorf("业务模块未指定产品交付仓或目录")
	}
	var target *domain.RepositoryContext
	for i := range repos {
		if repos[i].RepositoryID == m.ProductRepositoryID {
			if target != nil {
				return "", fmt.Errorf("产品交付仓重复")
			}
			target = &repos[i]
		}
	}
	if target == nil || writableWorkBranch(*target) == "" || target.ReadOnly || !domain.ValidProductDir(target.WorkspaceDir) || strings.EqualFold(strings.Split(target.WorkspaceDir, "/")[0], "product-delivery") {
		return "", fmt.Errorf("产品交付仓未绑定、目录不安全或没有可写工作分支")
	}
	return "python3 -I -c " + shellSingleQuote(productCopy) + " " + shellSingleQuote(target.WorkspaceDir) + " " + shellSingleQuote(target.WorkBranch) + " " + shellSingleQuote(m.ProductDir), nil
}

// Both local and Runner scripts start at the run root. Create new files
// exclusively and validate the complete tree before touching the checkout.
const productCopy = `
import os, pathlib, subprocess, sys, shutil
P = pathlib.Path
repo, branch, out = sys.argv[1:]
def check(ok):
    if not ok:
        sys.exit("Product delivery blocked: check branch, PRD.md, prototype/index.html, links and existing files")
def safe(p):
    for part in [p, *p.parents]:
        check(not part.is_symlink() and part.name.lower() != ".git")
repo = P(repo)
safe(repo)
def git(*args):
    return subprocess.check_output(["git","-C",str(repo),*args],text=True).strip()
check(git("rev-parse","--show-toplevel")==str(repo.resolve()) and git("branch","--show-current")==branch)
src = P("product-delivery")
safe(src)
check((src/"PRD.md").is_file() and (src/"prototype/index.html").is_file())
dest = repo/out
safe(dest)
files = []
for p in src.rglob("*"):
    safe(p)
    q = dest / p.relative_to(src)
    safe(q)
    check(not any((a/".git").exists() for a in [q,*q.parents] if a!=repo and repo in a.parents))
    if p.is_dir():
        check(not q.exists() or q.is_dir())
        continue
    check(p.is_file() and p.stat().st_nlink==1 and not q.exists())
    files.append((p,q))
for p,q in files:
    q.parent.mkdir(exist_ok=True,parents=True)
    with p.open("rb") as f, q.open("xb") as g:
        shutil.copyfileobj(f,g)
print("Product files:",len(files),dest)
`
