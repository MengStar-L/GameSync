package main

import (
	"context"
	"errors"
	"net"
	"strings"

	"gamesync/internal/core"
	"gamesync/internal/steam"
)

// The Steam wrapper is already visible in the process log. It has not
// started the game yet. Never choose a winner for diverging save files here.
func (a *App) prepareSteamSave(ctx context.Context, appID string) string {
	if !steam.AppIDsEqual(appID, appID) {
		return "invalid"
	}
	game, ok := a.localSteamGame(appID)
	if !ok || !game.Sync.Enabled {
		return "unconfigured"
	}
	if a.isGamePendingDelete(game.ID) {
		return "busy"
	}
	finish, err := a.beginSteamSave(ctx)
	if err != nil {
		return steamGateFailure(err)
	}
	defer finish()
	if ctx.Err() != nil {
		return "cancelled"
	}
	g, ok := a.localSteamGame(appID)
	if !ok || g.ID != game.ID || !g.Sync.Enabled || g.SavePath != game.SavePath {
		return "unconfigured"
	}
	if hasActiveLaunchRestoreOverride(g, a.store.Snapshot().Device.ID) {
		return "restore"
	}
	if err := a.refreshGameSyncTracking(g, true); err != nil {
		return "failed"
	}
	if ctx.Err() != nil {
		return "cancelled"
	}
	result, _ := a.syncSaveForCoordinator(core.SyncRunRequest{GameID: g.ID}, true)
	a.emitStateUpdated()
	switch result.Status {
	case "success":
		a.clearSteamRetry(g)
		if result.Downloaded > 0 {
			a.steamStatus(g, "已下载最新存档")
		} else {
			a.steamStatus(g, "存档已同步，正在启动")
		}
		return "ready"
	case "conflict":
		return "conflict"
	default:
		return steamGateFailure(errors.New(result.Message))
	}
}

func steamGateFailure(err error) string {
	var network net.Error
	if errors.As(err, &network) || strings.Contains(err.Error(), "连接 WebDAV 服务器失败") {
		return "offline"
	}
	return "failed"
}
