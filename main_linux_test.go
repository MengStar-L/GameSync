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
	if len(methods) != 46 {
		t.Fatalf("Qt method count = %d", len(methods))
	}
	for _, key := range []string{"DownloadUpdate", "ApplyUpdateAndRestart", "CheckForUpdates", "RestartForSteamSetup"} {
		if methods[key] == nil {
			t.Fatalf("missing method %s", key)
		}
	}
	for _, key := range []string{"shutdown", "ExportWindowState"} {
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

func TestLinuxMaintenance(t *testing.T) {
	const repo = "example/GameSync"
	asset := core.UpdatePlatformAsset{
		URL:    "https://github.com/" + repo + "/releases/download/v1.2.3/GameSync-Desktop-linux-arm64.tar.gz",
		SHA256: "hash", Size: 10,
	}
	checked := core.UpdateCheckResult{Status: core.UpdateStatusAvailable, Platform: "linux-arm64", LatestVersion: "1.2.3", Asset: asset}
	req := core.UpdateDownloadRequest{Asset: asset, Version: checked.LatestVersion}
	if !validLinuxUpdate(&checked, req, repo) {
		t.Fatal("valid release refused")
	}
	req.Asset.SHA256 = "from-renderer"
	if validLinuxUpdate(&checked, req, repo) {
		t.Fatal("untrusted hash")
	}
	a := NewApp()
	a.baseDir = t.TempDir()
	a.updateCheckState.Result = &checked
	a.runningGameIDsFn = func([]core.Game) map[string]bool { return nil }
	m := linuxMaintenance{app: a}
	dl := core.UpdateDownloadResult{Version: "1.2.3", ArchivePath: "verified", SHA256: "hash", Size: 10}
	if m.apply(dl) == nil {
		t.Fatal("accepted without download receipt")
	}
	m.pending = dl
	a.markGameRunning("playing", true)
	if m.apply(dl) == nil {
		t.Fatal("interrupted a game")
	}
	a.markGameRunning("playing", false)
	a.syncCoordinatorMu.RLock()
	if m.apply(dl) == nil {
		t.Fatal("interrupted a transfer")
	}
	a.syncCoordinatorMu.RUnlock()
	var event string
	a.runtimeEventFn = func(name string, payload any) { event = name }
	if err := m.apply(dl); err != nil || event != "desktop:install" || m.configure() == nil {
		t.Fatalf("unexpected restart %q %v", event, err)
	}
}
