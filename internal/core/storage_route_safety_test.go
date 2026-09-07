package core

import "testing"

func TestStorePreservesExplicitMissingStorageRouteAcrossRestart(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(StorageAccount{
		ID: "available", WebdavURL: "https://dav.example.test", WebdavUsername: "user",
		WebdavPassword: "password", WebdavRoot: "GameSync", Enabled: true, IsPrimary: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(Game{ID: "game", Name: "Game", StorageAccountID: "missing", BackupStorageAccountID: "missing-backup"})
	if err != nil {
		t.Fatal(err)
	}
	if game.StorageAccountID != "missing" || game.BackupStorageAccountID != "missing-backup" {
		t.Fatalf("explicit missing route was rewritten on save: %+v", game)
	}

	reopened, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.Snapshot().Games[0]
	if got.StorageAccountID != "missing" || got.BackupStorageAccountID != "missing-backup" {
		t.Fatalf("explicit missing route was rewritten on restart: %+v", got)
	}

	legacy, err := reopened.UpsertGame(Game{ID: "legacy", Name: "Legacy"})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.StorageAccountID != account.ID || legacy.BackupStorageAccountID != account.ID {
		t.Fatalf("empty legacy route was not initialized: %+v", legacy)
	}
}
