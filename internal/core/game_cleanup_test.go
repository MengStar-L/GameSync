package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDeleteGamePersistsCleanupRoutesAcrossRestart(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	accountIDs := map[string]string{}
	for _, account := range []StorageAccount{
		{ID: "primary", Enabled: true, WebdavURL: "https://dav.example/primary", WebdavUsername: "u", WebdavPassword: "p"},
		{ID: "save", Enabled: false, WebdavURL: "https://dav.example/save", WebdavUsername: "u", WebdavPassword: "p"},
		{ID: "backup", Enabled: false, WebdavURL: "https://dav.example/backup", WebdavUsername: "u", WebdavPassword: "p"},
	} {
		saved, err := store.UpsertAccount(account)
		if err != nil {
			t.Fatal(err)
		}
		accountIDs[account.ID] = saved.ID
	}
	if _, err := store.UpsertGame(Game{
		ID: "game", Name: "Game", StorageAccountID: accountIDs["save"],
		CoverCloudAccountID: accountIDs["save"], CoverCloudKey: "covers/game/hash.jpg",
		BackupStorageAccountID: accountIDs["backup"],
		BackupRegistry:         []BackupRecord{{Filename: "manual.zip", AccountID: accountIDs["backup"], Status: BackupStatusReady}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGame("game"); err != nil {
		t.Fatal(err)
	}

	state := store.Snapshot()
	if len(state.Games) != 0 || len(state.PendingGameCleanups) != 1 {
		t.Fatalf("delete transaction state = games:%d cleanups:%+v", len(state.Games), state.PendingGameCleanups)
	}
	cleanup := state.PendingGameCleanups[0]
	if cleanup.CatalogAccountID != accountIDs["primary"] || cleanup.StorageAccountID != accountIDs["save"] || cleanup.CoverAccountID != accountIDs["save"] ||
		len(cleanup.BackupAccountIDs) != 1 || cleanup.BackupAccountIDs[0] != accountIDs["backup"] || cleanup.DeletedAt.IsZero() {
		t.Fatalf("cleanup routes = %+v", cleanup)
	}
	if deletedAt := state.Tombstones.Games["game"]; !deletedAt.Equal(cleanup.DeletedAt) {
		t.Fatalf("tombstone %v does not match cleanup %v", deletedAt, cleanup.DeletedAt)
	}
	if !state.CatalogSync.Dirty {
		t.Fatal("atomic delete did not mark catalog dirty")
	}

	reopened, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := reopened.Snapshot().PendingGameCleanups
	if len(reloaded) != 1 || !reloaded[0].DeletedAt.Equal(cleanup.DeletedAt) || reloaded[0].StorageAccountID != accountIDs["save"] {
		t.Fatalf("cleanup did not survive restart: %+v", reloaded)
	}
	if err := reopened.DeleteAccount(accountIDs["save"]); !errors.Is(err, ErrDeleteReferencedAccount) {
		t.Fatalf("cleanup route account deletion error = %v", err)
	}
}

func TestRemoteAccountTombstoneRetainsCleanupCredentialsUntilJournalCompletes(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	primary, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://dav.example/primary", WebdavUsername: "user", WebdavPassword: "primary-secret", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cleanupAccount, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://dav.example/cleanup", WebdavUsername: "user", WebdavPassword: "cleanup-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(Game{
		ID: "game", Name: "Game", StorageAccountID: cleanupAccount.ID,
		CoverCloudAccountID: cleanupAccount.ID, CoverCloudKey: "covers/game/cover.jpg",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGame("game"); err != nil {
		t.Fatal(err)
	}

	deletedAt := time.Now().Add(time.Second)
	remote := RemoteCatalog{Tombstones: CatalogTombstones{Accounts: map[string]time.Time{cleanupAccount.ID: deletedAt}}}
	if err := store.MergeRemoteCatalog(remote); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	retained, ok := accountByIDForTest(state.Accounts, cleanupAccount.ID)
	if !ok {
		t.Fatal("remote account tombstone removed credentials needed by the pending cleanup")
	}
	if retained.WebdavPassword != "cleanup-secret" || retained.Enabled || retained.IsPrimary {
		t.Fatalf("retained cleanup account = %+v", retained)
	}
	if !state.Tombstones.Accounts[cleanupAccount.ID].Equal(deletedAt) {
		t.Fatalf("remote delete intent was lost: %+v", state.Tombstones.Accounts)
	}
	if current, ok := accountByIDForTest(state.Accounts, primary.ID); !ok || !current.IsPrimary || !current.Enabled {
		t.Fatalf("active primary changed while retaining cleanup credentials: %+v", state.Accounts)
	}

	reopened, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	state = reopened.Snapshot()
	retained, ok = accountByIDForTest(state.Accounts, cleanupAccount.ID)
	if !ok || retained.WebdavPassword != "cleanup-secret" || retained.Enabled || retained.IsPrimary {
		t.Fatalf("retired cleanup account did not survive restart safely: %+v", state.Accounts)
	}
	if !state.Tombstones.Accounts[cleanupAccount.ID].Equal(deletedAt) {
		t.Fatalf("restart consumed the remote account tombstone: %+v", state.Tombstones.Accounts)
	}

	cleanup := state.PendingGameCleanups[0]
	if err := reopened.CompletePendingGameCleanup(cleanup.GameID, cleanup.DeletedAt); err != nil {
		t.Fatal(err)
	}
	if err := reopened.MergeRemoteCatalog(remote); err != nil {
		t.Fatal(err)
	}
	if _, ok := accountByIDForTest(reopened.Snapshot().Accounts, cleanupAccount.ID); ok {
		t.Fatal("unreferenced tombstoned account remained after cleanup journal completion")
	}
}

func TestRemoteAccountTombstoneDoesNotPromoteSoleCleanupCredential(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://dav.example/only", WebdavUsername: "user", WebdavPassword: "secret", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(Game{ID: "game", Name: "Game", StorageAccountID: account.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGame("game"); err != nil {
		t.Fatal(err)
	}
	deletedAt := time.Now().Add(time.Second)
	remote := RemoteCatalog{Tombstones: CatalogTombstones{Accounts: map[string]time.Time{account.ID: deletedAt}}}
	if err := store.MergeRemoteCatalog(remote); err != nil {
		t.Fatal(err)
	}
	assertRetired := func(state AppState) {
		t.Helper()
		retained, ok := accountByIDForTest(state.Accounts, account.ID)
		if !ok || retained.WebdavPassword != "secret" {
			t.Fatalf("sole cleanup credential was not retained: %+v", state.Accounts)
		}
		if retained.IsPrimary || retained.Enabled {
			t.Fatalf("sole cleanup credential became active: %+v", retained)
		}
	}
	assertRetired(store.Snapshot())

	reopened, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	assertRetired(reopened.Snapshot())
}

func accountByIDForTest(accounts []StorageAccount, accountID string) (StorageAccount, bool) {
	for _, account := range accounts {
		if account.ID == accountID {
			return account, true
		}
	}
	return StorageAccount{}, false
}

func TestStoreRejectsUnsafePendingGameCleanupFromDisk(t *testing.T) {
	dataDir := t.TempDir()
	state := defaultState()
	state.PendingGameCleanups = []PendingGameCleanup{{GameID: "../outside", DeletedAt: time.Now()}}
	content, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "state.json"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(dataDir); err == nil {
		t.Fatal("unsafe pending cleanup ID was accepted")
	}
}

func TestPortableBackupOmitsDeviceLocalGameCleanup(t *testing.T) {
	state := defaultState()
	state.PendingGameCleanups = []PendingGameCleanup{{GameID: "game", DeletedAt: time.Now()}}
	encoded, err := EncodePortableBackup(state, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodePortableBackup(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.PendingGameCleanups) != 0 {
		t.Fatalf("portable backup leaked local cleanup journal: %+v", decoded.PendingGameCleanups)
	}
}

func TestPendingGameCleanupPreventsConcurrentRemoteResurrection(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(Game{ID: "game", Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGame(game.ID); err != nil {
		t.Fatal(err)
	}
	remote := game
	remote.Name = "Concurrent Remote Edit"
	remote.MetadataUpdatedAt = time.Now().Add(time.Hour)
	remote.CatalogUpdatedAt = remote.MetadataUpdatedAt
	if err := store.MergeRemoteCatalog(RemoteCatalog{Games: []Game{remote}}); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if len(state.Games) != 0 || len(state.PendingGameCleanups) != 1 {
		t.Fatalf("pending delete was resurrected by remote edit: games=%+v cleanup=%+v", state.Games, state.PendingGameCleanups)
	}
}

func TestCompletedGameCleanupTombstonePreventsLaterRemoteResurrection(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(Game{ID: "game", Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGame(game.ID); err != nil {
		t.Fatal(err)
	}
	cleanup := store.Snapshot().PendingGameCleanups[0]
	if err := store.CompletePendingGameCleanup(cleanup.GameID, cleanup.DeletedAt); err != nil {
		t.Fatal(err)
	}

	remote := game
	remote.Name = "Later Remote Edit"
	remote.MetadataUpdatedAt = time.Now().Add(24 * time.Hour)
	remote.CatalogUpdatedAt = remote.MetadataUpdatedAt
	if err := store.MergeRemoteCatalog(RemoteCatalog{Games: []Game{remote}}); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if len(state.Games) != 0 || len(state.PendingGameCleanups) != 0 {
		t.Fatalf("terminal tombstone allowed resurrection: games=%+v cleanup=%+v", state.Games, state.PendingGameCleanups)
	}
}

func TestTerminalGameTombstoneRejectsUpsertEvenWithInconsistentLocalRow(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(Game{ID: "game", Name: "Original"})
	if err != nil {
		t.Fatal(err)
	}
	deletedAt := time.Now()
	store.mu.Lock()
	store.ensureTombstonesLocked()
	store.state.Tombstones.Games[game.ID] = deletedAt
	store.mu.Unlock()

	game.Name = "Should Not Win"
	if _, err := store.UpsertGame(game); err == nil {
		t.Fatal("upsert consumed a terminal tombstone while an inconsistent row existed")
	}
	state := store.Snapshot()
	if len(state.Games) != 1 || state.Games[0].Name != "Original" || !state.Tombstones.Games[game.ID].Equal(deletedAt) {
		t.Fatalf("terminal tombstone invariant changed: games=%+v tombstones=%+v", state.Games, state.Tombstones.Games)
	}
}

func TestRemoteGameTombstoneWinsOverNewerRowOnFreshDevice(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deletedAt := time.Now()
	remote := Game{
		ID: "game", Name: "Invalid Newer Row",
		MetadataUpdatedAt: deletedAt.Add(time.Hour),
		CatalogUpdatedAt:  deletedAt.Add(time.Hour),
	}
	if err := store.MergeRemoteCatalog(RemoteCatalog{
		Games:      []Game{remote},
		Tombstones: CatalogTombstones{Games: map[string]time.Time{remote.ID: deletedAt}},
	}); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if len(state.Games) != 0 || state.Tombstones.Games[remote.ID].IsZero() {
		t.Fatalf("remote terminal tombstone lost to newer row: games=%+v tombstones=%+v", state.Games, state.Tombstones.Games)
	}
}

func TestPendingGameCleanupProgressIsMonotonic(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(Game{ID: "game", Name: "Game"}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGame("game"); err != nil {
		t.Fatal(err)
	}
	cleanup := store.Snapshot().PendingGameCleanups[0]
	cleanup.TombstoneConfirmed = true
	if cleanup.BackupObjectsCleared == nil {
		cleanup.BackupObjectsCleared = map[string]bool{}
	}
	cleanup.BackupObjectsCleared["backup"] = true
	if err := store.SavePendingGameCleanup(cleanup); err != nil {
		t.Fatal(err)
	}
	stale := cleanup
	stale.TombstoneConfirmed = false
	stale.BackupObjectsCleared = map[string]bool{}
	if err := store.SavePendingGameCleanup(stale); err != nil {
		t.Fatal(err)
	}
	got := store.Snapshot().PendingGameCleanups[0]
	if !got.TombstoneConfirmed || !got.BackupObjectsCleared["backup"] {
		t.Fatalf("stale progress moved cleanup backwards: %+v", got)
	}
}
