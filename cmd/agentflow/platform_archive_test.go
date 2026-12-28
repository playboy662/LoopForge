package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlatformArchiveRotation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "log")
	for range 2 {
		a, err := openPlatformArchive(dir, 220, 3)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 20; i++ {
			for _, msg := range []string{"2026/12/23 17:11:24 [HTTP] GET /api/runs/private-secret -> 502 (15 bytes, 6ms)", "error: private-secret\nprivate-secret"} {
				if _, err = a.Write([]byte(msg)); err != nil {
					t.Fatal(err)
				}
			}
		}
		a.file.Close()
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 3 {
		t.Fatal(len(entries))
	}
	var data string
	for _, e := range entries {
		st, _ := e.Info()
		if st.Mode().Perm() != 0600 || st.Size() > 220 {
			t.Fatal("mode or size")
		}
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		data += string(b)
	}
	if strings.Contains(data, "private-secret") || !strings.Contains(data, "http GET api/runs 502") {
		t.Fatal("unsafe or missing metadata")
	}
}
