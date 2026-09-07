package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gamesync/internal/core"
)

type backupRetryTimerStub struct {
	mu      sync.Mutex
	stopped bool
}

func (timer *backupRetryTimerStub) Stop() bool {
	timer.mu.Lock()
	defer timer.mu.Unlock()
	wasActive := !timer.stopped
	timer.stopped = true
	return wasActive
}

func (timer *backupRetryTimerStub) isStopped() bool {
	timer.mu.Lock()
	defer timer.mu.Unlock()
	return timer.stopped
}

func backupRetryTime(value time.Time) *time.Time {
	return &value
}

func TestBackupRetryDelayGrowsAndCaps(t *testing.T) {
	if first, second := backupRetryDelay(1), backupRetryDelay(2); first <= 0 || second <= first {
		t.Fatalf("retry delay did not grow: first=%s second=%s", first, second)
	}
	if got := backupRetryDelay(100); got != backupRetryMaximumDelay {
		t.Fatalf("retry delay did not cap: got=%s want=%s", got, backupRetryMaximumDelay)
	}
}

func TestSaveAccountReroutesDormantBackupWithoutPolling(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game",
	})
	if err != nil {
		t.Fatal(err)
	}
	backup := core.Backup{
		Filename: "waiting.zip", SourceDeviceID: store.Snapshot().Device.ID, Type: "manual", Name: "Waiting",
	}
	record := core.BackupRecord{Filename: backup.Filename, SourceDeviceID: backup.SourceDeviceID}
	localPath := core.BackupLocalPathForRecord(store.DataDir(), game.ID, record)
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, []byte("retained"), 0o600); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.store = store
	app.runtimeEventFn = func(string, any) {}
	acceptAccountVerification(t, app)
	app.objectStoreFn = func(context.Context, core.StorageAccount) (core.ObjectStore, error) {
		return nil, nil
	}
	var timerCalls int
	app.backupRetryAfterFn = func(time.Duration, func()) backgroundTimer {
		timerCalls++
		return &backupRetryTimerStub{}
	}
	t.Cleanup(func() {
		app.stopBackupRetryScheduler()
		app.catalogSyncMu.Lock()
		if app.catalogSyncTimer != nil {
			app.catalogSyncTimer.Stop()
		}
		if app.catalogRetryTimer != nil {
			app.catalogRetryTimer.Stop()
		}
		app.catalogSyncMu.Unlock()
	})

	saved, err := app.queueBackupUploadForGame(game, backup)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != core.BackupStatusUploadFailed || saved.StorageAccountID != "" || saved.LastError == "" {
		t.Fatalf("unroutable backup result = %+v", saved)
	}
	app.scheduleBackupRetryFromState()
	if timerCalls != 0 {
		t.Fatalf("waiting route installed %d retry timers", timerCalls)
	}
	before, err := findGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	waiting, _, ok := findBackupRecord(before, saved.ID)
	if !ok || waiting.AccountID != "" || waiting.NextRetryAt != nil || waiting.Status != core.BackupStatusUploadFailed {
		t.Fatalf("waiting route changed before an account was added: %+v", waiting)
	}

	snapshot, err := app.SaveAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.State.Accounts) != 1 {
		t.Fatalf("saved accounts = %+v", snapshot.State.Accounts)
	}
	updated, err := findGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	routed, _, ok := findBackupRecord(updated, saved.ID)
	if !ok || routed.AccountID != snapshot.State.Accounts[0].ID || routed.Status != core.BackupStatusPendingUpload || routed.NextRetryAt != nil {
		t.Fatalf("waiting backup was not rerouted after account save: %+v", routed)
	}
	app.backupUploadMu.Lock()
	queued, queuedOK := app.backupUploadSet[queuedBackupUploadKey(game.ID, saved.ID)]
	app.backupUploadMu.Unlock()
	if !queuedOK || queued.AccountID != routed.AccountID {
		t.Fatalf("rerouted upload was not queued: %+v, queued=%v", queued, queuedOK)
	}
	if content, readErr := os.ReadFile(localPath); readErr != nil || string(content) != "retained" {
		t.Fatalf("local backup was not retained: content=%q err=%v", content, readErr)
	}
}

