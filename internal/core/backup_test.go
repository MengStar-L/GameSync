package core

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type backupListingObjectStore struct {
	*memoryObjectStore
	listErr error
}

type failingDeleteBackupObjectStore struct {
	*memoryObjectStore
	err error
}

type errorReadCloser struct {
	io.Reader
	err error
}

func (reader *errorReadCloser) Close() error {
	return reader.err
}

type errorZipTargetFile struct {
	zipTargetFile
	syncErr  error
	closeErr error
}

func (writer *errorZipTargetFile) Sync() error {
	return errors.Join(writer.zipTargetFile.Sync(), writer.syncErr)
}

func (writer *errorZipTargetFile) Close() error {
	return errors.Join(writer.zipTargetFile.Close(), writer.closeErr)
}

type errorArchiveWriter struct {
	zipArchiveWriter
	err error
}

func (writer *errorArchiveWriter) Close() error {
	closeErr := writer.zipArchiveWriter.Close()
	return errors.Join(closeErr, writer.err)
}

func (s *failingDeleteBackupObjectStore) DeleteObject(context.Context, string) error {
	return s.err
}

func newBackupListingObjectStore() *backupListingObjectStore {
	return &backupListingObjectStore{memoryObjectStore: newMemoryObjectStore()}
}

func (s *backupListingObjectStore) ListObjects(_ context.Context, prefix string) ([]RemoteObjectInfo, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	objects := make([]RemoteObjectInfo, 0)
	for key, content := range s.objects {
		if strings.HasPrefix(key, prefix) {
			objects = append(objects, RemoteObjectInfo{
				Key:          key,
				Size:         int64(len(content)),
				LastModified: time.Unix(123, 0),
			})
		}
	}
	return objects, nil
}

func getSingleBackup(t *testing.T, game Game, dataDir string, gateways map[string]*StorageGateway) (Backup, BackupListResult) {
	t.Helper()
	result, err := NewBackupManager(NewEngine()).GetBackups(context.Background(), game, dataDir, gateways)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Backups) != 1 {
		t.Fatalf("backup count = %d, want 1", len(result.Backups))
	}
	return result.Backups[0], result
}

