package main

import (
	"gamesync/internal/steam"
	"path/filepath"
	"testing"
	"time"
)

func TestPlatformSessionRecovery(t *testing.T) {
	s := steam.Sessions{}
	now := time.Now()
	windowsStart := mergePlatformChange(nil, "", "1388880", nil)
	if e := s.Observe(now, windowsStart); len(e) != 1 || !e[0].Started {
		t.Fatal(e)
	}
	if e := s.Observe(now.Add(time.Second), []steam.ProcessChange{{AppID: "1388880", Started: true}}); len(e) != 0 {
		t.Fatal("duplicate popup", e)
	}
	s.Observe(now.Add(2*time.Second), mergePlatformChange(nil, "1388880", "", nil))
	if e := s.Observe(now.Add(12*time.Second), nil); len(e) != 1 || e[0].Started {
		t.Fatal(e)
	}
}

func TestSteamWatchOnlyOneOwnerAndNoRuntimePrompts(t *testing.T) {
	a, store, _, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "managed", "save")
	game.SteamAppID = "333600"
	game.InstallPath = filepath.Join(game.SavePath, "test.exe")
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	a.steamDiscovery = &fakeSteamDiscovery{result: steam.DiscoveryResult{Items: []steam.DiscoveryItem{
		{AppID: "420110", AppType: "game", Name: "Vol. 2"},
		{AppID: "123", AppType: "tool", Name: "Sample"},
		{AppID: "456", AppType: "unknown", Name: "Proton 11.0"},
	}}}
	g, item := a.steamSessionTarget("333600")
	if g.ID != game.ID || item != nil || !a.claimSteamGame(g) || a.claimSteamGame(g) {
		t.Fatal("duplicate or missing owner")
	}
	a.markGameRunning(g.ID, false)
	if _, item = a.steamSessionTarget("420110"); item == nil || item.Name != "Vol. 2" {
		t.Fatal("missing prompt")
	}
	for _, id := range []string{"123", "456", "100"} {
		if g, item = a.steamSessionTarget(id); item != nil || g.ID != "" {
			t.Fatal("unrelated application", id)
		}
	}
}
