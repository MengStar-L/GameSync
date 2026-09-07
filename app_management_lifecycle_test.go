package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gamesync/internal/core"
)

func newDisabledLifecycleGame(t *testing.T) (*App, *core.Store, core.Game) {
	t.Helper()
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	saveDir := filepath.Join(store.DataDir(), "save")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saveDir, "profile.dat"), []byte("save"), 0o600); err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(core.Game{
		ID: "archived", Name: "Archived", SavePath: saveDir,
		SteamAppID: "42", ManagementDisabled: true, PlayTime: 30,
		BackupRegistry: []core.BackupRecord{
			{Filename: "pending-upload.zip", AccountID: "account", Status: core.BackupStatusPendingUpload},
			{Filename: "pending-delete.zip", AccountID: "account", Status: core.BackupStatusPendingDelete, PendingDelete: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.baseDir = store.DataDir()
	return app, store, game
}

func TestManagementDisabledGameLifecycleHasNoSideEffects(t *testing.T) {
	app, store, game := newDisabledLifecycleGame(t)
	before := store.Snapshot().Games[0]

	app.handleGameSessionEnded(game.ID, time.Hour)
	after := store.Snapshot().Games[0]
	if after.PlayTime != before.PlayTime || after.LastPlayed != nil || len(after.BackupRegistry) != len(before.BackupRegistry) {
		t.Fatalf("session-end changed management-disabled game: before=%+v after=%+v", before, after)
	}
	if matches, err := filepath.Glob(filepath.Join(store.DataDir(), "backups", game.ID, "*.zip")); err != nil || len(matches) != 0 {
		t.Fatalf("session-end created backup for management-disabled game: matches=%v err=%v", matches, err)
	}

	if _, err := app.PrepareGameLaunch(game.ID, ""); err == nil {
		t.Fatal("launch preparation accepted management-disabled game")
	}
	if _, err := app.CreateGameBackup(game.ID, "manual", "manual"); err == nil {
		t.Fatal("backup creation accepted management-disabled game")
	}
	if err := app.DeleteGameBackup(game.ID, core.BackupRecordID(before.BackupRegistry[1])); err == nil {
		t.Fatal("backup deletion accepted management-disabled game")
	}

	app.requeuePendingBackupOperations()
	app.backupUploadMu.Lock()
	uploads := len(app.backupUploadSet)
	app.backupUploadMu.Unlock()
	app.backupDeleteMu.Lock()
	deletes := len(app.backupDeleteSet)
	app.backupDeleteMu.Unlock()
	if uploads != 0 || deletes != 0 {
		t.Fatalf("management-disabled backup operations were requeued: uploads=%d deletes=%d", uploads, deletes)
	}
}
