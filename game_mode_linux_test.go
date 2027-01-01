package main

import (
	"context"
	"encoding/json"
	"gamesync/internal/core"
	"gamesync/internal/steam"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModeTicketOneUse(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	valid := modeTicket{GameID: "game", AppID: "333600", Boot: "boot", Created: now}
	for _, tc := range []struct {
		app, boot string
		age       time.Duration
		ok        bool
	}{
		{"333600", "boot", time.Minute, true}, {"42 /other", "boot", 0, false}, {"0", "boot", 0, false}, {"333600", "boot", 5 * time.Minute, false}, {"333600", "new", time.Second, false},
	} {
		ticket := valid
		ticket.AppID = tc.app
		data, _ := json.Marshal(ticket)
		if err := saveModeFile(dir, modeTicketFile, data); err != nil {
			t.Fatal(err)
		}
		_, err := takeTicket(dir, now.Add(tc.age), tc.boot)
		if (err == nil) != tc.ok {
			t.Fatalf("ticket %+v error %v", tc, err)
		}
		if _, err = takeTicket(dir, now, "boot"); !os.IsNotExist(err) {
			t.Fatal("ticket reused")
		}
	}
}

func TestModeSteamReady(t *testing.T) {
	home := t.TempDir()
	proc := filepath.Join(home, "proc")
	pid := filepath.Join(proc, "42")
	for _, d := range []string{filepath.Join(home, ".steam"), filepath.Join(pid, "fd")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	put := func(path, data string) {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(home, ".steam", "steam.pid"), "42\n")
	put(filepath.Join(pid, "cmdline"), "steam\x00-steamdeck\x00")
	put(filepath.Join(pid, "environ"), "OTHER=sample\x00DISPLAY=:7\x00GAMESCOPE_WAYLAND_DISPLAY=gamescope-0\x00")
	if err := os.Symlink("/steamrtarm64/steam", filepath.Join(pid, "exe")); err != nil {
		t.Fatal(err)
	}
	if _, ready := modeSteamEnv(proc, home); ready {
		t.Fatal("desktop steam selected")
	}
	put(filepath.Join(pid, "cmdline"), "steam\x00-gamepadui\x00-steamos3\x00")
	put(filepath.Join(pid, "cgroup"), "0::/gamescope-session-plus@steam.service")
	if _, ready := modeSteamEnv(proc, home); ready {
		t.Fatal("Steam selected before pipe ready")
	}
	if err := os.Symlink(filepath.Join(home, ".steam", "steam.pipe"), filepath.Join(pid, "fd", "15")); err != nil {
		t.Fatal(err)
	}
	env, ready := modeSteamEnv(proc, home)
	if !ready || strings.Contains(strings.Join(env, " "), "OTHER") || !strings.Contains(strings.Join(env, " "), "DISPLAY=:7") {
		t.Fatal("wrong game mode environment")
	}
}

func TestModeExitBacksUpAndSyncs(t *testing.T) {
	app, store, catalog, _ := newSyncCoordinatorFixture(t)
	g := addSyncCoordinatorGame(t, store, "mode-test", "old save")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: g.ID}); err != nil {
		t.Fatal(err)
	}
	version := catalog.remoteManifest(g.ID).Version
	file := filepath.Join(g.SavePath, "profile.dat")
	if err := os.WriteFile(file, []byte("after playing"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	app.ctx = ctx
	defer app.shutdown(ctx)
	app.markGameRunning(g.ID, true)
	result := app.finishModeGame(ctx, g, 3*time.Minute)
	got := store.Snapshot().Games[0]
	if !strings.Contains(result, "同步成功，上传 1 项，下载 0 项") || !strings.Contains(result, "自动备份已上传") || got.PlayTime != 3 || len(got.BackupRegistry) == 0 || catalog.remoteManifest(g.ID).Version != version+1 {
		t.Fatalf("%s time=%v backups=%d old=%d now=%d", result, got.PlayTime, len(got.BackupRegistry), version, catalog.remoteManifest(g.ID).Version)
	}
	b := got.BackupRegistry[0]
	if _, err := os.Stat(core.ExistingBackupLocalPathForRecord(store.DataDir(), g.ID, b)); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(file)
	if err != nil || string(content) != "after playing" {
		t.Fatal("local save changed")
	}
}

func TestModeSlowExitDoesNotBlockPromptOrOtherGame(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	block := make(chan struct{})
	called := make(chan string, 2)
	q := modeUploads{finish: func(ctx context.Context, g core.Game, _ time.Duration) string {
		called <- g.ID
		select {
		case <-block:
		case <-ctx.Done():
		}
		return "done"
	}}
	q.waiting = []modeExit{{game: core.Game{ID: "first", Name: "first"}}, {game: core.Game{ID: "first", Name: "again"}}, {game: core.Game{ID: "second", Name: "second"}}}
	q.startNext(ctx)
	seen := map[string]bool{}
	for range 2 {
		select {
		case <-ctx.Done():
			t.Fatal("blocked")
		case id := <-called:
			seen[id] = true
		}
	}
	if !seen["first"] || !seen["second"] || len(q.waiting) != 1 {
		t.Fatal("wrong parallelism")
	}
	a, _, _, _ := newSyncCoordinatorFixture(t)
	a.steamDiscovery = &fakeSteamDiscovery{result: steam.DiscoveryResult{Items: []steam.DiscoveryItem{{AppID: "420110", Name: "Vol. 2", AppType: "game"}}}}
	if _, item := a.steamSessionTarget("420110"); item == nil || ctx.Err() != nil {
		t.Fatal("no prompt while uploading")
	}
	close(block)
	for range 2 {
		result := <-q.done
		delete(q.running, result.id)
	}
	q.startNext(ctx)
	if !strings.Contains((<-q.done).message, "again") {
		t.Fatal("lost queued job")
	}
}

func TestModeSwitchKeepsBothSaves(t *testing.T) {
	a, store, catalog, _ := newSyncCoordinatorFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a.ctx = ctx
	defer a.shutdown(ctx)
	ids := []string{"99000101", "99000102"}
	for _, id := range ids {
		g := addSyncCoordinatorGame(t, store, "test-"+id, "original")
		g.SteamAppID = id
		g.InstallPath = filepath.Join(g.SavePath, "mock.exe")
		if _, err := store.UpsertGame(g); err != nil {
			t.Fatal(err)
		}
		if _, err := a.RunSync(core.SyncRunRequest{GameID: g.ID}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(g.SavePath, "profile.dat"), []byte("after "+id), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sessions := steam.Sessions{}
	start := time.Now()
	step := func(sec int, changes ...steam.ProcessChange) {
		t.Helper()
		for _, e := range sessions.Observe(start.Add(time.Duration(sec)*time.Second), changes) {
			g, setup := a.steamSessionTarget(e.AppID)
			if setup != nil || g.ID != "test-"+e.AppID {
				t.Fatal("wrong game")
			}
			if e.Started {
				if !a.claimSteamGame(g) {
					t.Fatal("missing session")
				}
			} else {
				if !a.isGameRunning(g.ID) {
					t.Fatal("lost session")
				}
				a.markGameRunning(g.ID, false)
				status := a.finishModeGame(ctx, g, e.Duration)
				t.Log(e.AppID, status)
				if !strings.Contains(status, "自动备份已上传") || !strings.Contains(status, "同步成功，上传 1 项") {
					t.Fatal(status)
				}
			}
		}
	}
	step(0, steam.ProcessChange{AppID: ids[0], Started: true})
	step(60, steam.ProcessChange{AppID: ids[0]})
	step(62, steam.ProcessChange{AppID: ids[1], Started: true})
	step(70)
	step(182, steam.ProcessChange{AppID: ids[1]})
	step(192)
	for i, id := range ids {
		g, ok := a.localSteamGame(id)
		if !ok || g.PlayTime != float64(i+1) || len(g.BackupRegistry) != 1 || catalog.remoteManifest(g.ID).Version != 2 || a.isGameRunning(g.ID) {
			t.Fatalf("incorrect session for %s, minutes %v, backups %d", id, g.PlayTime, len(g.BackupRegistry))
		}
	}
}

func TestModeLaunchInspection(t *testing.T) {
	app, store, catalog, objects := newSyncCoordinatorFixture(t)
	g := addSyncCoordinatorGame(t, store, "mode-launch", "first")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: g.ID}); err != nil {
		t.Fatal(err)
	}
	g = store.Snapshot().Games[0]
	file := filepath.Join(g.SavePath, "profile.dat")
	check := func(status string) {
		t.Helper()
		result, err := core.InspectLaunchSync(context.Background(), g, &core.StorageGateway{Catalog: catalog, Objects: objects})
		if err != nil || result.Status != status || (status == "conflict" && !strings.Contains(result.Message, "profile.dat")) {
			t.Fatalf("expected %s, got %+v (%v)", status, result, err)
		}
	}
	later := time.Now().Add(8 * time.Hour)
	if err := os.Chtimes(file, later, later); err != nil {
		t.Fatal(err)
	}
	check("ready")
	if err := os.WriteFile(file, []byte("tablet"), 0600); err != nil {
		t.Fatal(err)
	}
	check("local_newer")
	remote := catalog.remoteManifest(g.ID)
	remote.Manifest.Files = append([]core.ManifestFile(nil), remote.Manifest.Files...)
	remote.Manifest.Files[0].SHA256 = strings.Repeat("a", 64)
	remote.Version++
	if err := catalog.SaveRemoteManifestIfVersion(context.Background(), remote, remote.Version-1); err != nil {
		t.Fatal(err)
	}
	check("conflict")
	if err := os.WriteFile(file, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	check("cloud_newer")
}
