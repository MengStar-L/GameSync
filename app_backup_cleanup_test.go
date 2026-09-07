package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gamesync/internal/core"
)

type backupCleanupDAV struct {
	mu             sync.Mutex
	propfindStatus int
	deleteStatus   int
	methods        []string
}

func (server *backupCleanupDAV) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	server.mu.Lock()
	server.methods = append(server.methods, request.Method)
	status := server.propfindStatus
	server.mu.Unlock()

	if request.Method == http.MethodGet {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	if request.Method == http.MethodDelete {
		if server.deleteStatus == 0 {
			writer.WriteHeader(http.StatusMethodNotAllowed)
		} else {
			writer.WriteHeader(server.deleteStatus)
		}
		return
	}
	if request.Method != "PROPFIND" {
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if status != 0 && status != http.StatusMultiStatus {
		writer.WriteHeader(status)
		return
	}
	writer.Header().Set("Content-Type", "application/xml; charset=utf-8")
	writer.WriteHeader(http.StatusMultiStatus)
	_, _ = fmt.Fprintf(writer, `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:">
  <d:response>
    <d:href>%s</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`, request.URL.EscapedPath())
}

func (server *backupCleanupDAV) methodCount(method string) int {
	server.mu.Lock()
	defer server.mu.Unlock()
	count := 0
	for _, current := range server.methods {
		if current == method {
			count++
		}
	}
	return count
}

func newBackupCleanupFixture(t *testing.T, propfindStatus int, createLocal bool) (*App, *core.Store, core.Game, string, *backupCleanupDAV) {
	t.Helper()
	dav := &backupCleanupDAV{propfindStatus: propfindStatus}
	server := httptest.NewServer(dav)
	t.Cleanup(server.Close)

	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(core.StorageAccount{
		Enabled: true, IsPrimary: true,
		WebdavURL: server.URL, WebdavUsername: "user", WebdavPassword: "password", WebdavRoot: "GameSync",
	})
	if err != nil {
		t.Fatal(err)
	}
	record := core.BackupRecord{
		Filename: "backup_manual_cleanup.zip", AccountID: account.ID,
		Type: "manual", SourceDeviceID: "device-a", Status: core.BackupStatusReady,
	}
	game, err := store.UpsertGame(core.Game{
		ID: "game-cleanup", Name: "Cleanup", SavePath: filepath.Join(store.DataDir(), "saves"),
		StorageAccountID: account.ID, BackupStorageAccountID: account.ID,
		BackupRegistry: []core.BackupRecord{record},
	})
	if err != nil {
		t.Fatal(err)
	}
	if createLocal {
		path := core.BackupLocalPathForRecord(store.DataDir(), game.ID, record)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("local backup"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	app := NewApp()
	app.store = store
	app.baseDir = store.DataDir()
	app.runtimeEventFn = func(string, any) {}
	t.Cleanup(func() {
		app.catalogSyncMu.Lock()
		if app.catalogSyncTimer != nil {
			app.catalogSyncTimer.Stop()
		}
		if app.catalogRetryTimer != nil {
			app.catalogRetryTimer.Stop()
		}
		app.catalogSyncMu.Unlock()
	})
	return app, store, game, core.BackupRecordID(record), dav
}

func TestCleanupUnavailableGameBackupCreatesTombstoneForFreshlyConfirmedMissingMetadata(t *testing.T) {
	app, store, game, backupID, dav := newBackupCleanupFixture(t, http.StatusMultiStatus, false)

	if err := app.CleanupUnavailableGameBackup(game.ID, backupID); err != nil {
		t.Fatal(err)
	}
	updated, err := findManagedGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.BackupRegistry) != 1 || updated.BackupRegistry[0].DeletedAt == nil {
		t.Fatalf("cleanup did not retain a deletion tombstone: %+v", updated.BackupRegistry)
	}
	if app.countKnownBackups(updated) != 0 {
		t.Fatalf("deletion tombstone remained visible: %+v", updated.BackupRegistry)
	}
	if err := store.MergeRemoteCatalog(core.RemoteCatalog{Games: []core.Game{game}}); err != nil {
		t.Fatal(err)
	}
	merged, err := findManagedGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.BackupRegistry) != 1 || merged.BackupRegistry[0].DeletedAt == nil {
		t.Fatalf("stale remote record resurrected after cleanup: %+v", merged.BackupRegistry)
	}
	if dav.methodCount("DELETE") != 0 {
		t.Fatal("metadata cleanup issued a remote DELETE")
	}
}

func TestCleanupUnavailableGameBackupRefusesAvailableOrUnknownContent(t *testing.T) {
	for _, testCase := range []struct {
		name           string
		propfindStatus int
		createLocal    bool
		wantError      string
	}{
		{name: "local file exists", propfindStatus: http.StatusMultiStatus, createLocal: true, wantError: "仍然存在"},
		{name: "cloud status unknown", propfindStatus: http.StatusInternalServerError, wantError: "状态未知"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			app, store, game, backupID, dav := newBackupCleanupFixture(t, testCase.propfindStatus, testCase.createLocal)
			err := app.CleanupUnavailableGameBackup(game.ID, backupID)
			if err == nil || !strings.Contains(err.Error(), testCase.wantError) {
				t.Fatalf("cleanup error = %v, want %q", err, testCase.wantError)
			}
			updated, findErr := findManagedGame(store.Snapshot(), game.ID)
			if findErr != nil {
				t.Fatal(findErr)
			}
			if len(updated.BackupRegistry) != 1 {
				t.Fatalf("refused cleanup changed metadata: %+v", updated.BackupRegistry)
			}
			if testCase.createLocal {
				path := core.BackupLocalPathForRecord(store.DataDir(), game.ID, updated.BackupRegistry[0])
				content, readErr := os.ReadFile(path)
				if readErr != nil || string(content) != "local backup" {
					t.Fatalf("refused cleanup changed local file: content=%q err=%v", content, readErr)
				}
			}
			if dav.methodCount("DELETE") != 0 {
				t.Fatal("refused cleanup issued a remote DELETE")
			}
		})
	}
}

