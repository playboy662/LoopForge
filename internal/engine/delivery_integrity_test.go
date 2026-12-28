package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestDeliveryFinalReviewer(t *testing.T) {
	e, st := cvEEngine(t)
	e.executeRuns = false
	if err := st.PutUser(domain.User{ID: 22, StaffID: 22, LoginName: "not-owner"}); err != nil {
		t.Fatal(err)
	}
	gate := domain.WorkflowNode{ID: "accept", Type: "approval", Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleOwner}}}
	w := domain.WorkflowDefinition{ID: repo.DeliveryAcceptanceID, Tags: []string{"delivery-review-v1"}, Nodes: []domain.WorkflowNode{gate}}
	r := domain.Run{ID: "review-v4", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "waiting", ExecutionContext: domain.TelemetryContext{ProjectID: "platform", ResponsibleUserID: 22}, Nodes: map[string]*domain.NodeRun{"accept": {NodeID: "accept", Status: "waiting_approval", Attempt: 2, ReworkCount: 1}}}
	if err := st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	current := NodeExpectation{NodeID: "accept", Attempt: 2, ReworkCount: 1, Status: "waiting_approval"}
	stale := current
	stale.Attempt--
	rework := current
	rework.ReworkCount--
	for _, tc := range []struct {
		name     string
		actor    int64
		expected []NodeExpectation
	}{
		{"anonymous", 0, []NodeExpectation{current}}, {"responsible but not owner", 22, []NodeExpectation{current}}, {"unknown", 55, []NodeExpectation{current}}, {"missing round", 1, nil}, {"old attempt", 1, []NodeExpectation{stale}}, {"old rework", 1, []NodeExpectation{rework}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := e.ApproveBy(tc.actor, r.ID, gate.ID, "", tc.expected...); err == nil {
				t.Fatal("unexpected approval")
			}
			if err := e.RejectBy(tc.actor, r.ID, domain.RejectRequest{NodeID: "accept", Reason: "退回"}, tc.expected...); err == nil {
				t.Fatal("unexpected rejection")
			}
			got, _ := st.RunState(r.ID)
			if got.Nodes["accept"].Status != "waiting_approval" || len(got.Events) != 0 {
				t.Fatal("unauthorized side effect")
			}
		})
	}
	if err := e.ApproveBy(1, r.ID, "accept", "", current); err != nil {
		t.Fatal(err)
	}
	approved, ok := st.RunState(r.ID)
	if !ok || len(approved.Events) == 0 || approved.Events[0].Decision == nil || approved.Events[0].Decision.ActorID != 1 {
		t.Fatal("missing attributed approval after reload")
	}
	if err := e.ApproveBy(1, r.ID, "accept", "", current); err == nil {
		t.Fatal("duplicate approval")
	}
	r.ID = "admin"
	if _, err := st.GrantPlatformAdmin("not-owner"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	if err := e.ApproveBy(22, r.ID, "accept", "", current); err != nil {
		t.Fatal("admin approval", err)
	}
	r.ID = "legacy"
	r.WorkflowSnapshot.Tags = nil
	if err := st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	if err := e.Approve(r.ID, "accept", ""); err != nil {
		t.Fatal("legacy approval", err)
	}
}

