package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gamesync/internal/core"
)

func TestSteamGateBeforeOriginalCommand(t *testing.T) {
	t.Setenv("SteamAppId", "333600")
	app, store, catalog, objects := newSyncCoordinatorFixture(t)
	g := addSyncCoordinatorGame(t, store, "preflight", "old")
	g.SteamAppID = "333600"
	g.InstallPath = filepath.Join(g.SavePath, "dummy.exe")
	g.Sync.ConflictStrategy = "remote"
	if _, err := store.UpsertGame(g); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RunSync(core.SyncRunRequest{GameID: g.ID}); err != nil {
		t.Fatal(err)
	}
	setCloud := func(text string) {
		folder := t.TempDir()
		file := filepath.Join(folder, "profile.dat")
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		manifest, err := core.BuildLocalManifest(folder, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		remote := catalog.remoteManifest(g.ID)
		remote.Version++
		remote.Manifest = manifest
		remote.Manifest.Version = remote.Version
		if err := objects.PutObjectFromFile(context.Background(), "games/"+g.ID+"/objects/"+manifest.Files[0].SHA256, file); err != nil {
			t.Fatal(err)
		}
		if err := catalog.SaveRemoteManifestIfVersion(context.Background(), remote, remote.Version-1); err != nil {
			t.Fatal(err)
		}
	}
	setCloud("new from cloud")
	// Steam can already have announced the helper process to the watcher.
	app.markGameRunning(g.ID, true)
	defer app.markGameRunning(g.ID, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer app.startLaunchService(ctx, false)()
	file := filepath.Join(g.SavePath, "profile.dat")
	read := func() string { b, _ := os.ReadFile(file); return string(b) }
	run := func(offline bool) (bool, string) {
		message := ""
		ran := false
		gatedCommand(store.DataDir(), "333600", []string{"fake game", "a b"}, func(msg string, allow bool) bool {
			message = msg
			return allow && offline
		}, func(args []string, started func()) int {
			if !offline && read() != "new from cloud" {
				t.Fatal("started before download")
			}
			if args[1] != "a b" {
				t.Fatal("changed arguments")
			}
			started()
			ran = true
			return 0
		})
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if _, busy := app.steamLaunchBusy.Load("333600"); !busy {
				break
			}
			time.Sleep(time.Millisecond)
		}
		return ran, message
	}
	if ran, msg := run(false); !ran || app.launchCancelled("333600") {
		t.Fatal("normal launch", msg)
	}
	if err := os.WriteFile(file, []byte("local edit"), 0600); err != nil {
		t.Fatal(err)
	}
	setCloud("different edit")
	if ran, msg := run(true); ran || !strings.Contains(msg, "冲突") || read() != "local edit" || !app.launchCancelled("333600") {
		t.Fatal("conflict", ran, msg)
	}
	if catalog.remoteManifest(g.ID).Version != 3 {
		t.Fatal("overwrote cloud")
	}
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) {
		return nil, errors.New("连接 WebDAV 服务器失败")
	}
	if ran, msg := run(true); ran || !strings.Contains(msg, "冲突") {
		t.Fatal("known conflict while offline", msg)
	}
	g, _ = findManagedGame(store.Snapshot(), g.ID)
	if err := store.UpdateGameSync(g.ID, g.Anchor, core.SyncSummary{Status: "success", SyncedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if ran, msg := run(false); ran || !strings.Contains(msg, "本地存档") || !app.launchCancelled("333600") {
		t.Fatal("offline cancelled", ran, msg)
	}
	if ran, msg := run(true); !ran || read() != "local edit" || app.launchCancelled("333600") {
		t.Fatal("offline local", ran, msg)
	}
}
