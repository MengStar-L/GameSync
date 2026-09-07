package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gamesync/internal/core"
)

type auditHeadHookCatalog struct {
	*headCatalogStore
	calls  int
	hook   func()
	opaque bool
}

func (c *auditHeadHookCatalog) ListRemoteManifestHeads(ctx context.Context) ([]core.RemoteManifestHead, error) {
	c.calls++
	if c.calls == 2 {
		c.hook()
	}
	heads, err := c.headCatalogStore.ListRemoteManifestHeads(ctx)
	if c.opaque {
		for i := range heads {
			heads[i].Version = 0
		}
	}
	return heads, err
}

func (c *auditHeadHookCatalog) LoadRemoteManifest(ctx context.Context, id string) (core.RemoteManifestRecord, error) {
	record, err := c.headCatalogStore.LoadRemoteManifest(ctx, id)
	if c.opaque {
		record.Token = fmt.Sprintf("test:%d:%s", record.Version, record.Manifest.Hash)
	}
	return record, err
}

func TestSyncAuditLateHeadMustNotHideUnsyncedVersion(t *testing.T) {
	testLateHeadMustNotHideUnsyncedVersion(t, false)
}

func TestSyncAuditOpaqueHeadMustNotHideUnsyncedVersion(t *testing.T) {
	testLateHeadMustNotHideUnsyncedVersion(t, true)
}

func testLateHeadMustNotHideUnsyncedVersion(t *testing.T, opaque bool) {
	app, store, catalog, objects := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "audit-token", "baseline")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(game.SavePath, "profile.dat")
	if err := os.WriteFile(path, []byte("local-v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	index, err := app.ensureDeviceIndex()
	if err != nil {
		t.Fatal(err)
	}
	if err := index.MarkDirty(game.ID, "profile.dat"); err != nil {
		t.Fatal(err)
	}
	remoteContent := []byte("other-device-v3")
	headCatalog := &auditHeadHookCatalog{
		opaque:           opaque,
		headCatalogStore: &headCatalogStore{countingCatalogStore: catalog},
		hook: func() {
			remote := catalog.remoteManifest(game.ID)
			remote.Version++
			remote.Manifest.Version = remote.Version
			remote.Manifest.Hash = "audit-remote-v3"
			remote.Manifest.GeneratedAt = time.Now().UTC()
			sha := fmt.Sprintf("%x", sha256.Sum256(remoteContent))
			remote.Manifest.Files = []core.ManifestFile{{Path: "profile.dat", Size: int64(len(remoteContent)), SHA256: sha, ModifiedAt: time.Now().UTC()}}
			catalog.migrationCatalogStore.mu.Lock()
			catalog.manifests[game.ID] = remote
			catalog.migrationCatalogStore.mu.Unlock()
			objects.mu.Lock()
			objects.objects[fmt.Sprintf("games/%s/objects/%s", game.ID, sha)] = remoteContent
			objects.mu.Unlock()
		},
	}
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return headCatalog, nil }
	if _, err := app.runBackgroundSyncOnce("audit local v2 upload"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := app.runBackgroundSyncOnce("audit follow-up poll"); err != nil {
			t.Fatal(err)
		}
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	indexed, _ := index.Game(game.ID)
	if string(content) != string(remoteContent) {
		t.Fatalf("missed remote version after 3 polls: local=%q appliedVersion=%d token=%q remoteVersion=%d", content, indexed.RemoteVersion, indexed.RemoteManifestToken, catalog.remoteManifest(game.ID).Version)
	}
}

func TestSyncAuditBackgroundMustReportSaveFailure(t *testing.T) {
	app, store, catalog, objects := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "audit-failure", "baseline")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) {
		return &headCatalogStore{countingCatalogStore: catalog}, nil
	}
	if err := os.WriteFile(filepath.Join(game.SavePath, "profile.dat"), []byte("upload-this-change"), 0o600); err != nil {
		t.Fatal(err)
	}
	index, err := app.ensureDeviceIndex()
	if err != nil {
		t.Fatal(err)
	}
	if err := index.MarkDirty(game.ID, "profile.dat"); err != nil {
		t.Fatal(err)
	}
	objects.failPut = objects.putCount + 1
	outcome, syncErr := app.runBackgroundSyncOnce("audit failed upload")
	updated, err := findGame(store.Snapshot(), game.ID)
	if err != nil || updated.LastSync == nil || updated.LastSync.Status != "failed" {
		t.Fatalf("failure injection did not reach save transfer: game=%+v err=%v", updated, err)
	}
	if syncErr == nil {
		t.Fatalf("background returned success: saveStatus=%s saveError=%q backgroundMessage=%q", updated.LastSync.Status, updated.LastSync.Message, backgroundSyncSuccessMessage(outcome))
	}
	objects.failPut = objects.putCount + 1
	var statuses []string
	app.runtimeEventFn = func(name string, payload any) {
		if name == "sync:background_state" {
			statuses = append(statuses, payload.(map[string]any)["status"].(string))
		}
	}
	app.stopBackgroundSyncScheduler()
	app.executeBackgroundSync("audit failed event")
	if len(statuses) == 0 || statuses[len(statuses)-1] != "failed" {
		t.Fatalf("failed save emitted the wrong terminal event: %v", statuses)
	}
	if store.Snapshot().CatalogSync.LastError != "" {
		t.Fatal("save failure incorrectly marked the catalog offline")
	}
}

