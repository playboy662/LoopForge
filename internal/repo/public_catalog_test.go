package repo

import (
	"agentflow/internal/domain"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func publicCatalogTemplates(t *testing.T) map[string]GenericTemplate {
	t.Helper()
	raw, err := os.ReadFile("../../migrations/seed/001_public_catalog.sql")
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`^INSERT IGNORE INTO generic_templates .*VALUES \('([^']*)','[^']*','(.*)',UTC_TIMESTAMP\(\)\);$`)
	templates := map[string]GenericTemplate{}
	for _, line := range strings.Split(string(raw), "\n") {
		match := pattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		var template GenericTemplate
		payload := strings.NewReplacer(`\\`, `\`, `''`, `'`).Replace(match[2])
		if err := json.Unmarshal([]byte(payload), &template); err != nil {
			t.Fatal(err)
		}
		templates[match[1]] = template
	}
	if len(templates) != 6 {
		t.Fatalf("expected main plus five stage templates, got %d", len(templates))
	}
	return templates
}

// The production catalog must pass the user's task to every executable role.
// Each public role stores that brief in prompt, including {{input}}.
func TestPublicCatalogPassesRunInputToEveryRole(t *testing.T) {
	for id, template := range publicCatalogTemplates(t) {
		if err := domain.ValidateWorkflowPreparation(template.Workflow); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		if err := domain.ValidateWorkflowMetricStages(template.Workflow); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		for _, agent := range template.Agents {
			if !strings.Contains(agent.Prompt, "{{input}}") {
				t.Errorf("%s role %s drops the user's run input", id, agent.ID)
			}
			if err := domain.ValidateVerificationGates(agent.Verification); err != nil {
				t.Errorf("%s role %s: %v", id, agent.ID, err)
			}
		}
	}
}

// A code LOOP must not succeed with its changes only in the reclaimed
// workspace: the MR node runs after acceptance and before the summary, and
// its command gate blocks while a checkout has unpushed work.
func TestPublicCodeSOPsOpenMRBeforeDeliver(t *testing.T) {
	templates := publicCatalogTemplates(t)
	for _, id := range []string{GenericFullDeliveryWorkflowID + "-delivery"} {
		template, ok := templates[id]
		if !ok {
			t.Fatalf("%s missing", id)
		}
		next := map[string][]string{}
		for _, edge := range template.Workflow.Edges {
			next[edge.Source] = append(next[edge.Source], edge.Target)
		}
		if got := strings.Join(next["accept"], ","); got != "mr" {
			t.Errorf("%s: accept leads to %q, want mr", id, got)
		}
		if got := strings.Join(next["mr"], ","); got != "deliver" {
			t.Errorf("%s: mr leads to %q, want deliver", id, got)
		}
		var mrAgentID string
		for _, node := range template.Workflow.Nodes {
			if node.ID != "mr" {
				continue
			}
			mrAgentID = node.AgentID
			if len(node.ArtifactOutputs) != 1 || node.ArtifactOutputs[0].Name != "mr-body" || node.ArtifactOutputs[0].Path != "delivery/mr-body.md" {
				t.Errorf("%s: mr node must publish mr-body.md, got %+v", id, node.ArtifactOutputs)
			}
		}
		found := false
		for _, agent := range template.Agents {
			if agent.ID != mrAgentID {
				continue
			}
			found = true
			if len(agent.Verification) != 2 || agent.Verification[0].Mode != "command" || agent.Verification[0].ExecutionScope != "run" || len(agent.Verification[0].Commands) != 1 || agent.Verification[1].Mode != domain.VerificationModeMR || len(agent.Verification[1].Commands) != 0 {
				t.Errorf("%s: mr role needs a run-scoped push gate followed by an MR gate, got %+v", id, agent.Verification)
			}
			if !agent.Loop.Enabled || agent.Loop.OnExhausted != "human" {
				t.Errorf("%s: mr role must hand an unresolved push to a person, got %+v", id, agent.Loop)
			}
			if !strings.Contains(agent.Prompt, "{{existingMR}}") {
				t.Errorf("%s: mr role drops the existing MR context", id)
			}
			if !strings.Contains(agent.Prompt, "git credential fill") || strings.Contains(agent.Prompt, "$AGENTFLOW_GIT_TOKEN") {
				t.Errorf("%s: mr role must use per-host Git credentials", id)
			}
		}
		if !found {
			t.Errorf("%s: mr node references missing role %q", id, mrAgentID)
		}
	}
	for _, node := range templates[GenericFullDeliveryWorkflowID+"-product"].Workflow.Nodes {
		if node.ID == "mr" {
			t.Errorf("product LOOP delivers documents only and must not open an MR")
		}
	}
}

// A fresh install gets only the seed, not migration 044. Without a rework
// target, a REJECT from the product review fails the run instead of sending
// design.md back.
func TestPublicProductReviewReworksDesign(t *testing.T) {
	for _, node := range publicCatalogTemplates(t)[GenericFullDeliveryWorkflowID+"-product"].Workflow.Nodes {
		if node.ID != "review" {
			continue
		}
		if node.RejectTo != "design" || node.MaxReworks != 3 {
			t.Fatalf("product review must rework design with a budget of 3, got rejectTo=%q maxReworks=%d", node.RejectTo, node.MaxReworks)
		}
		return
	}
	t.Fatal("product review node missing")
}

func TestPublicMRGateRequiresTheRunWorkBranchPushed(t *testing.T) {
	var gate string
	for _, agent := range publicCatalogTemplates(t)[GenericFullDeliveryWorkflowID+"-delivery"].Agents {
		if agent.ID == GenericFullDeliveryWorkflowID+"-mr" {
			gate = agent.Verification[0].Commands[0]
		}
	}
	if gate == "" {
		t.Fatal("mr gate missing")
	}
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	workspace := t.TempDir()
	passes := func(manifest ...string) bool {
		t.Helper()
		cmd := exec.Command("sh", "-lc", gate)
		cmd.Dir = workspace
		cmd.Env = append(os.Environ(), "AGENTFLOW_WORK_BRANCHES="+strings.Join(manifest, "\n"))
		return cmd.Run() == nil
	}
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	git(root, "init", "-q", "--bare", remote)
	seed := filepath.Join(root, "seed")
	git(root, "clone", "-q", remote, seed)
	write(filepath.Join(seed, "a.txt"), "a\n")
	git(seed, "add", ".")
	git(seed, "commit", "-qm", "init")
	git(seed, "push", "-q", "origin", "HEAD:main")
	write(filepath.Join(seed, "r.txt"), "release\n")
	git(seed, "add", ".")
	git(seed, "commit", "-qm", "release")
	git(seed, "push", "-q", "origin", "HEAD:release")

	write(filepath.Join(workspace, "requirement.md"), "doc\n")
	if !passes() {
		t.Fatal("a run without repositories must pass")
	}
	repo := filepath.Join(workspace, "app")
	git(workspace, "clone", "-q", remote, repo)
	git(repo, "checkout", "-qb", "work")
	app := "app\twork\tmain"
	write(filepath.Join(repo, ".agentflow", "state"), "x\n")
	write(filepath.Join(repo, "node_modules", "dep.js"), "x\n")
	if !passes(app) {
		t.Fatal("a repository the run left unchanged must pass; .agentflow and node_modules are ignored")
	}
	write(filepath.Join(repo, "a.txt"), "changed\n")
	write(filepath.Join(repo, "new.txt"), "new\n")
	if passes(app) {
		t.Fatal("modified and untracked files must block")
	}
	git(repo, "add", "a.txt", "new.txt")
	git(repo, "commit", "-qm", "change")
	if passes(app) {
		t.Fatal("an unpushed commit must block")
	}
	git(repo, "push", "-q", "origin", "HEAD:other")
	if passes(app) {
		t.Fatal("HEAD pushed to another branch must block while the work branch is not pushed")
	}
	git(repo, "push", "-q", "-u", "origin", "work")
	if !passes(app) {
		t.Fatal("a pushed work branch must pass")
	}
	write(filepath.Join(repo, "later.txt"), "later\n")
	git(repo, "add", ".")
	git(repo, "commit", "-qm", "later")
	if passes(app) {
		t.Fatal("a commit after the push must block")
	}
	git(repo, "push", "-q", "origin", "work")
	git(repo, "checkout", "-q", "-b", "elsewhere", "origin/main")
	if passes(app) {
		t.Fatal("a checkout moved off the work branch that holds the commits must block")
	}
	git(repo, "checkout", "-q", "work")
	if !passes(app) {
		t.Fatal("back on the pushed work branch must pass")
	}
	if passes("app\twork\tmissing") {
		t.Fatal("a target branch missing from origin must block")
	}

	release := filepath.Join(workspace, "svc")
	git(workspace, "clone", "-q", "-b", "release", remote, release)
	git(release, "checkout", "-qb", "fix")
	if !passes(app, "svc\tfix\trelease") {
		t.Fatal("a work branch with nothing beyond its frozen release target must pass")
	}
	if passes(app, "svc\tfix\tmain") {
		t.Fatal("measured against main the release commit is unpushed work and must block")
	}
}

func TestPublicFullDeliveryTopology(t *testing.T) {
	templates := publicCatalogTemplates(t)
	main := templates[GenericFullDeliveryWorkflowID].Workflow
	if len(main.Nodes) != 9 {
		t.Fatal("missing 00 entry point")
	}
	children := map[string]bool{}
	for _, n := range main.Nodes {
		if n.Type == "sop" {
			children[n.SOPWorkflowID] = true
		}
	}
	product := templates[main.ID+"-product"]
	if len(product.Rules) != 1 || len(product.Skills) != 1 {
		t.Fatal("missing shared delivery standards")
	}
	rule, skill := product.Rules[0], product.Skills[0]
	if rule.ID != "delivery-std-boundaries" || rule.ProjectID != "" || rule.Shared || rule.Disabled || rule.Content == "" ||
		skill.ID != "delivery-std-interface-review" || skill.ProjectID != "" || skill.Shared || skill.Disabled || skill.Content == "" || skill.Files["references/review.md"] == "" {
		t.Fatal("invalid built-in delivery standards")
	}
	uiRoles := map[string]bool{}
	for _, role := range []string{"prototype", "architect", "developer", "tester"} {
		uiRoles[main.ID+"-"+role] = true
	}
	total, reviews, owners, tickets := 0, 0, 0, 0
	for id, row := range templates {
		w := row.Workflow
		if id != w.ID || w.Status != "published" || !w.AutoSelectSandbox || w.SandboxProfileID != "" || w.ProjectID != "" || w.Shared || !w.Generic ||
			id != main.ID && (!IsDeliveryStage(id) || !children[id]) {
			t.Fatalf("invalid dependency %s", id)
		}
		for _, validate := range []func(domain.WorkflowDefinition) error{domain.ValidateWorkflowDAG, domain.ValidateWorkflowApprovers, domain.ValidateWorkflowRejectTargets, domain.ValidateWorkflowRunnerBindings} {
			if err := validate(w); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
		}
		total += len(w.Nodes)
		for _, a := range row.Agents {
			if a.ExecutorID != "" || a.ExecutionRunnerID != "" || a.Model != "" || a.ProjectID != "" || len(a.MCPServers) > 0 ||
				len(a.Rules) != 1 || a.Rules[0] != rule.ID {
				t.Fatalf("non-portable role %q", a.ID)
			}
			if uiRoles[a.ID] {
				if len(a.Skills) != 1 || a.Skills[0] != skill.ID {
					t.Fatalf("missing interface review for %s", a.ID)
				}
				delete(uiRoles, a.ID)
			} else if len(a.Skills) != 0 {
				t.Fatalf("unexpected skill for %s", a.ID)
			}
		}
		for _, n := range w.Nodes {
			if n.Type == "approval" {
				reviews++
				if n.RejectTo == "" {
					t.Fatal("missing approval rejection path")
				}
				if n.Approvers != nil {
					if len(n.Approvers.UserIDs) > 0 || len(n.Approvers.Roles) != 1 || n.Approvers.Roles[0] != "owner" || !n.RetainEnvironment || !n.RequireRejectReason {
						t.Fatal("invalid final review")
					}
					owners++
				}
			}
			if n.Type == domain.WorkflowNodeDefectIssue {
				tickets++
			}
		}
	}
	if len(uiRoles) != 0 {
		t.Fatalf("missing interface roles %v", uiRoles)
	}
	if total != 51 || reviews != 4 || owners != 1 || tickets != 1 {
		t.Fatalf("nodes=%d approvals=%d owners=%d defect steps=%d", total, reviews, owners, tickets)
	}
}

func TestFullDeliveryStageGates(t *testing.T) {
	templates := publicCatalogTemplates(t)
	dir := t.TempDir()
	t.Setenv("AGENTFLOW_RUN_REPOSITORIES_JSON", `[{"repositoryId":"demo","baseBranch":"main","workBranch":"topic"}]`)
	script := func(suffix, id string, pass bool) {
		t.Helper()
		for _, node := range templates[GenericFullDeliveryWorkflowID+suffix].Workflow.Nodes {
			if node.ID != id {
				continue
			}
			cmd := exec.Command("python3", "-I", "-c", node.Script)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); (err == nil) != pass {
				t.Fatalf("%s/%s: %v %s", suffix, id, err, out)
			}
			return
		}
		t.Fatalf("missing step %s/%s", suffix, id)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "delivery", name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AGENTFLOW_RUN_ID", "review-test")
	t.Setenv("AGENTFLOW_REVIEW_FILES", "{}")
	script("", "prepare", true)
	script("-product", "receive", true)
	script("-product", "draft", false)
	write("decision.json", `{"ready":false,"reason":"review design"}`)
	script("-development", "route", true)
	script("-development", "handoff", true)
	script("", "check-development", false)
	write("development.json", `{"versions":{"demo":"abc"}}`)
	for _, priority := range []string{"P0", "P1", "P2"} {
		write("results.json", `{"executed":2,"total":2,"versions":{"demo":"abc"},"defects":[{"priority":"`+priority+`","summary":"fixture"}]}`)
		script("-testing", "route", true)
		script("", "check-tests", priority == "P2")
		body, err := os.ReadFile(filepath.Join(dir, "delivery", "routing.json"))
		if err != nil || strings.Contains(string(body), `"submitDefectIssue": true`) != (priority == "P2") {
			t.Fatalf("ticket routing %s: %s", priority, body)
		}
	}
	write("results.json", `{"executed":0,"defects":[]}`)
	script("-testing", "route", false)
	write("results.json", `{"executed":2,"total":2,"versions":{"demo":"abc"},"defects":[]}`)
	if err := os.MkdirAll(filepath.Join(dir, "delivery/confirmed/cases"), 0700); err != nil {
		t.Fatal(err)
	}
	write("confirmed/cases/a.md", "abc")
	t.Setenv("AGENTFLOW_REVIEW_FILES", `{"delivery/confirmed/cases/a.md":"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}`)
	t.Setenv("AGENTFLOW_NODE_FEEDBACK", "rejected")
	script("-delivery", "receive", true)
	script("-delivery", "handoff", true)
	script("", "check-delivery", false)
	t.Setenv("AGENTFLOW_NODE_FEEDBACK", "")
	script("-delivery", "receive", true)
	script("-delivery", "environment", false)
	script("-delivery", "handoff", false)
}

func TestDeliveryReviewCollectionAndCleanup(t *testing.T) {
	templates := publicCatalogTemplates(t)
	for _, tc := range []struct {
		phase, kind string
		files       map[string]string
	}{
		{"product", "product", map[string]string{"requirements/仓库.md": "编号唯一", "prototypes/仓库/index.html": "<button>新增</button>", "prototypes/站点/index.html": "<button>查询</button>"}},
		{"architecture", "technical", map[string]string{"sql/warehouse.sql": "CREATE UNIQUE INDEX uk_warehouse ON warehouse(code);"}},
		{"architecture", "technical", map[string]string{"no-database-change": "true"}},
		{"architecture", "cases", map[string]string{"cases/仓库.md": "取消删除后，原记录仍存在。"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("AGENTFLOW_RUN_ID", "warehouse")
			root := filepath.Join(dir, "delivery/.lf-review/warehouse")
			folder := filepath.Join(root, tc.kind)
			for name, body := range tc.files {
				p := filepath.Join(folder, name)
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			wf := templates[GenericFullDeliveryWorkflowID+"-"+tc.phase].Workflow
			var pack, clean domain.WorkflowNode
			for _, n := range wf.Nodes {
				if n.ReviewKind == tc.kind {
					pack = n
				}
				if n.ID == tc.kind+"-cleanup" {
					clean = n
				}
			}
			run := func(script string, pass bool) {
				t.Helper()
				cmd := exec.Command("python3", "-I", "-c", script)
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); (err == nil) != pass {
					t.Fatalf("%v %s", err, out)
				}
			}
			if clean.ReviewCleanup != pack.ID || pack.ID == "" {
				t.Fatal("missing receipt link")
			}
			outside := filepath.Join(dir, "source.md")
			if err := os.WriteFile(outside, []byte("source"), 0600); err != nil {
				t.Fatal(err)
			}
			sym := filepath.Join(folder, "linked")
			if err := os.Symlink(outside, sym); err != nil {
				t.Fatal(err)
			}
			run(pack.Script, false)
			if err := os.Remove(sym); err != nil {
				t.Fatal(err)
			}
			run(pack.Script, true)
			p := filepath.Join(root, tc.kind+".json")
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			run("expected='wrong'\n"+clean.Script, false)
			cleanup := fmt.Sprintf("expected='%x'\n", sha256.Sum256(data)) + clean.Script
			run(cleanup, true)
			run(cleanup, true)
			for _, name := range []string{p, folder} {
				if _, err = os.Stat(name); !os.IsNotExist(err) {
					t.Fatal("temporary source retained")
				}
			}
			if b, err := os.ReadFile(outside); err != nil || string(b) != "source" {
				t.Fatal("user source changed")
			}
		})
	}
}
