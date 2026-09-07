package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"gamesync/internal/core"
	"golang.org/x/net/webdav"
)

func newStorageMigrationDAVServer(t *testing.T) *httptest.Server {
	t.Helper()
	handler := &webdav.Handler{
		Prefix:     "/",
		FileSystem: webdav.NewMemFS(),
		LockSystem: webdav.NewMemLS(),
	}
	var conditionalWriteMu sync.Mutex
	resourceETag := func(request *http.Request) (string, bool) {
		getRequest := request.Clone(request.Context())
		getRequest.Method = http.MethodGet
		getRequest.Body = nil
		getRequest.Header = request.Header.Clone()
		getRequest.Header.Del("If-Match")
		getRequest.Header.Del("If-None-Match")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, getRequest)
		if response.Code < 200 || response.Code >= 300 {
			return "", false
		}
		sum := sha256.Sum256(response.Body.Bytes())
		return fmt.Sprintf(`"%x"`, sum[:]), true
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		username, password, ok := request.BasicAuth()
		if !ok || username != "alice" || password != "secret" {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}

		// x/net/webdav does not enforce HTTP conditional PUT headers, and its
		// in-memory ETag may not change for same-size rewrites. The production
		// client requires both properties for catalog and manifest CAS.
		if request.Method == http.MethodPut {
			conditionalWriteMu.Lock()
			defer conditionalWriteMu.Unlock()
			currentETag, exists := resourceETag(request)
			if request.Header.Get("If-None-Match") == "*" && exists {
				writer.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			if expected := request.Header.Get("If-Match"); expected != "" {
				if !exists || currentETag != expected {
					writer.WriteHeader(http.StatusPreconditionFailed)
					return
				}
			}
		}

		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			handler.ServeHTTP(writer, request)
			return
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code >= 200 && response.Code < 300 {
			if etag, exists := resourceETag(request); exists {
				response.Header().Set("ETag", etag)
			}
		}
		for name, values := range response.Header() {
			writer.Header()[name] = append([]string(nil), values...)
		}
		writer.WriteHeader(response.Code)
		_, _ = writer.Write(response.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	return server
}

func TestStorageMigrationAcrossLiveWebdavServers(t *testing.T) {
	sourceServer := newStorageMigrationDAVServer(t)
	targetServer := newStorageMigrationDAVServer(t)
	dataDir := t.TempDir()
	store, err := core.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(core.StorageAccount{
		Name: "Source WebDAV", Enabled: true, IsPrimary: true,
		WebdavURL: sourceServer.URL, WebdavUsername: "alice", WebdavPassword: "secret", WebdavRoot: "GameSync",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCatalogInitialPullCompleted(); err != nil {
		t.Fatal(err)
	}

	saveDir := filepath.Join(dataDir, "save")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saveDir, "profile.dat"), []byte("live-save-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	coverPath := filepath.Join(dataDir, "cover.png")
	if err := os.WriteFile(coverPath, []byte("live-cover-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup := core.BackupRecord{
		Filename: "backup_manual_live.zip", Type: "manual", Status: core.BackupStatusReady,
		SourceDeviceID: store.Snapshot().Device.ID, AccountID: source.ID,
	}
	backupPath := core.BackupLocalPathForRecord(dataDir, "live-game", backup)
	if err := os.MkdirAll(filepath.Dir(backupPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backupPath, []byte("live-backup-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup.SHA256, err = sha256FileHex(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	backup.ObjectKey = core.BackupObjectKeyForRecord("live-game", backup)
	game, err := store.UpsertGame(core.Game{
		ID: "live-game", Name: "Live WebDAV Migration", SavePath: saveDir, CoverLocalPath: coverPath,
		StorageAccountID: source.ID, BackupStorageAccountID: source.ID,
		Sync: core.SyncConfig{Enabled: true}, BackupRegistry: []core.BackupRecord{backup},
	})
	if err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.store = store
	app.baseDir = dataDir
	app.recoveryPassword = "migration-recovery-password"
	app.runtimeEventFn = func(string, any) {}
	target := core.StorageAccount{
		Name:      "Target WebDAV",
		WebdavURL: targetServer.URL, WebdavUsername: "alice", WebdavPassword: "secret", WebdavRoot: "GameSync",
	}
	result, err := app.SwitchStoragePrimary(core.StorageSwitchRequest{UseLocalData: true, NewAccount: &target})
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("live WebDAV migration result=%+v err=%v", result, err)
	}

	primary, ok := store.PrimaryAccount()
	if !ok || primary.WebdavURL != targetServer.URL {
		t.Fatalf("primary account did not switch to target: %+v", primary)
	}
	sourceClient, err := core.NewWebdavClient(source)
	if err != nil {
		t.Fatal(err)
	}
	targetClient, err := core.NewWebdavClient(primary)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, client := range map[string]*core.WebdavClient{"source": sourceClient, "target": targetClient} {
		handoff, loadErr := client.LoadStorageHandoff(ctx)
		if loadErr != nil || handoff.State != core.StorageHandoffCommitted || handoff.TransactionID != result.TransactionID {
			t.Fatalf("%s handoff=%+v err=%v", name, handoff, loadErr)
		}
	}

	targetCatalog, _, err := targetClient.LoadRemoteCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(targetCatalog.Games) != 1 || targetCatalog.Games[0].ID != game.ID {
		t.Fatalf("target catalog missing migrated game: %+v", targetCatalog.Games)
	}
	targetGame := targetCatalog.Games[0]
	manifest, err := targetClient.LoadRemoteManifest(ctx, game.ID)
	if err != nil || len(manifest.Manifest.Files) != 1 {
		t.Fatalf("target manifest=%+v err=%v", manifest, err)
	}
	saveObject, err := targetClient.GetObjectBytes(ctx, "games/"+game.ID+"/objects/"+manifest.Manifest.Files[0].SHA256)
	if err != nil || string(saveObject) != "live-save-data" {
		t.Fatalf("target save object=%q err=%v", saveObject, err)
	}
	backupObject, err := targetClient.GetObjectBytes(ctx, backup.ObjectKey)
	if err != nil || string(backupObject) != "live-backup-data" {
		t.Fatalf("target backup object=%q err=%v", backupObject, err)
	}
	coverObject, err := targetClient.GetObjectBytes(ctx, targetGame.CoverCloudKey)
	if err != nil || string(coverObject) != "live-cover-data" {
		t.Fatalf("target cover object=%q err=%v", coverObject, err)
	}
}
