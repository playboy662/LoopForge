package web

import (
	"os/exec"
	"testing"
)

func TestCatalogSharedScopeAndPermissions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "catalog_scope_test.js", ".").CombinedOutput(); err != nil {
		t.Fatalf("catalog scope: %v\n%s", err, out)
	}
}