func TestMergeRemoteCatalogReroutesDormantBackupAfterCredentialRestore(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := core.BackupRecord{
		Filename: "restored-route.zip", SourceDeviceID: store.Snapshot().Device.ID, Type: "manual",
		Status: core.BackupStatusUploadFailed, LastError: msgNoBackupAccounts,
	}
	game, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game", BackupRegistry: []core.BackupRecord{record},
	})
	if err != nil {
		t.Fatal(err)
	}
	account, err := core.NormalizeStorageAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "restored-password",
		Enabled: true, IsPrimary: true, CatalogUpdatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.objectStoreFn = func(context.Context, core.StorageAccount) (core.ObjectStore, error) {
		return nil, nil
	}
	t.Cleanup(app.stopBackupRetryScheduler)

	if err := app.mergeRemoteCatalog(core.RemoteCatalog{Accounts: []core.StorageAccount{account}}); err != nil {
		t.Fatal(err)
	}
	updated, err := findGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	routed, _, ok := findBackupRecord(updated, core.BackupRecordID(record))
	if !ok || routed.AccountID != account.ID || routed.Status != core.BackupStatusPendingUpload {
		t.Fatalf("credential restore did not reroute waiting backup: %+v", routed)
	}
	app.backupUploadMu.Lock()
	queued, queuedOK := app.backupUploadSet[queuedBackupUploadKey(game.ID, core.BackupRecordID(record))]
	app.backupUploadMu.Unlock()
	if !queuedOK || queued.AccountID != account.ID {
		t.Fatalf("restored route was not queued: %+v, queued=%v", queued, queuedOK)
	}
}

func TestDueBackupOperationsIncludesRetryableFailuresAndPendingTombstone(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	deleted := now.Add(-time.Minute)
	game := core.Game{ID: "game", BackupRegistry: []core.BackupRecord{
		{
			Filename: "upload.zip", SourceDeviceID: "device", AccountID: "dav",
			Status: core.BackupStatusUploadFailed, RetryCount: 1, NextRetryAt: backupRetryTime(now),
		},
		{
			Filename: "delete.zip", SourceDeviceID: "device", AccountID: "dav",
			Status: core.BackupStatusDeleteFailed, DeletedAt: &deleted,
			RetryCount: 2, NextRetryAt: backupRetryTime(now),
		},
		{
			Filename: "cleanup.zip", SourceDeviceID: "device", AccountID: "dav",
			Status: core.BackupStatusPendingDelete, PendingDelete: true, DeletedAt: &deleted,
		},
		{
			Filename: "later.zip", SourceDeviceID: "device", AccountID: "dav",
			Status: core.BackupStatusUploadFailed, RetryCount: 1, NextRetryAt: backupRetryTime(now.Add(time.Hour)),
		},
	}}

	tasks := dueBackupOperations([]core.Game{game}, now)
	if len(tasks.Uploads) != 1 || tasks.Uploads[0].BackupID != "device:upload.zip" {
		t.Fatalf("due uploads = %+v", tasks.Uploads)
	}
	if len(tasks.Deletes) != 2 {
		t.Fatalf("due deletes = %+v", tasks.Deletes)
	}
	if tasks.NextRetryAt == nil || !tasks.NextRetryAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("next retry = %v", tasks.NextRetryAt)
	}
}

