package gatemcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRunProtocolAndValidation(t *testing.T) {
	resultPath := filepath.Join(t.TempDir(), "result.json")
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"human","reason":"ambiguous"}}}`,
		`{"jsonrpc":"2.0","id":31,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"pass","reason":"ok","findings":[{"title":"bad","extra":true}]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"rework","reason":"test failed","actionRequired":"fix it","findings":[{"title":"failure","evidence":"go test ./..."}]}}}`,
	}, "\n") + "\n"
	var output bytes.Buffer
	if err := Run(strings.NewReader(input), &output, resultPath); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"agentflow-gate", "submit_gate_result", "actionRequired is required", "finding contains unknown fields", "Gate result submitted"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("output missing %q:\n%s", want, output.String())
		}
	}
	var result gateResult
	raw, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if result.Decision != "rework" || result.Reason != "test failed" || len(result.Findings) != 1 {
		t.Fatalf("result=%+v", result)
	}
}

func TestWriteResultExclusiveAllowsOneSubmission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "result.json")
	const writers = 8
	var wg sync.WaitGroup
	wg.Add(writers)
	wins := make(chan struct{}, writers)
	for i := 0; i < writers; i++ {
		go func() {
			defer wg.Done()
			if err := writeResultExclusive(path, gateResult{Decision: "pass", Reason: "ok"}); err == nil {
				wins <- struct{}{}
			}
		}()
	}
	wg.Wait()
	close(wins)
	if got := len(wins); got != 1 {
		t.Fatalf("successful submissions=%d, want 1", got)
	}
}

func TestDecodeRouteValues(t *testing.T) {
	for _, raw := range []string{`{"decision":"pass","reason":"ok","route":"small"}`, `{"decision":"pass","reason":"ok","route":["small","frontend"]}`} {
		result, problem := decodeResult([]byte(raw))
		if problem != "" || len(result.Route) == 0 {
			t.Fatalf("decode %s: %q", raw, problem)
		}
	}
	for _, raw := range []string{`{"decision":"pass","reason":"ok","route":null}`, `{"decision":"pass","reason":"ok","route":[5]}`, `{"decision":"pass","reason":"ok","route":""}`} {
		if _, problem := decodeResult([]byte(raw)); problem == "" {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestRouteSchemaLimits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		route any
		valid bool
	}{
		{"label at limit", strings.Repeat("界", maxRouteLabelLen), true},
		{"label over limit", strings.Repeat("界", maxRouteLabelLen+1), false},
		{"labels at limit", makeLabels(maxRouteLabels), true},
		{"labels over limit", makeLabels(maxRouteLabels + 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"decision": "pass", "reason": "ok", "route": tc.route})
			if err != nil {
				t.Fatal(err)
			}
			_, problem := decodeResult(raw)
			if (problem == "") != tc.valid {
				t.Fatalf("problem=%q", problem)
			}
		})
	}
}

func makeLabels(n int) []string {
	labels := make([]string, n)
	for i := range labels {
		labels[i] = "label"
	}
	return labels
}

func TestToolsCallAcceptsPrefixedGateToolNames(t *testing.T) {
	accepted := []string{
		"submit_gate_result",
		" submit_gate_result ",
		"mcp__agentflow-gate__submit_gate_result",
		"agentflow-gate__submit_gate_result",
		"agentflow-gate_submit_gate_result",
		"agentflow-gate:submit_gate_result",
		"agentflow-gate/submit_gate_result",
		"agentflow-gate.submit_gate_result",
	}
	for _, toolName := range accepted {
		t.Run(toolName, func(t *testing.T) {
			resultPath := filepath.Join(t.TempDir(), "result.json")
			input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":` + strconvQuote(toolName) + `,"arguments":{"decision":"pass","reason":"ok"}}}` + "\n"
			var output bytes.Buffer
			if err := Run(strings.NewReader(input), &output, resultPath); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "Gate result submitted") {
				t.Fatalf("expected tool %q to succeed, got: %s", toolName, output.String())
			}
		})
	}
	rejected := []string{"", "unknown_tool", "submit_gate_result_extra", "other_submit_gate_result_v2", "__submit_gate_result"}
	for _, toolName := range rejected {
		t.Run("reject_"+toolName, func(t *testing.T) {
			resultPath := filepath.Join(t.TempDir(), "result.json")
			input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":` + strconvQuote(toolName) + `,"arguments":{"decision":"pass","reason":"ok"}}}` + "\n"
			var output bytes.Buffer
			if err := Run(strings.NewReader(input), &output, resultPath); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "unknown tool") {
				t.Fatalf("expected tool %q to be rejected, got: %s", toolName, output.String())
			}
		})
	}
}

func strconvQuote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func TestReviewDraftBeforeGatePass(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("AGENTFLOW_REVIEW_DRAFT", "run-1/technical")
	const base = "delivery/.lf-review/run-1/technical/"
	submit := func(decision string) string {
		t.Helper()
		var out bytes.Buffer
		req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_gate_result","arguments":{"decision":"` + decision + `","reason":"fixture"}}}`
		if err := Run(strings.NewReader(req), &out, decision+".json"); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	write := func(name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(base+name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(base+name, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	bad := "architecture/module/architecture.md"
	write("sql/module/schema.sql")
	write(bad)
	if out := submit("pass"); !strings.Contains(out, bad) || !strings.Contains(out, "technical/") {
		t.Fatal(out)
	}
	if _, err := os.Stat("pass.json"); !os.IsNotExist(err) {
		t.Fatal("invalid draft recorded a pass")
	}
	if out := submit("fail"); !strings.Contains(out, "Gate result submitted") {
		t.Fatal(out)
	}
	if b, err := os.ReadFile(base + bad); err != nil || string(b) != "original" {
		t.Fatal("draft changed")
	}
	if err := os.Remove(base + bad); err != nil {
		t.Fatal(err)
	}
	write("technical/module/architecture.md")
	if out := submit("pass"); !strings.Contains(out, "Gate result submitted") {
		t.Fatal(out)
	}
	if out := submit("pass"); !strings.Contains(out, "already submitted") {
		t.Fatal(out)
	}
}

func TestReviewCasesBeforePass(t *testing.T) {
	t.Chdir(t.TempDir())
	const path = "delivery/.lf-review/run/cases/cases/test.md"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const cases = `## [01] restart
验收条件 {"mode":"restart","inputs":["saved"],"control":"save","expected":"saved"}
## [02] recover
验收条件 {"mode":"change","inputs":["new"],"control":"save","expected":"busy","response":"POST /items 503"}`
	for _, status := range []string{"500", "699", "503"} {
		if err := os.WriteFile(path, []byte(strings.Replace(cases, "503", status, 1)), 0600); err != nil {
			t.Fatal(err)
		}
		err := checkReviewDraft("run/cases")
		if (err == nil) != (status == "503") || err != nil && !strings.Contains(err.Error(), "02") {
			t.Fatalf("%s: %v", status, err)
		}
	}
}
