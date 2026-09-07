package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gamesync/internal/core"
)

func findPendingGameCleanup(state core.AppState, gameID string) (core.PendingGameCleanup, bool) {
	gameID = strings.TrimSpace(gameID)
	for _, cleanup := range state.PendingGameCleanups {
		if strings.TrimSpace(cleanup.GameID) == gameID {
			return cleanup, true
		}
	}
	return core.PendingGameCleanup{}, false
}

func gameCleanupComplete(cleanup core.PendingGameCleanup) bool {
	if !cleanup.TombstoneConfirmed || !cleanup.CatalogRecordsCleared ||
		!cleanup.SaveObjectsCleared || !cleanup.CoverObjectsCleared ||
		!cleanup.LocalArtifactsCleared {
		return false
	}
	for _, accountID := range cleanup.BackupAccountIDs {
		if !cleanup.BackupObjectsCleared[strings.TrimSpace(accountID)] {
			return false
		}
	}
	return true
}

// requeuePendingGameCleanups reconstructs the volatile delete queue from the
// durable transaction journal. The journal, rather than deleteGamePending, is
// the source of truth across restarts.
func (a *App) requeuePendingGameCleanups() {
	if a.store == nil {
		return
	}
	a.startDeleteWorker()
	now := time.Now()
	for _, cleanup := range a.store.Snapshot().PendingGameCleanups {
		request := queuedGameDelete{GameID: cleanup.GameID, GameName: cleanup.GameName}
		if cleanup.NextRetryAt == nil || !cleanup.NextRetryAt.After(now) {
			a.enqueuePendingGameCleanup(request)
			continue
		}
		delay := cleanup.NextRetryAt.Sub(now)
		time.AfterFunc(delay, func() { a.enqueuePendingGameCleanup(request) })
	}
}

func (a *App) schedulePendingGameCleanup(cleanup core.PendingGameCleanup) {
	request := queuedGameDelete{GameID: cleanup.GameID, GameName: cleanup.GameName}
	delay := 30 * time.Second
	if cleanup.NextRetryAt != nil {
		delay = time.Until(*cleanup.NextRetryAt)
		if delay < 0 {
			delay = 0
		}
	}
	time.AfterFunc(delay, func() { a.enqueuePendingGameCleanup(request) })
}

func (a *App) processPendingGameCleanup(gameID string) error {
	// Keep the lock order identical to ordinary sync: coordinator first, then
	// the per-game lock. This prevents cleanup confirmation from deadlocking
	// against a sync batch that already owns the coordinator.
	a.syncCoordinatorMu.Lock()
	defer a.syncCoordinatorMu.Unlock()
	unlock := a.lockGameSync(gameID)
	defer unlock()
	return a.processPendingGameCleanupLocked(gameID)
}

func (a *App) processPendingGameCleanupLocked(gameID string) error {
	cleanup, ok := findPendingGameCleanup(a.store.Snapshot(), gameID)
	if !ok {
		return nil
	}
	if cleanup.BackupObjectsCleared == nil {
		cleanup.BackupObjectsCleared = map[string]bool{}
	}
	cleanup.NextRetryAt = nil
	cleanup.LastError = ""

	if !cleanup.TombstoneConfirmed {
		if err := a.confirmGameTombstoneRemote(cleanup); err != nil {
			return a.persistGameCleanupFailure(cleanup, fmt.Errorf("确认远端游戏删除墓碑: %w", err))
		}
		cleanup.TombstoneConfirmed = true
		if err := a.store.SavePendingGameCleanup(cleanup); err != nil {
			return fmt.Errorf("持久化远端游戏删除墓碑确认: %w", err)
		}
	}

	var cleanupErrors []error
	persistProgress := func() bool {
		if err := a.store.SavePendingGameCleanup(cleanup); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("持久化游戏清理进度: %w", err))
			return false
		}
		return true
	}
	accountFor := func(accountID string) (core.StorageAccount, error) {
		accountID = strings.TrimSpace(accountID)
		if accountID == "" {
			return core.StorageAccount{}, nil
		}
		return findAccount(a.store.Snapshot(), accountID)
	}

	if !cleanup.CatalogRecordsCleared {
		if strings.TrimSpace(cleanup.CatalogAccountID) == "" {
			cleanup.CatalogRecordsCleared = true
			if !persistProgress() {
				return errors.Join(cleanupErrors...)
			}
		} else if account, err := accountFor(cleanup.CatalogAccountID); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("目录连接 %s: %w", cleanup.CatalogAccountID, err))
		} else if catalogStore, err := a.catalogStoreFor(account); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("打开目录连接 %s: %w", cleanup.CatalogAccountID, err))
		} else if err := catalogStore.ClearGameRecords(a.syncContext(), cleanup.GameID); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("删除远端存档索引: %w", err))
		} else {
			cleanup.CatalogRecordsCleared = true
			if !persistProgress() {
				return errors.Join(cleanupErrors...)
			}
		}
	}

	if !cleanup.SaveObjectsCleared {
		if strings.TrimSpace(cleanup.StorageAccountID) == "" {
			cleanup.SaveObjectsCleared = true
			if !persistProgress() {
				return errors.Join(cleanupErrors...)
			}
		} else if account, err := accountFor(cleanup.StorageAccountID); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("存档连接 %s: %w", cleanup.StorageAccountID, err))
		} else if objects, err := a.objectStoreFor(a.syncContext(), account); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("打开存档连接 %s: %w", cleanup.StorageAccountID, err))
		} else if err := objects.ClearGameFiles(a.syncContext(), cleanup.GameID); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("删除远端存档对象: %w", err))
		} else {
			cleanup.SaveObjectsCleared = true
			if !persistProgress() {
				return errors.Join(cleanupErrors...)
			}
		}
	}

	for _, accountID := range cleanup.BackupAccountIDs {
		accountID = strings.TrimSpace(accountID)
		if accountID == "" || cleanup.BackupObjectsCleared[accountID] {
			continue
		}
		account, err := accountFor(accountID)
		if err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("备份连接 %s: %w", accountID, err))
			continue
		}
		objects, err := a.objectStoreFor(a.syncContext(), account)
		if err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("打开备份连接 %s: %w", accountID, err))
			continue
		}
		if err := objects.ClearPrefix(a.syncContext(), fmt.Sprintf("backups/%s/", cleanup.GameID)); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("删除连接 %s 中的远端备份: %w", accountID, err))
			continue
		}
		cleanup.BackupObjectsCleared[accountID] = true
		if !persistProgress() {
			return errors.Join(cleanupErrors...)
		}
	}

	if !cleanup.CoverObjectsCleared {
		if strings.TrimSpace(cleanup.CoverAccountID) == "" {
			cleanup.CoverObjectsCleared = true
			if !persistProgress() {
				return errors.Join(cleanupErrors...)
			}
		} else if account, err := accountFor(cleanup.CoverAccountID); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("封面连接 %s: %w", cleanup.CoverAccountID, err))
		} else if objects, err := a.objectStoreFor(a.syncContext(), account); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("打开封面连接 %s: %w", cleanup.CoverAccountID, err))
		} else if err := objects.ClearPrefix(a.syncContext(), fmt.Sprintf("covers/%s/", cleanup.GameID)); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("删除远端封面: %w", err))
		} else {
			cleanup.CoverObjectsCleared = true
			if !persistProgress() {
				return errors.Join(cleanupErrors...)
			}
		}
	}

	if !cleanup.LocalArtifactsCleared {
		if err := a.cleanupDeletedGameLocalArtifacts(cleanup.GameID); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("删除本地游戏附件: %w", err))
		} else {
			cleanup.LocalArtifactsCleared = true
			if !persistProgress() {
				return errors.Join(cleanupErrors...)
			}
		}
	}

	if len(cleanupErrors) > 0 {
		return a.persistGameCleanupFailure(cleanup, errors.Join(cleanupErrors...))
	}
	if !gameCleanupComplete(cleanup) {
		return a.persistGameCleanupFailure(cleanup, errors.New("游戏远端清理尚未完成"))
	}
	if err := a.store.CompletePendingGameCleanup(cleanup.GameID, cleanup.DeletedAt); err != nil {
		return fmt.Errorf("完成游戏清理事务: %w", err)
	}
	return nil
}

