package main

import (
	"encoding/json"
	"gamesync/internal/core"
	"testing"
)

func TestQtBindings(t *testing.T) {
	a := NewApp()
	a.baseDir = t.TempDir()
	methods := desktopMethods(a)
	if len(methods) != 42 {
		t.Fatalf("Qt method count = %d", len(methods))
	}
	for _, key := range []string{"DownloadUpdate", "ApplyUpdateAndRestart", "CheckForUpdates", "shutdown", "ExportWindowState"} {
		if methods[key] != nil {
			t.Fatalf("unexpected method %s", key)
		}
	}
	value, err := callDesktop(methods["GetAppInfo"], nil)
	if err != nil || value.(core.AppInfo).Platform != core.PlatformKey() {
		t.Fatal("platform")
	}
	first, err := callDesktop(methods["IsFirstLaunch"], nil)
	if err != nil || first != true {
		t.Fatal("initial state")
	}
	if _, err := callDesktop(methods["SaveGame"], []json.RawMessage{json.RawMessage("42")}); err == nil {
		t.Fatal("untyped call accepted")
	}
	if _, err := callDesktop(methods["DeleteGameBackup"], nil); err == nil {
		t.Fatal("missing arguments")
	}
	if _, err := callDesktop(methods["OpenPath"], []json.RawMessage{json.RawMessage("\"\"")}); err == nil {
		t.Fatal("lost error result")
	}
}
