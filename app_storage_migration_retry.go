package main

import (
	"time"

	"gamesync/internal/core"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	storageMigrationCleanupInitialDelay = 5 * time.Second
	storageMigrationCleanupMaximumDelay = 5 * time.Minute
)

func storageMigrationCleanupRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := storageMigrationCleanupInitialDelay
	for current := 1; current < attempt && delay < storageMigrationCleanupMaximumDelay; current++ {
		if delay > storageMigrationCleanupMaximumDelay/2 {
			return storageMigrationCleanupMaximumDelay
		}
		delay *= 2
	}
	if delay > storageMigrationCleanupMaximumDelay {
		return storageMigrationCleanupMaximumDelay
	}
	return delay
}

func (a *App) startStorageMigrationCleanupScheduler() {
	a.migrationCleanupMu.Lock()
	a.migrationCleanupStopped = false
	a.migrationCleanupMu.Unlock()
	a.scheduleStorageMigrationCleanupFromState()
}

func (a *App) scheduleStorageMigrationCleanupFromState() {
	transactionID := ""
	if a.store != nil {
		state := a.store.Snapshot()
		if migration := state.StorageMigration; migration != nil && migration.Phase == core.MigrationPhaseCancelPending {
			transactionID = migration.TransactionID
		}
	}

	a.migrationCleanupMu.Lock()
	defer a.migrationCleanupMu.Unlock()
	if a.migrationCleanupStopped {
		return
	}
	if transactionID == "" {
		a.clearStorageMigrationCleanupTimerLocked()
		a.migrationCleanupTxID = ""
		a.migrationCleanupAttempts = 0
		return
	}
	if a.migrationCleanupTimer != nil && a.migrationCleanupTxID == transactionID {
		return
	}
	if a.migrationCleanupTxID != transactionID {
		a.clearStorageMigrationCleanupTimerLocked()
		a.migrationCleanupTxID = transactionID
		a.migrationCleanupAttempts = 0
	}

	a.migrationCleanupAttempts++
	delay := storageMigrationCleanupRetryDelay(a.migrationCleanupAttempts)
	a.migrationCleanupID++
	scheduleID := a.migrationCleanupID
	afterFn := a.migrationCleanupAfterFn
	if afterFn == nil {
		afterFn = func(delay time.Duration, callback func()) backgroundTimer {
			return time.AfterFunc(delay, callback)
		}
	}
	a.migrationCleanupTimer = afterFn(delay, func() {
		a.migrationCleanupMu.Lock()
		if a.migrationCleanupStopped || scheduleID != a.migrationCleanupID || a.migrationCleanupTxID != transactionID {
			a.migrationCleanupMu.Unlock()
			return
		}
		a.migrationCleanupTimer = nil
		a.migrationCleanupMu.Unlock()

		if _, err := a.CancelStorageMigration(transactionID); err != nil && a.ctx != nil {
			wailsruntime.LogErrorf(a.ctx, "retry storage migration cleanup %s failed: %v", transactionID, err)
		}
		// CancelStorageMigration normally reschedules through its deferred state check.
		// Keep this explicit check for failures that happen before that defer is installed.
		a.scheduleStorageMigrationCleanupFromState()
	})
}

func (a *App) clearStorageMigrationCleanupTimerLocked() {
	a.migrationCleanupID++
	if a.migrationCleanupTimer != nil {
		a.migrationCleanupTimer.Stop()
		a.migrationCleanupTimer = nil
	}
}

func (a *App) stopStorageMigrationCleanupScheduler() {
	a.migrationCleanupMu.Lock()
	a.migrationCleanupStopped = true
	a.clearStorageMigrationCleanupTimerLocked()
	a.migrationCleanupMu.Unlock()
}
