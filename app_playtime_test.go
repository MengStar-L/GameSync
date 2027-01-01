package main

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gamesync/internal/core"
)

func TestGameSessionRecordsTimeBeforeWebDAVFailure(t *testing.T) {
	app, store, catalog, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "playtime-offline", "save")
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) {
		if got := store.Snapshot().Games[0].PlayTime; got != 12 {
			t.Fatalf("WebDAV accessed before local time was recorded: %v", got)
		}
		return &failingHandoffLoadStore{migrationCatalogStore: catalog.migrationCatalogStore, err: errors.New("offline")}, nil
	}
	events := map[string]int{}
	var mu sync.Mutex
	app.runtimeEventFn = func(name string, _ any) { mu.Lock(); events[name]++; mu.Unlock() }
	defer app.stopBackupRetryScheduler()
	app.handleGameSessionEnded(game.ID, 12*time.Minute)
	for until := time.Now().Add(3 * time.Second); app.isGameBackupQueueBusy(game.ID); {
		if time.Now().After(until) {
			t.Fatal("backup worker did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	reopened, err := core.NewStore(store.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.Snapshot().Games[0]
	if got.PlayTime != 12 || got.LastPlayed == nil || !reopened.HasPendingCatalogSync() {
		t.Fatalf("offline playtime was lost: %+v", got)
	}
	if len(got.BackupRegistry) != 1 || got.BackupRegistry[0].NextRetryAt == nil {
		t.Fatal("offline backup retry not durable")
	}
	if _, err := os.Stat(core.ExistingBackupLocalPathForRecord(store.DataDir(), got.ID, got.BackupRegistry[0])); err != nil {
		t.Fatal(err)
	}
	if events["game:ended"] != 1 || events["game:backup_error"] != 1 || events["game:session_error"] != 0 {
		t.Fatalf("session/backup events = %v", events)
	}
}

func TestGameSessionSaveFailureIsNotReportedAsRecorded(t *testing.T) {
	app, store, _, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "playtime-write-failure", "save")
	statePath := filepath.Join(store.DataDir(), "state.json")
	if err := os.Rename(statePath, statePath+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(statePath, "blocked"), 0o755); err != nil {
		t.Fatal(err)
	}
	events := map[string]int{}
	app.runtimeEventFn = func(name string, _ any) { events[name]++ }
	app.handleGameSessionEnded(game.ID, time.Minute)
	if events["game:session_error"] != 1 || events["game:ended"] != 0 || events["game:backup_starting"] != 0 {
		t.Fatalf("failed runtime write reported success: %v", events)
	}
	if got := store.Snapshot().Games[0].PlayTime; got != 0 {
		t.Fatalf("failed save changed runtime: %v", got)
	}
}

func TestLaunchAlreadyMonitoredGameDoesNotLaunchAgain(t *testing.T) {
	app, store, _, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "already-monitored", "save")
	app.markGameRunning(game.ID, true)
	// The missing launch path would fail if a second launch reached the monitor.
	if err := app.LaunchAndMonitorGame(game.ID); err != nil {
		t.Fatalf("duplicate launch was not ignored: %v", err)
	}
}
