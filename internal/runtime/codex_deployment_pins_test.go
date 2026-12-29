package runtime

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// These pins are shipped with the platform and the shared development image,
// and used for CI's real CLI protocol tests. Keep them compatible with the
// gate tool's minimum supported version.
func TestShippedCodexPinsSupportToolApproval(t *testing.T) {
	pin := regexp.MustCompile(`@openai/codex@([^[:space:]]+)`)
	for _, file := range []string{
		"Dockerfile",
		"deploy/catalog/shared-runtime-assets/Dockerfile",
		".github/workflows/platform.yml",
	} {
		t.Run(file, func(t *testing.T) {
			content, err := os.ReadFile(filepath.Join("..", "..", file))
			if err != nil {
				t.Fatal(err)
			}
			matches := pin.FindAllStringSubmatch(string(content), -1)
			if len(matches) == 0 {
				t.Fatal("missing pinned Codex CLI")
			}
			for _, match := range matches {
				version := match[1]
				if !SupportsCodexToolVersion(version) {
					t.Errorf("Codex CLI %s does not support tool approval (minimum %s)", version, CodexToolMinimum)
				}
			}
		})
	}
}
