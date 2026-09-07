package main

import (
	"os"
	"path/filepath"
	"testing"

	"gamesync/internal/core"
)

func TestCleanupDeletedGameLocalArtifactsRejectsUnsafeGameIDs(t *testing.T) {
	testCases := []string{"", ".", "..", "../..", `..\..`, "game/child", `game\child`, "/"}
	for _, gameID := range testCases {
		t.Run(gameID, func(t *testing.T) {
			outer := t.TempDir()
			dataDir := filepath.Join(outer, "data")
			store, err := core.NewStore(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			insideSentinel := filepath.Join(dataDir, "inside.sentinel")
			outsideSentinel := filepath.Join(outer, "outside.sentinel")
			for _, sentinel := range []string{insideSentinel, outsideSentinel} {
				if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			app := NewApp()
			app.store = store
			if err := app.cleanupDeletedGameLocalArtifacts(gameID); err == nil {
				t.Fatalf("expected unsafe game ID %q to be rejected", gameID)
			}
			for _, sentinel := range []string{insideSentinel, outsideSentinel} {
				if content, err := os.ReadFile(sentinel); err != nil || string(content) != "keep" {
					t.Fatalf("unsafe cleanup changed sentinel %s: content=%q err=%v", sentinel, content, err)
				}
			}
		})
	}
}

func TestCleanupDeletedGameLocalArtifactsRemovesOnlyValidGameDirectories(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store

	gameID := "550e8400-e29b-41d4-a716-446655440000"
	for _, category := range []string{"covers", "backups"} {
		gameDir := filepath.Join(store.DataDir(), category, gameID)
		if err := os.MkdirAll(gameDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gameDir, "artifact"), []byte("remove"), 0o600); err != nil {
			t.Fatal(err)
		}
		sibling := filepath.Join(store.DataDir(), category, "keep.sentinel")
		if err := os.WriteFile(sibling, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := app.cleanupDeletedGameLocalArtifacts(gameID); err != nil {
		t.Fatal(err)
	}
	for _, category := range []string{"covers", "backups"} {
		if _, err := os.Stat(filepath.Join(store.DataDir(), category, gameID)); !os.IsNotExist(err) {
			t.Fatalf("valid game artifact directory was not removed for %s: %v", category, err)
		}
		if content, err := os.ReadFile(filepath.Join(store.DataDir(), category, "keep.sentinel")); err != nil || string(content) != "keep" {
			t.Fatalf("cleanup changed sibling sentinel for %s: content=%q err=%v", category, content, err)
		}
	}
}

func TestSaveGameRejectsUnsafeIDBeforeCoverCacheWrite(t *testing.T) {
	outer := t.TempDir()
	store, err := core.NewStore(filepath.Join(outer, "data"))
	if err != nil {
		t.Fatal(err)
	}
	coverSource := filepath.Join(outer, "cover.jpg")
	if err := os.WriteFile(coverSource, []byte("cover"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.baseDir = store.DataDir()

	if _, err := app.SaveGame(core.Game{ID: "..", Name: "Unsafe", CoverPath: coverSource}); err == nil {
		t.Fatal("expected SaveGame with unsafe ID to fail")
	}
	if _, err := os.Stat(filepath.Join(store.DataDir(), "covers")); !os.IsNotExist(err) {
		t.Fatalf("unsafe SaveGame created cover cache paths: %v", err)
	}
}

func TestCancelStorageMigrationRejectsUnsafeTransactionIDWithoutDeletingFiles(t *testing.T) {
	outer := t.TempDir()
	store, err := core.NewStore(filepath.Join(outer, "data"))
	if err != nil {
		t.Fatal(err)
	}
	validTransactionID := "550e8400-e29b-41d4-a716-446655440001"
	if err := store.BeginStorageMigration(core.StorageMigrationState{
		TransactionID:   validTransactionID,
		SourceAccountID: "source",
		TargetAccountID: "target",
	}); err != nil {
		t.Fatal(err)
	}
	insideSentinel := filepath.Join(store.DataDir(), "inside.sentinel")
	outsideSentinel := filepath.Join(outer, "outside.sentinel")
	for _, sentinel := range []string{insideSentinel, outsideSentinel} {
		if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	app := NewApp()
	app.store = store
	app.baseDir = store.DataDir()

	if _, err := app.CancelStorageMigration("../.."); err == nil {
		t.Fatal("expected unsafe transaction ID to be rejected")
	}
	for _, sentinel := range []string{insideSentinel, outsideSentinel} {
		if content, err := os.ReadFile(sentinel); err != nil || string(content) != "keep" {
			t.Fatalf("unsafe migration cleanup changed sentinel %s: content=%q err=%v", sentinel, content, err)
		}
	}
	if migration := store.Snapshot().StorageMigration; migration == nil || migration.TransactionID != validTransactionID {
		t.Fatalf("unsafe cancellation changed active migration: %+v", migration)
	}
}

func TestCancelStorageMigrationRemovesOnlyValidTransactionDirectory(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	transactionID := "550e8400-e29b-41d4-a716-446655440002"
	if err := store.BeginStorageMigration(core.StorageMigrationState{
		TransactionID:   transactionID,
		SourceAccountID: "source",
		TargetAccountID: "target",
	}); err != nil {
		t.Fatal(err)
	}
	migrationDir := filepath.Join(store.DataDir(), "migrations", transactionID)
	if err := os.MkdirAll(migrationDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migrationDir, "temp"), []byte("remove"), 0o600); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(store.DataDir(), "migrations", "keep.sentinel")
	if err := os.WriteFile(sibling, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.baseDir = store.DataDir()

	if _, err := app.CancelStorageMigration(transactionID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(migrationDir); !os.IsNotExist(err) {
		t.Fatalf("valid migration directory was not removed: %v", err)
	}
	if content, err := os.ReadFile(sibling); err != nil || string(content) != "keep" {
		t.Fatalf("migration cleanup changed sibling: content=%q err=%v", content, err)
	}
}