func TestCleanupUnavailableGameBackupRefusesPartialCloudInspection(t *testing.T) {
	app, store, game, backupID, _ := newBackupCleanupFixture(t, http.StatusMultiStatus, false)
	game.BackupRegistry[0].AccountID = ""
	game.BackupLocations = map[string]string{}
	secondaryDAV := &backupCleanupDAV{propfindStatus: http.StatusInternalServerError}
	secondaryServer := httptest.NewServer(secondaryDAV)
	t.Cleanup(secondaryServer.Close)
	secondary, err := store.UpsertAccount(core.StorageAccount{
		Enabled:   true,
		WebdavURL: secondaryServer.URL, WebdavUsername: "secondary", WebdavPassword: "password", WebdavRoot: "GameSync",
	})
	if err != nil {
		t.Fatal(err)
	}
	game.BackupRegistry = append(game.BackupRegistry, core.BackupRecord{
		Filename: "backup_manual_other.zip", AccountID: secondary.ID,
		Type: "manual", SourceDeviceID: "device-b", Status: core.BackupStatusReady,
	})
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}

	err = app.CleanupUnavailableGameBackup(game.ID, backupID)
	if err == nil || !strings.Contains(err.Error(), "状态未知") {
		t.Fatalf("partial inspection cleanup error = %v; want unknown", err)
	}
	updated, findErr := findManagedGame(store.Snapshot(), game.ID)
	if findErr != nil {
		t.Fatal(findErr)
	}
	record, _, ok := findBackupRecord(updated, backupID)
	if !ok || record.DeletedAt != nil {
		t.Fatalf("partial inspection changed target record: %+v", updated.BackupRegistry)
	}
}

