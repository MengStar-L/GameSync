package main

import (
	"strings"
	"time"

	"gamesync/internal/core"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	backupRetryInitialDelay = 30 * time.Second
	backupRetryMaximumDelay = 30 * time.Minute
)

type backupRetryTask struct {
	GameID    string
	BackupID  string
	AccountID string
}

type backupRetryOperations struct {
	Uploads     []backupRetryTask
	Deletes     []backupRetryTask
	NextRetryAt *time.Time
}

func hasWaitingBackupRoute(games []core.Game) bool {
	for _, game := range games {
		if game.ManagementDisabled {
			continue
		}
		for _, record := range game.BackupRegistry {
			record = normalizeBackupRecord(record)
			if record.DeletedAt == nil && record.AccountID == "" &&
				(record.Status == core.BackupStatusPendingUpload || record.Status == core.BackupStatusUploadFailed) {
				return true
			}
		}
	}
	return false
}

func backupRetryDelay(retryCount int) time.Duration {
	if retryCount < 1 {
		retryCount = 1
	}
	delay := backupRetryInitialDelay
	for attempt := 1; attempt < retryCount && delay < backupRetryMaximumDelay; attempt++ {
		if delay > backupRetryMaximumDelay/2 {
			return backupRetryMaximumDelay
		}
		delay *= 2
	}
	if delay > backupRetryMaximumDelay {
		return backupRetryMaximumDelay
	}
	return delay
}

func backupRecordRetryAt(record core.BackupRecord) *time.Time {
	if record.NextRetryAt != nil {
		return record.NextRetryAt
	}
	if record.Status == core.BackupStatusDeleteFailed {
		return record.DeleteRetryAt
	}
	return nil
}

func backupRecordOperation(record core.BackupRecord, now time.Time) (string, bool, *time.Time) {
	record = normalizeBackupRecord(record)
	// An upload created while no WebDAV account was available is dormant until
	// startup or an account/catalog change explicitly runs the requeue pass. It
	// deliberately has no retry deadline, so the scheduler cannot spin on it.
	if record.DeletedAt == nil && record.AccountID == "" &&
		(record.Status == core.BackupStatusPendingUpload || record.Status == core.BackupStatusUploadFailed) {
		return "upload", true, nil
	}
	retryAt := backupRecordRetryAt(record)
	if retryAt != nil && retryAt.After(now) {
		return "", false, retryAt
	}
	switch record.Status {
	case core.BackupStatusPendingUpload:
		if record.DeletedAt == nil && record.AccountID != "" {
			return "upload", true, nil
		}
	case core.BackupStatusUploadFailed:
		if record.DeletedAt == nil && record.AccountID != "" && retryAt != nil {
			return "upload", true, nil
		}
	case core.BackupStatusPendingDelete:
		return "delete", true, nil
	case core.BackupStatusDeleteFailed:
		if retryAt != nil {
			return "delete", true, nil
		}
	}
	return "", false, nil
}

func dueBackupOperations(games []core.Game, now time.Time) backupRetryOperations {
	result := backupRetryOperations{}
	setNext := func(candidate *time.Time) {
		if candidate == nil {
			return
		}
		if result.NextRetryAt == nil || candidate.Before(*result.NextRetryAt) {
			value := *candidate
			result.NextRetryAt = &value
		}
	}
	for _, game := range games {
		if game.ManagementDisabled {
			continue
		}
		for _, record := range game.BackupRegistry {
			operation, due, next := backupRecordOperation(record, now)
			setNext(next)
			if !due {
				continue
			}
			task := backupRetryTask{
				GameID:    strings.TrimSpace(game.ID),
				BackupID:  core.BackupRecordID(record),
				AccountID: strings.TrimSpace(record.AccountID),
			}
			switch operation {
			case "upload":
				result.Uploads = append(result.Uploads, task)
			case "delete":
				result.Deletes = append(result.Deletes, task)
			}
		}
	}
	return result
}

func (a *App) requeuePendingBackupOperations() {
	if a.store == nil {
		return
	}
	now := a.backupRetryNow()
	operations := dueBackupOperations(a.store.Snapshot().Games, now)
	for _, task := range operations.Uploads {
		if prepared, ok := a.prepareBackupRetryTask(task, core.BackupStatusUploadFailed, core.BackupStatusPendingUpload, now); ok {
			a.enqueueBackupUpload(queuedBackupUpload{GameID: prepared.GameID, BackupID: prepared.BackupID, AccountID: prepared.AccountID})
		}
	}
	for _, task := range operations.Deletes {
		if prepared, ok := a.prepareBackupRetryTask(task, core.BackupStatusDeleteFailed, core.BackupStatusPendingDelete, now); ok {
			a.enqueueBackupDelete(queuedBackupDelete{GameID: prepared.GameID, BackupID: prepared.BackupID})
		}
	}
	// Workers may complete (and persist a new retry deadline) while due tasks are
	// being enqueued. Re-read persisted state instead of installing the deadline
	// captured before enqueueing, otherwise that stale value can replace the
	// worker's newer timer.
	a.scheduleBackupRetryFromState()
}

