package core

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSyncConfigFingerprintCanonicalizesEquivalentRules(t *testing.T) {
	left := SyncConfigFingerprint([]string{" *.sav ", "profiles/*", "*.sav"}, []string{"cache/*", " tmp/* "})
	right := SyncConfigFingerprint([]string{"profiles\\*", "*.sav"}, []string{"tmp\\*", "cache/*"})
	if left == "" || left != right {
		t.Fatalf("equivalent fingerprints differ: %q != %q", left, right)
	}
	if SyncConfigFingerprint(nil, nil) != SyncConfigFingerprint([]string{"*"}, []string{}) {
		t.Fatal("implicit and explicit include-all rules should have the same fingerprint")
	}
}

func TestDeviceIndexStoreGameLifecycle(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewDeviceIndexStore(dataDir, "device-1")
	if err != nil {
		t.Fatal(err)
	}

	configured, err := store.ConfigureGame(" game-1 ", filepath.Join(dataDir, "saves"), []string{"*.sav"}, []string{"cache/*"})
	if err != nil {
		t.Fatal(err)
	}
	if configured.ScanState != ScanStateRebuild || configured.SyncConfigFingerprint == "" {
		t.Fatalf("configured index = %+v", configured)
	}

	generatedAt := time.Unix(100, 0).UTC()
	manifest := SyncManifest{
		GeneratedAt: generatedAt,
		Files: []ManifestFile{
			{Path: "slot/a.sav", Size: 4, ModifiedAt: time.Unix(90, 0).UTC(), SHA256: "aaaa"},
			{Path: "slot/b.sav", Size: 8, ModifiedAt: time.Unix(91, 0).UTC(), SHA256: "bbbb"},
		},
	}
	manifest.Hash = hashManifestFiles(manifest.Files)
	committed, err := store.CommitGame("game-1", 7, "remote-manifest-hash", manifest)
	if err != nil {
		t.Fatal(err)
	}
	if committed.ScanState != ScanStateClean || len(committed.DirtyPaths) != 0 || committed.RemoteVersion != 7 ||
		committed.RemoteManifestHash != "remote-manifest-hash" || !committed.GeneratedAt.Equal(generatedAt) || len(committed.Files) != 2 {
		t.Fatalf("committed index = %+v", committed)
	}
	if err := store.UpdateRemoteManifestToken("game-1", "etag:v7"); err != nil {
		t.Fatal(err)
	}

	if err := store.MarkDirty("game-1", "slot\\b.sav", "slot/a.sav", "slot/a.sav"); err != nil {
		t.Fatal(err)
	}
	dirty, ok := store.Game("game-1")
	if !ok || dirty.ScanState != ScanStateDirty || !reflect.DeepEqual(dirty.DirtyPaths, []string{"slot/a.sav", "slot/b.sav"}) {
		t.Fatalf("dirty index = %+v", dirty)
	}
	if err := store.MarkRebuild("game-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDirty("game-1", "slot/c.sav"); err != nil {
		t.Fatal(err)
	}
	rebuild, _ := store.Game("game-1")
	if rebuild.ScanState != ScanStateRebuild || len(rebuild.DirtyPaths) != 0 {
		t.Fatalf("rebuild was downgraded: %+v", rebuild)
	}

	cover := DeviceCoverIndex{
		SourceFingerprint: "cover-hash",
		AccountID:         "account-1",
		ObjectKey:         "covers/game-1/cover-hash.jpg",
	}
	updated, err := store.UpdateCover("game-1", cover)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Cover != cover {
		t.Fatalf("cover = %+v", updated.Cover)
	}
	if err := store.RepointAccountIDs(map[string]string{"account-1": "webdav-stable"}); err != nil {
		t.Fatal(err)
	}
	cover.AccountID = "webdav-stable"
	updated, _ = store.Game("game-1")
	if updated.Cover != cover {
		t.Fatalf("repointed cover = %+v", updated.Cover)
	}

	clone := store.Clone()
	clone.Games["game-1"] = DeviceGameIndex{}
	actual, _ := store.Game("game-1")
	if actual.Cover != cover || actual.ScanState != ScanStateRebuild {
		t.Fatalf("mutating clone changed store: %+v", actual)
	}

	reloaded, err := NewDeviceIndexStore(dataDir, "device-1")
	if err != nil {
		t.Fatal(err)
	}
	persisted, ok := reloaded.Game("game-1")
	if !ok || persisted.Cover != cover || persisted.ScanState != ScanStateRebuild || persisted.RemoteManifestToken != "etag:v7" {
		t.Fatalf("persisted index = %+v", persisted)
	}

	if err := reloaded.RemoveGame("game-1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Game("game-1"); ok {
		t.Fatal("removed game is still indexed")
	}
}

