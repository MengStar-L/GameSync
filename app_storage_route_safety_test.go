package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gamesync/internal/core"
)

func TestFindPrimaryAccountNeverUsesRetiredOrIncompleteCredentialRows(t *testing.T) {
	deletedAt := time.Now()
	retired := core.StorageAccount{
		ID: "retired", IsPrimary: true, Enabled: true,
		WebdavURL: "https://retired.example.test", WebdavUsername: "user", WebdavPassword: "retained-secret",
		CatalogUpdatedAt: deletedAt.Add(-time.Minute),
	}
	incomplete := core.StorageAccount{
		ID: "incomplete", IsPrimary: true, Enabled: true,
		WebdavURL: "https://incomplete.example.test", WebdavUsername: "user",
	}
	fallback := core.StorageAccount{
		ID: "fallback", Enabled: true,
		WebdavURL: "https://fallback.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	}
	state := core.AppState{
		Accounts:   []core.StorageAccount{retired, incomplete, fallback},
		Tombstones: core.CatalogTombstones{Accounts: map[string]time.Time{retired.ID: deletedAt}},
	}
	primary, err := findPrimaryAccount(state)
	if err != nil || primary.ID != fallback.ID {
		t.Fatalf("safe enabled fallback = %+v, err = %v", primary, err)
	}

	state.Accounts = []core.StorageAccount{retired, incomplete}
	if primary, err := findPrimaryAccount(state); err == nil || primary.ID != "" {
		t.Fatalf("retired/incomplete rows were accepted as primary: %+v, err = %v", primary, err)
	}
}

func TestFindGameAndAccountRejectsExplicitMissingStorageRoute(t *testing.T) {
	state := core.AppState{
		Accounts: []core.StorageAccount{{ID: "available", Enabled: true}},
		Games:    []core.Game{{ID: "game", Name: "Game", StorageAccountID: "missing"}},
	}
	_, _, err := findGameAndAccount(state, "game")
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("explicit missing route error = %v", err)
	}

	state.Games[0].StorageAccountID = ""
	_, account, err := findGameAndAccount(state, "game")
	if err != nil || account.ID != "available" {
		t.Fatalf("legacy empty route did not use enabled account: account=%+v err=%v", account, err)
	}
}

func TestFindGameAndAccountRejectsExplicitDisabledStorageRoute(t *testing.T) {
	disabled := core.StorageAccount{
		ID: "disabled", Enabled: false,
		WebdavURL: "https://disabled.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	}
	fallback := core.StorageAccount{
		ID: "fallback", Enabled: true,
		WebdavURL: "https://fallback.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	}
	state := core.AppState{
		Accounts: []core.StorageAccount{disabled, fallback},
		Games:    []core.Game{{ID: "game", Name: "Game", StorageAccountID: disabled.ID}},
	}
	_, account, err := findGameAndAccount(state, "game")
	if err == nil || !strings.Contains(err.Error(), "不可用") {
		t.Fatalf("explicit disabled route error = %v", err)
	}
	if account.ID != "" {
		t.Fatalf("disabled route resolved to account %+v", account)
	}

	if _, err := (&App{}).resolveStorageAccountForGame(state, state.Games[0]); err == nil {
		t.Fatal("local cover route accepted explicit disabled account")
	}

	state.Accounts = []core.StorageAccount{disabled}
	state.Games[0].StorageAccountID = ""
	if _, _, err := findGameAndAccount(state, "game"); err == nil {
		t.Fatal("legacy empty route selected a disabled account")
	}
	if _, err := (&App{}).resolveStorageAccountForGame(state, state.Games[0]); err == nil {
		t.Fatal("legacy local cover route selected a disabled account")
	}
}

func TestCoordinatorSyncDoesNotFallbackExplicitMissingStorageRoute(t *testing.T) {
	dataDir := t.TempDir()
	store, err := core.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAccount(core.StorageAccount{
		ID: "available", WebdavURL: "https://dav.example.test", WebdavUsername: "user",
		WebdavPassword: "password", WebdavRoot: "GameSync", Enabled: true, IsPrimary: true,
	}); err != nil {
		t.Fatal(err)
	}
	savePath := filepath.Join(dataDir, "save")
	if err := os.MkdirAll(savePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(savePath, "profile.dat"), []byte("save"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game", SavePath: savePath, StorageAccountID: "missing", Sync: core.DefaultSyncConfig(),
	}); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.store = store
	app.baseDir = dataDir
	objectStoreCalls := 0
	app.objectStoreFn = func(context.Context, core.StorageAccount) (core.ObjectStore, error) {
		objectStoreCalls++
		return newMigrationObjectStore(), nil
	}
	result, _ := app.syncSaveForCoordinator(core.SyncRunRequest{GameID: "game"}, false)
	if result.Status != "failed" || !strings.Contains(result.Message, "missing") {
		t.Fatalf("sync result = %+v", result)
	}
	if objectStoreCalls != 0 {
		t.Fatalf("sync touched a fallback WebDAV object store %d times", objectStoreCalls)
	}
}

func TestCoordinatorSyncDoesNotWriteExplicitDisabledStorageRoute(t *testing.T) {
	dataDir := t.TempDir()
	store, err := core.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	primary := core.StorageAccount{
		ID: "primary", WebdavURL: "https://primary.example.test", WebdavUsername: "user",
		WebdavPassword: "password", WebdavRoot: "GameSync", Enabled: true, IsPrimary: true,
	}
	disabled := core.StorageAccount{
		ID: "disabled", WebdavURL: "https://disabled.example.test", WebdavUsername: "user",
		WebdavPassword: "password", WebdavRoot: "GameSync", Enabled: false,
	}
	if _, err := store.UpsertAccount(primary); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAccount(disabled); err != nil {
		t.Fatal(err)
	}
	savePath := filepath.Join(dataDir, "save")
	if err := os.MkdirAll(savePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(savePath, "profile.dat"), []byte("save"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game", SavePath: savePath, StorageAccountID: disabled.ID, Sync: core.DefaultSyncConfig(),
	}); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.store = store
	app.baseDir = dataDir
	objectStoreCalls := 0
	app.objectStoreFn = func(context.Context, core.StorageAccount) (core.ObjectStore, error) {
		objectStoreCalls++
		return newMigrationObjectStore(), nil
	}
	result, _ := app.syncSaveForCoordinator(core.SyncRunRequest{GameID: "game"}, false)
	if result.Status != "failed" || !strings.Contains(result.Message, "不可用") {
		t.Fatalf("sync result = %+v", result)
	}
	if objectStoreCalls != 0 {
		t.Fatalf("sync touched disabled route object store %d times", objectStoreCalls)
	}
}
