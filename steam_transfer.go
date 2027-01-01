package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"gamesync/internal/core"
	"gamesync/internal/steam"
)

type launchRevisionReader interface {
	LaunchRevision(context.Context) (int64, error)
}

// A new manifest is always fetched. Only the catalog merge can be skipped,
// and only for a matching, freshly read, non-migrating WebDAV catalog.
// Shared coordinator access allows independent games to transfer concurrently.
// A catalog mutation still requires exclusive access.
func (a *App) beginSteamSave(ctx context.Context) (func(), error) {
	a.remoteOpsMu.RLock()
	a.syncCoordinatorMu.RLock()
	release := func() { a.syncCoordinatorMu.RUnlock(); a.remoteOpsMu.RUnlock() }
	state := a.store.Snapshot()
	if state.StorageMigration == nil && state.LastStorageHandoff == nil && state.StorageGeneration == 0 && state.CatalogSync.InitialPullCompleted && state.CatalogSync.LastKnownRevision > 0 {
		if primary, e := findPrimaryAccount(state); e == nil {
			client, err := a.catalogStoreFor(primary)
			if err != nil {
				release()
				return nil, err
			}
			if reader, ok := client.(launchRevisionReader); ok {
				rev, err := reader.LaunchRevision(ctx)
				if err != nil {
					release()
					return nil, err
				}
				if rev == state.CatalogSync.LastKnownRevision {
					return release, nil
				}
			}
		}
	}
	release()
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return nil, err
	}
	a.syncCoordinatorMu.Lock()
	changed, err := a.pullRemoteCatalog()
	a.syncCoordinatorMu.Unlock()
	if err != nil {
		finish()
		return nil, err
	}
	if changed {
		a.emitStateUpdated()
	}
	a.syncCoordinatorMu.RLock()
	return func() { a.syncCoordinatorMu.RUnlock(); finish() }, nil
}

func (a *App) steamStatus(g core.Game, message string) {
	if a.steamNotify != nil {
		a.steamNotify(g.Name, message)
	}
}

func (a *App) retryFile(g core.Game) string {
	if core.ValidateGameID(g.ID) != nil || !steam.AppIDsEqual(g.SteamAppID, g.SteamAppID) {
		return ""
	}
	return filepath.Join(a.store.DataDir(), "steam-pending-"+g.ID+".json")
}

type steamPending struct{ AppID, SavePath string }

func (a *App) markSteamRetry(g core.Game) error {
	path := a.retryFile(g)
	if path == "" || !g.Sync.Enabled || !readyOnDevice(g) {
		return nil
	}
	b, err := json.Marshal(steamPending{g.SteamAppID, g.SavePath})
	if err != nil {
		return err
	}
	return saveModeFile(a.store.DataDir(), filepath.Base(path), b)
}
func (a *App) hasSteamRetry(g core.Game) bool {
	path := a.retryFile(g)
	if path == "" {
		return false
	}
	b, e := os.ReadFile(path)
	var p steamPending
	return e == nil && json.Unmarshal(b, &p) == nil && p.AppID == g.SteamAppID && p.SavePath == g.SavePath
}
func (a *App) clearSteamRetry(g core.Game) {
	if a.hasSteamRetry(g) {
		_ = os.Remove(a.retryFile(g))
	}
}

func (a *App) transferSteamExit(ctx context.Context, g core.Game) (core.SyncGameResult, error) {
	finish, err := a.beginSteamSave(ctx)
	if err != nil {
		return core.SyncGameResult{}, err
	}
	defer finish()
	latest, err := findManagedGame(a.store.Snapshot(), g.ID)
	if err != nil || !latest.Sync.Enabled || latest.SavePath != g.SavePath || latest.SteamAppID != g.SteamAppID || ctx.Err() != nil {
		return core.SyncGameResult{}, errors.New("游戏配置已变化或会话已结束")
	}
	if _, launching := a.steamLaunchBusy.Load(g.SteamAppID); launching || core.RunningGameIDs([]core.Game{latest})[g.ID] {
		return core.SyncGameResult{}, errors.New("游戏已重新启动")
	}
	if err := a.refreshGameSyncTracking(latest, true); err != nil {
		return core.SyncGameResult{}, err
	}
	unlock := a.lockGameSync(g.ID)
	defer unlock()
	if _, launching := a.steamLaunchBusy.Load(g.SteamAppID); launching || a.isGamePendingDelete(g.ID) || (!a.hasSteamRetry(g) && a.retryFile(g) != "" && readyOnDevice(g)) {
		return core.SyncGameResult{}, errors.New("已重新启动或已处理")
	}
	r, _ := a.syncSaveLocked(core.SyncRunRequest{GameID: g.ID}, true)
	if r.Status == "success" || r.Status == "conflict" {
		a.clearSteamRetry(g)
	}
	a.emitStateUpdated()
	return r, nil
}

// Disk markers survive a reboot. Always recompute the three-way diff, never
// blindly publish the ZIP as the active save.
func (a *App) retrySteamTransfers(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		for _, g := range a.store.Snapshot().Games {
			if !g.Sync.Enabled || !readyOnDevice(g) || !a.hasSteamRetry(g) || a.isGameRunning(g.ID) || a.isGamePendingDelete(g.ID) {
				continue
			}
			if g.LastSync != nil && g.LastSync.Status == "conflict" || hasActiveLaunchRestoreOverride(g, a.store.Snapshot().Device.ID) {
				continue
			}
			if _, busy := a.steamRetryBusy.LoadOrStore(g.ID, true); busy {
				continue
			}
			r, e := a.transferSteamExit(ctx, g)
			a.steamRetryBusy.Delete(g.ID)
			if e == nil && r.Status == "success" {
				a.steamStatus(g, "待同步存档已同步")
			} else if r.Status == "conflict" {
				a.steamStatus(g, "存档冲突，请在桌面处理")
			}
		}
	}
}
