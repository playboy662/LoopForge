package engine

import (
	"agentflow/internal/domain"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestBusinessModuleOfflineDelivery(t *testing.T) {
	root := t.TempDir()
	run := func(name string, args ...string) error {
		cmd := exec.Command(name, args...)
		cmd.Dir = root
		return cmd.Run()
	}
	for _, name := range []string{"api", "web"} {
		if err := run("git", "init", "-q", "-b", "work", name); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "product-delivery/prototype"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"PRD.md", "prototype/index.html"} {
		if err := os.WriteFile(filepath.Join(root, "product-delivery", file), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	m := &domain.BusinessModule{ProductRepositoryID: "web", ProductDir: "docs/wms"}
	repos := []domain.RepositoryContext{{RepositoryID: "api", WorkspaceDir: "api", WorkBranch: "work"}, {RepositoryID: "web", WorkspaceDir: "web", WorkBranch: "work"}}
	cmd, err := productDeliveryCommand(m, repos)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "api"), filepath.Join(root, "web/docs")); err != nil {
		t.Fatal(err)
	}
	if run("sh", "-c", cmd) == nil {
		t.Fatal("symlink")
	}
	if err := os.Remove(filepath.Join(root, "web/docs")); err != nil {
		t.Fatal(err)
	}
	if err := run("sh", "-c", cmd); err != nil {
		t.Fatal(err)
	}
	if run("sh", "-c", cmd) == nil {
		t.Fatal("overwrote existing")
	}
	for _, file := range []string{"PRD.md", "prototype/index.html"} {
		if b, err := os.ReadFile(filepath.Join(root, "web/docs/wms", file)); err != nil || string(b) != "synthetic" {
			t.Fatal(file, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "api/docs")); !os.IsNotExist(err) {
		t.Fatal("wrong repo")
	}
	repos[1].ReadOnly = true
	if _, err := productDeliveryCommand(m, repos); err == nil {
		t.Fatal("read-only target")
	}
	if _, err := productDeliveryCommand(m, repos[:1]); err == nil {
		t.Fatal("missing target")
	}
}
