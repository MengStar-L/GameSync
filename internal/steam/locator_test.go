package steam

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeSteamRootCandidatesPreservesPriorityAndDeduplicates(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	got := normalizeSteamRootCandidates([]string{
		"  \"" + root + "\"  ",
		strings.ToUpper(root),
		"",
	})
	if len(got) != 1 || got[0] != filepath.Clean(root) {
		t.Fatalf("candidates = %#v", got)
	}
}

func TestSelectSteamRootUsesFirstCandidateContainingSteamapps(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "missing")
	first := filepath.Join(base, "first")
	second := filepath.Join(base, "second")
	for _, root := range []string{first, second} {
		if err := os.MkdirAll(filepath.Join(root, "steamapps"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got, err := selectSteamRoot([]string{missing, first, second})
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Clean(first) {
		t.Fatalf("root = %q, want %q", got, first)
	}
}

func TestSelectSteamRootReportsNotFound(t *testing.T) {
	if _, err := selectSteamRoot([]string{filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("missing Steam root was accepted")
	}
}