func TestCleanupUnavailableGameBackupUsesExactRouteDespiteUnrelatedPartialAccount(t *testing.T) {
	app, store, game, backupID, _ := newBackupCleanupFixture(t, http.StatusMultiStatus, false)
	secondaryDAV := &backupCleanupDAV{propfindStatus: http.StatusInternalServerError}
	secondaryServer := httptest.NewServer(secondaryDAV)
	t.Cleanup(secondaryServer.Close)
	secondary, err := store.UpsertAccount(core.StorageAccount{
		Enabled:   true,
		WebdavURL: secondaryServer.URL, WebdavUsername: "secondary", WebdavPassword: "password", WebdavRoot: "GameSync",
	})
	if err != nil {
		t.Fatal(err)
	}
	game.BackupRegistry = append(game.BackupRegistry, core.BackupRecord{
		Filename: "backup_manual_other.zip", AccountID: secondary.ID,
		Type: "manual", SourceDeviceID: "device-b", Status: core.BackupStatusReady,
	})
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}

	if err := app.CleanupUnavailableGameBackup(game.ID, backupID); err != nil {
		t.Fatalf("exact routed cleanup was blocked by unrelated account: %v", err)
	}
	updated, findErr := findManagedGame(store.Snapshot(), game.ID)
	if findErr != nil {
		t.Fatal(findErr)
	}
	record, _, ok := findBackupRecord(updated, backupID)
	if !ok || record.DeletedAt == nil {
		t.Fatalf("exact routed cleanup did not create tombstone: %+v", updated.BackupRegistry)
	}
}

func TestGetBackupGatewaysReportsPartialConstructionFailure(t *testing.T) {
	app, store, game, _, _ := newBackupCleanupFixture(t, http.StatusMultiStatus, false)
	const brokenAccountID = "broken-webdav"
	broken := core.StorageAccount{
		ID: brokenAccountID, Enabled: false,
		WebdavURL: "://invalid", WebdavUsername: "user", WebdavPassword: "password", WebdavRoot: "GameSync",
		CatalogUpdatedAt: time.Now(),
	}
	snapshot := store.Snapshot()
	if err := store.MergeRemoteCatalog(core.RemoteCatalog{Accounts: append(snapshot.Accounts, broken)}); err != nil {
		t.Fatal(err)
	}
	game.BackupRegistry = append(game.BackupRegistry, core.BackupRecord{
		Filename: "backup_manual_broken.zip", AccountID: brokenAccountID,
		Type: "manual", SourceDeviceID: "device-b", Status: core.BackupStatusReady,
	})
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}

	gateways, err := app.getBackupGateways(context.Background(), game)
	if err == nil {
		t.Fatal("partial gateway construction failure was discarded")
	}
	if len(gateways) != 2 || gateways[brokenAccountID] != nil {
		t.Fatalf("gateway result = %+v; want usable gateway plus explicit failed route", gateways)
	}
	result, listErr := core.NewBackupManager(core.NewEngine()).GetBackups(context.Background(), game, store.DataDir(), gateways)
	if listErr != nil {
		t.Fatal(listErr)
	}
	if !result.Partial || len(result.FailedAccounts) != 1 || result.FailedAccounts[0] != brokenAccountID {
		t.Fatalf("failed gateway was not represented in backup list: %+v", result)
	}
}

func TestBackupDeleteWorkerPersistsRetryAndKeepsLocalCopyOnWebdavFailure(t *testing.T) {
	app, store, game, backupID, _ := newBackupCleanupFixture(t, http.StatusMultiStatus, true)
	app.backupTombstoneConfirmFn = func(string, string) error { return nil }
	record, _, ok := findBackupRecord(game, backupID)
	if !ok {
		t.Fatal("fixture backup record missing")
	}
	record.Status = core.BackupStatusPendingDelete
	record.PendingDelete = true
	upsertBackupRecord(&game, record)
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.stopBackupRetryScheduler)

	app.processQueuedBackupDelete(queuedBackupDelete{GameID: game.ID, BackupID: backupID})

	updated, err := findManagedGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	failed, _, ok := findBackupRecord(updated, backupID)
	if !ok || failed.Status != core.BackupStatusDeleteFailed || failed.RetryCount != 1 || failed.NextRetryAt == nil {
		t.Fatalf("delete failure was not persisted for retry: %+v", failed)
	}
	localPath := core.BackupLocalPathForRecord(store.DataDir(), game.ID, record)
	if content, readErr := os.ReadFile(localPath); readErr != nil || string(content) != "local backup" {
		t.Fatalf("delete failure changed local backup: content=%q err=%v", content, readErr)
	}
}

