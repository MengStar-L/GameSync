package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWebdavSaveRemoteCatalogIfRevisionRejectsConcurrentWrite(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	clientA := newTestWebdavClient(t, server.URL)
	clientB := newTestWebdavClient(t, server.URL)
	if _, err := clientB.SaveRemoteCatalog(ctx, RemoteCatalog{Games: []Game{{ID: "other", Name: "Other"}}}, nil, DeviceInfo{ID: "b"}); err != nil {
		t.Fatal(err)
	}

	_, err := clientA.SaveRemoteCatalogIfRevision(ctx, RemoteCatalog{Games: []Game{{ID: "migration", Name: "Migration"}}}, nil, DeviceInfo{ID: "a"}, 0)
	if !errors.Is(err, ErrRemoteCatalogChanged) {
		t.Fatalf("conditional save error = %v, want ErrRemoteCatalogChanged", err)
	}
	loaded, _, loadErr := clientA.LoadRemoteCatalog(ctx)
	if loadErr != nil || len(loaded.Games) != 1 || loaded.Games[0].ID != "other" {
		t.Fatalf("concurrent catalog was overwritten: catalog=%+v err=%v", loaded, loadErr)
	}
}

func TestWebdavRevisionGuardedHandoffRejectsConcurrentCatalogWrite(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	clientA := newTestWebdavClient(t, server.URL)
	clientB := newTestWebdavClient(t, server.URL)
	revision, err := clientA.SaveRemoteCatalog(ctx, RemoteCatalog{Games: []Game{{ID: "baseline", Name: "Baseline"}}}, nil, DeviceInfo{ID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clientB.SaveRemoteCatalog(ctx, RemoteCatalog{Games: []Game{{ID: "concurrent", Name: "Concurrent"}}}, nil, DeviceInfo{ID: "b"}); err != nil {
		t.Fatal(err)
	}
	handoff := StorageHandoff{
		TransactionID: "migration", SourceAccountID: "source", TargetAccountID: "target",
		State: StorageHandoffCommitted, Generation: 1,
	}
	if err := clientA.SaveStorageHandoffIfGenerationAndRevision(ctx, handoff, 0, revision); !errors.Is(err, ErrRemoteCatalogChanged) {
		t.Fatalf("guarded handoff error = %v, want ErrRemoteCatalogChanged", err)
	}
	loaded, _, err := clientA.LoadRemoteCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Handoff != nil || loaded.StorageGeneration != 0 || len(loaded.Games) != 1 || loaded.Games[0].ID != "concurrent" {
		t.Fatalf("guarded handoff changed concurrent catalog: %+v", loaded)
	}
}

func TestWebdavClearPreparedStorageHandoffRestoresPreviousState(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)
	prepared := StorageHandoff{TransactionID: "tx-new", SourceAccountID: "source", TargetAccountID: "target", State: StorageHandoffPrepared, Generation: 2}
	previous := StorageHandoff{TransactionID: "tx-old", SourceAccountID: "old-source", TargetAccountID: "old-target", State: StorageHandoffCommitted, Generation: 1}
	if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{Handoff: &prepared, StorageGeneration: 2}, nil, DeviceInfo{}, 0); err != nil {
		t.Fatal(err)
	}
	if err := client.ClearPreparedStorageHandoff(ctx, prepared, previous); err != nil {
		t.Fatal(err)
	}
	if err := client.ClearPreparedStorageHandoff(ctx, prepared, previous); err != nil {
		t.Fatalf("repeated cleanup was not idempotent: %v", err)
	}
	got, err := client.LoadStorageHandoff(ctx)
	if err != nil || got.TransactionID != previous.TransactionID || got.Generation != previous.Generation {
		t.Fatalf("restored handoff = %+v, err = %v", got, err)
	}
}