func TestDeliveryCheckoutIntegrity(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=example@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = filepath.Join(dir, "code")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	write("code/warehouse", "a")
	git("init", "-q")
	git("add", "warehouse")
	git("commit", "-qm", "测试基线")
	sha := git("rev-parse", "HEAD")
	git("commit", "-qm", "测试切换版本", "--allow-empty")
	other := git("rev-parse", "HEAD")
	git("checkout", "-q", sha)
	r := cvERunnerRun("inspect", "runner-terminal")
	r.ExecutionContext.ParentRunID = "parent"
	r.ExecutionContext.ParentNodeID = "testing"
	r.ExecutionContext.WorkspaceRunID = "parent"
	r.WorkflowSnapshot.ID = repo.DeliveryTestingID("platform")
	r.WorkflowSnapshot.ProjectID = "platform"
	r.WorkflowID = r.WorkflowSnapshot.ID
	r.WorkflowSnapshot.Tags = []string{"delivery-review-v1", "generic-source:" + repo.DeliveryTestingTemplateID}
	r.Repositories = []domain.RepositoryContext{{RepositoryID: "warehouse", WorkspaceDir: "code"}}
	file := func(name, body string) domain.Artifact {
		p := "delivery/" + name
		write(p, body)
		return newArtifact(r.ID, deliveryInputNode, 0, name, p, "application/json", []byte(body))
	}
	proof := fmt.Sprintf(`{"ready":true,"versions":{"warehouse":"%s"}}`, sha)
	result := fmt.Sprintf(`{"executed":1,"total":1,"versions":{"warehouse":"%s"}}`, sha)
	const cases = `## [one] case
验收条件 {"mode":"restart","inputs":["nonce"],"control":"echo","expected":"nonce"}
## [two] recover
验收条件 {"mode":"change","inputs":["fresh"],"control":"save","expected":"busy","response":"POST /items 503"}`
	r.Artifacts = []domain.Artifact{file("development.json", proof), file("commits.md", sha), file("build.md", sha), file("confirmed/cases/warehouse.md", cases)}
	r.ExecutionContext.ProjectID = "platform"
	r.ExecutionContext.IssueID = "fixture"
	r.Nodes["test"] = &domain.NodeRun{NodeID: "test", Status: "succeeded", Attempt: 1}
	report := file("results.json", result)
	report.NodeID, report.Attempt = "test", 1
	// Reproduce a test executor writing the old SHA after switching commits.
	git("branch", "baseline", sha)
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprintf("native-change-%v", change), func(t *testing.T) {
			_, st := cvEEngine(t)
			e := New(st, runtime.NewManagerWithLimit(t.TempDir(), 1))
			node := domain.WorkflowNode{ID: "test", Type: "script", Name: "test", ScriptLanguage: "shell", MaxAttempts: 1, ExecutionScope: "run", ArtifactOutputs: []domain.ArtifactContract{{Name: "results", Path: "delivery/results.json", Required: true}}}
			if change {
				node.Script = "git -C code -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgSign=false -c core.hooksPath=/dev/null commit --allow-empty -qm 测试执行中切换版本 || exit 9\n"
			}
			node.Script += "printf %s " + shellSingleQuote(result) + " > delivery/results.json"
			local := r
			local.ExecutionContext = domain.TelemetryContext{ProjectID: "platform"}
			local.Repositories = []domain.RepositoryContext{{RepositoryID: "warehouse", WorkspaceDir: "code", LocalPath: filepath.Join(dir, "code"), BaseBranch: "baseline"}}
			local.WorkflowSnapshot.Nodes = []domain.WorkflowNode{node}
			local.Nodes = map[string]*domain.NodeRun{"test": {NodeID: "test", Status: "pending"}}
			leaseRunnerDispatch(t, e, local)
			e.executeNode(context.Background(), local.ID, local.WorkflowSnapshot, node)
			got, _ := st.RunState(local.ID)
			n := got.Nodes["test"]
			if n.Status != "failed" {
				t.Fatalf("unexpected result %s %s %s", n.Status, n.Error, n.Output)
			}
		})
	}
	run := func(command string) (string, error) {
		cmd := exec.Command("sh", "-c", command)
		cmd.Dir = dir
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	check := func(node string, pass bool, extra ...domain.Artifact) {
		t.Helper()
		command, err := deliveryCheckoutCommand(r, node, extra...)
		if err != nil {
			if pass {
				t.Fatal(err)
			}
			return
		}
		command = bindExecutionTarget(command, executionTarget{Scope: domain.ExecutionScopeRun, Repositories: r.Repositories})
		out, err := run(command)
		if (err == nil) != pass {
			t.Fatalf("%s expected pass=%v, %v %s", node, pass, err, out)
		}
	}
	check("receive", true)
	for _, file := range []string{"delivery/commits.md", "delivery/build.md"} {
		write(file, "tampered")
		check("receive", false)
		write(file, sha)
	}
	// Counts alone are not evidence. Exercise Git, archive and branch checks
	// independently using a synthetic, structurally valid receipt.
	check("test", false, report)
	v, err := deliveryScope(r, "runner-terminal")
	if err != nil {
		t.Fatal(err)
	}
	var shot bytes.Buffer
	if err := jpeg.Encode(&shot, image.NewGray(image.Rect(0, 0, 320, 200)), nil); err != nil {
		t.Fatal(err)
	}
	sample := domain.DeliveryEvidence{BuildCommand: []string{"test"}, BuildOutputSHA: v.Inputs, AppImage: "sha256:" + v.Inputs, BrowserImage: "sha256:" + v.Inputs, Verification: v, Task: "fixture", Port: 13400, Versions: map[string]string{"warehouse": sha}, Total: 1, Executed: 1, Defects: []string{}, Build: v.Inputs, Before: v.Inputs, After: v.Inputs, RestartCase: "one", BeforeScreenshot: shot.Bytes(), Cases: []domain.DeliveryCaseEvidence{{ID: "one", Observed: v.Criteria["one"], Screenshot: shot.Bytes(), Actions: json.RawMessage(`[{"op":"text"}]`), Assertions: []string{"fixture"}, Requests: []string{"GET / 200"}}}}
	sample.Total, sample.Executed = 2, 2
	sample.Cases = append(sample.Cases, domain.DeliveryCaseEvidence{
		ID: "two", Observed: v.Criteria["two"], Screenshot: shot.Bytes(), Intermediate: shot.Bytes(),
		Actions:    json.RawMessage(`{"id":"two","read":"/items","actions":[{"op":"response","method":"POST","path":"/items","status":503,"code":"busy"}]}`),
		Requests:   []string{"READ /items 200", "POST /items 503", "READ /items 200", "POST /items 201", "READ /items 200"},
		Assertions: []string{"code busy", "POST /items 503", "POST /items 201"}, ReadBefore: v.Inputs, ReadAfter: v.Inputs,
		Recovery: &domain.CreateRecovery{Read: "/items", Locked: true, Code: "busy", Counts: []int{0, 0, 1}, Row: []string{"fresh"}, Body: v.Inputs, RetryBody: v.Inputs, ReadRecovered: strings.Repeat("a", 64)},
	})
	body, _ := json.Marshal(sample)
	result = string(body)
	report = file("results.json", result)
	report.NodeID, report.Attempt = "test", 1
	e, st := cvEEngine(t)
	if _, err := e.deliveryReceipt(r, v.Runner, []domain.Artifact{report}); err == nil {
		t.Fatal("unattested output accepted")
	}
	task := domain.RunnerTask{ID: "fixture", Provider: "codex", Prompt: "check", NodeID: "test", RunID: r.ID, RunnerID: v.Runner, Status: domain.RunnerTaskSuccess, Attempt: 1, Invocation: &domain.RunnerInvocation{DeliveryVerification: &v}, Outputs: &domain.RunnerTaskOutputs{VerifiedDeliverySHA: report.SHA256}}
	if err := st.PutRunnerTask(task); err != nil {
		t.Fatal(err)
	}
	if _, err := e.deliveryReceipt(r, v.Runner, []domain.Artifact{report}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.deliveryReceipt(r, "other", []domain.Artifact{report}); err == nil {
		t.Fatal("cross-runner report")
	}
	if err := st.PutRunner(domain.Runner{ID: v.Runner, OwnerUserID: 1, Runtimes: []domain.RunnerRuntime{{Provider: "codex", AuthMode: domain.RuntimeAuthLocal, Status: domain.RuntimeStatusOnline}}, RunnerVersion: domain.RunnerVersionDeliveryEvidence}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunnerSharedProjects(v.Runner, 1, []string{"platform"}); err != nil {
		t.Fatal(err)
	}
	inv := &domain.RunnerInvocation{NodeID: "test", Executor: domain.ExecutorDefinition{Kind: "codex"}, ArtifactTransfer: true, CredentialSource: "local", CodexMCPPolicy: &domain.CodexMCPPolicy{ProjectID: v.Project, BrowserVerification: true}}
	if err := e.bindDeliveryVerification(r, v.Runner, inv); err != nil {
		t.Fatal(err)
	}
	inv.CodexMCPPolicy.BrowserVerification = false
	if err := e.bindDeliveryVerification(r, v.Runner, inv); err == nil {
		t.Fatal("missing browser permission")
	}
	inv.CodexMCPPolicy.BrowserVerification = true
	inv.CredentialSource = "personal"
	inv.CodexAPIKey = "fixture-private-canary"
	if err := e.bindDeliveryVerification(r, v.Runner, inv); err == nil {
		t.Fatal("auth drift")
	}
	if err := st.SetRunnerRuntimeAuthMode(v.Runner, "codex", domain.RuntimeAuthPersonal, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.bindDeliveryVerification(r, v.Runner, inv); err != nil {
		t.Fatal(err)
	}
	if !inv.DeliveryVerification.Matches(v) {
		t.Fatal("personal changed scope")
	}
	inv.CodexMCPPolicy.ProjectID = "other"
	if err := e.bindDeliveryVerification(r, v.Runner, inv); err == nil {
		t.Fatal("cross project")
	}
	inv.CodexMCPPolicy.ProjectID = v.Project
	inv.CodexAPIKey = " "
	if err := e.bindDeliveryVerification(r, v.Runner, inv); err == nil {
		t.Fatal("missing key")
	}
	inv.CodexAPIKey = ""
	inv.CredentialSource = "local"
	if err := e.bindDeliveryVerification(r, v.Runner, inv); err == nil {
		t.Fatal("fallback to machine login")
	}
	inv.CredentialSource = ""
	inv.NodeID = "environment"
	inv.Executor = domain.ExecutorDefinition{}
	for _, mutate := range []func(*domain.DeliveryEvidence){
		func(x *domain.DeliveryEvidence) { x.BeforeScreenshot = nil },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Recovery = nil },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Recovery.Locked = false },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Intermediate = nil },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Recovery.Counts[1] = 1 },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Recovery.Counts[2] = 2 },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Recovery.RetryBody = strings.Repeat("b", 64) },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Recovery.Row[0] = "other" },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Recovery.Code = "other" },
		func(x *domain.DeliveryEvidence) { x.Cases[1].ReadAfter = "" },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Recovery.ReadRecovered = x.Cases[1].ReadBefore },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Requests[3] = "POST /items 503" },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Requests[2] = "READ /other 200" },
		func(x *domain.DeliveryEvidence) { x.Cases[0].Requests = append(x.Cases[0].Requests, "GET /oops 500") },
		func(x *domain.DeliveryEvidence) { x.Cases[1].Requests = append(x.Cases[1].Requests, "POST /items 503") },
		func(x *domain.DeliveryEvidence) { x.Cases[0].Assertions = nil },
		func(x *domain.DeliveryEvidence) { x.Cases[0].ID = "different" },
		func(x *domain.DeliveryEvidence) { x.Cases[0].Observed.Control = "different" },
		func(x *domain.DeliveryEvidence) { x.Cases[0].Initial = &x.Cases[0].Observed.Expected },
		func(x *domain.DeliveryEvidence) { x.After = "" }, func(x *domain.DeliveryEvidence) { x.Verification.Project = "different" },
		func(x *domain.DeliveryEvidence) { x.Verification.Attempt++ },
		func(x *domain.DeliveryEvidence) { x.Cases = nil },
	} {
		var invalid domain.DeliveryEvidence
		_ = json.Unmarshal(body, &invalid)
		mutate(&invalid)
		if invalid.Validate(v) == nil {
			t.Fatal("bad evidence accepted")
		}
	}
	check("test", true, report)
	check("test", false, []domain.Artifact{}...)
	testingRun := r
	testingRun.Artifacts = slices.Clone(r.Artifacts)
	git("checkout", "-q", other)
	check("test", false, report)
	git("checkout", "-q", sha)
	write("code/warehouse", "dirty")
	check("test", false, report)
	git("add", "warehouse")
	check("test", false, report)
	git("restore", "--staged", "--worktree", "warehouse")
	write("code/extra", "untracked")
	check("test", false, report)
	if err := os.Remove(filepath.Join(dir, "code/extra")); err != nil {
		t.Fatal(err)
	}
	bad := file("results.json", strings.ReplaceAll(result, sha, other))
	check("test", false, bad)
	write("delivery/results.json", result)
	check("handoff", false)
	r.Artifacts = append(r.Artifacts, report)
	check("handoff", true)
	write("delivery/confirmed/cases/warehouse.md", "changed")
	check("handoff", false)
	write("delivery/confirmed/cases/warehouse.md", cases)
	source := r
	source.Status = "succeeded"
	source.Artifacts = slices.Clone(r.Artifacts)
	if err := st.PutRun(source); err != nil {
		t.Fatal(err)
	}
	parent := cvERunnerRun("parent", v.Runner)
	parent.ExecutionContext.ProjectID = v.Project
	parent.ExecutionContext.IssueID = v.Issue
	parent.Nodes["testing"] = &domain.NodeRun{NodeID: "testing", Status: "succeeded", ChildRunID: source.ID, Attempt: 1}
	parent.WorkflowSnapshot.Edges = []domain.WorkflowEdge{{Source: "testing", Target: "acceptance"}}
	if err := st.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	r.ID = "acceptance-run"
	r.ExecutionContext.ParentNodeID = "acceptance"
	r.Artifacts[len(r.Artifacts)-1].NodeID = deliveryInputNode
	r.WorkflowSnapshot.ID = repo.DeliveryAcceptanceID
	r.WorkflowID = r.WorkflowSnapshot.ID
	r.Artifacts = append(r.Artifacts, file("routing.json", `{"passed":true}`))
	if err := e.bindDeliveryVerification(r, v.Runner, inv); err != nil || inv.DeliveryVerification.Receipt != report.SHA256 {
		t.Fatal("environment", err)
	}
	check("mr", true)
	parent.Nodes["testing"].ChildRunID = "replaced"
	if err := st.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	if _, err := e.deliveryReceipt(r, v.Runner, nil); err == nil {
		t.Fatal("replaced test accepted")
	}
	parent.Nodes["testing"].ChildRunID = source.ID
	if err := st.PutRun(parent); err != nil {
		t.Fatal(err)
	}
	source.Nodes["test"].Attempt = 2
	source.Nodes["test"].Status = "failed"
	if err := st.PutRun(source); err != nil {
		t.Fatal(err)
	}
	if _, err := e.deliveryReceipt(r, v.Runner, nil); err == nil {
		t.Fatal("old task accepted after failed test")
	}
	source.Nodes["test"].Attempt = 1
	source.Nodes["test"].Status = "succeeded"
	if err := st.PutRun(source); err != nil {
		t.Fatal(err)
	}
	if _, err := e.deliveryReceipt(r, v.Runner, nil); err != nil {
		t.Fatal(err)
	}
	write("delivery/results.json", result+" ")
	check("mr", false)
	write("delivery/results.json", result)
	git("checkout", "-q", other)
	check("mr", false)
	check("handoff", false)
	git("checkout", "-q", sha)
	for _, node := range []string{"test", "mr"} {
		fixture := r
		var evidence []domain.Artifact
		if node == "test" {
			fixture = testingRun
			evidence = []domain.Artifact{report}
		}
		for _, pass := range []bool{true, false} {
			if !pass {
				git("checkout", "-q", other)
			}
			e, _ := cvEEngine(t)
			cvERunner(t, e, "runner-terminal", domain.RunnerStatusOnline, "terminal")
			// This separate checkout probe uses a fresh store and standalone lease.
			fixture.ExecutionContext.ParentRunID, fixture.ExecutionContext.ParentNodeID = "", ""
			owned := leaseRunnerDispatch(t, e, fixture)
			command, err := deliveryCheckoutCommand(owned, node, evidence...)
			if err != nil {
				t.Fatal(err)
			}
			command = bindExecutionTarget(command, executionTarget{Scope: domain.ExecutionScopeRun, Repositories: r.Repositories})
			workspace := runnerWorkspaceRel(owned, node)
			e.SetRunnerDispatchNotify(func(string) {
				task := e.repo.RunnerTasks()[0]
				if task.Invocation != nil || task.Workspace != workspace || task.NodeID != node {
					t.Fatal("probe changed checkout or workspace")
				}
				out, err := run(task.Command)
				status := domain.RunnerTaskSuccess
				if err != nil {
					status = domain.RunnerTaskFailed
				}
				cvEFinishQueuedTask(t, e, status, out, out, nil)
			})
			_, err = e.dispatchWorkspaceCommand(context.Background(), "runner-terminal", owned.ID, owned.Generation, node, workspace, command, nil, false)
			if (err == nil) != pass {
				t.Fatalf("runner expected pass=%v, %v", pass, err)
			}
		}
		git("checkout", "-q", sha)
	}
	write("code/warehouse", "legacy dirty")
	r.WorkflowSnapshot.Tags = nil
	check("receive", true)
}

