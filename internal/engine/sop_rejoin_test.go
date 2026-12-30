package engine

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

func TestSOPRejoin(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run(fmt.Sprint("siblingFinished=", first), func(t *testing.T) {
			s, err := openPrivateExecutionTestStore()
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			e := New(s, runtime.NewManagerWithLimit(t.TempDir(), 4))
			marker := filepath.Join(t.TempDir(), "ok")
			child := domain.WorkflowDefinition{ProjectID: "platform", ID: "branch", Name: "Branch", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{
				{ID: "write", Name: "Write", Type: "script", ScriptLanguage: "shell", Script: "test -e " + marker + " && printf ready > result.md", MaxAttempts: 1, ArtifactOutputs: []domain.ArtifactContract{{Name: "result", Path: "result.md", Required: true}}},
				{ID: "review", Name: "Review", Type: "approval", MaxAttempts: 1},
			}, Edges: []domain.WorkflowEdge{{ID: "gate", Source: "write", Target: "review", When: "success"}}}
			other := domain.WorkflowDefinition{ProjectID: "platform", ID: "sibling", Name: "Sibling", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{ID: "gate", Name: "Cases", Type: "approval", MaxAttempts: 1}}}
			parent := domain.WorkflowDefinition{ProjectID: "platform", ID: "parent", Name: "Parent", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{
				{ID: "sub", Name: "Sub", Type: "sop", SOPWorkflowID: child.ID, MaxAttempts: 1},
				{ID: "other", Name: "Other", Type: "sop", SOPWorkflowID: other.ID, MaxAttempts: 1},
				{ID: "join", Name: "Join", Type: "command", Command: "true", MaxAttempts: 1},
			}, Edges: []domain.WorkflowEdge{{ID: "one", Source: "sub", Target: "join", When: "success"}, {ID: "two", Source: "other", Target: "join", When: "success"}}}
			for _, wf := range []domain.WorkflowDefinition{child, other, parent} {
				if err := s.PutWorkflow(wf); err != nil {
					t.Fatal(err)
				}
			}
			p, err := e.Start(parent.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			wait := func(id string, f func(domain.Run) bool) domain.Run {
				t.Helper()
				return waitRun(t, s, id, 10*time.Second, f)
			}
			p = wait(p.ID, func(v domain.Run) bool { return v.Nodes["sub"].Status == "failed" && v.Nodes["other"].ChildRunID != "" })
			cid, oid := p.Nodes["sub"].ChildRunID, p.Nodes["other"].ChildRunID
			wait(oid, func(v domain.Run) bool { return v.Status == "waiting" })
			if first {
				if err := e.Approve(oid, "gate", ""); err != nil {
					t.Fatal(err)
				}
				wait(p.ID, func(v domain.Run) bool { return v.Status == "failed" })
			}
			retry := func(i int) {
				t.Helper()
				ex := NodeExpectation{NodeID: "write", Status: "failed", Attempt: i}
				if err := e.Retry(cid, "write", "", "", ex); err != nil {
					t.Fatal(err)
				}
				if err := e.Retry(cid, "write", "", "", ex); err == nil {
					t.Fatal("duplicate retry")
				}
			}
			retry(1)
			wait(p.ID, func(v domain.Run) bool {
				return v.Nodes["sub"].Status == "failed" && v.Nodes["sub"].Attempt == 2 && (!first || v.Status == "failed")
			})
			e.resumeParentAfterChildRecovery(cid)
			if err := os.WriteFile(marker, nil, 0600); err != nil {
				t.Fatal(err)
			}
			retry(2)
			wait(cid, func(v domain.Run) bool {
				return v.Status == "waiting" && v.Nodes["review"].Status == "waiting_approval"
			})
			p, _ = s.RunState(p.ID)
			if p.Status != "running" || p.Nodes["sub"].Status != "running" || p.Nodes["join"].Attempt != 0 {
				t.Fatal("lost review or premature join")
			}
			if err := e.Approve(cid, "review", ""); err != nil {
				t.Fatal(err)
			}
			if !first {
				wait(p.ID, func(v domain.Run) bool { return v.Nodes["sub"].Status == "succeeded" && v.Nodes["join"].Attempt == 0 })
				if err := e.Approve(oid, "gate", ""); err != nil {
					t.Fatal(err)
				}
			}
			p = wait(p.ID, func(v domain.Run) bool { return v.Status == "succeeded" })
			e.resumeParentAfterChildRecovery(cid)
			p, _ = s.RunState(p.ID)
			count := 0
			for _, a := range p.Artifacts {
				if a.Name == "result" && a.NodeID == "sub" {
					count++
				}
			}
			if count != 1 || childRunsOf(s, p.ID) != 2 || p.Nodes["sub"].ChildRunID != cid || p.Nodes["other"].ChildRunID != oid || p.Nodes["sub"].Attempt != 3 || p.Nodes["other"].Attempt != 1 || p.Nodes["join"].Attempt != 1 {
				t.Fatalf("duplicate or missing handoff %d %+v", count, p.Nodes["sub"])
			}
		})
	}
}