func TestWebdavClearPreparedStorageHandoffHandlesEquivalentCommittedTimeZones(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)
	prepared := StorageHandoff{TransactionID: "tx-new", SourceAccountID: "source", TargetAccountID: "target", State: StorageHandoffPrepared, Generation: 2}
	previous := StorageHandoff{
		TransactionID: "tx-old", SourceAccountID: "old-source", TargetAccountID: "old-target",
		InitiatingDeviceID: "device", State: StorageHandoffCommitted, Generation: 1,
		CommittedAt: time.Date(2026, 9, 2, 12, 30, 0, 0, time.FixedZone("CST", 8*60*60)),
	}
	if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{Handoff: &prepared, StorageGeneration: prepared.Generation}, nil, DeviceInfo{}, 0); err != nil {
		t.Fatal(err)
	}
	if err := client.ClearPreparedStorageHandoff(ctx, prepared, previous); err != nil {
		t.Fatal(err)
	}
	if err := client.ClearPreparedStorageHandoff(ctx, prepared, previous); err != nil {
		t.Fatalf("equivalent-time cleanup was not idempotent: %v", err)
	}
}

func TestWebdavClearPreparedStorageHandoffIsIdempotentForEmptyPreviousState(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)
	prepared := StorageHandoff{TransactionID: "tx-new", SourceAccountID: "source", TargetAccountID: "target", State: StorageHandoffPrepared, Generation: 1}
	if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{Handoff: &prepared, StorageGeneration: 1}, nil, DeviceInfo{}, 0); err != nil {
		t.Fatal(err)
	}
	if err := client.ClearPreparedStorageHandoff(ctx, prepared, StorageHandoff{}); err != nil {
		t.Fatal(err)
	}
	if err := client.ClearPreparedStorageHandoff(ctx, prepared, StorageHandoff{}); err != nil {
		t.Fatalf("repeated empty-state cleanup was not idempotent: %v", err)
	}
}

func TestWebdavClearPreparedStorageHandoffRequiresExactIdentityAndCatalogGeneration(t *testing.T) {
	prepared := StorageHandoff{
		TransactionID: "tx-new", SourceAccountID: "source", TargetAccountID: "target",
		State: StorageHandoffPrepared, Generation: 2,
	}
	mutations := map[string]func(*StorageHandoff){
		"transaction": func(handoff *StorageHandoff) { handoff.TransactionID = "tx-foreign" },
		"source":      func(handoff *StorageHandoff) { handoff.SourceAccountID = "foreign-source" },
		"target":      func(handoff *StorageHandoff) { handoff.TargetAccountID = "foreign-target" },
		"generation":  func(handoff *StorageHandoff) { handoff.Generation++ },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			_, server := startFakeDav(t)
			ctx := context.Background()
			client := newTestWebdavClient(t, server.URL)
			if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{Handoff: &prepared, StorageGeneration: prepared.Generation}, nil, DeviceInfo{}, 0); err != nil {
				t.Fatal(err)
			}
			foreign := prepared
			mutate(&foreign)
			if err := client.ClearPreparedStorageHandoff(ctx, foreign, StorageHandoff{}); !errors.Is(err, ErrStorageHandoffChanged) {
				t.Fatalf("cleanup error = %v, want ErrStorageHandoffChanged", err)
			}
			got, err := client.LoadStorageHandoff(ctx)
			if err != nil || got != prepared {
				t.Fatalf("foreign cleanup changed prepared lock: handoff=%+v err=%v", got, err)
			}
		})
	}

	t.Run("catalog_generation", func(t *testing.T) {
		_, server := startFakeDav(t)
		ctx := context.Background()
		client := newTestWebdavClient(t, server.URL)
		if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{Handoff: &prepared, StorageGeneration: prepared.Generation}, nil, DeviceInfo{}, 0); err != nil {
			t.Fatal(err)
		}
		document, etag, exists, err := client.loadCatalogDocument(ctx)
		if err != nil {
			t.Fatal(err)
		}
		document.Revision++
		document.Catalog.Revision = document.Revision
		document.Catalog.StorageGeneration++
		payload, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		conflict, err := client.casPut(ctx, client.catalogResource(), payload, etag, exists, "inject mismatched storage generation", func(readBack []byte) bool {
			var got webdavCatalogDocument
			return json.Unmarshal(readBack, &got) == nil && got.Revision == document.Revision
		})
		if err != nil || conflict {
			t.Fatalf("inject catalog generation mismatch: conflict=%v err=%v", conflict, err)
		}
		if err := client.ClearPreparedStorageHandoff(ctx, prepared, StorageHandoff{}); !errors.Is(err, ErrStorageHandoffChanged) {
			t.Fatalf("cleanup error = %v, want ErrStorageHandoffChanged", err)
		}
	})
}