func (a *App) prepareBackupRetryTask(task backupRetryTask, failedStatus string, pendingStatus string, now time.Time) (backupRetryTask, bool) {
	unlock := a.lockGameSync(task.GameID)
	defer unlock()
	state := a.store.Snapshot()
	game, err := findGame(state, task.GameID)
	if err != nil || game.ManagementDisabled {
		return backupRetryTask{}, false
	}
	record, _, ok := findBackupRecord(game, task.BackupID)
	if !ok {
		return backupRetryTask{}, false
	}
	operation, due, _ := backupRecordOperation(record, now)
	if !due || (pendingStatus == core.BackupStatusPendingUpload && operation != "upload") ||
		(pendingStatus == core.BackupStatusPendingDelete && operation != "delete") {
		return backupRetryTask{}, false
	}
	record = normalizeBackupRecord(record)
	if pendingStatus == core.BackupStatusPendingUpload && !backupUploadOwnedByDevice(record, state.Device.ID) {
		return backupRetryTask{}, false
	}
	changed := false
	if pendingStatus == core.BackupStatusPendingUpload && record.AccountID == "" {
		account, err := a.selectBackupStorageAccount(a.syncContext(), game, record.Type, 0)
		if err != nil {
			return backupRetryTask{}, false
		}
		record.AccountID = account.ID
		if record.Type == "auto" {
			game.AutoBackupAccountID = account.ID
		} else {
			game.BackupStorageAccountID = account.ID
		}
		changed = true
	}
	if record.Status == failedStatus {
		record.Status = pendingStatus
		record.PendingDelete = pendingStatus == core.BackupStatusPendingDelete
		record.NextRetryAt = nil
		record.DeleteRetryAt = nil
		changed = true
	}
	if changed {
		upsertBackupRecord(&game, record)
		if _, err := a.store.UpsertGame(game); err != nil {
			wailsruntime.LogErrorf(a.ctx, "persist backup retry transition %s/%s failed: %v", task.GameID, task.BackupID, err)
			return backupRetryTask{}, false
		}
	}
	task.AccountID = strings.TrimSpace(record.AccountID)
	return task, true
}

func backupUploadOwnedByDevice(record core.BackupRecord, deviceID string) bool {
	sourceDeviceID := strings.TrimSpace(record.SourceDeviceID)
	return sourceDeviceID != "" && sourceDeviceID == strings.TrimSpace(deviceID)
}

func (a *App) backupRetryNow() time.Time {
	if a.backupRetryNowFn != nil {
		return a.backupRetryNowFn()
	}
	return time.Now()
}

func (a *App) resetBackupRetryTimerLocked(next *time.Time, now time.Time) {
	if a.backupRetryTimer != nil {
		a.backupRetryTimer.Stop()
		a.backupRetryTimer = nil
	}
	if a.backupRetryStopped || next == nil {
		return
	}
	delay := next.Sub(now)
	if delay < 0 {
		delay = 0
	}
	afterFn := a.backupRetryAfterFn
	if afterFn == nil {
		afterFn = func(delay time.Duration, callback func()) backgroundTimer {
			return time.AfterFunc(delay, callback)
		}
	}
	a.backupRetryTimer = afterFn(delay, func() {
		a.backupRetryMu.Lock()
		if a.backupRetryStopped {
			a.backupRetryMu.Unlock()
			return
		}
		a.backupRetryTimer = nil
		a.backupRetryMu.Unlock()
		a.requeuePendingBackupOperations()
	})
}

func (a *App) scheduleBackupRetryFromState() {
	if a.store == nil {
		return
	}
	a.backupRetryMu.Lock()
	defer a.backupRetryMu.Unlock()
	now := a.backupRetryNow()
	operations := dueBackupOperations(a.store.Snapshot().Games, now)
	a.resetBackupRetryTimerLocked(operations.NextRetryAt, now)
}

func (a *App) stopBackupRetryScheduler() {
	a.backupRetryMu.Lock()
	a.backupRetryStopped = true
	if a.backupRetryTimer != nil {
		a.backupRetryTimer.Stop()
		a.backupRetryTimer = nil
	}
	a.backupRetryMu.Unlock()
}
