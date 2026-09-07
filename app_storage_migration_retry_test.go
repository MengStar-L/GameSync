package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gamesync/internal/core"
)

type migrationCleanupCatalogStore struct {
	*migrationCatalogStore
	cleanupMu       sync.Mutex
	cleanupFailures int
	cleanupCalls    int
}

func (store *migrationCleanupCatalogStore) ClearPreparedStorageHandoff(
	ctx context.Context,
	prepared core.StorageHandoff,
	previous core.StorageHandoff,
) error {
	store.cleanupMu.Lock()
	store.cleanupCalls++
	if store.cleanupFailures > 0 {
		store.cleanupFailures--
		store.cleanupMu.Unlock()
		return errors.New("injected prepared handoff cleanup failure")
	}
	store.cleanupMu.Unlock()
	return store.migrationCatalogStore.ClearPreparedStorageHandoff(ctx, prepared, previous)
}

func (store *migrationCleanupCatalogStore) calls() int {
	store.cleanupMu.Lock()
	defer store.cleanupMu.Unlock()
	return store.cleanupCalls
}

type migrationCleanupTimerStub struct {
	mu      sync.Mutex
	stopped bool
}

func (timer *migrationCleanupTimerStub) Stop() bool {
	timer.mu.Lock()
	defer timer.mu.Unlock()
	wasActive := !timer.stopped
	timer.stopped = true
	return wasActive
}

func (timer *migrationCleanupTimerStub) isStopped() bool {
	timer.mu.Lock()
	defer timer.mu.Unlock()
	return timer.stopped
}

type migrationCleanupSchedule struct {
	delay    time.Duration
	callback func()
	timer    *migrationCleanupTimerStub
}

func prepareTargetReadyMigration(t *testing.T, cleanupFailures int) (migrationFixture, *migrationCleanupCatalogStore, core.StorageMigrationState) {
	t.Helper()
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if _, err := fixture.app.store.UpsertAccount(target); err != nil {
		t.Fatal(err)
	}
	previous := core.StorageHandoff{
		TransactionID: "previous-transaction", SourceAccountID: "previous-source", TargetAccountID: fixture.source.ID,
		State: core.StorageHandoffCommitted, Generation: 1,
	}
	if err := fixture.app.store.FollowStorageHandoff(fixture.source, fixture.app.store.Snapshot().Games, previous); err != nil {
		t.Fatal(err)
	}
	migration := core.StorageMigrationState{
		TransactionID: "retry-prepared-cleanup", SourceAccountID: fixture.source.ID, TargetAccountID: target.ID,
		Phase: core.MigrationPhaseTargetReady, Generation: 2, TargetHandoff: previous,
	}
	if err := fixture.app.store.BeginStorageMigration(migration); err != nil {
		t.Fatal(err)
	}
	prepared := storageMigrationHandoff(migration, fixture.app.store.Snapshot().Device.ID, core.StorageHandoffPrepared)
	fixture.sourceCatalog.handoff = previous
	fixture.sourceCatalog.catalog.Handoff = &previous
	fixture.sourceCatalog.catalog.StorageGeneration = previous.Generation
	fixture.targetCatalog.handoff = prepared
	fixture.targetCatalog.catalog.Handoff = &prepared
	fixture.targetCatalog.catalog.StorageGeneration = prepared.Generation

	cleanupStore := &migrationCleanupCatalogStore{
		migrationCatalogStore: fixture.targetCatalog,
		cleanupFailures:       cleanupFailures,
	}
	baseCatalogStoreFn := fixture.app.catalogStoreFn
	fixture.app.catalogStoreFn = func(account core.StorageAccount) (core.CatalogStore, error) {
		if account.ID == target.ID {
			return cleanupStore, nil
		}
		return baseCatalogStoreFn(account)
	}
	return fixture, cleanupStore, migration
}

func captureMigrationCleanupSchedules(app *App) *[]migrationCleanupSchedule {
	schedules := make([]migrationCleanupSchedule, 0, 2)
	app.migrationCleanupAfterFn = func(delay time.Duration, callback func()) backgroundTimer {
		timer := &migrationCleanupTimerStub{}
		schedules = append(schedules, migrationCleanupSchedule{delay: delay, callback: callback, timer: timer})
		return timer
	}
	return &schedules
}

func TestStorageMigrationCleanupRetryDelayGrowsAndCaps(t *testing.T) {
	first := storageMigrationCleanupRetryDelay(1)
	second := storageMigrationCleanupRetryDelay(2)
	if first != storageMigrationCleanupInitialDelay || second <= first {
		t.Fatalf("cleanup retry delay did not grow: first=%s second=%s", first, second)
	}
	if got := storageMigrationCleanupRetryDelay(100); got != storageMigrationCleanupMaximumDelay {
		t.Fatalf("cleanup retry delay did not cap: got=%s want=%s", got, storageMigrationCleanupMaximumDelay)
	}
}

