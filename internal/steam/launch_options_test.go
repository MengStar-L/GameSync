package steam

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLaunchOptionsRoundTrip(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "Game Sync", "GameSync.exe")
	for _, arg := range []string{"", "-novid", "env LANG=C %command% -x"} {
		raw := []byte("\"UserLocalConfigStore\"\n{\n\"Software\"\n{\n\"Valve\"\n{\n\"Steam\"\n{\n\"apps\"\n{\n\"333600\"\n{\n\"LaunchOptions\"\t\t" + strconv.Quote(arg) + "\n}\n\"420110\"\n{\n}\n}\n}\n}\n}\n}\n")
		enabled := map[string]bool{"333600": true, "420110": true}
		b, err := editLaunchOptions(raw, exe, enabled)
		if err != nil || strings.Count(string(b), launchFlag) != 2 {
			t.Fatal(err, string(b))
		}
		again, err := editLaunchOptions(b, exe, enabled)
		if err != nil || !bytes.Equal(b, again) {
			t.Fatal("not idempotent", err)
		}
		off, err := editLaunchOptions(b, exe, nil)
		if err != nil || !strings.Contains(string(off), strconv.Quote(arg)) || bytes.Contains(off, []byte(launchFlag)) {
			t.Fatal("uninstall", err)
		}
	}
}

func TestLaunchProfileReadOnly(t *testing.T) {
	if os.Getenv("GS_PROFILE_DRYRUN") != "1" {
		t.Skip()
	}
	path, err := localProfile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	b, err := editLaunchOptions(raw, exe, map[string]bool{"333600": true, "420110": true})
	if err != nil {
		t.Fatal(err)
	}
	t.Log("client open", clientOpen(), "profile size", len(raw), "edits", bytes.Count(b, []byte(launchFlag))-bytes.Count(raw, []byte(launchFlag)))
}