func TestCommitGameSnapshotPreservesChangesArrivingAfterSnapshot(t *testing.T) {
	store, err := NewDeviceIndexStore(t.TempDir(), "device-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConfigureGame("game-1", filepath.Join(t.TempDir(), "save"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitGame("game-1", 0, "baseline", SyncManifest{}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDirty("game-1", "profile.dat"); err != nil {
		t.Fatal(err)
	}
	snapshot, ok := store.Game("game-1")
	if !ok {
		t.Fatal("configured game is missing from index")
	}
	if err := store.MarkDirty("game-1", "late.dat"); err != nil {
		t.Fatal(err)
	}

	manifest := SyncManifest{Files: []ManifestFile{{
		Path: "profile.dat", Size: 1, SHA256: strings.Repeat("a", 64),
	}}}
	committed, err := store.CommitGameSnapshot(
		"game-1", snapshot.ChangeGeneration, snapshot.DirtyPaths,
		1, "remote-manifest-hash", manifest,
	)
	if err != nil {
		t.Fatal(err)
	}
	if committed.ScanState != ScanStateDirty || !containsString(committed.DirtyPaths, "late.dat") {
		t.Fatalf("late event was consumed: %+v", committed)
	}
}

func TestCommitGameSnapshotKeepsSyncedFilesWhileDirtyWorkRemains(t *testing.T) {
	store, err := NewDeviceIndexStore(t.TempDir(), "device-1")
	if err != nil {
		t.Fatal(err)
	}
	configured, err := store.ConfigureGame("game-1", filepath.Join(t.TempDir(), "save"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseline := SyncManifest{Files: []ManifestFile{{Path: "profile.dat", Size: 1, SHA256: strings.Repeat("a", 64)}}}
	if _, err := store.CommitGameSnapshot("game-1", configured.ChangeGeneration, nil, 1, "baseline", baseline); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDirty("game-1", "profile.dat"); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := store.Game("game-1")
	if err := store.MarkDirty("game-1", "late.dat"); err != nil {
		t.Fatal(err)
	}
	merged := SyncManifest{Files: []ManifestFile{
		{Path: "profile.dat", Size: 1, SHA256: strings.Repeat("b", 64)},
		{Path: "remote.dat", Size: 1, SHA256: strings.Repeat("c", 64)},
	}}
	committed, err := store.CommitGameSnapshot("game-1", snapshot.ChangeGeneration, snapshot.DirtyPaths, 2, "merged", merged)
	if err != nil {
		t.Fatal(err)
	}
	if committed.ScanState != ScanStateDirty || len(committed.Files) != 2 || committed.Files["remote.dat"].SHA256 == "" {
		t.Fatalf("synced files were lost while preserving dirty work: %+v", committed)
	}
}

func TestCommitGameSnapshotDoesNotReplaceCacheAfterSavePathChange(t *testing.T) {
	store, err := NewDeviceIndexStore(t.TempDir(), "device-1")
	if err != nil {
		t.Fatal(err)
	}
	firstPath := filepath.Join(t.TempDir(), "first")
	configured, err := store.ConfigureGame("game-1", firstPath, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitGame("game-1", 0, "baseline", SyncManifest{}); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := store.Game("game-1")
	if snapshot.ChangeGeneration != configured.ChangeGeneration {
		t.Fatalf("unexpected baseline generation: configured=%d snapshot=%d", configured.ChangeGeneration, snapshot.ChangeGeneration)
	}
	secondPath := filepath.Join(t.TempDir(), "second")
	if _, err := store.ConfigureGame("game-1", secondPath, nil, nil); err != nil {
		t.Fatal(err)
	}

	manifest := SyncManifest{Files: []ManifestFile{{
		Path: "profile.dat", Size: 1, SHA256: strings.Repeat("a", 64),
	}}}
	committed, err := store.CommitGameSnapshotWithOptions(
		"game-1", snapshot.ChangeGeneration, snapshot.DirtyPaths,
		1, "remote-manifest-hash", manifest,
		DeviceIndexCommitOptions{FullHash: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	if committed.ScanState != ScanStateRebuild || committed.SavePath != secondPath {
		t.Fatalf("changed configuration was not preserved: %+v", committed)
	}
	if len(committed.Files) != 0 || !committed.LastFullHashAt.IsZero() {
		t.Fatalf("old-path scan polluted new-path cache: %+v", committed)
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func TestDeviceIndexStoreConfigureScopesRebuildAndClearsFilesWithoutSavePath(t *testing.T) {
	store, err := NewDeviceIndexStore(t.TempDir(), "device-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, gameID := range []string{"game-1", "game-2"} {
		if _, err := store.ConfigureGame(gameID, filepath.Join(t.TempDir(), gameID), []string{"*"}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CommitGame(gameID, 1, "hash", SyncManifest{Files: []ManifestFile{{Path: "save.dat", Size: 1, SHA256: gameID}}}); err != nil {
			t.Fatal(err)
		}
	}

	unchanged, err := store.ConfigureGame("game-1", store.Clone().Games["game-1"].SavePath, []string{"*"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.ScanState != ScanStateClean {
		t.Fatalf("unchanged config dirtied game: %+v", unchanged)
	}

	withoutPath, err := store.ConfigureGame("game-1", "", []string{"*.sav"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if withoutPath.ScanState != ScanStateRebuild || withoutPath.SavePath != "" || len(withoutPath.Files) != 0 {
		t.Fatalf("path removal did not clear local files: %+v", withoutPath)
	}
	other, _ := store.Game("game-2")
	if other.ScanState != ScanStateClean || len(other.Files) != 1 {
		t.Fatalf("configuring game-1 changed game-2: %+v", other)
	}
}

func TestDeviceIndexStoreQuarantinesInvalidIndexes(t *testing.T) {
	for name, content := range map[string]string{
		"malformed":       "{not-json",
		"unknown-version": `{"version":99,"deviceId":"device-1","games":{}}`,
		"wrong-device":    `{"version":1,"deviceId":"device-2","games":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			indexDir := filepath.Join(dataDir, "indexes")
			if err := os.MkdirAll(indexDir, 0o755); err != nil {
				t.Fatal(err)
			}
			indexPath := filepath.Join(indexDir, "device-index.json")
			if err := os.WriteFile(indexPath, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}

			store, err := NewDeviceIndexStore(dataDir, "device-1")
			if err != nil {
				t.Fatal(err)
			}
			clone := store.Clone()
			if clone.Version != DeviceIndexVersion || clone.DeviceID != "device-1" || len(clone.Games) != 0 {
				t.Fatalf("replacement index = %+v", clone)
			}
			matches, err := filepath.Glob(indexPath + ".invalid-*")
			if err != nil || len(matches) != 1 {
				t.Fatalf("quarantined files = %v, err = %v", matches, err)
			}
			if _, err := os.Stat(indexPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid index remains active: %v", err)
			}
		})
	}
}

func TestDeviceIndexStoreMigratesVersionOneWithoutTrustingOldHashesAsFullyVerified(t *testing.T) {
	dataDir := t.TempDir()
	indexDir := filepath.Join(dataDir, "indexes")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(indexDir, "device-index.json")
	content := `{"version":1,"deviceId":"device-1","games":{"game-1":{"scanState":"clean","files":{"profile.dat":{"size":4,"sha256":"aaaa"}}}}}`
	if err := os.WriteFile(indexPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := NewDeviceIndexStore(dataDir, "device-1")
	if err != nil {
		t.Fatal(err)
	}
	indexed, ok := store.Game("game-1")
	if !ok || store.Clone().Version != DeviceIndexVersion {
		t.Fatalf("migrated index = %+v", store.Clone())
	}
	if indexed.ChangeGeneration == 0 || !indexed.LastFullHashAt.IsZero() {
		t.Fatalf("migrated game verification state = %+v", indexed)
	}
	if matches, err := filepath.Glob(indexPath + ".invalid-*"); err != nil || len(matches) != 0 {
		t.Fatalf("valid v1 index was quarantined: matches=%v err=%v", matches, err)
	}
}

func TestDeviceIndexVersionTwoDiscardsUnverifiedManifestToken(t *testing.T) {
	index := DeviceIndex{Version: 2, DeviceID: "device-1", Games: map[string]DeviceGameIndex{
		"game-1": {ScanState: ScanStateClean, RemoteVersion: 2, RemoteManifestToken: "etag:v3", LastFullHashAt: time.Now()},
	}}
	if err := normalizeAndValidateDeviceIndex(&index, "device-1"); err != nil {
		t.Fatal(err)
	}
	game := index.Games["game-1"]
	if index.Version != DeviceIndexVersion || game.RemoteManifestToken != "" || !game.LastFullHashAt.IsZero() || game.RemoteVersion != 2 {
		t.Fatalf("legacy token survived migration: %+v", index)
	}
}

func TestDeviceIndexStoreFailedCommitPreservesMemoryAndDisk(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewDeviceIndexStore(dataDir, "device-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConfigureGame("game-1", filepath.Join(dataDir, "saves"), []string{"*"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitGame("game-1", 1, "hash", SyncManifest{}); err != nil {
		t.Fatal(err)
	}
	beforeMemory := store.Clone()
	beforeDisk, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}

	store.writeAtomic = func(string, []byte) error { return errors.New("injected write failure") }
	if err := store.MarkRebuild("game-1"); err == nil {
		t.Fatal("expected write failure")
	}
	afterDisk, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(store.Clone(), beforeMemory) {
		t.Fatalf("failed commit changed memory: before=%+v after=%+v", beforeMemory, store.Clone())
	}
	if !bytes.Equal(afterDisk, beforeDisk) {
		t.Fatal("failed commit changed persisted index")
	}
}

func TestDeviceIndexStoreCoverOnlyGameHasRebuildState(t *testing.T) {
	store, err := NewDeviceIndexStore(t.TempDir(), "device-1")
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpdateCover("game-1", DeviceCoverIndex{SourceFingerprint: "HASH"})
	if err != nil {
		t.Fatal(err)
	}
	if game.ScanState != ScanStateRebuild || game.Cover.SourceFingerprint != "hash" {
		t.Fatalf("cover-only game = %+v", game)
	}
}