func TestWebdavOrdinaryConditionalCatalogSavePreservesStorageHandoff(t *testing.T) {
	states := []string{StorageHandoffPrepared, StorageHandoffCommitted}
	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			_, server := startFakeDav(t)
			ctx := context.Background()
			client := newTestWebdavClient(t, server.URL)
			handoff := StorageHandoff{
				TransactionID: "tx", SourceAccountID: "source", TargetAccountID: "target",
				State: state, Generation: 1,
			}
			if state == StorageHandoffPrepared {
				if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{Handoff: &handoff, StorageGeneration: 1}, nil, DeviceInfo{}, 0); err != nil {
					t.Fatal(err)
				}
			} else {
				prepared := handoff
				prepared.State = StorageHandoffPrepared
				if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{Handoff: &prepared, StorageGeneration: 1}, nil, DeviceInfo{}, 0); err != nil {
					t.Fatal(err)
				}
				if err := client.SaveStorageHandoffIfGeneration(ctx, handoff, handoff.Generation); err != nil {
					t.Fatal(err)
				}
			}
			revision, err := client.LoadCatalogRevision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, saveErr := client.SaveRemoteCatalogIfRevision(ctx, RemoteCatalog{
				Games: []Game{{ID: "ordinary", Name: "Ordinary"}}, StorageGeneration: 0, Handoff: nil,
			}, nil, DeviceInfo{}, revision)
			if state == StorageHandoffPrepared {
				if !errors.Is(saveErr, ErrStorageHandoffChanged) {
					t.Fatalf("ordinary save while prepared error = %v, want ErrStorageHandoffChanged", saveErr)
				}
			} else if saveErr != nil {
				t.Fatal(saveErr)
			}
			loaded, _, err := client.LoadRemoteCatalog(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Handoff == nil || *loaded.Handoff != handoff || loaded.StorageGeneration != handoff.Generation {
				t.Fatalf("ordinary save changed handoff: %+v generation=%d", loaded.Handoff, loaded.StorageGeneration)
			}
			if state == StorageHandoffPrepared && len(loaded.Games) != 0 {
				t.Fatalf("ordinary save changed prepared catalog: %+v", loaded.Games)
			}
			if state == StorageHandoffCommitted && (len(loaded.Games) != 1 || loaded.Games[0].ID != "ordinary") {
				t.Fatalf("ordinary catalog fields were not updated: %+v", loaded.Games)
			}
		})
	}
}

func TestWebdavPreparedHandoffBlocksOrdinaryCatalogAndManifestWrites(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)
	prepared := StorageHandoff{
		TransactionID: "tx-prepared", SourceAccountID: "source", TargetAccountID: "target",
		State: StorageHandoffPrepared, Generation: 1,
	}
	if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{Handoff: &prepared, StorageGeneration: prepared.Generation}, nil, DeviceInfo{}, 0); err != nil {
		t.Fatal(err)
	}
	revision, err := client.LoadCatalogRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	objectPath := filepath.Join(t.TempDir(), "object.bin")
	if err := os.WriteFile(objectPath, []byte("object"), 0o600); err != nil {
		t.Fatal(err)
	}
	operations := map[string]func() error{
		"catalog": func() error {
			_, err := client.SaveRemoteCatalog(ctx, RemoteCatalog{Games: []Game{{ID: "game", Name: "Game"}}}, nil, DeviceInfo{})
			return err
		},
		"conditional_catalog": func() error {
			_, err := client.SaveRemoteCatalogIfRevision(ctx, RemoteCatalog{Games: []Game{{ID: "game", Name: "Game"}}}, nil, DeviceInfo{}, revision)
			return err
		},
		"catalog_revision": func() error {
			_, err := client.IncrementCatalogRevision(ctx)
			return err
		},
		"manifest": func() error {
			return client.SaveRemoteManifest(ctx, RemoteManifestRecord{GameID: "game", Version: 1})
		},
		"conditional_manifest": func() error {
			return client.SaveRemoteManifestIfVersion(ctx, RemoteManifestRecord{GameID: "game", Version: 1}, 0)
		},
		"clear_manifest": func() error { return client.ClearGameRecords(ctx, "game") },
		"put_object":     func() error { return client.PutObjectFromFile(ctx, "games/game/objects/hash", objectPath) },
		"delete_object":  func() error { return client.DeleteObject(ctx, "games/game/objects/hash") },
		"clear_objects":  func() error { return client.ClearPrefix(ctx, "games/game/") },
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			if err := operation(); !errors.Is(err, ErrStorageHandoffChanged) {
				t.Fatalf("operation error = %v, want ErrStorageHandoffChanged", err)
			}
		})
	}
	loaded, _, err := client.LoadRemoteCatalog(ctx)
	if err != nil || loaded.Handoff == nil || !storageHandoffSemanticallyMatches(*loaded.Handoff, prepared) || len(loaded.Games) != 0 {
		t.Fatalf("prepared catalog changed: catalog=%+v err=%v", loaded, err)
	}
	manifest, err := client.LoadRemoteManifest(ctx, "game")
	if err != nil || manifest.Version != 0 {
		t.Fatalf("prepared manifest changed: record=%+v err=%v", manifest, err)
	}
}