func TestDeliveryLegacyAttachmentBoundary(t *testing.T) {
	e, st := cvEEngine(t)
	ec := domain.TelemetryContext{ProjectID: "platform", IssueID: "handoff-legacy"}
	if err := st.PutIssue(domain.Issue{ID: ec.IssueID, ProjectID: ec.ProjectID, Title: "仓库修改", Description: "取消后保留仓库"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutRepository(domain.Repository{ID: "stage", ProjectID: ec.ProjectID, Name: "Stage", CloneURL: "https://example.test/stage.git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	var files []repo.IssueAttachment
	for _, name := range []string{"design.md", "architecture.md", "schema.md", "cases.md"} {
		files = append(files, repo.IssueAttachment{ID: "file-" + name, Name: name, Kind: repo.IssueAttachmentKindFile, Size: 4, Data: []byte("case")})
	}
	if _, err := st.AddIssueAttachments(ec.IssueID, files, 10, 1<<20); err != nil {
		t.Fatal(err)
	}
	w := domain.WorkflowDefinition{ID: repo.DeliveryDevelopmentID, Status: "published", Generic: true}
	repos := []domain.RepositoryContext{{RepositoryID: "stage", CloneURL: "https://example.test/stage.git"}}
	if got, err := e.deliveryInputs(&w, repos, ec); err != nil || len(got) < 4 {
		t.Fatalf("legacy handoff: %v (%d files)", err, len(got))
	}
	w.Tags = []string{"delivery-review-v1"}
	if _, err := e.deliveryInputs(&w, repos, ec); err == nil || !strings.Contains(err.Error(), "已确认的上游交接") {
		t.Fatalf("unconfirmed attachments: %v", err)
	}
}

func TestDeliveryAcceptanceFeedback(t *testing.T) {
	e, st := cvEEngine(t)
	e.executeRuns = false
	const note = "工作区故障后重试"
	w := domain.WorkflowDefinition{ID: repo.DeliveryAcceptanceID, Tags: []string{"delivery-review-v1"}, Nodes: []domain.WorkflowNode{
		{ID: "receive", Type: "script"}, {ID: "accept", Type: "approval", RequireRejectReason: true, RejectTo: "receive", Approvers: &domain.NodeApprovers{Roles: []string{domain.ApproverRoleOwner}}},
	}, Edges: []domain.WorkflowEdge{{Source: "receive", Target: "accept", When: "success"}}}
	r := domain.Run{ID: "final-feedback", WorkflowID: w.ID, WorkflowSnapshot: w, Status: "waiting", ExecutionContext: domain.TelemetryContext{ProjectID: "platform"}, Nodes: map[string]*domain.NodeRun{
		"receive": {NodeID: "receive", Attempt: 1, Status: "succeeded"}, "accept": {NodeID: "accept", Attempt: 1, Status: "waiting_approval"},
	}}
	if err := st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	if err := e.RejectBy(1, r.ID, domain.RejectRequest{NodeID: "accept", Reason: note}, NodeExpectation{NodeID: "accept", Attempt: 1, Status: "waiting_approval"}); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", e.bindScriptContext(r, "receive", `printf %s "$AGENTFLOW_NODE_FEEDBACK"`))
		if out, err := cmd.Output(); err != nil || string(out) != want || r.Nodes["receive"].Feedback != note {
			t.Fatalf("feedback %q want %q: %v", out, want, err)
		}
	}
	r, _ = st.RunState(r.ID)
	check(note)
	r.Nodes["accept"].Attempt++
	check("")
	r.Nodes["accept"].Attempt--
	r.Status = "failed"
	r.Nodes["receive"].Status = "failed"
	if err := st.PutRun(r); err != nil {
		t.Fatal(err)
	}
	if err := e.Retry(r.ID, "receive", note, ""); err != nil {
		t.Fatal(err)
	}
	r, _ = st.RunState(r.ID)
	check("")
}

func TestDeliveryRetryRequiresOwnedReceipt(t *testing.T) {
	e, st := cvEEngine(t)
	const id = "run-receipt"
	rel := reviewPackagePath(id, "product")
	run := domain.Run{ID: id, WorkflowSnapshot: domain.WorkflowDefinition{Nodes: []domain.WorkflowNode{{ID: "pack", ReviewKind: "product"}}}, Nodes: map[string]*domain.NodeRun{"pack": {NodeID: "pack", Attempt: 2, ReworkCount: 1, ReviewRetryTask: "task1"}}}
	b := domain.ArtifactBlob{ID: domain.RunnerOutputBlobID("task1", rel), SHA256: sha256Hex([]byte("test")), Size: 4}
	task := domain.RunnerTask{ID: "task1", RunnerID: "owner", RunID: id, NodeID: "pack", Workspace: "dir", Provider: "terminal", Status: domain.RunnerTaskSuccess, Invocation: &domain.RunnerInvocation{RunID: id, NodeID: "pack", ArtifactTransfer: true, OutputFiles: []string{rel}, ReviewAttempt: 1, ReviewRework: 1}, Outputs: &domain.RunnerTaskOutputs{ReviewUpload: &b, FileErrors: map[string]string{rel: "missing response"}}}
	if err := st.PutRunnerTask(task); err != nil {
		t.Fatal(err)
	}
	check := func(runner, dir string, want bool) {
		t.Helper()
		inv := &domain.RunnerInvocation{OutputFiles: []string{rel}}
		err := e.bindReviewRetry(run, "pack", runner, dir, inv)
		if (err == nil) != want || want && inv.RetainedOutputSHA256[rel] != b.SHA256 {
			t.Fatalf("wrong retry authorization %v", err)
		}
	}
	check("owner", "dir", true)
	check("other", "dir", false)
	check("owner", "foreign", false)
	run.Nodes["pack"].ReworkCount++
	check("owner", "dir", false)
	run.Nodes["pack"].ReworkCount--
	run.ID = "foreign"
	check("owner", "dir", false)
}

func TestDeliveryReviewedCriteria(t *testing.T) {
	const first = `## [01] echo
验收条件 {"mode":"restart","inputs":["a  b"],"control":"echo","expected":"a  b"}`
	const next = `
## [02] cancel
验收条件 {"mode":"unchanged","inputs":[],"control":"cancel","expected":"a  b"}`
	read := func(content string) error {
		return bindReviewedCriteria(&domain.DeliveryVerification{}, []domain.Artifact{{Path: "delivery/confirmed/cases/fixture.md", Content: content}})
	}
	const recovery = `
## [03] retry
验收条件 {"mode":"change","inputs":["new"],"control":"save","expected":"busy","response":"POST /items 503"}`
	if err := read(recovery + "\n" + first + next); err != nil {
		t.Fatal(err)
	}
	if err := read(first + next); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"## [01] title",
		first + strings.Replace(recovery, "[03]", "[00]", 1),
		first + strings.Replace(recovery, "POST", "GET", 1),
		first + strings.Replace(recovery, "503", "500", 1),
		first + strings.Replace(recovery, "503", "504", 1),
		first + strings.Replace(recovery, `["new"]`, "[]", 1),
		first + strings.Replace(recovery, "/items", "/items?q", 1),
		first + next + strings.ReplaceAll(next, "[02]", "[03]"),
		first + strings.ReplaceAll(next, "[02]", "[01]"),
		strings.Replace(first, "a  b", "a b", 1),
		first + strings.Replace(next, "[]", "null", 1),
		first + strings.Replace(next, "\"mode\"", "\"actions\":[],\"mode\"", 1),
		next,
	} {
		if read(bad) == nil {
			t.Fatal("ambiguous or incomplete condition accepted")
		}
	}
}
