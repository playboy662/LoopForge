package domain

import (
	"path"
	"strings"
)

// ValidReviewPath is shared by the gate's draft check and the authoritative
// package reader. Names are relative to the directory for a single review.
func ValidReviewPath(kind, name string) bool {
	role, rest, ok := strings.Cut(name, "/")
	if !ok || strings.HasPrefix(name, ".") || strings.Contains(name, "/.") || !SafeWorkspaceRelPath(name) || path.Clean(name) != name || strings.ContainsAny(name, "\\:\x00\r\n") || len(name) > 450 || strings.TrimSpace(rest) == "" {
		return false
	}
	ext := path.Ext(rest)
	switch kind {
	case "product":
		return role == "requirements" && ext == ".md" || role == "prototypes" && ext == ".html"
	case "technical":
		return role == "sql" && ext == ".sql" || role == "technical" && ext == ".md"
	case "cases":
		return role == "cases" && ext == ".md"
	}
	return false
}

// A batch is a server receipt. Paths and checksums refer to the original files,
// never to rendered previews or text copied out of an approval message.
type ReviewFile struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
}
type ReviewBatch struct {
	NoUI             bool         `json:"noUI,omitempty"`
	Kind             string       `json:"kind"`
	Digest           string       `json:"digest"`
	Files            []ReviewFile `json:"files"`
	NoDatabaseChange bool         `json:"noDatabaseChange,omitempty"`
	Accepted         bool         `json:"accepted,omitempty"`
}
type ReviewChoice struct {
	Digest string       `json:"digest"`
	Files  []ReviewFile `json:"files"`
}