func TestDeleteGameBackupPersistsTombstoneBeforeWorkerRuns(t *testing.T) {
	app, store, game, backupID, dav := newBackupCleanupFixture(t, http.StatusMultiStatus, true)
	// Keep the queue deterministic so this test observes the state at API return.
	app.backupDeleteOnce.Do(func() {})

	if err := app.DeleteGameBackup(game.ID, backupID); err != nil {
		t.Fatal(err)
	}
	updated, err := findManagedGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	record, _, ok := findBackupRecord(updated, backupID)
	if !ok || record.DeletedAt == nil || record.Status != core.BackupStatusPendingDelete || !record.PendingDelete {
		t.Fatalf("delete request did not persist its tombstone first: %+v", record)
	}
	if dav.methodCount(http.MethodDelete) != 0 {
		t.Fatal("delete API issued a remote DELETE before the worker confirmed the catalog tombstone")
	}
}

func TestBackupDeleteWorkerDoesNotDeleteBeforeTombstoneConfirmation(t *testing.T) {
	app, store, game, backupID, dav := newBackupCleanupFixture(t, http.StatusMultiStatus, true)
	record, _, ok := findBackupRecord(game, backupID)
	if !ok {
		t.Fatal("fixture backup record missing")
	}
	now := time.Now().UTC()
	record.DeletedAt = &now
	record.Status = core.BackupStatusPendingDelete
	record.PendingDelete = true
	upsertBackupRecord(&game, record)
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	confirmCalls := 0
	app.backupTombstoneConfirmFn = func(gameID string, requestedBackupID string) error {
		confirmCalls++
		if dav.methodCount(http.MethodDelete) != 0 {
			t.Fatal("remote DELETE happened before catalog confirmation")
		}
		latest, err := findManagedGame(store.Snapshot(), gameID)
		if err != nil {
			t.Fatal(err)
		}
		latestRecord, _, found := findBackupRecord(latest, requestedBackupID)
		if !found || latestRecord.DeletedAt == nil {
			t.Fatalf("catalog confirmation ran before the local tombstone was durable: %+v", latestRecord)
		}
		return errors.New("catalog unavailable")
	}
	t.Cleanup(app.stopBackupRetryScheduler)

	app.processQueuedBackupDelete(queuedBackupDelete{GameID: game.ID, BackupID: backupID})

	if confirmCalls != 1 {
		t.Fatalf("confirmation calls = %d, want 1", confirmCalls)
	}
	if dav.methodCount(http.MethodDelete) != 0 {
		t.Fatal("catalog confirmation failure still issued a remote DELETE")
	}
	updated, err := findManagedGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	failed, _, ok := findBackupRecord(updated, backupID)
	if !ok || failed.DeletedAt == nil || failed.Status != core.BackupStatusDeleteFailed || failed.NextRetryAt == nil {
		t.Fatalf("confirmation failure was not persisted for retry: %+v", failed)
	}
	localPath := core.BackupLocalPathForRecord(store.DataDir(), game.ID, record)
	if content, readErr := os.ReadFile(localPath); readErr != nil || string(content) != "local backup" {
		t.Fatalf("confirmation failure changed local backup: content=%q err=%v", content, readErr)
	}
}

func TestBackupDeleteWorkerDeletesOnlyAfterTombstoneConfirmation(t *testing.T) {
	app, store, game, backupID, dav := newBackupCleanupFixture(t, http.StatusMultiStatus, true)
	dav.deleteStatus = http.StatusNoContent
	record, _, ok := findBackupRecord(game, backupID)
	if !ok {
		t.Fatal("fixture backup record missing")
	}
	now := time.Now().UTC()
	record.DeletedAt = &now
	record.Status = core.BackupStatusPendingDelete
	record.PendingDelete = true
	upsertBackupRecord(&game, record)
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	confirmed := false
	app.backupTombstoneConfirmFn = func(string, string) error {
		if dav.methodCount(http.MethodDelete) != 0 {
			t.Fatal("remote DELETE happened before catalog confirmation")
		}
		confirmed = true
		return nil
	}
	t.Cleanup(app.stopBackupRetryScheduler)

	app.processQueuedBackupDelete(queuedBackupDelete{GameID: game.ID, BackupID: backupID})

	if !confirmed || dav.methodCount(http.MethodDelete) != 1 {
		t.Fatalf("confirmed=%v DELETE count=%d", confirmed, dav.methodCount(http.MethodDelete))
	}
	if _, err := os.Stat(core.BackupLocalPathForRecord(store.DataDir(), game.ID, record)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local backup remained after confirmed remote deletion: %v", err)
	}
	updated, err := findManagedGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	deleted, _, ok := findBackupRecord(updated, backupID)
	if !ok || deleted.DeletedAt == nil || deleted.Status != core.BackupStatusReady || deleted.PendingDelete {
		t.Fatalf("confirmed deletion was not finalized: %+v", deleted)
	}
}