func TestGetBackupsReportsAvailability(t *testing.T) {
	t.Run("local present", func(t *testing.T) {
		dataDir := t.TempDir()
		record := BackupRecord{Filename: "local.zip"}
		path := BackupLocalPathForRecord(dataDir, "game-1", record)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("local"), 0o600); err != nil {
			t.Fatal(err)
		}

		backup, _ := getSingleBackup(t, Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, dataDir, nil)
		if !backup.LocalExists || backup.Availability != BackupAvailabilityAvailable {
			t.Fatalf("local backup availability = %+v", backup)
		}
	})

	t.Run("cloud present", func(t *testing.T) {
		dataDir := t.TempDir()
		record := BackupRecord{Filename: "cloud.zip", AccountID: "account-a", SourceDeviceID: "device-a"}
		store := newBackupListingObjectStore()
		store.objects[BackupObjectKeyForRecord("game-1", record)] = []byte("cloud")

		backup, result := getSingleBackup(t, Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, dataDir, map[string]*StorageGateway{
			"account-a": {Objects: store},
		})
		if !backup.CloudExists || backup.Availability != BackupAvailabilityAvailable || backup.Size != 5 {
			t.Fatalf("cloud backup availability = %+v", backup)
		}
		if result.Partial || len(result.FailedAccounts) != 0 {
			t.Fatalf("complete cloud listing reported partial: %+v", result)
		}
	})

	t.Run("complete routed listing confirms missing", func(t *testing.T) {
		record := BackupRecord{Filename: "missing.zip", AccountID: "account-a"}
		backup, result := getSingleBackup(t, Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, t.TempDir(), map[string]*StorageGateway{
			"account-a": {Objects: newBackupListingObjectStore()},
		})
		if backup.LocalExists || backup.CloudExists || backup.Availability != BackupAvailabilityUnavailable {
			t.Fatalf("missing backup availability = %+v", backup)
		}
		if result.Partial || len(result.FailedAccounts) != 0 {
			t.Fatalf("complete missing result reported partial: %+v", result)
		}
	})

	t.Run("missing routed account remains unknown", func(t *testing.T) {
		record := BackupRecord{Filename: "missing-route.zip", AccountID: "account-a"}
		backup, result := getSingleBackup(t, Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, t.TempDir(), nil)
		if backup.Availability != BackupAvailabilityUnknown {
			t.Fatalf("missing route availability = %+v", backup)
		}
		if !result.Partial || len(result.FailedAccounts) != 1 || result.FailedAccounts[0] != "account-a" {
			t.Fatalf("missing route result = %+v", result)
		}
	})

	t.Run("failed routed listing remains unknown", func(t *testing.T) {
		record := BackupRecord{Filename: "failed-list.zip", AccountID: "account-a"}
		store := newBackupListingObjectStore()
		store.listErr = errors.New("listing failed")
		backup, result := getSingleBackup(t, Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, t.TempDir(), map[string]*StorageGateway{
			"account-a": {Objects: store},
		})
		if backup.Availability != BackupAvailabilityUnknown {
			t.Fatalf("failed listing availability = %+v", backup)
		}
		if !result.Partial || len(result.FailedAccounts) != 1 || result.FailedAccounts[0] != "account-a" {
			t.Fatalf("failed listing result = %+v", result)
		}
	})

	t.Run("unrouted incomplete listing remains unknown", func(t *testing.T) {
		record := BackupRecord{Filename: "unrouted.zip"}
		backup, result := getSingleBackup(t, Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, t.TempDir(), map[string]*StorageGateway{
			"account-a": {Objects: newMemoryObjectStore()},
		})
		if backup.Availability != BackupAvailabilityUnknown {
			t.Fatalf("unrouted incomplete availability = %+v", backup)
		}
		if !result.Partial || len(result.FailedAccounts) != 1 || result.FailedAccounts[0] != "account-a" {
			t.Fatalf("unrouted incomplete result = %+v", result)
		}
	})

	t.Run("local stat failure remains unknown", func(t *testing.T) {
		dataDir := t.TempDir()
		record := BackupRecord{Filename: "blocked.zip", AccountID: "account-a", SourceDeviceID: "device-a"}
		manager := NewBackupManager(NewEngine())
		manager.statFile = func(path string) (os.FileInfo, error) {
			if strings.HasSuffix(path, record.Filename) {
				return nil, os.ErrPermission
			}
			return os.Stat(path)
		}
		result, err := manager.GetBackups(context.Background(), Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, dataDir, map[string]*StorageGateway{
			"account-a": {Objects: newBackupListingObjectStore()},
		})
		if err != nil || len(result.Backups) != 1 {
			t.Fatalf("GetBackups result = %+v, err = %v", result, err)
		}
		backup := result.Backups[0]
		if backup.Availability != BackupAvailabilityUnknown {
			t.Fatalf("local stat failure availability = %+v", backup)
		}
		if !result.Partial {
			t.Fatalf("local stat failure result = %+v; want partial", result)
		}
	})
}

func TestBackupFilenameTimestampIncludesSubsecondPrecision(t *testing.T) {
	first := backupFilenameTimestamp(time.Date(2026, 8, 27, 12, 34, 56, 1, time.UTC))
	second := backupFilenameTimestamp(time.Date(2026, 8, 27, 12, 34, 56, 2, time.UTC))
	if first == second {
		t.Fatalf("subsecond timestamps collided: %q", first)
	}
	if strings.Contains(first, ".") {
		t.Fatalf("timestamp is not filename-safe: %q", first)
	}
}