func TestSOPRejoinRestore(t *testing.T) {
	worker, e, id := remoteWorkspaceRestoreFixture(t, "sqlite")
	serveWorkspaceRestoreWorker(t, worker, http.HandlerFunc(worker.HandleWorkspaceCheckpoint))
	p, _ := e.repo.RunState(id)
	n := &p.WorkflowSnapshot.Nodes[1]
	n.Type, n.SOPWorkflowID = "sop", "branch"
	p.Nodes["close"].ChildRunID = "child"
	if err := e.repo.PutRun(p); err != nil {
		t.Fatal(err)
	}
	c := syntheticFlow("branch", domain.TelemetryContext{ParentRunID: id, ParentNodeID: "close", WorkspaceRunID: id}, "check")
	c.ID, c.Status, c.Nodes["check"].Status = "child", "failed", "failed"
	c.WorkflowSnapshot.Nodes[0].Type = "command"
	if err := e.repo.PutRun(c); err != nil {
		t.Fatal(err)
	}
	if err := e.Retry(c.ID, "check", "", ""); err == nil {
		t.Fatal("cleaned workspace accepted")
	}
	if _, err := e.StartWorkspaceRestore(id); err != nil {
		t.Fatal(err)
	}
	if state := awaitWorkspaceRestore(t, e, id); state.Status != "ready" {
		t.Fatal(state)
	}
	if data, err := os.ReadFile(filepath.Join(worker.RunWorkspace(id), "README.md")); err != nil || string(data) != "saved changes" {
		t.Fatal("checkpoint content")
	}
	if err := e.Retry(c.ID, "check", "", ""); err != nil {
		t.Fatal(err)
	}
	p, _ = e.repo.RunState(id)
	c, _ = e.repo.RunState(c.ID)
	if !p.WorkspaceCleanedAt.IsZero() || p.Nodes["prepare"].Status != "succeeded" || p.Nodes["close"].ChildRunID != c.ID || p.Nodes["close"].Status != "pending" || c.AdmissionState != repo.AwaitingParentAdmission {
		t.Fatal("recovery not atomic")
	}
}