func TestRequeuePendingBackupOperationsPersistsFailureTransitions(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Minute)
	deleted := now.Add(-time.Minute)
	deviceID := store.Snapshot().Device.ID
	game, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game",
		BackupRegistry: []core.BackupRecord{
			{
				Filename: "upload.zip", SourceDeviceID: deviceID, AccountID: "dav",
				Status: core.BackupStatusUploadFailed, RetryCount: 1, NextRetryAt: &now,
			},
			{
				Filename: "delete.zip", SourceDeviceID: deviceID, AccountID: "dav",
				Status: core.BackupStatusDeleteFailed, DeletedAt: &deleted,
				RetryCount: 1, NextRetryAt: &now,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.requeuePendingBackupOperations()
	t.Cleanup(app.stopBackupRetryScheduler)

	updated, err := findGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	upload, _, ok := findBackupRecord(updated, deviceID+":upload.zip")
	if !ok || upload.Status != core.BackupStatusPendingUpload || upload.NextRetryAt != nil {
		t.Fatalf("upload retry transition = %+v", upload)
	}
	deletedRecord, _, ok := findBackupRecord(updated, deviceID+":delete.zip")
	if !ok || deletedRecord.Status != core.BackupStatusPendingDelete || !deletedRecord.PendingDelete || deletedRecord.NextRetryAt != nil {
		t.Fatalf("delete retry transition = %+v", deletedRecord)
	}
	app.backupUploadMu.Lock()
	_, uploadQueued := app.backupUploadSet[queuedBackupUploadKey(game.ID, deviceID+":upload.zip")]
	app.backupUploadMu.Unlock()
	app.backupDeleteMu.Lock()
	_, deleteQueued := app.backupDeleteSet[queuedBackupDeleteKey(game.ID, deviceID+":delete.zip")]
	app.backupDeleteMu.Unlock()
	if !uploadQueued || !deleteQueued {
		t.Fatalf("restart did not requeue due operations: upload=%v delete=%v", uploadQueued, deleteQueued)
	}
}

func TestBackupUploadFailurePersistsAndRetriesWithoutRestart(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := core.BackupRecord{
		Filename: "upload.zip", SourceDeviceID: store.Snapshot().Device.ID, AccountID: "dav",
		Status: core.BackupStatusPendingUpload,
	}
	game, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game", BackupRegistry: []core.BackupRecord{record},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.runtimeEventFn = func(string, any) {}
	now := time.Unix(1_700_000_000, 0)
	app.backupRetryNowFn = func() time.Time { return now }
	var scheduledDelay time.Duration
	var scheduledCallback func()
	app.backupRetryAfterFn = func(delay time.Duration, callback func()) backgroundTimer {
		scheduledDelay = delay
		scheduledCallback = callback
		return &backupRetryTimerStub{}
	}
	t.Cleanup(func() {
		app.stopBackupRetryScheduler()
		app.catalogSyncMu.Lock()
		if app.catalogSyncTimer != nil {
			app.catalogSyncTimer.Stop()
		}
		if app.catalogRetryTimer != nil {
			app.catalogRetryTimer.Stop()
		}
		app.catalogSyncMu.Unlock()
	})

	app.markBackupUploadFailed(game, core.BackupRecordID(record), "offline", true)
	failed, err := findGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	failedRecord, _, ok := findBackupRecord(failed, core.BackupRecordID(record))
	if !ok || failedRecord.Status != core.BackupStatusUploadFailed || failedRecord.RetryCount != 1 || failedRecord.NextRetryAt == nil {
		t.Fatalf("upload failure was not persisted with retry metadata: %+v", failedRecord)
	}
	if scheduledDelay != backupRetryInitialDelay || scheduledCallback == nil {
		t.Fatalf("retry timer = %s callback=%v", scheduledDelay, scheduledCallback != nil)
	}

	now = now.Add(scheduledDelay)
	scheduledCallback()
	retrying, err := findGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	retryingRecord, _, ok := findBackupRecord(retrying, core.BackupRecordID(record))
	if !ok || retryingRecord.Status != core.BackupStatusPendingUpload || retryingRecord.NextRetryAt != nil {
		t.Fatalf("due failure did not transition back to pending upload: %+v", retryingRecord)
	}
	app.backupUploadMu.Lock()
	_, queued := app.backupUploadSet[queuedBackupUploadKey(game.ID, core.BackupRecordID(record))]
	app.backupUploadMu.Unlock()
	if !queued {
		t.Fatal("due upload was not requeued")
	}
}

func TestRequeuePendingBackupOperationsUsesWorkerUpdatedRetryDeadline(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	deletedAt := now.Add(-time.Minute)
	upload := core.BackupRecord{
		Filename: "upload.zip", SourceDeviceID: store.Snapshot().Device.ID, AccountID: "missing-account",
		Status: core.BackupStatusUploadFailed, RetryCount: 1, NextRetryAt: backupRetryTime(now),
	}
	game, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game",
		BackupRegistry: []core.BackupRecord{
			upload,
			{
				Filename: "delete.zip", SourceDeviceID: "device", AccountID: "missing-account",
				Status: core.BackupStatusPendingDelete, PendingDelete: true, DeletedAt: &deletedAt,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	backupPath := core.BackupLocalPathForRecord(store.DataDir(), game.ID, upload)
	if err := os.MkdirAll(filepath.Dir(backupPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backupPath, []byte("backup"), 0o600); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.store = store
	app.runtimeEventFn = func(string, any) {}
	app.backupRetryNowFn = func() time.Time { return now }
	app.backupUploadQueue = make(chan queuedBackupUpload)
	app.backupDeleteQueue = make(chan queuedBackupDelete)
	var scheduledMu sync.Mutex
	var scheduledDelay time.Duration
	app.backupRetryAfterFn = func(delay time.Duration, _ func()) backgroundTimer {
		scheduledMu.Lock()
		scheduledDelay = delay
		scheduledMu.Unlock()
		return &backupRetryTimerStub{}
	}
	t.Cleanup(func() {
		app.stopBackupRetryScheduler()
		app.catalogSyncMu.Lock()
		if app.catalogSyncTimer != nil {
			app.catalogSyncTimer.Stop()
		}
		if app.catalogRetryTimer != nil {
			app.catalogRetryTimer.Stop()
		}
		app.catalogSyncMu.Unlock()
	})

	workerDone := make(chan struct{})
	go func() {
		request := <-app.backupUploadQueue
		app.processQueuedBackupUpload(request)
		close(workerDone)
	}()
	requeueDone := make(chan struct{})
	go func() {
		app.requeuePendingBackupOperations()
		close(requeueDone)
	}()

	select {
	case <-workerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("upload worker did not persist its retry deadline")
	}
	// The requeue pass is deliberately held at the delete enqueue until after the
	// upload worker has installed a fresh retry deadline. This reproduces the
	// stale-snapshot ordering that used to clear the worker's timer.
	select {
	case <-app.backupDeleteQueue:
	case <-time.After(2 * time.Second):
		t.Fatal("requeue pass did not reach the blocking delete enqueue")
	}
	select {
	case <-requeueDone:
	case <-time.After(2 * time.Second):
		t.Fatal("requeue pass did not finish")
	}

	app.backupRetryMu.Lock()
	activeTimer := app.backupRetryTimer
	app.backupRetryMu.Unlock()
	if activeTimer == nil {
		t.Fatal("stale requeue snapshot cleared the worker's retry timer")
	}
	if timer, ok := activeTimer.(*backupRetryTimerStub); ok && timer.isStopped() {
		t.Fatal("latest retry timer is already stopped")
	}
	scheduledMu.Lock()
	delay := scheduledDelay
	scheduledMu.Unlock()
	if delay != backupRetryDelay(2) {
		t.Fatalf("scheduled delay = %s, want %s", delay, backupRetryDelay(2))
	}
}

func TestRequeuePendingBackupUploadOnlyOnSourceDevice(t *testing.T) {
	t.Run("foreign device skips without mutating shared state", func(t *testing.T) {
		store, err := core.NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		record := core.BackupRecord{
			Filename: "foreign.zip", SourceDeviceID: "source-device", AccountID: "dav",
			Status: core.BackupStatusPendingUpload,
		}
		game, err := store.UpsertGame(core.Game{ID: "game", Name: "Game", BackupRegistry: []core.BackupRecord{record}})
		if err != nil {
			t.Fatal(err)
		}
		app := NewApp()
		app.store = store
		app.requeuePendingBackupOperations()
		t.Cleanup(app.stopBackupRetryScheduler)

		app.backupUploadMu.Lock()
		_, queued := app.backupUploadSet[queuedBackupUploadKey(game.ID, core.BackupRecordID(record))]
		app.backupUploadMu.Unlock()
		if queued {
			t.Fatal("foreign-device backup upload was queued")
		}
		updated, err := findGame(store.Snapshot(), game.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, _, ok := findBackupRecord(updated, core.BackupRecordID(record))
		if !ok || got.Status != core.BackupStatusPendingUpload || got.LastError != "" || got.NextRetryAt != nil {
			t.Fatalf("foreign-device upload state was mutated: %+v", got)
		}
	})

	t.Run("source device requeues after restart", func(t *testing.T) {
		dataDir := t.TempDir()
		store, err := core.NewStore(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		record := core.BackupRecord{
			Filename: "owned.zip", SourceDeviceID: store.Snapshot().Device.ID, AccountID: "dav",
			Status: core.BackupStatusPendingUpload,
		}
		if _, err := store.UpsertGame(core.Game{ID: "game", Name: "Game", BackupRegistry: []core.BackupRecord{record}}); err != nil {
			t.Fatal(err)
		}
		reopened, err := core.NewStore(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		app := NewApp()
		app.store = reopened
		app.requeuePendingBackupOperations()
		t.Cleanup(app.stopBackupRetryScheduler)

		app.backupUploadMu.Lock()
		_, queued := app.backupUploadSet[queuedBackupUploadKey("game", core.BackupRecordID(record))]
		app.backupUploadMu.Unlock()
		if !queued {
			t.Fatal("source-device pending upload was not requeued after restart")
		}
	})
}

func TestNonSourceDeviceCannotFailPendingBackupUpload(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := core.BackupRecord{
		Filename: "foreign.zip", SourceDeviceID: "source-device", AccountID: "dav",
		Status: core.BackupStatusPendingUpload,
	}
	game, err := store.UpsertGame(core.Game{ID: "game", Name: "Game", BackupRegistry: []core.BackupRecord{record}})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.runtimeEventFn = func(string, any) {}
	app.markBackupUploadFailed(game, core.BackupRecordID(record), "missing local archive", false)

	updated, err := findGame(store.Snapshot(), game.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _, ok := findBackupRecord(updated, core.BackupRecordID(record))
	if !ok || got.Status != core.BackupStatusPendingUpload || got.LastError != "" || got.NextRetryAt != nil {
		t.Fatalf("non-source device poisoned shared upload state: %+v", got)
	}
}

func TestEnqueueBackupUploadDoesNotBlockWhenQueueIsFull(t *testing.T) {
	app := NewApp()
	app.backupUploadQueue = make(chan queuedBackupUpload, 1)
	app.backupUploadQueue <- queuedBackupUpload{GameID: "blocker", BackupID: "blocker", AccountID: "dav"}
	request := queuedBackupUpload{GameID: "game", BackupID: "backup", AccountID: "dav"}

	returned := make(chan struct{})
	go func() {
		app.enqueueBackupUpload(request)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("upload enqueue blocked on a full durable-work queue")
	}

	<-app.backupUploadQueue
	select {
	case got := <-app.backupUploadQueue:
		if got != request {
			t.Fatalf("delivered upload = %+v, want %+v", got, request)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deferred upload was not delivered after queue capacity returned")
	}
}

func TestEnqueueBackupDeleteDoesNotBlockWhenQueueIsFull(t *testing.T) {
	app := NewApp()
	app.backupDeleteQueue = make(chan queuedBackupDelete, 1)
	app.backupDeleteQueue <- queuedBackupDelete{GameID: "blocker", BackupID: "blocker"}
	request := queuedBackupDelete{GameID: "game", BackupID: "backup"}

	returned := make(chan struct{})
	go func() {
		app.enqueueBackupDelete(request)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("delete enqueue blocked on a full durable-work queue")
	}

	<-app.backupDeleteQueue
	select {
	case got := <-app.backupDeleteQueue:
		if got != request {
			t.Fatalf("delivered delete = %+v, want %+v", got, request)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deferred delete was not delivered after queue capacity returned")
	}
}
