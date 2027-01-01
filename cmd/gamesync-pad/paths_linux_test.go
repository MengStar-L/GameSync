package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPadSteamHintsAreOnlyPickerRoots(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	root := filepath.Join(home, ".local/share/Steam")
	remote := filepath.Join(root, "userdata/34/736190/remote")
	proton := filepath.Join(root, "steamapps/compatdata/736190/pfx/drive_c/users/steamuser")
	data := filepath.Join(home, ".local/share/gamesync-pad")
	for _, dir := range []string{remote, proton, data} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	hints := steamHints(context.Background(), "736190")
	if len(hints) != 2 || hints[0] != remote || hints[1] != proton {
		t.Fatalf("hints=%v", hints)
	}
	if _, err := saveDirectory(proton, data); err == nil {
		t.Fatal("bound a whole Proton profile")
	}
	if err := os.Symlink(home, filepath.Join(remote, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := saveDirectory(remote, data); err == nil {
		t.Fatal("accepted symlink in save tree")
	}
}
