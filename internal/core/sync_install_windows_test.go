package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMoveDownloadedFilePreservesConcurrentTarget(t *testing.T) {
	root := t.TempDir()
	syncSafetyFile(t, root, "temp", "remote")
	syncSafetyFile(t, root, "target", "local")
	if err := moveDownloadedFileNoReplace(filepath.Join(root, "temp"), filepath.Join(root, "target")); err == nil {
		t.Fatal("atomic install replaced an existing target")
	}
	assertSyncSafetyContent(t, root, "target", "local")
	if err := os.Remove(filepath.Join(root, "target")); err != nil {
		t.Fatal(err)
	}
	if err := moveDownloadedFileNoReplace(filepath.Join(root, "temp"), filepath.Join(root, "target")); err != nil {
		t.Fatal(err)
	}
	assertSyncSafetyContent(t, root, "target", "remote")
}