func TestCancelStorageMigrationRetriesPreparedCleanupAndCompletes(t *testing.T) {
	fixture, cleanupStore, migration := prepareTargetReadyMigration(t, 2)
	schedules := captureMigrationCleanupSchedules(fixture.app)
	t.Cleanup(fixture.app.stopStorageMigrationCleanupScheduler)
	stateEvents := make([]core.AppState, 0, 3)
	fixture.app.runtimeEventFn = func(name string, payload any) {
		if name != "state:updated" {
			return
		}
		state, ok := payload.(core.AppState)
		if !ok {
			t.Fatalf("state:updated payload type = %T", payload)
		}
		stateEvents = append(stateEvents, state)
	}
	migrationDir, err := fixture.app.storageMigrationLocalPath(migration.TransactionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(migrationDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migrationDir, "partial"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := fixture.app.CancelStorageMigration(migration.TransactionID); err == nil {
		t.Fatal("initial cleanup unexpectedly succeeded")
	}
	pending := fixture.app.store.Snapshot().StorageMigration
	if pending == nil || pending.Phase != core.MigrationPhaseCancelPending || pending.LastError == "" {
		t.Fatalf("cleanup failure was not persisted: %+v", pending)
	}
	if len(stateEvents) != 1 || stateEvents[0].StorageMigration == nil || stateEvents[0].StorageMigration.Phase != core.MigrationPhaseCancelPending {
		t.Fatalf("cleanup failure state event = %+v", stateEvents)
	}
	if len(*schedules) != 1 || (*schedules)[0].delay != storageMigrationCleanupInitialDelay {
		t.Fatalf("initial cleanup retry schedule = %+v", *schedules)
	}

	(*schedules)[0].callback()
	if len(*schedules) != 2 || (*schedules)[1].delay != storageMigrationCleanupRetryDelay(2) {
		t.Fatalf("second cleanup retry schedule = %+v", *schedules)
	}
	if state := fixture.app.store.Snapshot(); state.StorageMigration == nil || state.StorageMigration.Phase != core.MigrationPhaseCancelPending {
		t.Fatalf("failed automatic retry cleared migration state: %+v", state.StorageMigration)
	}

	(*schedules)[1].callback()
	if state := fixture.app.store.Snapshot(); state.StorageMigration != nil {
		t.Fatalf("automatic cleanup retained migration state: %+v", state.StorageMigration)
	}
	if len(stateEvents) != 3 || stateEvents[2].StorageMigration != nil {
		t.Fatalf("cleanup retry state events = %+v", stateEvents)
	}
	if cleanupStore.calls() != 3 {
		t.Fatalf("prepared cleanup calls = %d, want 3", cleanupStore.calls())
	}
	if _, err := os.Stat(migrationDir); !os.IsNotExist(err) {
		t.Fatalf("migration temp directory survived successful retry: %v", err)
	}
}

func TestCancelCopyingStorageMigrationRetriesAmbiguousPreparedCleanup(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.failPreparedSaveAfterWrite = true
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchRetryable {
		t.Fatalf("prepare ambiguous target: result=%+v err=%v", result, err)
	}
	migration := fixture.app.store.Snapshot().StorageMigration
	if migration == nil || migration.Phase != core.MigrationPhaseCopying || fixture.targetCatalog.handoff.State != core.StorageHandoffPrepared {
		t.Fatalf("ambiguous prepared state was not reproduced: migration=%+v target=%+v", migration, fixture.targetCatalog.handoff)
	}

	cleanupStore := &migrationCleanupCatalogStore{migrationCatalogStore: fixture.targetCatalog, cleanupFailures: 1}
	baseCatalogStoreFn := fixture.app.catalogStoreFn
	fixture.app.catalogStoreFn = func(account core.StorageAccount) (core.CatalogStore, error) {
		if account.ID == migration.TargetAccountID {
			return cleanupStore, nil
		}
		return baseCatalogStoreFn(account)
	}
	schedules := captureMigrationCleanupSchedules(fixture.app)
	t.Cleanup(fixture.app.stopStorageMigrationCleanupScheduler)

	if _, err := fixture.app.CancelStorageMigration(migration.TransactionID); err == nil {
		t.Fatal("injected cleanup failure unexpectedly succeeded")
	}
	pending := fixture.app.store.Snapshot().StorageMigration
	if pending == nil || pending.Phase != core.MigrationPhaseCancelPending || fixture.targetCatalog.handoff.State != core.StorageHandoffPrepared {
		t.Fatalf("copying cleanup failure was not persisted: migration=%+v target=%+v", pending, fixture.targetCatalog.handoff)
	}
	if len(*schedules) != 1 {
		t.Fatalf("cleanup retry was not scheduled: %+v", *schedules)
	}

	if _, err := fixture.app.CancelStorageMigration(migration.TransactionID); err != nil {
		t.Fatal(err)
	}
	if fixture.app.store.Snapshot().StorageMigration != nil || fixture.targetCatalog.handoff.TransactionID != "" {
		t.Fatalf("ambiguous cleanup retry did not finish: migration=%+v target=%+v", fixture.app.store.Snapshot().StorageMigration, fixture.targetCatalog.handoff)
	}
}

func TestStorageMigrationSourceChangeCleanupFailureRemainsCancelable(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	cleanupStore := &migrationCleanupCatalogStore{migrationCatalogStore: fixture.targetCatalog, cleanupFailures: 1}
	baseCatalogStoreFn := fixture.app.catalogStoreFn
	fixture.app.catalogStoreFn = func(account core.StorageAccount) (core.CatalogStore, error) {
		if account.ID == target.ID {
			return cleanupStore, nil
		}
		return baseCatalogStoreFn(account)
	}
	fixture.targetCatalog.afterPreparedCatalogLoad = func() {
		fixture.sourceCatalog.mu.Lock()
		defer fixture.sourceCatalog.mu.Unlock()
		fixture.sourceCatalog.revision++
		fixture.sourceCatalog.catalog.Revision = fixture.sourceCatalog.revision
	}

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchRetryable {
		t.Fatalf("source-change result=%+v err=%v", result, err)
	}
	migration := fixture.app.store.Snapshot().StorageMigration
	if migration == nil || migration.Phase != core.MigrationPhaseTargetReady || fixture.targetCatalog.handoff.State != core.StorageHandoffPrepared {
		t.Fatalf("failed cleanup did not retain cancellable target_ready state: migration=%+v target=%+v", migration, fixture.targetCatalog.handoff)
	}

	if _, err := fixture.app.CancelStorageMigration(migration.TransactionID); err != nil {
		t.Fatal(err)
	}
	if fixture.app.store.Snapshot().StorageMigration != nil || fixture.targetCatalog.handoff.TransactionID != "" {
		t.Fatalf("source-change cleanup was not cancellable: migration=%+v target=%+v", fixture.app.store.Snapshot().StorageMigration, fixture.targetCatalog.handoff)
	}
}

func TestStorageMigrationCleanupSchedulerRestoresPersistedStateAndStops(t *testing.T) {
	fixture, cleanupStore, migration := prepareTargetReadyMigration(t, 0)
	if err := fixture.app.store.MarkStorageMigrationCancelPending(migration.TransactionID, "offline"); err != nil {
		t.Fatal(err)
	}

	reopenedStore, err := core.NewStore(fixture.app.store.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewApp()
	restarted.store = reopenedStore
	restarted.baseDir = fixture.app.baseDir
	restarted.catalogStoreFn = fixture.app.catalogStoreFn
	schedules := captureMigrationCleanupSchedules(restarted)

	restarted.startStorageMigrationCleanupScheduler()
	if len(*schedules) != 1 || (*schedules)[0].delay != storageMigrationCleanupInitialDelay {
		t.Fatalf("restart did not restore cleanup retry: %+v", *schedules)
	}
	restarted.stopStorageMigrationCleanupScheduler()
	if !(*schedules)[0].timer.isStopped() {
		t.Fatal("shutdown did not stop cleanup retry timer")
	}
	(*schedules)[0].callback()
	if cleanupStore.calls() != 0 {
		t.Fatalf("stopped cleanup timer still ran remote cleanup %d times", cleanupStore.calls())
	}
	if state := reopenedStore.Snapshot(); state.StorageMigration == nil || state.StorageMigration.Phase != core.MigrationPhaseCancelPending {
		t.Fatalf("stopped scheduler mutated persisted cleanup state: %+v", state.StorageMigration)
	}
}

func TestCancelStorageMigrationRecoversCommittedSourceBeforeTargetCleanup(t *testing.T) {
	fixture, cleanupStore, migration := prepareTargetReadyMigration(t, 0)
	t.Cleanup(fixture.app.stopStorageMigrationCleanupScheduler)
	committed := storageMigrationHandoff(migration, fixture.app.store.Snapshot().Device.ID, core.StorageHandoffCommitted)
	fixture.sourceCatalog.handoff = committed
	fixture.sourceCatalog.catalog.Handoff = &committed
	fixture.sourceCatalog.catalog.StorageGeneration = committed.Generation

	stateEvents := make([]core.AppState, 0, 1)
	fixture.app.runtimeEventFn = func(name string, payload any) {
		if name == "state:updated" {
			stateEvents = append(stateEvents, payload.(core.AppState))
		}
	}

	_, err := fixture.app.CancelStorageMigration(migration.TransactionID)
	if !errors.Is(err, core.ErrStorageMigrationCommitted) {
		t.Fatalf("cancel error = %v, want committed", err)
	}
	persisted := fixture.app.store.Snapshot().StorageMigration
	if persisted == nil || persisted.Phase != core.MigrationPhaseSourceCommitted {
		t.Fatalf("local crash window was not recovered: %+v", persisted)
	}
	if cleanupStore.calls() != 0 {
		t.Fatalf("committed migration cleared target handoff %d times", cleanupStore.calls())
	}
	if fixture.targetCatalog.handoff.State != core.StorageHandoffPrepared {
		t.Fatalf("committed migration target was cleared: %+v", fixture.targetCatalog.handoff)
	}
	if len(stateEvents) != 1 || stateEvents[0].StorageMigration == nil || stateEvents[0].StorageMigration.Phase != core.MigrationPhaseSourceCommitted {
		t.Fatalf("source-commit recovery event = %+v", stateEvents)
	}
}

func TestCancelStorageMigrationDoesNotAcceptMismatchedCommittedSource(t *testing.T) {
	fixture, cleanupStore, migration := prepareTargetReadyMigration(t, 0)
	t.Cleanup(fixture.app.stopStorageMigrationCleanupScheduler)
	committed := storageMigrationHandoff(migration, fixture.app.store.Snapshot().Device.ID, core.StorageHandoffCommitted)
	committed.SourceAccountID = "foreign-source"
	fixture.sourceCatalog.handoff = committed
	fixture.sourceCatalog.catalog.Handoff = &committed
	fixture.sourceCatalog.catalog.StorageGeneration = committed.Generation

	_, err := fixture.app.CancelStorageMigration(migration.TransactionID)
	if !errors.Is(err, core.ErrStorageHandoffChanged) {
		t.Fatalf("cancel error = %v, want ErrStorageHandoffChanged", err)
	}
	persisted := fixture.app.store.Snapshot().StorageMigration
	if persisted == nil || persisted.Phase != core.MigrationPhaseCancelPending {
		t.Fatalf("mismatched source commit was accepted: %+v", persisted)
	}
	if cleanupStore.calls() != 0 {
		t.Fatalf("mismatched source commit allowed target cleanup %d times", cleanupStore.calls())
	}
}

func TestCancelStorageMigrationRejectsSourceCatalogGenerationMismatch(t *testing.T) {
	fixture, cleanupStore, migration := prepareTargetReadyMigration(t, 0)
	t.Cleanup(fixture.app.stopStorageMigrationCleanupScheduler)
	wrongGeneration := fixture.app.store.Snapshot().StorageGeneration + 1
	fixture.sourceCatalog.catalogGenerationOverride = &wrongGeneration

	_, err := fixture.app.CancelStorageMigration(migration.TransactionID)
	if !errors.Is(err, core.ErrStorageHandoffChanged) {
		t.Fatalf("cancel error = %v, want ErrStorageHandoffChanged", err)
	}
	persisted := fixture.app.store.Snapshot().StorageMigration
	if persisted == nil || persisted.Phase != core.MigrationPhaseCancelPending {
		t.Fatalf("source catalog generation mismatch was accepted: %+v", persisted)
	}
	if cleanupStore.calls() != 0 {
		t.Fatalf("source catalog generation mismatch allowed target cleanup %d times", cleanupStore.calls())
	}
}

func TestResumeTargetReadyMigrationRecoversCommittedSourceCrashWindow(t *testing.T) {
	fixture, _, migration := prepareTargetReadyMigration(t, 0)
	committed := storageMigrationHandoff(migration, fixture.app.store.Snapshot().Device.ID, core.StorageHandoffCommitted)
	if err := fixture.sourceCatalog.SaveStorageHandoffIfGeneration(context.Background(), committed, committed.Generation-1); err != nil {
		t.Fatal(err)
	}
	if fixture.sourceCatalog.revision == migration.SourceRevision {
		t.Fatal("fixture did not reproduce the source revision crash window")
	}

	result, err := fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{TransactionID: migration.TransactionID})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchCompleted {
		t.Fatalf("resume result = %+v", result)
	}
	if fixture.sourceCatalog.conditionalSaveCalls != 0 {
		t.Fatalf("resume performed %d ordinary source catalog saves after committed handoff", fixture.sourceCatalog.conditionalSaveCalls)
	}
	if fixture.sourceCatalog.handoff.TransactionID != committed.TransactionID || fixture.sourceCatalog.handoff.State != core.StorageHandoffCommitted {
		t.Fatalf("committed source handoff was changed: %+v", fixture.sourceCatalog.handoff)
	}
	state := fixture.app.store.Snapshot()
	if state.StorageMigration != nil || state.StorageGeneration != committed.Generation {
		t.Fatalf("recovered migration was not finalized: migration=%+v generation=%d", state.StorageMigration, state.StorageGeneration)
	}
}
