package main

import (
	"errors"
	"fmt"
	"regexp"
	"sync"

	"gamesync/internal/core"
)

// The renderer can select a checked release, never supply an arbitrary archive
// or installation path. Keep the trusted receipt inside this Qt session.
type linuxMaintenance struct {
	app        *App
	mu         sync.Mutex
	pending    core.UpdateDownloadResult
	restarting bool
}

var linuxVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func validLinuxUpdate(checked *core.UpdateCheckResult, request core.UpdateDownloadRequest, repo string) bool {
	if checked == nil || checked.Status != core.UpdateStatusAvailable || checked.Platform != "linux-arm64" ||
		checked.LatestVersion != request.Version || checked.Asset != request.Asset ||
		!linuxVersion.MatchString(request.Version) || request.Asset.Size <= 0 || request.Asset.Size > 128<<20 || repo == "" {
		return false
	}
	return request.Asset.URL == fmt.Sprintf("https://github.com/%s/releases/download/v%s/GameSync-Desktop-linux-arm64.tar.gz", repo, request.Version)
}

func (m *linuxMaintenance) download(request core.UpdateDownloadRequest) (core.UpdateDownloadResult, error) {
	if !m.mu.TryLock() {
		return core.UpdateDownloadResult{}, errors.New("正在处理更新，请稍候")
	}
	defer m.mu.Unlock()
	if m.restarting || !validLinuxUpdate(m.app.currentUpdateCheckState().Result, request, core.UpdateRepo) {
		return core.UpdateDownloadResult{}, errors.New("更新信息已变化，请重新检查更新")
	}
	m.pending = core.UpdateDownloadResult{}
	dl, err := m.app.DownloadUpdate(request)
	if err == nil {
		m.pending = dl
	}
	return dl, err
}

func (m *linuxMaintenance) apply(dl core.UpdateDownloadResult) error {
	return m.restart("desktop:install", dl)
}

func (m *linuxMaintenance) configure() error {
	return m.restart("desktop:configure", core.UpdateDownloadResult{})
}

func (m *linuxMaintenance) restart(event string, dl core.UpdateDownloadResult) error {
	if !m.mu.TryLock() {
		return errors.New("正在处理更新，请稍候")
	}
	defer m.mu.Unlock()
	if m.restarting {
		return errors.New("正在重启")
	}
	a := m.app
	if event == "desktop:install" {
		latest := a.currentUpdateCheckState().Result
		if dl.ArchivePath == "" || dl != m.pending || latest == nil || latest.Status != core.UpdateStatusAvailable || latest.LatestVersion != dl.Version || latest.Asset.SHA256 != dl.SHA256 {
			return errors.New("请重新下载更新包")
		}
	}
	if err := a.ensureReady(); err != nil {
		return err
	}
	busy := errors.New("正在同步、备份或迁移，请在任务完成后重试")
	if !a.remoteOpsMu.TryLock() {
		return busy
	}
	defer a.remoteOpsMu.Unlock()
	if !a.syncCoordinatorMu.TryLock() {
		return busy
	}
	defer a.syncCoordinatorMu.Unlock()
	a.catalogSyncMu.Lock()
	catalogBusy := a.catalogSyncActive
	a.catalogSyncMu.Unlock()
	if catalogBusy {
		return busy
	}
	games := a.store.Snapshot().Games
	if len(a.runningGameIDs(games)) != 0 {
		return errors.New("请先退出正在运行的游戏")
	}
	for _, g := range games {
		if a.isGameBackupQueueBusy(g.ID) || a.isGamePendingDelete(g.ID) {
			return busy
		}
	}
	m.restarting = true
	a.emitRuntimeEvent(event, dl)
	return nil
}
