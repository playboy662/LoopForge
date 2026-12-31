package web

import (
	"os/exec"
	"testing"
)

func TestApprovalDisplayTitles(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "approval_title_test.js", appBundlePath(t)).CombinedOutput(); err != nil {
		t.Fatalf("approval titles: %v\n%s", err, out)
	}
}
