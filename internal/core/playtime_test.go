package core

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRecordGamePlayTimeIsAtomicAndPreservesOtherFields(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(Game{ID: "playtime", Name: "Latest name", PlayTime: 10, Tags: []string{"keep"}, LastSync: &SyncSummary{Status: "success"}})
	if err != nil {
		t.Fatal(err)
	}
	endedAt := time.Now()
	var workers sync.WaitGroup
	for i := 0; i < 20; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if err := store.RecordGamePlayTime(game.ID, time.Minute, endedAt); err != nil {
				t.Error(err)
			}
		}()
	}
	workers.Wait()
	reopened, err := NewStore(store.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	state := reopened.Snapshot()
	got := state.Games[0]
	if got.PlayTime != 30 || got.LastPlayed == nil || !got.LastPlayed.Equal(endedAt) || !state.CatalogSync.Dirty {
		t.Fatalf("session not durably accumulated: %+v", got)
	}
	if got.Name != game.Name || got.Tags[0] != "keep" || got.LastSync.Status != "success" {
		t.Fatalf("session overwrote unrelated fields: %+v", got)
	}
}

func TestRecordGamePlayTimeFailureCanRetryWithoutDoubleCounting(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(Game{ID: "playtime", Name: "Game", PlayTime: 10})
	if err != nil {
		t.Fatal(err)
	}
	originalPath := store.path
	store.path = filepath.Join(store.DataDir(), "blocked")
	if err := os.MkdirAll(filepath.Join(store.path, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	endedAt := time.Now()
	if err := store.RecordGamePlayTime(game.ID, time.Minute, endedAt); err == nil {
		t.Fatal("save to directory unexpectedly succeeded")
	}
	if got := store.Snapshot().Games[0]; got.PlayTime != 10 || got.LastPlayed != nil {
		t.Fatalf("failed save mutated in-memory runtime: %+v", got)
	}
	store.path = originalPath
	if err := store.RecordGamePlayTime(game.ID, time.Minute, endedAt); err != nil {
		t.Fatal(err)
	}
	if got := store.Snapshot().Games[0].PlayTime; got != 11 {
		t.Fatalf("retry counted session more than once: %v", got)
	}
}

func TestRecordGamePlayTimeDoesNotReviveUnmanagedOrDeletedGames(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(Game{ID: "playtime", Name: "Game", ManagementDisabled: true, PlayTime: 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordGamePlayTime(game.ID, time.Minute, time.Now()); err == nil {
		t.Fatal("unmanaged game accepted runtime update")
	}
	store.state.Games[0].ManagementDisabled = false
	store.state.Tombstones.Games[game.ID] = time.Now()
	if err := store.RecordGamePlayTime(game.ID, time.Minute, time.Now()); err == nil {
		t.Fatal("deleted game accepted runtime update")
	}
	if got := store.Snapshot().Games[0].PlayTime; got != 10 {
		t.Fatalf("inactive game runtime changed: %v", got)
	}
}
