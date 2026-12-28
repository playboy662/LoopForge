package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// This sink accepts only structured, low-cardinality metadata. Never copy
// request paths, caller IDs, prompts, raw errors or credentials into archives.
var httpLine = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d \[HTTP\] (GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS) /[^\s]* -> ([1-5]\d\d) \((-?\d{1,12}) bytes, ([0-9.hms]{1,24})\)$`)

func archiveSummary(raw []byte) string {
	line := strings.TrimSpace(string(raw))
	if m := httpLine.FindStringSubmatch(line); m != nil {
		category := "other"
		for _, prefix := range []string{"api/runs", "api/assistant", "api/auth", "api/health", "runners", "chatbot"} {
			if strings.HasPrefix(line[20:], "[HTTP] "+m[1]+" /"+prefix) {
				category = prefix
				break
			}
		}
		return fmt.Sprintf("http %s %s %s bytes=%s duration=%s", m[1], category, m[2], m[3], m[4])
	}
	lower := strings.ToLower(line)
	for _, kind := range []string{"panic", "fatal", "timeout", "deadline exceeded", "error", "failed", "warning", "失败", "超时"} {
		if strings.Contains(lower, kind) {
			return "platform " + kind
		}
	}
	return "platform info"
}

type platformArchive struct {
	mu    sync.Mutex
	path  string
	size  int64
	limit int64
	files int
	file  *os.File
}

func openPlatformArchive(dir string, limit int64, files int) (*platformArchive, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("platform log directory must be private")
	}
	a := &platformArchive{path: filepath.Join(dir, "platform.log"), limit: limit, files: files}
	return a, a.open()
}
func (a *platformArchive) open() error {
	f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		f.Close()
		return fmt.Errorf("invalid platform log permissions")
	}
	a.file = f
	a.size = st.Size()
	return nil
}
func (a *platformArchive) rotate() error {
	a.file.Close()
	a.file = nil
	for i := a.files - 1; i > 0; i-- {
		src := a.path
		if i > 1 {
			src = fmt.Sprintf("%s.%d", a.path, i-1)
		}
		if err := os.Rename(src, fmt.Sprintf("%s.%d", a.path, i)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return a.open()
}
func (a *platformArchive) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	line := time.Now().UTC().Format(time.RFC3339Nano) + " " + archiveSummary(p) + "\n"
	if a.file == nil {
		if err := a.open(); err != nil {
			return 0, err
		}
	}
	if a.size+int64(len(line)) > a.limit {
		if err := a.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := io.WriteString(a.file, line)
	a.size += int64(n)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