func TestSOPRejoinFences(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := New(s, runtime.NewManager(t.TempDir()))
	e.ConfigureExecution("", "", 0, false)
	p := syntheticFlow("owner", domain.TelemetryContext{}, "branch")
	p.Status, p.Nodes["branch"].Status, p.Nodes["branch"].ChildRunID = "running", "failed", "run-branch"
	c := syntheticFlow("branch", domain.TelemetryContext{ParentRunID: p.ID, ParentNodeID: "branch", WorkspaceRunID: p.ID}, "task")
	c.Status, c.Nodes["task"].Status = "failed", "failed"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutRun(p))
	must(s.PutRun(c))
	p, _ = s.RunState(p.ID)
	c, _ = s.RunState(c.ID)
	for _, key := range []string{"project", "issue", "workspace", "link", "flow", "id"} {
		wrong := c
		switch key {
		case "project":
			wrong.ExecutionContext.ProjectID = "other"
		case "issue":
			wrong.ExecutionContext.IssueID = "other"
		case "workspace":
			wrong.ExecutionContext.WorkspaceRunID = "other"
		case "link":
			wrong.ExecutionContext.ParentNodeID = "other"
		case "flow":
			wrong.WorkflowID = "other"
		case "id":
			wrong.ID = "other"
		}
		if handled, err := e.recoverParentLocked(t.Context(), wrong, nil); !handled || err == nil {
			t.Fatal(key)
		}
	}
	p.Nodes["branch"].Status = "pending"
	c.Status, c.Nodes["task"].Status = "running", "pending"
	must(s.TryAcquireRunLease(c.ID, "new-child", c.Generation, time.Minute))
	if s.PutRecoveredRun(p, []domain.Run{c}) == nil {
		t.Fatal("stale child lease")
	}
	c, _ = s.RunState(c.ID)
	if c.Status != "failed" {
		t.Fatal("partial child")
	}
	c.Status, c.Nodes["task"].Status = "running", "pending"
	must(s.TryAcquireRunLease(p.ID, "new-parent", p.Generation, time.Minute))
	if s.PutRecoveredRun(p, []domain.Run{c}) == nil {
		t.Fatal("stale parent lease")
	}
	p, _ = s.RunState(p.ID)
	if p.Nodes["branch"].Status != "failed" {
		t.Fatal("partial parent")
	}
	p.Nodes["branch"].Status = "pending"
	must(s.PutRecoveredRun(p, []domain.Run{c}))
	if s.PutRecoveredRun(p, []domain.Run{c}) == nil {
		t.Fatal("repeated transaction")
	}
	p, _ = s.RunState(p.ID)
	c, _ = s.RunState(c.ID)
	p.Nodes["branch"].Status = "running"
	p.Nodes["branch"].Attempt++
	must(s.PutRun(p))
	must(s.TryAcquireRunLease(c.ID, "waiter", c.Generation, time.Minute))
	c, _ = s.RunState(c.ID)
	c.Status = "running"
	if s.ResumeParkedChild(c, p, p.Nodes["branch"].Attempt-1) == nil {
		t.Fatal("stale waiter")
	}
	must(s.ReleaseRunLease(p.ID, p.OwnerInstanceID, p.Generation))
	must(s.TryAcquireRunLease(p.ID, "replacement", p.Generation, time.Minute))
	if s.ResumeParkedChild(c, p, p.Nodes["branch"].Attempt) == nil {
		t.Fatal("old generation")
	}
	p, _ = s.RunState(p.ID)
	must(s.ResumeParkedChild(c, p, p.Nodes["branch"].Attempt))
	if s.ResumeParkedChild(c, p, p.Nodes["branch"].Attempt) == nil {
		t.Fatal("second release")
	}
}

func TestSOPLegacyParentLinkIsUniqueAndUnmanaged(t *testing.T) {
	parent := syntheticFlow("parent", domain.TelemetryContext{}, "branch")
	node := reviewNode(parent.WorkflowSnapshot, "branch")
	child := syntheticFlow(node.SOPWorkflowID, domain.TelemetryContext{ParentRunID: parent.ID, WorkspaceRunID: parent.ID}, "task")
	parent.Nodes["branch"].ChildRunID = child.ID
	if !linkedSOP(parent, node, child) {
		t.Fatal("legacy explicit child link rejected")
	}
	parent.Nodes["other"] = &domain.NodeRun{ChildRunID: child.ID}
	if linkedSOP(parent, node, child) {
		t.Fatal("ambiguous legacy child link accepted")
	}
	delete(parent.Nodes, "other")
	parent.WorkflowSnapshot.Inputs = []domain.WorkflowInput{{Name: "explicit-source", WorkflowID: "upstream"}}
	if linkedSOP(parent, node, child) {
		t.Fatal("configured handoff accepted a missing reciprocal node")
	}
	child.ExecutionContext.ParentNodeID = node.ID
	if !linkedSOP(parent, node, child) {
		t.Fatal("complete configured link rejected")
	}
}
