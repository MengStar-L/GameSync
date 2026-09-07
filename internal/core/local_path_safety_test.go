package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUpsertGameRejectsUnsafeExplicitIDs(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	for _, gameID := range []string{".", "..", "../..", `..\..`, "game/child", `game\child`, "C:drive"} {
		if _, err := store.UpsertGame(Game{ID: gameID, Name: "Unsafe"}); err == nil {
			t.Fatalf("expected unsafe game ID %q to be rejected", gameID)
		}
	}
	validID := "550e8400-e29b-41d4-a716-446655440000"
	if game, err := store.UpsertGame(Game{ID: validID, Name: "Valid"}); err != nil || game.ID != validID {
		t.Fatalf("valid UUID rejected: game=%+v err=%v", game, err)
	}
	if generated, err := store.UpsertGame(Game{Name: "Generated"}); err != nil || generated.ID == "" {
		t.Fatalf("empty ID should still generate a safe ID: game=%+v err=%v", generated, err)
	}
}

func TestMergeRemoteCatalogRejectsUnsafeGameIDsBeforeMutation(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	before := store.Snapshot()
	err = store.MergeRemoteCatalog(RemoteCatalog{Games: []Game{{
		ID: "../outside", Name: "Remote", CatalogUpdatedAt: time.Now(),
	}}})
	if err == nil {
		t.Fatal("expected unsafe remote game ID to be rejected")
	}
	after := store.Snapshot()
	if len(after.Games) != len(before.Games) {
		t.Fatalf("rejected remote catalog partially mutated games: before=%d after=%d", len(before.Games), len(after.Games))
	}
}

func TestMergeRemoteCatalogRejectsUnsafeGameTombstone(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MergeRemoteCatalog(RemoteCatalog{Tombstones: CatalogTombstones{
		Games: map[string]time.Time{"../outside": time.Now()},
	}}); err == nil {
		t.Fatal("expected unsafe remote game tombstone to be rejected")
	}
}

func TestBackupPathsRejectUnsafeSyncedIdentifiers(t *testing.T) {
	dataDir := t.TempDir()
	testCases := []struct {
		name   string
		gameID string
		record BackupRecord
	}{
		{name: "game traversal", gameID: "../outside", record: BackupRecord{Filename: "backup.zip"}},
		{name: "windows game traversal", gameID: `..\outside`, record: BackupRecord{Filename: "backup.zip"}},
		{name: "filename traversal", gameID: "game", record: BackupRecord{Filename: "../outside.zip"}},
		{name: "device traversal", gameID: "game", record: BackupRecord{Filename: "backup.zip", SourceDeviceID: "../outside"}},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			if path := BackupLocalPathForRecord(dataDir, testCase.gameID, testCase.record); path != "" {
				t.Fatalf("unsafe backup identifiers produced local path %q", path)
			}
		})
	}
}

func TestCreateBackupRejectsUnsafeGameIDBeforeWriting(t *testing.T) {
	outer := t.TempDir()
	dataDir := filepath.Join(outer, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	saveDir := filepath.Join(outer, "save")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saveDir, "save.dat"), []byte("save"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := NewBackupManager(NewEngine()).CreateBackup(context.Background(), Game{
		ID: "../outside", Name: "Unsafe", SavePath: saveDir,
	}, "manual", "", "device", dataDir, nil)
	if err == nil {
		t.Fatal("expected backup creation with unsafe game ID to fail")
	}
	if _, err := os.Stat(filepath.Join(outer, "outside")); !os.IsNotExist(err) {
		t.Fatalf("unsafe backup creation wrote outside data directory: %v", err)
	}
}

func TestBeginStorageMigrationRejectsUnsafeTransactionID(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, transactionID := range []string{"", ".", "..", "../outside", `..\outside`, "tx/child", `tx\child`, "C:drive"} {
		err := store.BeginStorageMigration(StorageMigrationState{
			TransactionID:   transactionID,
			SourceAccountID: "source",
			TargetAccountID: "target",
		})
		if err == nil {
			t.Fatalf("expected unsafe transaction ID %q to be rejected", transactionID)
		}
	}
}