func TestBackupDeleteWorkerUsesDisabledHistoricalRoute(t *testing.T) {
	app, store, game, backupID, dav := newBackupCleanupFixture(t, http.StatusMultiStatus, true)
	dav.deleteStatus = http.StatusNoContent
	state := store.Snapshot()
	account := state.Accounts[0]
	account.Enabled = false
	if _, err := store.UpsertAccount(account); err != nil {
		t.Fatal(err)
	}
	record, _, ok := findBackupRecord(game, backupID)
	if !ok {
		t.Fatal("fixture backup record missing")
	}
	now := time.Now().UTC()
	record.DeletedAt = &now
	record.Status = core.BackupStatusPendingDelete
	record.PendingDelete = true
	upsertBackupRecord(&game, record)
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	if accounts := writableObjectAccounts(store.Snapshot()); len(accounts) != 0 {
		t.Fatalf("disabled historical route became writable: %+v", accounts)
	}
	app.backupTombstoneConfirmFn = func(string, string) error { return nil }
	t.Cleanup(app.stopBackupRetryScheduler)

	app.processQueuedBackupDelete(queuedBackupDelete{GameID: game.ID, BackupID: backupID})

	if dav.methodCount(http.MethodDelete) != 1 {
		t.Fatalf("disabled routed account DELETE count = %d, want 1", dav.methodCount(http.MethodDelete))
	}
	updated, err := findManagedGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	deleted, _, ok := findBackupRecord(updated, backupID)
	if !ok || deleted.Status != core.BackupStatusReady || deleted.DeletedAt == nil {
		t.Fatalf("disabled routed account deletion was not finalized: %+v", deleted)
	}
}

func TestConfirmBackupTombstoneRemoteRequiresReadback(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		dropGames bool
		wantError bool
	}{
		{name: "confirmed", wantError: false},
		{name: "missing from readback", dropGames: true, wantError: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			app, store, game, backupID, _ := newBackupCleanupFixture(t, http.StatusMultiStatus, false)
			if err := store.MarkCatalogInitialPullCompleted(); err != nil {
				t.Fatal(err)
			}
			remote := newMigrationCatalogStore()
			remoteAccount := store.Snapshot().Accounts[0]
			remoteAccount.WebdavPassword = ""
			remote.catalog = core.RemoteCatalog{Accounts: []core.StorageAccount{remoteAccount}, Games: []core.Game{game}}
			remote.revision = 1
			remote.dropCatalogGamesOnLoad = testCase.dropGames
			if err := store.MarkCatalogRevision(remote.revision); err != nil {
				t.Fatal(err)
			}
			record, _, ok := findBackupRecord(game, backupID)
			if !ok {
				t.Fatal("fixture backup record missing")
			}
			now := time.Now().UTC()
			record.DeletedAt = &now
			record.Status = core.BackupStatusPendingDelete
			record.PendingDelete = true
			upsertBackupRecord(&game, record)
			if _, err := store.UpsertGame(game); err != nil {
				t.Fatal(err)
			}
			if err := store.MarkCatalogDirty(); err != nil {
				t.Fatal(err)
			}
			app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return remote, nil }

			err := app.confirmBackupTombstoneRemote(game.ID, backupID)
			if testCase.wantError && err == nil {
				t.Fatal("missing remote tombstone readback was accepted")
			}
			if !testCase.wantError && err != nil {
				t.Fatalf("confirmed remote tombstone failed: %v", err)
			}
		})
	}
}

func TestQueueRemoteCatalogSyncPersistsDirtyWithoutWailsContext(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCatalogSynced(7); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store

	app.queueRemoteCatalogSync("backup tombstone")

	if !store.HasPendingCatalogSync() {
		t.Fatal("catalog dirty state was not persisted without a Wails context")
	}
	app.catalogSyncMu.Lock()
	timer := app.catalogSyncTimer
	app.catalogSyncMu.Unlock()
	if timer != nil {
		t.Fatal("catalog timer was started without a Wails lifecycle context")
	}
}