func TestZipDirectoryPropagatesFinalizationErrorsAndRemovesIncompleteTarget(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "save.dat"), []byte("save"), 0o600); err != nil {
		t.Fatal(err)
	}

	testCases := []struct {
		name    string
		wantErr string
		mutate  func(*zipDirectoryOperations)
	}{
		{
			name: "relative path", wantErr: "relative path failed",
			mutate: func(operations *zipDirectoryOperations) {
				operations.rel = func(string, string) (string, error) {
					return "", errors.New("relative path failed")
				}
			},
		},
		{
			name: "source close", wantErr: "source close failed",
			mutate: func(operations *zipDirectoryOperations) {
				operations.openSource = func(path string) (io.ReadCloser, error) {
					content, err := os.ReadFile(path)
					if err != nil {
						return nil, err
					}
					return &errorReadCloser{Reader: strings.NewReader(string(content)), err: errors.New("source close failed")}, nil
				}
			},
		},
		{
			name: "archive close", wantErr: "archive close failed",
			mutate: func(operations *zipDirectoryOperations) {
				original := operations.newArchive
				operations.newArchive = func(target io.Writer) zipArchiveWriter {
					return &errorArchiveWriter{zipArchiveWriter: original(target), err: errors.New("archive close failed")}
				}
			},
		},
		{
			name: "target sync", wantErr: "target sync failed",
			mutate: func(operations *zipDirectoryOperations) {
				operations.createTarget = func(path string) (zipTargetFile, error) {
					file, err := os.Create(path)
					if err != nil {
						return nil, err
					}
					return &errorZipTargetFile{zipTargetFile: file, syncErr: errors.New("target sync failed")}, nil
				}
			},
		},
		{
			name: "target close", wantErr: "target close failed",
			mutate: func(operations *zipDirectoryOperations) {
				operations.createTarget = func(path string) (zipTargetFile, error) {
					file, err := os.Create(path)
					if err != nil {
						return nil, err
					}
					return &errorZipTargetFile{zipTargetFile: file, closeErr: errors.New("target close failed")}, nil
				}
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "backup.zip")
			operations := defaultZipDirectoryOperations()
			testCase.mutate(&operations)
			err := zipDirectoryWithOperations(source, target, operations)
			if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
				t.Fatalf("zipDirectoryWithOperations error = %v, want %q", err, testCase.wantErr)
			}
			if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("incomplete archive remained at %s: %v", target, statErr)
			}
		})
	}
}

func TestZipDirectoryPropagatesIncompleteTargetRemovalFailure(t *testing.T) {
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "save.dat"), []byte("save"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "backup.zip")
	operations := defaultZipDirectoryOperations()
	operations.rel = func(string, string) (string, error) {
		return "", errors.New("relative path failed")
	}
	operations.remove = func(string) error {
		return errors.New("remove failed")
	}

	err := zipDirectoryWithOperations(source, target, operations)
	if err == nil || !strings.Contains(err.Error(), "relative path failed") || !strings.Contains(err.Error(), "remove failed") {
		t.Fatalf("combined cleanup error = %v", err)
	}
	_ = os.Remove(target)
}

