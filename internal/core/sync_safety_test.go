package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type auditCleanupGateway struct {
	*syncTestGateway
	onLoad func()
}

func (f *auditCleanupGateway) LoadRemoteManifest(context.Context, string) (RemoteManifestRecord, error) {
	observed := f.loadManifest
	if f.onLoad != nil {
		f.onLoad()
		f.onLoad = nil
	}
	return observed, nil
}

func (f *auditCleanupGateway) DeleteObject(_ context.Context, key string) error {
	delete(f.files, key)
	f.deletedKeys = append(f.deletedKeys, key)
	return nil
}

func TestSyncAuditCleanupMustPreserveConcurrentlyReferencedObject(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "profile.dat"), []byte("current-v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := BuildLocalManifest(root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	manifest.Version = 2
	oldContent := []byte("old-v1-restored-by-another-device")
	oldFile := ManifestFile{Path: "profile.dat", Size: int64(len(oldContent)), SHA256: testSHA256(oldContent), ModifiedAt: time.Now().UTC()}
	oldKey := objectKey("audit-cleanup", oldFile.SHA256)
	backend := &auditCleanupGateway{syncTestGateway: &syncTestGateway{
		files:        map[string][]byte{oldKey: oldContent},
		loadManifest: RemoteManifestRecord{GameID: "audit-cleanup", Version: 2, Manifest: manifest},
	}}
	backend.onLoad = func() {
		newManifest := SyncManifest{Version: 3, GeneratedAt: time.Now().UTC(), Files: []ManifestFile{oldFile}, TotalBytes: oldFile.Size}
		newManifest.Hash = hashManifestFiles(newManifest.Files)
		backend.loadManifest = RemoteManifestRecord{GameID: "audit-cleanup", Version: 3, Manifest: newManifest}
	}
	game := Game{ID: "audit-cleanup", SavePath: root, Sync: DefaultSyncConfig(), Anchor: SyncAnchor{
		LastRemoteVersion: 2, LastManifest: manifest,
		PendingRemoteCleanups: []PendingRemoteCleanup{{SHA256: oldFile.SHA256, ReplacedAt: time.Now().Add(-time.Hour)}},
	}}
	summary, _, err := NewEngine().SyncGameWithGateway(context.Background(), DeviceInfo{ID: "device-a"}, game, &StorageGateway{Catalog: backend, Objects: backend}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := backend.files[oldKey]; !exists {
		t.Fatalf("deleted object referenced by live remote v%d while reporting %s; deleted=%v", backend.loadManifest.Version, summary.Status, backend.deletedKeys)
	}
}

func TestSyncAuditInterruptedDownloadMustRecoverBeforeScan(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "profile.dat")
	if err := os.WriteFile(target, []byte("original-local-save"), 0o600); err != nil {
		t.Fatal(err)
	}
	expected := testManifestFile(t, root, "profile.dat")
	transaction, err := newLocalDownloadRollback(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := transaction.stage(target, expected); err != nil {
		t.Fatal(err)
	}
	transaction.release()
	// The on-disk state is the state left by termination after stage() and before install.
	manifest, err := BuildLocalManifest(root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(manifest.Files))
	for _, file := range manifest.Files {
		paths = append(paths, file.Path)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("restart scan did not recover original save: %v; manifest paths=%v", err, paths)
	}
	for _, path := range paths {
		if strings.HasPrefix(path, ".gamesync-") {
			t.Fatalf("internal transaction file included in save manifest: %s", path)
		}
	}
}

func TestSyncAuditExcludedRemoteFileMustNotBeDownloaded(t *testing.T) {
	root := t.TempDir()
	content := []byte("excluded-remote-content")
	file := ManifestFile{Path: "ignored.dat", Size: int64(len(content)), SHA256: testSHA256(content), ModifiedAt: time.Now().UTC()}
	manifest := SyncManifest{Version: 1, GeneratedAt: time.Now().UTC(), Files: []ManifestFile{file}, TotalBytes: file.Size}
	manifest.Hash = hashManifestFiles(manifest.Files)
	backend := &syncTestGateway{
		files:        map[string][]byte{objectKey("audit-exclusion", file.SHA256): content},
		loadManifest: RemoteManifestRecord{GameID: "audit-exclusion", Version: 1, Manifest: manifest},
	}
	game := Game{ID: "audit-exclusion", SavePath: root, Sync: DefaultSyncConfig()}
	game.Sync.ExcludePatterns = []string{"ignored.dat"}
	summary, _, err := NewEngine().SyncGameWithGateway(context.Background(), DeviceInfo{ID: "device-a"}, game, &StorageGateway{Catalog: backend, Objects: backend}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "ignored.dat")); !os.IsNotExist(err) {
		t.Fatalf("excluded remote file was downloaded: status=%s downloaded=%d statError=%v", summary.Status, summary.Downloaded, err)
	}
}
