package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gamesync/internal/core"
)

type gameCleanupCatalogStore struct {
	*migrationCatalogStore
	muCleanup sync.Mutex
	saveErr   error
	clears    int
}

func (s *gameCleanupCatalogStore) SaveRemoteCatalogIfRevision(ctx context.Context, catalog core.RemoteCatalog, credentials map[string]core.EncryptedCredentialBlob, device core.DeviceInfo, expected int64) (int64, error) {
	if s.saveErr != nil {
		return 0, s.saveErr
	}
	return s.migrationCatalogStore.SaveRemoteCatalogIfRevision(ctx, catalog, credentials, device, expected)
}

func (s *gameCleanupCatalogStore) ClearGameRecords(ctx context.Context, gameID string) error {
	s.muCleanup.Lock()
	s.clears++
	s.muCleanup.Unlock()
	return s.migrationCatalogStore.ClearGameRecords(ctx, gameID)
}

func (s *gameCleanupCatalogStore) clearCount() int {
	s.muCleanup.Lock()
	defer s.muCleanup.Unlock()
	return s.clears
}

type gameCleanupObjectStore struct {
	*migrationObjectStore
	muCleanup sync.Mutex
	calls     map[string]int
	failures  map[string]int
}

func newGameCleanupObjectStore() *gameCleanupObjectStore {
	return &gameCleanupObjectStore{
		migrationObjectStore: newMigrationObjectStore(),
		calls:                map[string]int{},
		failures:             map[string]int{},
	}
}

func (s *gameCleanupObjectStore) clear(key string, clear func() error) error {
	s.muCleanup.Lock()
	s.calls[key]++
	if s.failures[key] > 0 {
		s.failures[key]--
		s.muCleanup.Unlock()
		return fmt.Errorf("clear %s failed", key)
	}
	s.muCleanup.Unlock()
	return clear()
}

func (s *gameCleanupObjectStore) ClearGameFiles(ctx context.Context, gameID string) error {
	return s.clear("games/"+gameID+"/", func() error {
		return s.migrationObjectStore.ClearGameFiles(ctx, gameID)
	})
}

func (s *gameCleanupObjectStore) ClearPrefix(ctx context.Context, prefix string) error {
	return s.clear(prefix, func() error {
		return s.migrationObjectStore.ClearPrefix(ctx, prefix)
	})
}

func (s *gameCleanupObjectStore) callCount(key string) int {
	s.muCleanup.Lock()
	defer s.muCleanup.Unlock()
	return s.calls[key]
}