func TestWebdavPreparedHandoffRejectsForeignHigherGeneration(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)
	locked := StorageHandoff{
		TransactionID: "tx-locked", SourceAccountID: "source-a", TargetAccountID: "target-a",
		State: StorageHandoffPrepared, Generation: 2,
	}
	if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{
		Handoff: &locked, StorageGeneration: locked.Generation,
	}, nil, DeviceInfo{}, 0); err != nil {
		t.Fatal(err)
	}
	revision, err := client.LoadCatalogRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreign := StorageHandoff{
		TransactionID: "tx-foreign", SourceAccountID: "source-b", TargetAccountID: "target-b",
		State: StorageHandoffPrepared, Generation: 9,
	}
	if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{
		Handoff: &foreign, StorageGeneration: foreign.Generation,
	}, nil, DeviceInfo{}, revision); !errors.Is(err, ErrStorageHandoffChanged) {
		t.Fatalf("foreign prepared catalog error = %v, want ErrStorageHandoffChanged", err)
	}
	for _, state := range []string{StorageHandoffPrepared, StorageHandoffCommitted} {
		foreign.State = state
		if err := client.SaveStorageHandoffIfGeneration(ctx, foreign, locked.Generation); !errors.Is(err, ErrStorageHandoffChanged) {
			t.Fatalf("foreign %s handoff update error = %v, want ErrStorageHandoffChanged", state, err)
		}
	}
	got, err := client.LoadStorageHandoff(ctx)
	if err != nil || got != locked {
		t.Fatalf("prepared lock changed: handoff=%+v err=%v", got, err)
	}
}

func TestWebdavCommittedHandoffRejectsDowngradeAndAllowsNewHigherTransaction(t *testing.T) {
	_, server := startFakeDav(t)
	ctx := context.Background()
	client := newTestWebdavClient(t, server.URL)
	prepared := StorageHandoff{
		TransactionID: "tx-old", SourceAccountID: "source-a", TargetAccountID: "target-a",
		State: StorageHandoffPrepared, Generation: 2,
	}
	if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{
		Handoff: &prepared, StorageGeneration: prepared.Generation,
	}, nil, DeviceInfo{}, 0); err != nil {
		t.Fatal(err)
	}
	committed := prepared
	committed.State = StorageHandoffCommitted
	if err := client.SaveStorageHandoffIfGeneration(ctx, committed, committed.Generation); err != nil {
		t.Fatal(err)
	}
	if err := client.SaveStorageHandoffIfGeneration(ctx, prepared, committed.Generation); !errors.Is(err, ErrStorageHandoffChanged) {
		t.Fatalf("committed downgrade error = %v, want ErrStorageHandoffChanged", err)
	}

	revision, err := client.LoadCatalogRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := StorageHandoff{
		TransactionID: "tx-new", SourceAccountID: "source-b", TargetAccountID: "target-b",
		State: StorageHandoffPrepared, Generation: 7,
	}
	if _, err := client.SavePreparedRemoteCatalogIfRevision(ctx, RemoteCatalog{
		Handoff: &next, StorageGeneration: next.Generation,
	}, nil, DeviceInfo{}, revision); err != nil {
		t.Fatalf("new transaction above committed baseline failed: %v", err)
	}
	got, err := client.LoadStorageHandoff(ctx)
	if err != nil || got != next {
		t.Fatalf("new prepared handoff=%+v err=%v", got, err)
	}
}
