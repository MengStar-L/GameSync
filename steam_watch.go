package main

import (
	"context"
	"os"
	"strings"
	"time"

	"gamesync/internal/core"
	"gamesync/internal/steam"
)

// Read continuously, even while a previous game's backup is uploading.
func (a *App) steamSessionEvents(ctx context.Context, log *steam.ProcessLog, launch *core.Game) <-chan steam.SessionEvent {
	ch := make(chan steam.SessionEvent, 32)
	go func() {
		defer close(ch)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		sessions := steam.Sessions{}
		deadline := time.Now().Add(150 * time.Second)
		fallback := false
		var nextCheck time.Time
		var platformID string
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if log == nil {
					log = steam.OpenProcessLog()
				}
				changes := log.Poll()
				check := !now.Before(nextCheck)
				if check {
					nextCheck = now.Add(time.Second)
					id := platformRunningApp()
					changes = mergePlatformChange(changes, platformID, id, log)
					platformID = id
				}
				// A manager launch can also be observed via Proton's environment when
				// Steam logging is unavailable. Never infer an exit from a failed launch.
				if launch != nil {
					for _, c := range changes {
						if c.AppID == launch.SteamAppID {
							launch = nil
							break
						}
					}
					if launch != nil && check {
						if !fallback && now.After(deadline) {
							launch = nil
						} else if live := core.RunningGameIDs([]core.Game{*launch})[launch.ID]; live != fallback {
							changes = append(changes, steam.ProcessChange{AppID: launch.SteamAppID, Started: live})
							fallback = live
							if !live {
								launch = nil
							}
						}
					}
				}
				for _, e := range sessions.ObserveLaunch(now, changes, log, func(id string) time.Time {
					if t, ok := a.steamStarted.LoadAndDelete(id); ok {
						return t.(time.Time)
					}
					return time.Time{}
				}) {
					select {
					case ch <- e:
					case <-ctx.Done():
						return
					}
				}
			}
		}
	}()
	return ch
}

// Windows also publishes the current AppID. This covers launches that
// predate the log cursor. Active log PIDs still own concurrent sessions.
func mergePlatformChange(changes []steam.ProcessChange, old, id string, log *steam.ProcessLog) []steam.ProcessChange {
	if old == id {
		return changes
	}
	if old != "" && log.TrackedPID(old) == 0 {
		changes = append(changes, steam.ProcessChange{AppID: old})
	}
	if id != "" && log.TrackedPID(id) == 0 {
		changes = append(changes, steam.ProcessChange{AppID: id, Started: true})
	}
	return changes
}

func readyOnDevice(g core.Game) bool {
	if g.ManagementDisabled || g.SavePath == "" || g.InstallPath == "" {
		return false
	}
	info, err := os.Stat(g.SavePath)
	return err == nil && info.IsDir()
}

func (a *App) localSteamGame(id string) (core.Game, bool) {
	var found core.Game
	for _, g := range a.store.Snapshot().Games {
		if !g.ManagementDisabled && steam.AppIDsEqual(g.SteamAppID, id) {
			if found.ID != "" {
				return core.Game{}, false
			}
			found = g
		}
	}
	return found, found.ID != "" && readyOnDevice(found)
}

func (a *App) steamSessionTarget(id string) (core.Game, *steam.DiscoveryItem) {
	if g, ok := a.localSteamGame(id); ok {
		return g, nil
	}
	result, err := a.DiscoverSteamGames()
	if err != nil {
		return core.Game{}, nil
	}
	item, ok := findSteamDiscoveryItem(result.Items, id)
	if !ok {
		return core.Game{}, nil
	}
	if item.ManagementState == steam.ManagementStateManaged {
		if g, err := findManagedGame(a.store.Snapshot(), item.ManagedGameID); err == nil && readyOnDevice(g) {
			return g, nil
		}
	}
	switch item.AppType {
	case "game", "demo", "mod", steam.AppTypeUnknown, "":
		name := strings.ToLower(item.Name)
		for _, prefix := range []string{"steam linux runtime", "steamlinuxruntime", "proton ", "steamworks common redistributables", "steam controller configs"} {
			if strings.HasPrefix(name, prefix) {
				return core.Game{}, nil
			}
		}
		return core.Game{}, &item
	}
	return core.Game{}, nil
}

// A manager launch already has a ProcessMonitor. Only an external session
// without an owner can acquire the right to account and back it up.
func (a *App) claimSteamGame(g core.Game) bool {
	if g.ID == "" {
		return false
	}
	unlock := a.lockGameSync(g.ID)
	defer unlock()
	if a.isGameRunning(g.ID) || a.isGamePendingDelete(g.ID) {
		return false
	}
	a.markGameRunning(g.ID, true)
	return true
}

func (a *App) finishDesktopSession(id string, d time.Duration) {
	backed := a.handleGameSessionEnded(id, d)
	a.markGameRunning(id, false)
	if g, err := findManagedGame(a.store.Snapshot(), id); err == nil && a.retryFile(g) != "" && g.Sync.Enabled && readyOnDevice(g) {
		if backed && a.hasSteamRetry(g) {
			if _, busy := a.steamRetryBusy.LoadOrStore(id, true); !busy {
				go func() {
					defer a.steamRetryBusy.Delete(id)
					_, _ = a.transferSteamExit(a.syncContext(), g)
				}()
			}
		}
		return
	}
	a.requestBackgroundSync("game exited")
}

func (a *App) startSteamWatch(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	a.stopSteamWatch = cancel
	events := a.steamSessionEvents(ctx, steam.OpenProcessLog(), nil)
	go func() {
		owned := map[string]core.Game{}
		pending := map[string]bool{}
		for e := range events {
			if ctx.Err() != nil {
				return
			}
			if e.Started {
				game, item := a.steamSessionTarget(e.AppID)
				if item != nil {
					pending[e.AppID] = true
					go a.offerSteamSetup(ctx, *item)
				} else if a.claimSteamGame(game) {
					owned[e.AppID] = game
					a.emitRuntimeEvent("game:started", game.ID)
				}
				continue
			}
			game, ok := owned[e.AppID]
			delete(owned, e.AppID)
			if pending[e.AppID] {
				delete(pending, e.AppID)
				game, ok = a.localSteamGame(e.AppID)
				ok = ok && a.claimSteamGame(game)
			}
			if !ok {
				continue
			}
			if a.launchCancelled(e.AppID) {
				a.markGameRunning(game.ID, false)
				a.emitRuntimeEvent("steam:cancelled", game.ID)
				continue
			}
			if core.RunningGameIDs([]core.Game{game})[game.ID] {
				a.markGameRunning(game.ID, false)
				continue
			}
			a.finishDesktopSession(game.ID, e.Duration)
		}
	}()
}