// resumePendingGameCleanup is the retry entry point used by the delete worker.
// It takes the same remote-operation guard as ordinary delete requests so a
// WebDAV migration cannot race cleanup against the recorded account routes.
func (a *App) resumePendingGameCleanup(request queuedGameDelete) {
	if err := a.ensureReady(); err != nil {
		return
	}
	finishRemote, err := a.beginRemoteOperation()
	if err != nil {
		if cleanup, ok := findPendingGameCleanup(a.store.Snapshot(), request.GameID); ok {
			a.schedulePendingGameCleanup(cleanup)
		}
		return
	}
	defer finishRemote()
	if err := a.processPendingGameCleanup(request.GameID); err != nil {
		if cleanup, ok := findPendingGameCleanup(a.store.Snapshot(), request.GameID); ok {
			a.schedulePendingGameCleanup(cleanup)
		}
	}
}

func (a *App) persistGameCleanupFailure(cleanup core.PendingGameCleanup, cleanupErr error) error {
	cleanup.Attempts++
	next := time.Now().Add(backupRetryDelay(cleanup.Attempts))
	cleanup.NextRetryAt = &next
	cleanup.LastError = cleanupErr.Error()
	if err := a.store.SavePendingGameCleanup(cleanup); err != nil {
		return errors.Join(cleanupErr, fmt.Errorf("持久化游戏清理失败状态: %w", err))
	}
	return cleanupErr
}

func (a *App) confirmGameTombstoneRemote(cleanup core.PendingGameCleanup) error {
	accountID := strings.TrimSpace(cleanup.CatalogAccountID)
	if accountID == "" {
		return nil
	}

	state := a.store.Snapshot()
	account, err := findAccount(state, accountID)
	if err != nil {
		return err
	}
	catalogStore, err := a.catalogStoreFor(account)
	if err != nil {
		return err
	}
	if catalog, _, loadErr := catalogStore.LoadRemoteCatalog(a.syncContext()); loadErr == nil && remoteCatalogConfirmsGameTombstone(catalog, cleanup) {
		return nil
	}

	primary, err := findPrimaryAccount(state)
	if err != nil {
		return err
	}
	if primary.ID != accountID {
		return errors.New("原 WebDAV 目录尚未确认游戏删除墓碑")
	}
	if err := a.syncRemoteCatalog(); err != nil {
		return err
	}

	catalog, _, err := catalogStore.LoadRemoteCatalog(a.syncContext())
	if err != nil {
		return err
	}
	if !remoteCatalogConfirmsGameTombstone(catalog, cleanup) {
		return errors.New("远端目录尚未确认游戏删除墓碑")
	}
	return nil
}

func remoteCatalogConfirmsGameTombstone(catalog core.RemoteCatalog, cleanup core.PendingGameCleanup) bool {
	deletedAt, ok := catalog.Tombstones.Games[cleanup.GameID]
	if !ok || deletedAt.Before(cleanup.DeletedAt) {
		return false
	}
	for _, game := range catalog.Games {
		if game.ID == cleanup.GameID && core.GameEditTimestamp(game).After(deletedAt) {
			return false
		}
	}
	return true
}