func TestSyncAuditChangingSaveDirectoryMustNotDeleteCloudSave(t *testing.T) {
	app, store, catalog, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "audit-path-change", "valuable-cloud-save")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	game, err := findGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	game.SavePath = t.TempDir()
	if _, err := app.SaveGame(game); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	remote := catalog.remoteManifest(game.ID)
	if len(remote.Manifest.Files) == 0 {
		updated, _ := findGame(store.Snapshot(), game.ID)
		t.Fatalf("changing save directory erased cloud manifest: remoteVersion=%d status=%s message=%q", remote.Version, updated.LastSync.Status, updated.LastSync.Message)
	}
	if content, err := os.ReadFile(filepath.Join(game.SavePath, "profile.dat")); err != nil || string(content) != "valuable-cloud-save" {
		t.Fatalf("new save directory did not initialize from cloud: %q, %v", content, err)
	}
}

func TestSyncRulesExcludeThenReincludePreserveBothCopies(t *testing.T) {
	app, store, catalog, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "audit-rules", "keep-this-save")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	game, _ = findGame(store.Snapshot(), game.ID)
	game.Sync.ExcludePatterns = []string{"profile.dat"}
	if _, err := app.SaveGame(game); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(game.SavePath, "other.dat"), []byte("tracked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	if got := catalog.remoteManifest(game.ID); len(got.Manifest.Files) != 2 {
		t.Fatalf("excluded cloud file was lost: %+v", got)
	}
	index, _ := app.ensureDeviceIndex()
	indexed, _ := index.Game(game.ID)
	if _, exists := indexed.Files["profile.dat"]; exists {
		t.Fatal("excluded cloud file leaked into local index")
	}
	if err := os.Remove(filepath.Join(game.SavePath, "profile.dat")); err != nil {
		t.Fatal(err)
	}
	game, _ = findGame(store.Snapshot(), game.ID)
	game.Sync.ExcludePatterns = []string{}
	if _, err := app.SaveGame(game); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(game.SavePath, "profile.dat")); err != nil || string(content) != "keep-this-save" {
		t.Fatalf("reinclude did not restore cloud save: %q, %v", content, err)
	}
	if len(catalog.remoteManifest(game.ID).Manifest.Files) != 2 {
		t.Fatal("reinclude removed cloud files")
	}
}

func TestSyncSaveDirectoryRebindSurvivesRestartAndRequiresConflictChoice(t *testing.T) {
	app, store, catalog, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "rebind-conflict", "cloud")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	game, _ = findGame(store.Snapshot(), game.ID)
	game.SavePath = t.TempDir()
	if err := os.WriteFile(filepath.Join(game.SavePath, "profile.dat"), []byte("different-local"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SaveGame(game); err != nil {
		t.Fatal(err)
	}
	app.store, _ = core.NewStore(store.DataDir())
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	updated, _ := findGame(app.store.Snapshot(), game.ID)
	if updated.LastSync == nil || updated.LastSync.Status != "conflict" || catalog.remoteManifest(game.ID).Version != 1 {
		t.Fatalf("new directory silently overwrote cloud: %+v", updated.LastSync)
	}
}

func TestEquivalentSaveDirectoryPreservesDeletionBaseline(t *testing.T) {
	app, store, catalog, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "equivalent-path", "cloud")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	game, _ = findGame(store.Snapshot(), game.ID)
	version := game.Anchor.LastRemoteVersion
	game.SavePath = filepath.Join(game.SavePath, "subdir", "..")
	if _, err := app.SaveGame(game); err != nil {
		t.Fatal(err)
	}
	updated, _ := findGame(store.Snapshot(), game.ID)
	if updated.Anchor.LastRemoteVersion != version {
		t.Fatal("equivalent path reset the anchor")
	}
	if err := os.Remove(filepath.Join(game.SavePath, "profile.dat")); err != nil {
		t.Fatal(err)
	}
	index, _ := app.ensureDeviceIndex()
	if err := index.MarkDirty(game.ID, "profile.dat"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	if len(catalog.remoteManifest(game.ID).Manifest.Files) != 0 {
		t.Fatal("real deletion in the same directory was not synchronized")
	}
}

func TestRemoteRuleReincludeDoesNotDeleteCloudSave(t *testing.T) {
	app, store, catalog, _ := newSyncCoordinatorFixture(t)
	game := addSyncCoordinatorGame(t, store, "remote-rules", "cloud")
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	game, _ = findGame(store.Snapshot(), game.ID)
	game.Sync.ExcludePatterns = []string{"profile.dat"}
	if _, err := app.SaveGame(game); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(game.SavePath, "profile.dat")); err != nil {
		t.Fatal(err)
	}
	game, _ = findGame(store.Snapshot(), game.ID)
	game.Sync.ExcludePatterns = []string{}
	game.SyncConfigUpdatedAt = time.Now().Add(time.Minute)
	if err := store.MergeRemoteCatalog(core.RemoteCatalog{Games: []core.Game{game}}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RunSync(core.SyncRunRequest{GameID: game.ID}); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(game.SavePath, "profile.dat"))
	if err != nil || strings.TrimSpace(string(content)) != "cloud" || len(catalog.remoteManifest(game.ID).Manifest.Files) != 1 {
		t.Fatalf("remote rule change erased excluded save: %q, %v", content, err)
	}
}