func newGameCleanupFixture(t *testing.T) (*App, *core.Store, core.PendingGameCleanup) {
	t.Helper()
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(core.StorageAccount{
		ID: "primary", Enabled: true, IsPrimary: true,
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCatalogInitialPullCompleted(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game", StorageAccountID: account.ID,
		CoverCloudAccountID: account.ID, CoverCloudKey: "covers/game/hash.jpg",
		BackupStorageAccountID: account.ID,
		BackupRegistry:         []core.BackupRecord{{Filename: "manual.zip", AccountID: account.ID, Status: core.BackupStatusReady}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, category := range []string{"covers", "backups"} {
		dir := filepath.Join(store.DataDir(), category, "game")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "artifact"), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeleteGame("game"); err != nil {
		t.Fatal(err)
	}
	cleanup := store.Snapshot().PendingGameCleanups[0]
	app := NewApp()
	app.store = store
	app.baseDir = store.DataDir()
	return app, store, cleanup
}

func confirmCleanupTombstone(catalog *gameCleanupCatalogStore, cleanup core.PendingGameCleanup) {
	catalog.mu.Lock()
	catalog.catalog.Tombstones = core.CatalogTombstones{Games: map[string]time.Time{cleanup.GameID: cleanup.DeletedAt}}
	catalog.mu.Unlock()
}

func TestGameCleanupCatalogPushFailureDoesNotClearRemoteObjects(t *testing.T) {
	app, store, _ := newGameCleanupFixture(t)
	catalog := &gameCleanupCatalogStore{migrationCatalogStore: newMigrationCatalogStore(), saveErr: errors.New("catalog push failed")}
	objects := newGameCleanupObjectStore()
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return catalog, nil }
	app.objectStoreFn = func(context.Context, core.StorageAccount) (core.ObjectStore, error) { return objects, nil }

	err := app.processPendingGameCleanup("game")
	if err == nil || !strings.Contains(err.Error(), "catalog push failed") {
		t.Fatalf("cleanup error = %v", err)
	}
	if catalog.clearCount() != 0 || objects.callCount("games/game/") != 0 ||
		objects.callCount("backups/game/") != 0 || objects.callCount("covers/game/") != 0 {
		t.Fatalf("payload cleared before tombstone confirmation: catalog=%d calls=%+v", catalog.clearCount(), objects.calls)
	}
	pending := store.Snapshot().PendingGameCleanups
	if len(pending) != 1 || pending[0].TombstoneConfirmed {
		t.Fatalf("failed confirmation was not retained: %+v", pending)
	}
}

func TestGameCleanupClearsOnlyAfterRemoteTombstoneConfirmation(t *testing.T) {
	app, store, cleanup := newGameCleanupFixture(t)
	catalog := &gameCleanupCatalogStore{migrationCatalogStore: newMigrationCatalogStore()}
	confirmCleanupTombstone(catalog, cleanup)
	objects := newGameCleanupObjectStore()
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return catalog, nil }
	app.objectStoreFn = func(context.Context, core.StorageAccount) (core.ObjectStore, error) { return objects, nil }

	if err := app.processPendingGameCleanup("game"); err != nil {
		t.Fatal(err)
	}
	if len(store.Snapshot().PendingGameCleanups) != 0 {
		t.Fatalf("completed cleanup journal remains: %+v", store.Snapshot().PendingGameCleanups)
	}
	if catalog.clearCount() != 1 || objects.callCount("games/game/") != 1 ||
		objects.callCount("backups/game/") != 1 || objects.callCount("covers/game/") != 1 {
		t.Fatalf("confirmed cleanup calls: catalog=%d objects=%+v", catalog.clearCount(), objects.calls)
	}
	for _, category := range []string{"covers", "backups"} {
		if _, err := os.Stat(filepath.Join(store.DataDir(), category, "game")); !os.IsNotExist(err) {
			t.Fatalf("local %s artifact was not cleared: %v", category, err)
		}
	}
}

func TestGameCleanupPartialFailureResumesAfterRestart(t *testing.T) {
	app, store, cleanup := newGameCleanupFixture(t)
	catalog := &gameCleanupCatalogStore{migrationCatalogStore: newMigrationCatalogStore()}
	confirmCleanupTombstone(catalog, cleanup)
	firstObjects := newGameCleanupObjectStore()
	firstObjects.failures["games/game/"] = 1
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return catalog, nil }
	app.objectStoreFn = func(context.Context, core.StorageAccount) (core.ObjectStore, error) { return firstObjects, nil }

	if err := app.processPendingGameCleanup("game"); err == nil {
		t.Fatal("expected partial cleanup failure")
	}
	pending := store.Snapshot().PendingGameCleanups
	if len(pending) != 1 || !pending[0].TombstoneConfirmed || !pending[0].CatalogRecordsCleared ||
		pending[0].SaveObjectsCleared || !pending[0].CoverObjectsCleared ||
		!pending[0].BackupObjectsCleared[cleanup.CatalogAccountID] || !pending[0].LocalArtifactsCleared {
		t.Fatalf("partial progress was not persisted: %+v", pending)
	}

	reopened, err := core.NewStore(store.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewApp()
	restarted.store = reopened
	restarted.baseDir = reopened.DataDir()
	secondCatalog := &gameCleanupCatalogStore{migrationCatalogStore: newMigrationCatalogStore()}
	secondObjects := newGameCleanupObjectStore()
	restarted.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return secondCatalog, nil }
	restarted.objectStoreFn = func(context.Context, core.StorageAccount) (core.ObjectStore, error) { return secondObjects, nil }

	if err := restarted.processPendingGameCleanup("game"); err != nil {
		t.Fatal(err)
	}
	if len(reopened.Snapshot().PendingGameCleanups) != 0 {
		t.Fatalf("resumed cleanup journal remains: %+v", reopened.Snapshot().PendingGameCleanups)
	}
	if secondObjects.callCount("games/game/") != 1 || secondObjects.callCount("backups/game/") != 0 ||
		secondObjects.callCount("covers/game/") != 0 || secondCatalog.clearCount() != 0 {
		t.Fatalf("restart repeated completed cleanup steps: catalog=%d objects=%+v", secondCatalog.clearCount(), secondObjects.calls)
	}
}

func TestActiveCatalogTombstonesNeverDropsTerminalGameDelete(t *testing.T) {
	deletedAt := time.Now()
	state := core.AppState{
		Games: []core.Game{{
			ID: "game", Name: "Inconsistent Row",
			MetadataUpdatedAt: deletedAt.Add(time.Hour),
		}},
		Tombstones: core.CatalogTombstones{Games: map[string]time.Time{"game": deletedAt}},
	}
	got := activeCatalogTombstones(state)
	if !got.Games["game"].Equal(deletedAt) {
		t.Fatalf("terminal game tombstone was suppressed: %+v", got.Games)
	}
}

func TestRequestDeleteGamePersistsIntentBeforeQueue(t *testing.T) {
	dataDir := t.TempDir()
	store, err := core.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(core.Game{ID: "game", Name: "Game"}); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.store = store
	app.baseDir = dataDir
	app.runtimeEventFn = func(string, any) {}
	// Keep the volatile worker stopped so the assertion observes the exact state
	// that RequestDeleteGame promises before handing cleanup to the queue.
	app.deleteQueueOnce.Do(func() {})

	if err := app.RequestDeleteGame("game"); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if len(state.Games) != 0 || len(state.PendingGameCleanups) != 1 {
		t.Fatalf("delete request returned before durable intent: games=%+v cleanups=%+v", state.Games, state.PendingGameCleanups)
	}
	cleanup := state.PendingGameCleanups[0]
	if deletedAt, ok := state.Tombstones.Games["game"]; !ok || !deletedAt.Equal(cleanup.DeletedAt) {
		t.Fatalf("delete tombstone does not match cleanup journal: tombstones=%+v cleanup=%+v", state.Tombstones.Games, cleanup)
	}

	reopened, err := core.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	restarted := reopened.Snapshot()
	if len(restarted.Games) != 0 || len(restarted.PendingGameCleanups) != 1 ||
		!restarted.PendingGameCleanups[0].DeletedAt.Equal(cleanup.DeletedAt) {
		t.Fatalf("delete intent did not survive restart: games=%+v cleanups=%+v", restarted.Games, restarted.PendingGameCleanups)
	}
	select {
	case queued := <-app.deleteGameQueue:
		if queued.GameID != "game" || queued.GameName != "Game" {
			t.Fatalf("queued cleanup = %+v", queued)
		}
	default:
		t.Fatal("durable delete cleanup was not handed to the volatile queue")
	}
}