func TestDeleteBackupRejectsPathsOutsideBackupNamespace(t *testing.T) {
	t.Run("local filename traversal", func(t *testing.T) {
		dataDir := t.TempDir()
		outside := filepath.Join(dataDir, "backups", "outside.txt")
		if err := os.MkdirAll(filepath.Dir(outside), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		record := BackupRecord{Filename: "../outside.txt", Status: BackupStatusReady}
		err := NewBackupManager(NewEngine()).DeleteBackup(context.Background(), Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, BackupRecordID(record), dataDir, nil)
		if err == nil {
			t.Fatal("traversal filename was accepted")
		}
		if content, readErr := os.ReadFile(outside); readErr != nil || string(content) != "keep" {
			t.Fatalf("outside file changed: content=%q err=%v", content, readErr)
		}
	})

	t.Run("remote object key escape", func(t *testing.T) {
		store := newBackupListingObjectStore()
		store.objects["covers/game-1/cover.jpg"] = []byte("keep")
		record := BackupRecord{
			Filename: "backup.zip", SourceDeviceID: "device-a", AccountID: "account-a",
			ObjectKey: "covers/game-1/cover.jpg", Status: BackupStatusReady,
		}
		err := NewBackupManager(NewEngine()).DeleteBackup(context.Background(), Game{ID: "game-1", BackupRegistry: []BackupRecord{record}}, BackupRecordID(record), t.TempDir(), map[string]*StorageGateway{
			"account-a": {Objects: store},
		})
		if err == nil {
			t.Fatal("out-of-namespace object key was accepted")
		}
		if string(store.objects["covers/game-1/cover.jpg"]) != "keep" {
			t.Fatal("out-of-namespace object was deleted")
		}
	})
}

func TestDeleteBackupKeepsLocalCopyWhenRemoteDeleteFails(t *testing.T) {
	dataDir := t.TempDir()
	record := BackupRecord{
		Filename: "backup.zip", SourceDeviceID: "device", AccountID: "dav",
		Status: BackupStatusReady,
	}
	localPath := BackupLocalPathForRecord(dataDir, "game", record)
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, []byte("recoverable"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &failingDeleteBackupObjectStore{
		memoryObjectStore: newMemoryObjectStore(),
		err:               errors.New("delete unavailable"),
	}

	err := NewBackupManager(NewEngine()).DeleteBackup(
		context.Background(),
		Game{ID: "game", BackupRegistry: []BackupRecord{record}},
		BackupRecordID(record),
		dataDir,
		map[string]*StorageGateway{"dav": {Objects: store}},
	)
	if err == nil {
		t.Fatal("expected remote delete failure")
	}
	if content, readErr := os.ReadFile(localPath); readErr != nil || string(content) != "recoverable" {
		t.Fatalf("local copy changed before remote deletion succeeded: content=%q err=%v", content, readErr)
	}
}

func TestBackupRecordLookupIgnoresDeletionTombstone(t *testing.T) {
	deleted := time.Now()
	record := BackupRecord{Filename: "backup.zip", SourceDeviceID: "device-a", DeletedAt: &deleted}
	if _, ok := backupRecordForID(BackupRecordID(record), []BackupRecord{record}); ok {
		t.Fatal("deleted backup record remained actionable")
	}
}

func TestRestoreBackupRejectsZipSlipAndKeepsSave(t *testing.T) {
	dir := t.TempDir()
	saveDir := filepath.Join(dir, "save")
	backupDir := filepath.Join(dir, "backups", "game-1")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	originalPath := filepath.Join(saveDir, "profile.dat")
	if err := os.WriteFile(originalPath, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(backupDir, "backup_manual_bad.zip")
	writeTestZip(t, backupPath, map[string]string{
		"../outside.txt": "bad",
	})
	record := BackupRecord{Filename: filepath.Base(backupPath)}

	manager := NewBackupManager(NewEngine())
	err := manager.RestoreBackup(context.Background(), Game{
		ID:             "game-1",
		SavePath:       saveDir,
		BackupRegistry: []BackupRecord{record},
	}, BackupRecordID(record), dir, nil)
	if err == nil || !strings.Contains(err.Error(), "unsafe backup entry") {
		t.Fatalf("expected unsafe backup entry error, got %v", err)
	}
	content, readErr := os.ReadFile(originalPath)
	if readErr != nil {
		t.Fatalf("original save was removed: %v", readErr)
	}
	if string(content) != "original" {
		t.Fatalf("original save changed: %q", content)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "outside.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("zip slip wrote outside save dir: %v", statErr)
	}
}

func TestRestoreBackupRejectsHashMismatchAndKeepsSave(t *testing.T) {
	dir := t.TempDir()
	saveDir := filepath.Join(dir, "save")
	backupDir := filepath.Join(dir, "backups", "game-1")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	originalPath := filepath.Join(saveDir, "profile.dat")
	if err := os.WriteFile(originalPath, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(backupDir, "backup_manual_hash.zip")
	writeTestZip(t, backupPath, map[string]string{
		"profile.dat": "new",
	})

	manager := NewBackupManager(NewEngine())
	record := BackupRecord{
		Filename: "backup_manual_hash.zip",
		SHA256:   strings.Repeat("0", 64),
	}
	err := manager.RestoreBackup(context.Background(), Game{
		ID:             "game-1",
		SavePath:       saveDir,
		BackupRegistry: []BackupRecord{record},
	}, BackupRecordID(record), dir, nil)
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch, got %v", err)
	}
	content, readErr := os.ReadFile(originalPath)
	if readErr != nil {
		t.Fatalf("original save was removed: %v", readErr)
	}
	if string(content) != "original" {
		t.Fatalf("original save changed: %q", content)
	}
}

func TestRestoreBackupReplacesSaveAfterValidation(t *testing.T) {
	dir := t.TempDir()
	saveDir := filepath.Join(dir, "save")
	backupDir := filepath.Join(dir, "backups", "game-1")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saveDir, "old.dat"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(backupDir, "backup_manual_good.zip")
	writeTestZip(t, backupPath, map[string]string{
		"profile/main.dat": "new",
	})
	backupHash, err := sha256File(backupPath)
	if err != nil {
		t.Fatal(err)
	}

	manager := NewBackupManager(NewEngine())
	record := BackupRecord{
		Filename: "backup_manual_good.zip",
		SHA256:   backupHash,
	}
	err = manager.RestoreBackup(context.Background(), Game{
		ID:             "game-1",
		SavePath:       saveDir,
		BackupRegistry: []BackupRecord{record},
	}, BackupRecordID(record), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(saveDir, "old.dat")); !os.IsNotExist(statErr) {
		t.Fatalf("old save file still exists: %v", statErr)
	}
	content, readErr := os.ReadFile(filepath.Join(saveDir, "profile", "main.dat"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(content) != "new" {
		t.Fatalf("restored content = %q", content)
	}
}

func TestRecoverInterruptedBackupRestoreRestoresPreviousSaveAfterCrashWindow(t *testing.T) {
	parent := t.TempDir()
	savePath := filepath.Join(parent, "save")
	if err := os.MkdirAll(savePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(savePath, "profile.dat"), []byte("old-save"), 0o600); err != nil {
		t.Fatal(err)
	}
	staging, err := os.MkdirTemp(parent, ".save.restore-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "profile.dat"), []byte("new-save"), 0o600); err != nil {
		t.Fatal(err)
	}
	rollback, err := os.MkdirTemp(parent, ".save.rollback-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(rollback); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(savePath, rollback); err != nil {
		t.Fatal(err)
	}
	transaction := backupRestoreTransaction{
		Phase: backupRestorePhaseOldMoved, StagingName: filepath.Base(staging), RollbackName: filepath.Base(rollback), HadTarget: true,
	}
	if err := writeBackupRestoreTransaction(backupRestoreMarkerPath(savePath), transaction); err != nil {
		t.Fatal(err)
	}

	if err := RecoverInterruptedBackupRestore(savePath); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(savePath, "profile.dat"))
	if err != nil || string(content) != "old-save" {
		t.Fatalf("previous save was not recovered: content=%q err=%v", string(content), err)
	}
	if _, err := os.Stat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging survived recovery: %v", err)
	}
	if _, err := os.Stat(backupRestoreMarkerPath(savePath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore marker survived recovery: %v", err)
	}
}

func TestRecoverInterruptedBackupRestoreCompletesRestoreWithoutPreviousSave(t *testing.T) {
	parent := t.TempDir()
	savePath := filepath.Join(parent, "save")
	staging, err := os.MkdirTemp(parent, ".save.restore-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "profile.dat"), []byte("restored"), 0o600); err != nil {
		t.Fatal(err)
	}
	transaction := backupRestoreTransaction{Phase: backupRestorePhasePrepared, StagingName: filepath.Base(staging)}
	if err := writeBackupRestoreTransaction(backupRestoreMarkerPath(savePath), transaction); err != nil {
		t.Fatal(err)
	}

	if err := RecoverInterruptedBackupRestore(savePath); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(savePath, "profile.dat"))
	if err != nil || string(content) != "restored" {
		t.Fatalf("staged restore was not completed: content=%q err=%v", string(content), err)
	}
}

func TestRecoverInterruptedBackupRestorePreservesExternallyRecreatedSave(t *testing.T) {
	for _, phase := range []string{backupRestorePhasePrepared, backupRestorePhaseOldMoved} {
		t.Run(phase, func(t *testing.T) {
			parent := t.TempDir()
			savePath := filepath.Join(parent, "save")
			staging, err := os.MkdirTemp(parent, ".save.restore-*")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(staging, "profile.dat"), []byte("backup-restore"), 0o600); err != nil {
				t.Fatal(err)
			}
			rollback, err := os.MkdirTemp(parent, ".save.rollback-*")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(rollback, "profile.dat"), []byte("complete-old-save"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(savePath, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(savePath, "profile.dat"), []byte("external-new-write"), 0o600); err != nil {
				t.Fatal(err)
			}
			transaction := backupRestoreTransaction{
				Phase: phase, StagingName: filepath.Base(staging), RollbackName: filepath.Base(rollback), HadTarget: true,
			}
			if err := writeBackupRestoreTransaction(backupRestoreMarkerPath(savePath), transaction); err != nil {
				t.Fatal(err)
			}

			if err := RecoverInterruptedBackupRestore(savePath); err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(filepath.Join(savePath, "profile.dat"))
			if err != nil || string(content) != "complete-old-save" {
				t.Fatalf("complete rollback was not restored: content=%q err=%v", string(content), err)
			}
			matches, err := filepath.Glob(filepath.Join(parent, ".save.concurrent-*"))
			if err != nil || len(matches) != 1 {
				t.Fatalf("external write was not preserved: matches=%v err=%v", matches, err)
			}
			concurrent, err := os.ReadFile(filepath.Join(matches[0], "profile.dat"))
			if err != nil || string(concurrent) != "external-new-write" {
				t.Fatalf("preserved external write = %q err=%v", string(concurrent), err)
			}
		})
	}
}

func TestRestoreBackupArchiveReportsRollbackFailureAndKeepsRecoveryState(t *testing.T) {
	parent := t.TempDir()
	savePath := filepath.Join(parent, "save")
	if err := os.MkdirAll(savePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(savePath, "profile.dat"), []byte("old-save"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(parent, "backup.zip")
	writeTestZip(t, archivePath, map[string]string{"profile.dat": "new-save"})

	rename := func(oldPath string, newPath string) error {
		if newPath == savePath && strings.Contains(filepath.Base(oldPath), ".restore-") {
			return errors.New("injected install failure")
		}
		if newPath == savePath && strings.Contains(filepath.Base(oldPath), ".rollback-") {
			return errors.New("injected rollback failure")
		}
		return os.Rename(oldPath, newPath)
	}
	err := restoreBackupArchiveAtomicWithRename(archivePath, savePath, rename)
	if err == nil || !strings.Contains(err.Error(), "injected install failure") || !strings.Contains(err.Error(), "injected rollback failure") {
		t.Fatalf("restore error did not include install and rollback failures: %v", err)
	}
	if _, statErr := os.Stat(backupRestoreMarkerPath(savePath)); statErr != nil {
		t.Fatalf("recovery marker was not retained: %v", statErr)
	}
	if err := RecoverInterruptedBackupRestore(savePath); err != nil {
		t.Fatal(err)
	}
	content, readErr := os.ReadFile(filepath.Join(savePath, "profile.dat"))
	if readErr != nil || string(content) != "old-save" {
		t.Fatalf("retained rollback could not recover old save: content=%q err=%v", string(content), readErr)
	}
}

func TestRecoverInterruptedBackupRestoreWaitsForActiveRestoreOnSamePath(t *testing.T) {
	parent := t.TempDir()
	savePath := filepath.Join(parent, "save")
	if err := os.MkdirAll(savePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(savePath, "profile.dat"), []byte("old-save"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(parent, "backup.zip")
	writeTestZip(t, archivePath, map[string]string{"profile.dat": "new-save"})

	oldMoved := make(chan struct{})
	continueRestore := make(chan struct{})
	rename := func(oldPath string, newPath string) error {
		if oldPath == savePath && strings.Contains(filepath.Base(newPath), ".rollback-") {
			if err := os.Rename(oldPath, newPath); err != nil {
				return err
			}
			close(oldMoved)
			<-continueRestore
			return nil
		}
		return os.Rename(oldPath, newPath)
	}
	restoreDone := make(chan error, 1)
	go func() {
		restoreDone <- restoreBackupArchiveAtomicWithRename(archivePath, savePath, rename)
	}()
	<-oldMoved

	recoveryStarted := make(chan struct{})
	recoveryDone := make(chan error, 1)
	go func() {
		close(recoveryStarted)
		recoveryDone <- RecoverInterruptedBackupRestore(savePath)
	}()
	<-recoveryStarted
	select {
	case err := <-recoveryDone:
		t.Fatalf("concurrent recovery bypassed active restore lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(continueRestore)
	if err := <-restoreDone; err != nil {
		t.Fatal(err)
	}
	if err := <-recoveryDone; err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(savePath, "profile.dat"))
	if err != nil || string(content) != "new-save" {
		t.Fatalf("restored save = %q, err = %v", string(content), err)
	}
}

func TestRestoreBackupAtomicallyReplacesCorruptLocalCache(t *testing.T) {
	dataDir := t.TempDir()
	game := Game{ID: "game-1", SavePath: filepath.Join(dataDir, "save")}
	record := BackupRecord{
		Filename: "backup_manual_remote.zip", SourceDeviceID: "device-a",
		AccountID: "dav", Status: BackupStatusReady,
	}
	validArchive := filepath.Join(dataDir, "valid.zip")
	writeTestZip(t, validArchive, map[string]string{"profile.dat": "remote-valid"})
	validContent, err := os.ReadFile(validArchive)
	if err != nil {
		t.Fatal(err)
	}
	record.SHA256, err = sha256File(validArchive)
	if err != nil {
		t.Fatal(err)
	}
	game.BackupRegistry = []BackupRecord{record}
	cachePath := BackupLocalPathForRecord(dataDir, game.ID, record)
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newMemoryObjectStore()
	store.objects[BackupObjectKeyForRecord(game.ID, record)] = validContent

	if err := NewBackupManager(NewEngine()).RestoreBackup(
		context.Background(), game, BackupRecordID(record), dataDir,
		map[string]*StorageGateway{"dav": {Objects: store}},
	); err != nil {
		t.Fatal(err)
	}
	if err := verifyBackupArchive(cachePath, record.SHA256); err != nil {
		t.Fatalf("downloaded cache was not installed: %v", err)
	}
	if _, err := os.Stat(cachePath + ".rollback"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cache rollback file was not cleaned up: %v", err)
	}
}

func TestBackupOperationsDistinguishSameFilenameFromDifferentDevices(t *testing.T) {
	dir := t.TempDir()
	filename := "backup_manual_same.zip"
	sourceA := filepath.Join(dir, "device-a.zip")
	sourceB := filepath.Join(dir, "device-b.zip")
	writeTestZip(t, sourceA, map[string]string{"profile.dat": "device-a"})
	writeTestZip(t, sourceB, map[string]string{"profile.dat": "device-b"})

	store := newMemoryObjectStore()
	recordA := BackupRecord{Filename: filename, SourceDeviceID: "device-a"}
	recordB := BackupRecord{Filename: filename, SourceDeviceID: "device-b"}
	if err := store.PutObjectFromFile(context.Background(), BackupObjectKeyForRecord("game-1", recordA), sourceA); err != nil {
		t.Fatal(err)
	}
	if err := store.PutObjectFromFile(context.Background(), BackupObjectKeyForRecord("game-1", recordB), sourceB); err != nil {
		t.Fatal(err)
	}

	game := Game{
		ID:             "game-1",
		SavePath:       filepath.Join(dir, "save"),
		BackupRegistry: []BackupRecord{recordA, recordB},
	}
	gateway := &StorageGateway{Objects: store}
	manager := NewBackupManager(NewEngine())
	for _, testCase := range []struct {
		record  BackupRecord
		content string
	}{
		{record: recordA, content: "device-a"},
		{record: recordB, content: "device-b"},
	} {
		_ = os.Remove(filepath.Join(dir, "backups", game.ID, filename))
		if err := manager.RestoreBackup(context.Background(), game, BackupRecordID(testCase.record), dir, map[string]*StorageGateway{"storage": gateway}); err != nil {
			t.Fatal(err)
		}
		content, err := os.ReadFile(filepath.Join(game.SavePath, "profile.dat"))
		if err != nil {
			t.Fatal(err)
		}
		if string(content) != testCase.content {
			t.Fatalf("restored %s content = %q", BackupRecordID(testCase.record), content)
		}
	}

	if err := manager.DeleteBackup(context.Background(), game, BackupRecordID(recordA), dir, map[string]*StorageGateway{"storage": gateway}); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.objects[BackupObjectKeyForRecord(game.ID, recordA)]; ok {
		t.Fatal("device-a object was not deleted")
	}
	if _, ok := store.objects[BackupObjectKeyForRecord(game.ID, recordB)]; !ok {
		t.Fatal("deleting device-a backup also deleted device-b object")
	}
}

func TestBackupObjectKeyForLegacyRecordUsesLegacyPath(t *testing.T) {
	record := BackupRecord{Filename: "backup_manual_legacy.zip"}
	if got := BackupObjectKeyForRecord("game-1", record); got != "backups/game-1/backup_manual_legacy.zip" {
		t.Fatalf("legacy object key = %q", got)
	}
}

func TestLegacyBackupMultiAccountRestoreFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	saveDir := filepath.Join(dataDir, "save")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	originalPath := filepath.Join(saveDir, "profile.dat")
	if err := os.WriteFile(originalPath, []byte("current-save"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := BackupRecord{Filename: "backup_manual_legacy.zip", Status: BackupStatusReady}
	remoteKey := BackupObjectKeyForRecord("game", record)
	stores := []*memoryObjectStore{newMemoryObjectStore(), newMemoryObjectStore()}
	for index, content := range []string{"account-a-save", "account-b-save"} {
		archivePath := filepath.Join(dataDir, fmt.Sprintf("remote-%d.zip", index))
		writeTestZip(t, archivePath, map[string]string{"profile.dat": content})
		archive, err := os.ReadFile(archivePath)
		if err != nil {
			t.Fatal(err)
		}
		stores[index].objects[remoteKey] = archive
	}

	err := NewBackupManager(NewEngine()).RestoreBackup(
		context.Background(),
		Game{ID: "game", SavePath: saveDir, BackupRegistry: []BackupRecord{record}},
		BackupRecordID(record), dataDir,
		map[string]*StorageGateway{
			"account-a": {Objects: stores[0]},
			"account-b": {Objects: stores[1]},
		},
	)
	if err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("ambiguous legacy restore error = %v", err)
	}
	content, readErr := os.ReadFile(originalPath)
	if readErr != nil || string(content) != "current-save" {
		t.Fatalf("ambiguous legacy restore changed save: content=%q err=%v", content, readErr)
	}
	if _, statErr := os.Stat(BackupLocalPathForRecord(dataDir, "game", record)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("ambiguous legacy restore populated local cache: %v", statErr)
	}
}

func TestLegacyBackupMultiAccountDeleteFailsClosed(t *testing.T) {
	dataDir := t.TempDir()
	record := BackupRecord{Filename: "backup_manual_legacy.zip", Status: BackupStatusPendingDelete}
	localPath := BackupLocalPathForRecord(dataDir, "game", record)
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, []byte("local-recovery-copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	remoteKey := BackupObjectKeyForRecord("game", record)
	storeA := newMemoryObjectStore()
	storeB := newMemoryObjectStore()
	storeA.objects[remoteKey] = []byte("account-a-object")
	storeB.objects[remoteKey] = []byte("account-b-object")

	err := NewBackupManager(NewEngine()).DeleteBackup(
		context.Background(), Game{ID: "game", BackupRegistry: []BackupRecord{record}},
		BackupRecordID(record), dataDir,
		map[string]*StorageGateway{
			"account-a": {Objects: storeA},
			"account-b": {Objects: storeB},
		},
	)
	if err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("ambiguous legacy delete error = %v", err)
	}
	if string(storeA.objects[remoteKey]) != "account-a-object" || string(storeB.objects[remoteKey]) != "account-b-object" {
		t.Fatal("ambiguous legacy delete removed a remote object")
	}
	if content, readErr := os.ReadFile(localPath); readErr != nil || string(content) != "local-recovery-copy" {
		t.Fatalf("ambiguous legacy delete changed local cache: content=%q err=%v", content, readErr)
	}
}

func writeTestZip(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, content := range entries {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
