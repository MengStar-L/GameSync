package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gamesync/internal/core"
)

type slowSteamCatalog struct {
	*countingCatalogStore
	stalled string
	started chan struct{}
	resume  chan struct{}
}

func (s *slowSteamCatalog) LaunchRevision(ctx context.Context) (int64, error) {
	return s.LoadCatalogRevision(ctx)
}
func (s *slowSteamCatalog) LoadRemoteManifest(ctx context.Context, id string) (core.RemoteManifestRecord, error) {
	if s.stalled == id {
		select {
		case s.started <- struct{}{}:
		default:
		}
		select {
		case <-s.resume:
		case <-time.After(6 * time.Second):
			return core.RemoteManifestRecord{}, errors.New("timeout")
		}
	}
	return s.countingCatalogStore.LoadRemoteManifest(ctx, id)
}

func TestSteamParallelAndOfflineRecovery(t *testing.T) {
	a, store, catalog, _ := newSyncCoordinatorFixture(t)
	game := func(id string) core.Game {
		g := addSyncCoordinatorGame(t, store, id, "original")
		g.SteamAppID = id
		g.InstallPath = filepath.Join(store.DataDir(), "test.exe")
		g, err := store.UpsertGame(g)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.RunSync(core.SyncRunRequest{GameID: g.ID}); err != nil {
			t.Fatal(err)
		}
		return g
	}
	first, second := game("99000101"), game("99000102")
	if err := a.markSteamRetry(first); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first.SavePath, "profile.dat"), []byte("offline progress"), 0600); err != nil {
		t.Fatal(err)
	}
	a.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return nil, errors.New("offline") }
	if _, err := a.transferSteamExit(context.Background(), first); err == nil || !a.hasSteamRetry(first) {
		t.Fatal("lost offline work")
	}
	slow := &slowSteamCatalog{catalog, first.ID, make(chan struct{}, 1), make(chan struct{})}
	a.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return slow, nil }
	done := make(chan core.SyncGameResult, 1)
	go func() { r, _ := a.transferSteamExit(context.Background(), first); done <- r }()
	select {
	case <-slow.started:
	case <-time.After(3 * time.Second):
		close(slow.resume)
		t.Fatal("no transfer")
	}
	next := make(chan string, 1)
	go func() { next <- a.prepareSteamSave(context.Background(), second.SteamAppID) }()
	select {
	case status := <-next:
		if status != "ready" {
			close(slow.resume)
			t.Fatal(status)
		}
	case <-time.After(2 * time.Second):
		close(slow.resume)
		t.Fatal("unrelated transfer blocked launch")
	}
	close(slow.resume)
	r := <-done
	if r.Status != "success" || r.Uploaded != 1 || a.hasSteamRetry(first) {
		t.Fatalf("retry %+v", r)
	}
}
