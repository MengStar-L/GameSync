package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gamesync/internal/core"
)

const (
	storageSwitchCompleted          = "completed"
	storageSwitchPaused             = "paused"
	storageSwitchRetryable          = "retryable"
	storageSwitchTargetChanged      = "target_changed"
	storageSwitchUnavailableBackups = "unavailable_backups"
)

var errPendingStorageHandoff = errors.New("检测到已提交的存储交接，但目标连接尚不可用")
var errStorageMigrationInProgress = errors.New("存储迁移尚未完成，请先继续或取消切换")

func (a *App) beginRemoteOperation() (func(), error) {
	a.handoffMu.Lock()
	a.remoteOpsMu.RLock()
	if a.store != nil && a.store.Snapshot().StorageMigration != nil {
		a.remoteOpsMu.RUnlock()
		a.handoffMu.Unlock()
		return nil, errStorageMigrationInProgress
	}
	err := a.followCommittedStorageHandoffs()
	a.handoffMu.Unlock()
	if err != nil {
		a.remoteOpsMu.RUnlock()
		return nil, err
	}
	return a.remoteOpsMu.RUnlock, nil
}

func (a *App) beginLocalAccountMutation() (func(), error) {
	a.handoffMu.Lock()
	a.remoteOpsMu.Lock()
	if a.store != nil && a.store.Snapshot().StorageMigration != nil {
		a.remoteOpsMu.Unlock()
		a.handoffMu.Unlock()
		return nil, errStorageMigrationInProgress
	}
	a.handoffMu.Unlock()
	return a.remoteOpsMu.Unlock, nil
}

func (a *App) followCommittedStorageHandoffs() error {
	const maxHops = 8
	visited := make(map[string]bool)
	for hop := 0; hop < maxHops; hop++ {
		state := a.store.Snapshot()
		primary, err := findPrimaryAccount(state)
		if err != nil {
			return nil
		}
		if visited[primary.ID] {
			return fmt.Errorf("%w: storage handoff loop", errPendingStorageHandoff)
		}
		visited[primary.ID] = true
		sourceCatalog, err := a.catalogStoreFor(primary)
		if err != nil {
			return err
		}
		handoff, err := sourceCatalog.LoadStorageHandoff(a.syncContext())
		if err != nil {
			return err
		}
		if handoff.State != core.StorageHandoffCommitted {
			if state.StorageGeneration == 0 && state.LastStorageHandoff == nil && handoff == (core.StorageHandoff{}) {
				return nil
			}
			return fmt.Errorf("%w: 当前 WebDAV 缺少与本机存储代数匹配的已提交交接", errPendingStorageHandoff)
		}
		sourceRemote, sourceCredentials, err := sourceCatalog.LoadRemoteCatalog(a.syncContext())
		if err != nil {
			return err
		}
		catalogHandoff := remoteStorageHandoff(sourceRemote)
		if !storageHandoffMatches(catalogHandoff, handoff) || catalogHandoff.State != handoff.State {
			return fmt.Errorf("%w: source handoff changed while loading catalog", errPendingStorageHandoff)
		}
		if handoff.Generation <= 0 || sourceRemote.StorageGeneration != handoff.Generation {
			return fmt.Errorf("%w: invalid source handoff (source=%q primary=%q target=%q generation=%d catalogGeneration=%d)",
				errPendingStorageHandoff, handoff.SourceAccountID, primary.ID, handoff.TargetAccountID, handoff.Generation, sourceRemote.StorageGeneration)
		}
		if handoff.Generation < state.StorageGeneration {
			return fmt.Errorf("%w: 远端存储代数低于本机状态，请确认 WebDAV 未被回滚", errPendingStorageHandoff)
		}
		if handoff.Generation == state.StorageGeneration {
			if state.LastStorageHandoff != nil && storageHandoffMatches(handoff, *state.LastStorageHandoff) {
				return nil
			}
			return fmt.Errorf("%w: 同代存储交接与本机状态不匹配，请先连接并确认对应 WebDAV", errPendingStorageHandoff)
		}
		if strings.TrimSpace(handoff.SourceAccountID) != primary.ID || strings.TrimSpace(handoff.TargetAccountID) == "" {
			return fmt.Errorf("%w: invalid source handoff", errPendingStorageHandoff)
		}
		if strings.TrimSpace(a.recoveryPassword) == "" {
			return fmt.Errorf("%w: %s", errPendingStorageHandoff, msgRecoveryPasswordRequired)
		}

		sourceRemote, sourceCredentials = normalizeRemoteCatalogForMerge(sourceRemote, sourceCredentials)
		sourceRemote, failures := decryptCatalogCredentials(sourceRemote, sourceCredentials, a.recoveryPassword)
		if credentialErr := catalogCredentialFailure(failures); credentialErr != nil {
			return fmt.Errorf("%w: %v", errPendingStorageHandoff, credentialErr)
		}
		target, err := findAccount(core.AppState{Accounts: sourceRemote.Accounts}, handoff.TargetAccountID)
		if err != nil || !hasObjectCredentials(target) || !catalogAccountHasWritableCredentials(target) {
			return fmt.Errorf("%w: target credentials are missing", errPendingStorageHandoff)
		}
		verified, verifyErr := a.verifyStorageAccountFor(a.syncContext(), target)
		if verifyErr != nil || verified.LastError != "" {
			if verifyErr == nil {
				verifyErr = errors.New(verified.LastError)
			}
			return fmt.Errorf("%w: %v", errPendingStorageHandoff, verifyErr)
		}
		verified.ID = target.ID
		verified.IsPrimary = true
		verified.Enabled = true

		targetCatalog, err := a.catalogStoreFor(verified)
		if err != nil {
			return err
		}
		targetRemote, targetCredentials, err := targetCatalog.LoadRemoteCatalog(a.syncContext())
		if err != nil {
			return err
		}
		targetRemote, targetCredentials = normalizeRemoteCatalogForMerge(targetRemote, targetCredentials)
		if targetRemote.Handoff != nil && targetRemote.Handoff.State == core.StorageHandoffPrepared && storageHandoffMatches(*targetRemote.Handoff, handoff) {
			if err := targetCatalog.SaveStorageHandoffIfGeneration(a.syncContext(), handoff, handoff.Generation); err != nil {
				return fmt.Errorf("%w: %v", errPendingStorageHandoff, err)
			}
			targetRemote, targetCredentials, err = targetCatalog.LoadRemoteCatalog(a.syncContext())
			if err != nil {
				return err
			}
			targetRemote, targetCredentials = normalizeRemoteCatalogForMerge(targetRemote, targetCredentials)
		}
		// A newer target handoff does not prove that this transaction reached the
		// target. Without retained handoff history, following it could skip data.
		if targetRemote.Handoff == nil || targetRemote.Handoff.State != core.StorageHandoffCommitted ||
			!storageHandoffMatches(*targetRemote.Handoff, handoff) || targetRemote.StorageGeneration != handoff.Generation {
			return fmt.Errorf("%w: 目标端交接与源事务不匹配，请先连接中间 WebDAV 目标", errPendingStorageHandoff)
		}
		targetRemote, failures = decryptCatalogCredentials(targetRemote, targetCredentials, a.recoveryPassword)
		if credentialErr := catalogCredentialFailure(failures); credentialErr != nil {
			return fmt.Errorf("%w: %v", errPendingStorageHandoff, credentialErr)
		}
		if err := a.mergeRemoteCatalog(targetRemote); err != nil {
			return err
		}
		merged := a.store.Snapshot()
		if err := a.store.FollowStorageHandoffAtRevision(verified, merged.Games, handoff, targetRemote.Revision); err != nil {
			return err
		}
		a.emitStateUpdated()
	}
	return fmt.Errorf("%w: too many chained handoffs", errPendingStorageHandoff)
}

func (a *App) catalogStoreFor(account core.StorageAccount) (core.CatalogStore, error) {
	if a.catalogStoreFn != nil {
		return a.catalogStoreFn(account)
	}
	return newCatalogStore(account)
}

func (a *App) objectStoreFor(ctx context.Context, account core.StorageAccount) (core.ObjectStore, error) {
	if a.objectStoreFn != nil {
		return a.objectStoreFn(ctx, account)
	}
	return newObjectStore(ctx, account)
}

func (a *App) verifyStorageAccountFor(ctx context.Context, account core.StorageAccount) (core.StorageAccount, error) {
	if a.verifyStorageFn != nil {
		return a.verifyStorageFn(ctx, account)
	}
	return verifyStorageAccount(ctx, account)
}

func (a *App) storageGatewayFor(ctx context.Context, catalogAccount core.StorageAccount, objectAccount core.StorageAccount) (*core.StorageGateway, error) {
	catalog, err := a.catalogStoreFor(catalogAccount)
	if err != nil {
		return nil, err
	}
	objects, err := a.objectStoreFor(ctx, objectAccount)
	if err != nil {
		return nil, err
	}
	return &core.StorageGateway{Catalog: catalog, Objects: objects}, nil
}

func (a *App) storageSwitchResult(status, transactionID, conflictGameID, message string) core.StorageSwitchResult {
	snapshot, _ := a.snapshot()
	return core.StorageSwitchResult{
		Snapshot:       snapshot,
		Status:         status,
		TransactionID:  strings.TrimSpace(transactionID),
		ConflictGameID: strings.TrimSpace(conflictGameID),
		Message:        strings.TrimSpace(message),
	}
}

func (a *App) beginStorageSwitch() (func(), error) {
	a.switchStorageMu.Lock()
	if a.switchStorageBusy {
		a.switchStorageMu.Unlock()
		return nil, errors.New(msgStorageSwitchBusy)
	}
	a.switchStorageBusy = true
	a.switchStorageMu.Unlock()

	a.handoffMu.Lock()
	a.remoteOpsMu.Lock()
	if a.store != nil && a.store.Snapshot().StorageMigration == nil {
		if err := a.followCommittedStorageHandoffs(); err != nil {
			a.remoteOpsMu.Unlock()
			a.handoffMu.Unlock()
			a.switchStorageMu.Lock()
			a.switchStorageBusy = false
			a.switchStorageMu.Unlock()
			return nil, err
		}
	}
	a.handoffMu.Unlock()
	return func() {
		a.remoteOpsMu.Unlock()
		a.switchStorageMu.Lock()
		a.switchStorageBusy = false
		a.switchStorageMu.Unlock()
	}, nil
}

func (a *App) SwitchStoragePrimary(request core.StorageSwitchRequest) (core.StorageSwitchResult, error) {
	if err := a.ensureReady(); err != nil {
		return core.StorageSwitchResult{}, err
	}
	finish, err := a.beginStorageSwitch()
	if err != nil {
		return core.StorageSwitchResult{}, err
	}
	defer finish()

	if strings.TrimSpace(a.recoveryPassword) == "" {
		return core.StorageSwitchResult{}, errors.New(msgRecoveryPasswordRequired)
	}
	state := a.store.Snapshot()
	if state.StorageMigration != nil {
		return a.storageSwitchResult(storageSwitchRetryable, state.StorageMigration.TransactionID, state.StorageMigration.ConflictGameID, "已有存储迁移尚未完成，请继续或取消该迁移"), nil
	}
	source, err := findPrimaryAccount(state)
	if err != nil {
		return core.StorageSwitchResult{}, err
	}
	target, err := resolveStorageSwitchTarget(state, request)
	if err != nil {
		return core.StorageSwitchResult{}, err
	}

	a.emitStorageSwitchProgress("verify", msgStorageSwitchVerifying, 0, 0)
	verified, verifyErr := a.verifyStorageAccountFor(a.syncContext(), target)
	if verified.LastError != "" {
		return core.StorageSwitchResult{}, fmt.Errorf(msgStorageSwitchVerifyFailed, verified.LastError)
	}
	if verifyErr != nil {
		return core.StorageSwitchResult{}, fmt.Errorf(msgStorageSwitchVerifyFailed, verifyErr)
	}
	if target.ID != "" {
		verified.ID = target.ID
	}
	if verified.ID == "" {
		verified.ID = core.NewID()
	}
	verified.IsPrimary = false
	verified.Enabled = false
	verified.VerificationState = "valid"
	verified.CredentialRevision = target.CredentialRevision
	verified.CredentialsBackedUp = target.CredentialsBackedUp
	if strings.TrimSpace(verified.CredentialRevision) == "" {
		verified.CredentialRevision = core.NewID()
		verified.CredentialsBackedUp = false
	}
	verified, err = a.store.UpsertAccount(verified)
	if err != nil {
		return core.StorageSwitchResult{}, err
	}

	migration := core.StorageMigrationState{
		TransactionID:   core.NewID(),
		SourceAccountID: source.ID,
		TargetAccountID: verified.ID,
		Phase:           core.MigrationPhaseCopying,
		Generation:      state.StorageGeneration + 1,
	}
	if err := a.store.BeginStorageMigration(migration); err != nil {
		return core.StorageSwitchResult{}, err
	}
	return a.continueStorageMigration(migration.TransactionID, request.UseLocalData)
}

func (a *App) ResumeStorageMigration(request core.StorageMigrationResumeRequest) (core.StorageSwitchResult, error) {
	if err := a.ensureReady(); err != nil {
		return core.StorageSwitchResult{}, err
	}
	finish, err := a.beginStorageSwitch()
	if err != nil {
		return core.StorageSwitchResult{}, err
	}
	defer finish()

	request.TransactionID = strings.TrimSpace(request.TransactionID)
	choice := strings.ToLower(strings.TrimSpace(request.ConflictChoice))
	state := a.store.Snapshot()
	if state.StorageMigration == nil || state.StorageMigration.TransactionID != request.TransactionID {
		return core.StorageSwitchResult{}, core.ErrStorageMigrationChanged
	}
	if (state.StorageMigration.ConflictGameID != "" || state.StorageMigration.TargetChanged) && choice != "local" {
		return core.StorageSwitchResult{}, errors.New("存储切换只能取消或明确使用本地数据")
	}
	return a.continueStorageMigration(request.TransactionID, choice == "local", request.DiscardUnavailableBackups)
}

func (a *App) CancelStorageMigration(transactionID string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer a.scheduleStorageMigrationCleanupFromState()
	finish, err := a.beginStorageSwitch()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()

	transactionID = strings.TrimSpace(transactionID)
	state := a.store.Snapshot()
	if state.StorageMigration == nil || state.StorageMigration.TransactionID != transactionID {
		return core.DashboardSnapshot{}, core.ErrStorageMigrationChanged
	}
	migration := *state.StorageMigration
	migrationDir, err := a.storageMigrationLocalPath(transactionID)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	mayHaveRemoteHandoff := migration.Phase == core.MigrationPhaseTargetReady ||
		migration.Phase == core.MigrationPhaseCancelPending ||
		(migration.Phase == core.MigrationPhaseCopying && migration.TargetBaselineCaptured)
	if mayHaveRemoteHandoff {
		target, findErr := findAccount(state, migration.TargetAccountID)
		if findErr != nil {
			return a.snapshotWithError(a.markStorageMigrationCancelPending(transactionID, findErr))
		}
		targetCatalog, catalogErr := a.catalogStoreFor(target)
		if catalogErr != nil {
			return a.snapshotWithError(a.markStorageMigrationCancelPending(transactionID, catalogErr))
		}
		current, loadErr := targetCatalog.LoadStorageHandoff(a.syncContext())
		if loadErr != nil {
			return a.snapshotWithError(a.markStorageMigrationCancelPending(transactionID, loadErr))
		}
		expected := storageMigrationHandoff(migration, state.Device.ID, core.StorageHandoffPrepared)
		if guardErr := a.guardStorageMigrationCancellation(state, migration); guardErr != nil {
			if errors.Is(guardErr, core.ErrStorageMigrationCommitted) {
				return a.snapshotWithError(guardErr)
			}
			return a.snapshotWithError(a.markStorageMigrationCancelPending(transactionID, guardErr))
		}
		if storageHandoffMatches(current, expected) &&
			(current.State == core.StorageHandoffPrepared || current.State == core.StorageHandoffCommitted) {
			if clearErr := targetCatalog.ClearPreparedStorageHandoff(a.syncContext(), expected, migration.TargetHandoff); clearErr != nil {
				return a.snapshotWithError(a.markStorageMigrationCancelPending(transactionID, clearErr))
			}
		}
	}
	if err := a.store.CancelStorageMigration(transactionID); err != nil {
		return core.DashboardSnapshot{}, err
	}
	_ = os.RemoveAll(migrationDir)
	a.emitStateUpdated()
	return a.snapshot()
}

func (a *App) guardStorageMigrationCancellation(state core.AppState, migration core.StorageMigrationState) error {
	source, err := findAccount(state, migration.SourceAccountID)
	if err != nil {
		return err
	}
	sourceCatalog, err := a.catalogStoreFor(source)
	if err != nil {
		return err
	}
	remoteSource, _, err := sourceCatalog.LoadRemoteCatalog(a.syncContext())
	if err != nil {
		return err
	}
	current := remoteStorageHandoff(remoteSource)
	expected := storageMigrationHandoff(migration, state.Device.ID, core.StorageHandoffCommitted)
	if current.State == core.StorageHandoffCommitted && remoteSource.StorageGeneration == expected.Generation && storageHandoffMatches(current, expected) {
		if err := a.store.MarkStorageMigrationPhase(migration.TransactionID, core.MigrationPhaseSourceCommitted); err != nil {
			return errors.Join(core.ErrStorageMigrationCommitted, err)
		}
		a.emitStateUpdated()
		return core.ErrStorageMigrationCommitted
	}
	if !storageSourceBaselineMatches(state, current, remoteSource.StorageGeneration) {
		return core.ErrStorageHandoffChanged
	}
	return nil
}

func (a *App) markStorageMigrationCancelPending(transactionID string, cause error) error {
	if err := a.store.MarkStorageMigrationCancelPending(transactionID, cause.Error()); err != nil {
		return errors.Join(cause, err)
	}
	a.emitStateUpdated()
	return cause
}

func (a *App) snapshotWithError(err error) (core.DashboardSnapshot, error) {
	snapshot, snapshotErr := a.snapshot()
	if snapshotErr != nil {
		return core.DashboardSnapshot{}, snapshotErr
	}
	return snapshot, err
}

func (a *App) continueStorageMigration(transactionID string, useLocalData bool, discardUnavailableBackups ...bool) (core.StorageSwitchResult, error) {
	state := a.store.Snapshot()
	migration := state.StorageMigration
	if migration == nil || migration.TransactionID != transactionID {
		return core.StorageSwitchResult{}, core.ErrStorageMigrationChanged
	}
	discardUnavailable := len(discardUnavailableBackups) > 0 && discardUnavailableBackups[0]
	if discardUnavailable {
		if err := a.discardUnavailableMigrationBackups(state, *migration); err != nil {
			return core.StorageSwitchResult{}, err
		}
		state = a.store.Snapshot()
		migration = state.StorageMigration
	}
	if migration.TargetChanged {
		if !useLocalData {
			return a.storageSwitchResult(storageSwitchTargetChanged, transactionID, "", migration.LastError), nil
		}
		reset := *migration
		reset.TargetChanged = false
		reset.ConflictGameID = ""
		reset.LastError = ""
		for index := range reset.Items {
			if reset.Items[index].UnavailableReason == "" {
				reset.Items[index].Status = core.MigrationItemPending
			}
		}
		if err := a.store.BeginStorageMigration(reset); err != nil {
			return core.StorageSwitchResult{}, err
		}
		migration = a.store.Snapshot().StorageMigration
		state = a.store.Snapshot()
	}
	source, err := findAccount(state, migration.SourceAccountID)
	if err != nil {
		return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
	}
	target, err := findAccount(state, migration.TargetAccountID)
	if err != nil {
		return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
	}

	if migration.Phase == core.MigrationPhaseCopying {
		recovered, recoverErr := a.recoverPreparedMigrationTarget(*migration, source, target)
		if recoverErr != nil {
			return a.retryStorageMigration(transactionID, recoverErr), nil
		}
		if recovered {
			migration = a.store.Snapshot().StorageMigration
		}
	}

	if migration.Phase == core.MigrationPhaseCopying {
		if result := a.synchronizeMigrationSource(transactionID, source, useLocalData); result != nil {
			return *result, nil
		}
		state = a.store.Snapshot()
		migration = state.StorageMigration

		targetCatalog, catalogErr := a.catalogStoreFor(target)
		if catalogErr != nil {
			return a.retryStorageMigration(transactionID, catalogErr), nil
		}
		if err := targetCatalog.EnsureSchema(a.syncContext()); err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		remoteTarget, targetCredentials, err := targetCatalog.LoadRemoteCatalog(a.syncContext())
		if err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		targetRevision := migration.TargetRevision
		targetManifestVersions := cloneIntMap(migration.TargetManifestVersion)
		targetManifestTokens := cloneStringMap(migration.TargetManifestTokens)
		targetHandoff := migration.TargetHandoff
		if migration.TargetBaselineCaptured {
			if err := revalidateTargetMigrationBaseline(a.syncContext(), targetCatalog, *migration); err != nil {
				return a.targetChangedStorageMigration(transactionID, err), nil
			}
		} else {
			targetRevision, targetManifestVersions, targetManifestTokens, targetHandoff, err = captureTargetMigrationBaseline(a.syncContext(), targetCatalog, remoteTarget)
			if err != nil {
				return a.retryStorageMigration(transactionID, err), nil
			}
		}
		if !useLocalData {
			hasTargetData := targetStorageSnapshotHasBusinessData(remoteTarget, targetCredentials, targetRevision, targetManifestTokens)
			if hasTargetData {
				conflictGameID := target.ID
				for _, remoteGame := range remoteTarget.Games {
					if _, findErr := findGame(state, remoteGame.ID); findErr == nil {
						conflictGameID = remoteGame.ID
						break
					}
				}
				message := "目标存储已有数据，请取消切换或明确使用本地数据覆盖目标端"
				paused := *migration
				paused.TargetRevision = targetRevision
				paused.TargetManifestVersion = targetManifestVersions
				paused.TargetManifestTokens = targetManifestTokens
				paused.TargetHandoff = targetHandoff
				paused.TargetBaselineCaptured = true
				paused.TargetChanged = true
				if beginErr := a.store.BeginStorageMigration(paused); beginErr != nil {
					return a.retryStorageMigration(transactionID, beginErr), nil
				}
				_ = a.store.PauseStorageMigration(transactionID, conflictGameID, message)
				return a.storageSwitchResult(storageSwitchPaused, transactionID, conflictGameID, message), nil
			}
		}
		if targetHandoff.State == core.StorageHandoffPrepared {
			expectedPrepared := storageMigrationHandoff(*migration, state.Device.ID, core.StorageHandoffPrepared)
			if !storageHandoffMatches(targetHandoff, expectedPrepared) {
				return a.targetChangedStorageMigration(transactionID, core.ErrStorageHandoffChanged), nil
			}
		}

		a.emitStorageSwitchProgress("inventory", "正在生成存档、封面和历史备份清单...", 0, 0)
		inventory, manifests, migratedGames, manifestVersions, err := a.buildStorageMigrationInventory(state, source, target)
		if err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		inventory = preserveVerifiedMigrationItems(migration.Items, inventory)
		revision, err := a.loadCatalogRevision(source)
		if err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		localHashes := make(map[string]string, len(manifests))
		for _, game := range state.Games {
			if game.ManagementDisabled || !game.Sync.Enabled || strings.TrimSpace(game.SavePath) == "" {
				continue
			}
			if manifest, ok := manifests[game.ID]; ok {
				localHashes[game.ID] = manifest.Hash
			}
		}
		updated := *migration
		if useLocalData {
			updated.Generation = nextStorageMigrationGeneration(updated.Generation, state.StorageGeneration, targetHandoff.Generation)
		}
		updated.Items = inventory
		updated.TargetGames = migratedGames
		updated.SourceRevision = revision
		updated.SourceManifestVersion = manifestVersions
		updated.LocalManifestHash = localHashes
		updated.TargetRevision = targetRevision
		updated.TargetManifestVersion = targetManifestVersions
		updated.TargetManifestTokens = targetManifestTokens
		updated.TargetHandoff = targetHandoff
		updated.TargetBaselineCaptured = true
		updated.TargetChanged = false
		updated.ConflictGameID = ""
		updated.LastError = ""
		if err := a.store.BeginStorageMigration(updated); err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		if unavailable := unavailableMigrationBackups(updated.Items); len(unavailable) > 0 {
			message := fmt.Sprintf("有 %d 个历史备份的源 WebDAV 连接不可用；请恢复连接或明确丢弃这些记录", len(unavailable))
			_ = a.store.PauseStorageMigration(transactionID, "", message)
			return a.storageSwitchResult(storageSwitchUnavailableBackups, transactionID, "", message), nil
		}

		if err := a.copyStorageMigrationItems(updated, source, target); err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		a.emitStorageSwitchProgress("target", "正在发布并复核目标端目录...", 0, 0)
		if err := a.publishPreparedTarget(updated, target, migratedGames, manifests); err != nil {
			if errors.Is(err, core.ErrRemoteCatalogChanged) || errors.Is(err, core.ErrRemoteManifestChanged) {
				return a.targetChangedStorageMigration(transactionID, err), nil
			}
			return a.retryStorageMigration(transactionID, err), nil
		}
		if err := a.store.MarkStorageMigrationPhase(transactionID, core.MigrationPhaseTargetReady); err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		migration = a.store.Snapshot().StorageMigration
	}

	if migration.Phase == core.MigrationPhaseTargetReady {
		a.emitStorageSwitchProgress("handoff", "正在确认源端未发生变化并提交存储交接...", 0, 0)
		currentState := a.store.Snapshot()
		handoff := storageMigrationHandoff(*migration, currentState.Device.ID, core.StorageHandoffCommitted)
		sourceCatalog, err := a.catalogStoreFor(source)
		if err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		remoteSource, _, err := sourceCatalog.LoadRemoteCatalog(a.syncContext())
		if err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		current := remoteStorageHandoff(remoteSource)
		alreadyCommitted := current.State == core.StorageHandoffCommitted && remoteSource.StorageGeneration == handoff.Generation && storageHandoffMatches(current, handoff)
		if !alreadyCommitted {
			if !storageSourceBaselineMatches(currentState, current, remoteSource.StorageGeneration) {
				return a.retryStorageMigration(transactionID, core.ErrStorageHandoffChanged), nil
			}
			targetCatalog, catalogErr := a.catalogStoreFor(target)
			if catalogErr != nil {
				return a.retryStorageMigration(transactionID, catalogErr), nil
			}
			if err := a.revalidatePreparedMigrationTarget(*migration, target, targetCatalog); err != nil {
				prepared := storageMigrationHandoff(*migration, currentState.Device.ID, core.StorageHandoffPrepared)
				if clearErr := targetCatalog.ClearPreparedStorageHandoff(a.syncContext(), prepared, migration.TargetHandoff); clearErr != nil {
					return a.retryStorageMigration(transactionID, errors.Join(err, clearErr)), nil
				}
				return a.targetChangedStorageMigration(transactionID, err), nil
			}
			if err := a.revalidateMigrationSource(*migration, source); err != nil {
				if guardErr := a.guardStorageMigrationCancellation(currentState, *migration); guardErr != nil {
					return a.retryStorageMigration(transactionID, errors.Join(err, guardErr)), nil
				}
				prepared := storageMigrationHandoff(*migration, currentState.Device.ID, core.StorageHandoffPrepared)
				if clearErr := targetCatalog.ClearPreparedStorageHandoff(a.syncContext(), prepared, migration.TargetHandoff); clearErr != nil {
					return a.retryStorageMigration(transactionID, errors.Join(err, clearErr)), nil
				}
				restarted := *migration
				restarted.Phase = core.MigrationPhaseCopying
				restarted.SourceRevision = 0
				restarted.SourceManifestVersion = nil
				restarted.LocalManifestHash = nil
				restarted.TargetBaselineCaptured = false
				restarted.TargetRevision = 0
				restarted.TargetManifestVersion = nil
				restarted.TargetManifestTokens = nil
				restarted.TargetHandoff = core.StorageHandoff{}
				restarted.LastError = err.Error()
				if beginErr := a.store.BeginStorageMigration(restarted); beginErr != nil {
					return a.retryStorageMigration(transactionID, errors.Join(err, beginErr)), nil
				}
				return a.retryStorageMigration(transactionID, err), nil
			}
			sourcePublisher, ok := sourceCatalog.(core.RevisionGuardedStorageHandoffPublisher)
			if !ok {
				return a.retryStorageMigration(transactionID, errors.New("source storage does not support revision-guarded handoff publication")), nil
			}
			if err := sourcePublisher.SaveStorageHandoffIfGenerationAndRevision(
				a.syncContext(), handoff, currentState.StorageGeneration, migration.SourceRevision,
			); err != nil {
				return a.retryStorageMigration(transactionID, err), nil
			}
		}
		if err := a.store.MarkStorageMigrationPhase(transactionID, core.MigrationPhaseSourceCommitted); err != nil {
			return a.retryStorageMigration(transactionID, err), nil
		}
		migration = a.store.Snapshot().StorageMigration
	}

	if migration.Phase == core.MigrationPhaseSourceCommitted {
		handoff := storageMigrationHandoff(*migration, a.store.Snapshot().Device.ID, core.StorageHandoffCommitted)
		targetCatalog, err := a.catalogStoreFor(target)
		if err != nil {
			return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
		}
		remoteTarget, _, err := targetCatalog.LoadRemoteCatalog(a.syncContext())
		if err != nil {
			return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
		}
		current := remoteStorageHandoff(remoteTarget)
		if current.State != core.StorageHandoffCommitted || remoteTarget.StorageGeneration != handoff.Generation || !storageHandoffMatches(current, handoff) {
			if current.State != core.StorageHandoffPrepared || !storageHandoffMatches(current, handoff) {
				return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", core.ErrStorageHandoffChanged.Error()), nil
			}
			if remoteTarget.StorageGeneration != handoff.Generation {
				return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", core.ErrStorageHandoffChanged.Error()), nil
			}
			if err := targetCatalog.SaveStorageHandoffIfGeneration(a.syncContext(), handoff, handoff.Generation); err != nil {
				return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
			}
		}
		targetRevision, err := targetCatalog.LoadCatalogRevision(a.syncContext())
		if err != nil {
			return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
		}
		if err := a.store.UpdateStorageMigrationTargetRevision(transactionID, targetRevision); err != nil {
			return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
		}
		migration = a.store.Snapshot().StorageMigration

		games := migration.TargetGames
		if len(games) == 0 {
			games = migratedGamesForTarget(a.store.Snapshot().Games, target.ID)
		}
		a.emitStorageSwitchProgress("commit", "正在原子切换本地连接和同步路由...", 0, 0)
		target.Enabled = true
		target.IsPrimary = true
		if err := a.store.CommitStorageMigration(transactionID, target, games, handoff); err != nil {
			return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
		}
		migration = a.store.Snapshot().StorageMigration
		a.emitStateUpdated()
	}

	if migration != nil && migration.Phase == core.MigrationPhaseLocalCommitted {
		a.emitStorageSwitchProgress("sync", "正在新存储上执行首次正常同步...", 0, 0)
		if err := a.synchronizeCommittedTarget(target); err != nil {
			return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
		}
		if err := a.store.FinishStorageMigration(transactionID); err != nil {
			return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", err.Error()), nil
		}
		if migrationDir, pathErr := a.storageMigrationLocalPath(transactionID); pathErr == nil {
			_ = os.RemoveAll(migrationDir)
		}
	}

	a.emitStorageSwitchProgress("done", msgStorageSwitchDone, 0, 0)
	a.emitStateUpdated()
	return a.storageSwitchResult(storageSwitchCompleted, transactionID, "", msgStorageSwitchDone), nil
}

func targetStorageHasBusinessData(ctx context.Context, catalogStore core.CatalogStore, catalog core.RemoteCatalog, credentials map[string]core.EncryptedCredentialBlob) (bool, error) {
	revision, err := catalogStore.LoadCatalogRevision(ctx)
	if err != nil {
		return false, err
	}
	if revision > 0 || catalog.Revision > 0 || len(catalog.Accounts) > 0 || len(catalog.Games) > 0 ||
		catalog.Preferences != nil || len(catalog.Tombstones.Games) > 0 || len(catalog.Tombstones.Accounts) > 0 ||
		catalog.Handoff != nil || catalog.StorageGeneration > 0 || len(credentials) > 0 {
		return true, nil
	}
	lister, ok := catalogStore.(core.RemoteManifestHeadLister)
	if !ok {
		return false, errors.New("无法确认目标存储是否包含已有清单")
	}
	heads, err := lister.ListRemoteManifestHeads(ctx)
	if err != nil {
		return false, err
	}
	return len(heads) > 0, nil
}

func targetStorageSnapshotHasBusinessData(catalog core.RemoteCatalog, credentials map[string]core.EncryptedCredentialBlob, revision int64, manifestTokens map[string]string) bool {
	return revision > 0 || catalog.Revision > 0 || len(catalog.Accounts) > 0 || len(catalog.Games) > 0 ||
		catalog.Preferences != nil || len(catalog.Tombstones.Games) > 0 || len(catalog.Tombstones.Accounts) > 0 ||
		catalog.Handoff != nil || catalog.StorageGeneration > 0 || len(credentials) > 0 || len(manifestTokens) > 0
}

func captureTargetMigrationBaseline(ctx context.Context, catalogStore core.CatalogStore, catalog core.RemoteCatalog) (int64, map[string]int, map[string]string, core.StorageHandoff, error) {
	revision, err := catalogStore.LoadCatalogRevision(ctx)
	if err != nil {
		return 0, nil, nil, core.StorageHandoff{}, err
	}
	if catalog.Revision != revision {
		return 0, nil, nil, core.StorageHandoff{}, core.ErrRemoteCatalogChanged
	}
	versions, tokens, err := loadTargetManifestBaseline(ctx, catalogStore)
	if err != nil {
		return 0, nil, nil, core.StorageHandoff{}, err
	}
	handoff := core.StorageHandoff{}
	if catalog.Handoff != nil {
		handoff = *catalog.Handoff
		if handoff.Generation != catalog.StorageGeneration {
			return 0, nil, nil, core.StorageHandoff{}, core.ErrStorageHandoffChanged
		}
	} else {
		handoff.Generation = catalog.StorageGeneration
	}
	return revision, versions, tokens, handoff, nil
}

func loadTargetManifestBaseline(ctx context.Context, catalogStore core.CatalogStore) (map[string]int, map[string]string, error) {
	lister, ok := catalogStore.(core.RemoteManifestHeadLister)
	if !ok {
		return nil, nil, errors.New("目标 WebDAV 不支持清单基线检查")
	}
	heads, err := lister.ListRemoteManifestHeads(ctx)
	if err != nil {
		return nil, nil, err
	}
	versions := make(map[string]int, len(heads))
	tokens := make(map[string]string, len(heads))
	for _, head := range heads {
		gameID := strings.TrimSpace(head.GameID)
		if gameID == "" {
			continue
		}
		record, loadErr := catalogStore.LoadRemoteManifest(ctx, gameID)
		if loadErr != nil {
			return nil, nil, loadErr
		}
		versions[gameID] = record.Version
		token := strings.TrimSpace(head.Token)
		if token == "" {
			token = fmt.Sprintf("record:%d:%s", record.Version, strings.TrimSpace(record.Manifest.Hash))
		}
		tokens[gameID] = token
	}
	return versions, tokens, nil
}

func revalidateTargetMigrationBaseline(ctx context.Context, catalogStore core.CatalogStore, migration core.StorageMigrationState) error {
	revision, err := catalogStore.LoadCatalogRevision(ctx)
	if err != nil {
		return err
	}
	if revision != migration.TargetRevision {
		return core.ErrRemoteCatalogChanged
	}
	versions, tokens, err := loadTargetManifestBaseline(ctx, catalogStore)
	if err != nil {
		return err
	}
	if !equalIntMap(versions, migration.TargetManifestVersion) || !equalStringMap(tokens, migration.TargetManifestTokens) {
		return core.ErrRemoteManifestChanged
	}
	return nil
}

func equalIntMap(left, right map[string]int) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func equalStringMap(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func cloneIntMap(source map[string]int) map[string]int {
	if source == nil {
		return nil
	}
	cloned := make(map[string]int, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	cloned := make(map[string]string, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

func (a *App) targetChangedStorageMigration(transactionID string, cause error) core.StorageSwitchResult {
	message := "目标 WebDAV 在迁移期间发生变化，请重新确认后再继续"
	if cause != nil {
		message = cause.Error()
	}
	state := a.store.Snapshot()
	if state.StorageMigration != nil && state.StorageMigration.TransactionID == transactionID {
		updated := *state.StorageMigration
		updated.Phase = core.MigrationPhaseCopying
		updated.TargetChanged = true
		updated.TargetBaselineCaptured = false
		updated.TargetRevision = 0
		updated.TargetManifestVersion = nil
		updated.TargetManifestTokens = nil
		updated.LastError = message
		updated.ConflictGameID = ""
		_ = a.store.BeginStorageMigration(updated)
	}
	return a.storageSwitchResult(storageSwitchTargetChanged, transactionID, "", message)
}

func unavailableMigrationBackups(items []core.StorageMigrationItem) []core.StorageMigrationItem {
	unavailable := make([]core.StorageMigrationItem, 0)
	for _, item := range items {
		if item.Status == core.MigrationItemUnavailable && !item.Discarded {
			unavailable = append(unavailable, item)
		}
	}
	return unavailable
}

func (a *App) discardUnavailableMigrationBackups(state core.AppState, migration core.StorageMigrationState) error {
	unavailable := unavailableMigrationBackups(migration.Items)
	if len(unavailable) == 0 {
		return nil
	}
	byGame := make(map[string][]core.StorageMigrationItem)
	for _, item := range unavailable {
		if item.Kind != "backup" {
			return fmt.Errorf("迁移项 %s 不允许丢弃", item.TargetKey)
		}
		byGame[item.GameID] = append(byGame[item.GameID], item)
	}
	now := time.Now()
	for _, sourceGame := range state.Games {
		items := byGame[sourceGame.ID]
		if len(items) == 0 {
			continue
		}
		game := sourceGame
		for recordIndex := range game.BackupRegistry {
			record := &game.BackupRegistry[recordIndex]
			key := core.BackupObjectKeyForRecord(game.ID, *record)
			for _, item := range items {
				if key != item.SourceKey && key != item.TargetKey && record.ObjectKey != item.SourceKey {
					continue
				}
				deletedAt := now
				record.DeletedAt = &deletedAt
				record.PendingDelete = false
				record.Status = core.BackupStatusReady
				record.DeleteRetryAt = nil
				record.NextRetryAt = nil
				record.LastError = ""
				record.LastDeleteError = ""
				break
			}
		}
		if _, err := a.store.UpsertGame(game); err != nil {
			return err
		}
	}
	remaining := make([]core.StorageMigrationItem, 0, len(migration.Items)-len(unavailable))
	for _, item := range migration.Items {
		if item.Status == core.MigrationItemUnavailable && item.Kind == "backup" {
			continue
		}
		remaining = append(remaining, item)
	}
	migration.Items = remaining
	migration.LastError = ""
	migration.ConflictGameID = ""
	return a.store.BeginStorageMigration(migration)
}

func (a *App) retryStorageMigration(transactionID string, err error) core.StorageSwitchResult {
	message := "存储迁移可重试"
	if err != nil {
		message = err.Error()
		_ = a.store.PauseStorageMigration(transactionID, "", message)
	}
	return a.storageSwitchResult(storageSwitchRetryable, transactionID, "", message)
}

func (a *App) synchronizeMigrationSource(transactionID string, source core.StorageAccount, useLocalData bool) *core.StorageSwitchResult {
	state := a.store.Snapshot()
	for index, game := range state.Games {
		if game.ManagementDisabled || !game.Sync.Enabled || strings.TrimSpace(game.SavePath) == "" {
			continue
		}
		a.emitStorageSwitchProgress("source_sync", fmt.Sprintf("正在同步源存储中的《%s》...", game.Name), index+1, len(state.Games))
		objectAccount, err := findAccount(state, game.StorageAccountID)
		if err != nil {
			result := a.retryStorageMigration(transactionID, fmt.Errorf("游戏 %s 的存档存储路由不可用: %w", game.ID, err))
			return &result
		}
		gateway, err := a.storageGatewayFor(a.syncContext(), source, objectAccount)
		if err != nil {
			result := a.retryStorageMigration(transactionID, err)
			return &result
		}
		choice := ""
		if useLocalData {
			choice = "local"
		}
		unlock := a.lockGameSync(game.ID)
		latest, findErr := findGame(a.store.Snapshot(), game.ID)
		if findErr != nil || latest.ManagementDisabled {
			unlock()
			continue
		}
		game = latest
		summary, anchor, syncErr := a.engine.SyncGameWithGateway(a.syncContext(), state.Device, game, gateway, choice, func(message string) {
			a.emitSyncProgress(game.ID, message)
		})
		unlock()
		if syncErr != nil {
			result := a.retryStorageMigration(transactionID, syncErr)
			return &result
		}
		if summary.Status == "conflict" {
			message := "源存储同步存在冲突，请取消切换或使用本地数据"
			_ = a.store.PauseStorageMigration(transactionID, game.ID, message)
			result := a.storageSwitchResult(storageSwitchPaused, transactionID, game.ID, message)
			return &result
		}
		if summary.Status == "success" {
			if coverErr := a.syncGameCover(state, game); coverErr != nil {
				result := a.retryStorageMigration(transactionID, fmt.Errorf(msgCoverSyncFailed, coverErr))
				return &result
			}
		}
		if err := a.store.UpdateGameSync(game.ID, anchor, summary); err != nil {
			result := a.retryStorageMigration(transactionID, err)
			return &result
		}
	}
	if err := a.syncRemoteCatalog(); err != nil {
		result := a.retryStorageMigration(transactionID, err)
		return &result
	}
	return nil
}

func (a *App) buildStorageMigrationInventory(state core.AppState, source, target core.StorageAccount) ([]core.StorageMigrationItem, map[string]core.SyncManifest, []core.Game, map[string]int, error) {
	items := make([]core.StorageMigrationItem, 0)
	seen := make(map[string]bool)
	manifests := make(map[string]core.SyncManifest)
	manifestVersions := make(map[string]int)
	games := append([]core.Game(nil), state.Games...)
	accountLookup := make(map[string]core.StorageAccount, len(state.Accounts))
	for _, account := range state.Accounts {
		accountLookup[account.ID] = account
	}
	sourceCatalog, err := a.catalogStoreFor(source)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	for gameIndex := range games {
		sourceGame := state.Games[gameIndex]
		game := &games[gameIndex]
		if game.ManagementDisabled {
			continue
		}
		sourceObjectAccountID := strings.TrimSpace(sourceGame.StorageAccountID)
		if sourceObjectAccountID == "" {
			return nil, nil, nil, nil, fmt.Errorf("游戏 %s 的存档存储路由不可用: %w", game.Name, errors.New(msgAccountIDNotFound))
		}
		if _, ok := accountLookup[sourceObjectAccountID]; !ok {
			return nil, nil, nil, nil, fmt.Errorf("游戏 %s 的存档存储路由不可用: %w", game.Name, errors.New(msgAccountIDNotFound))
		}
		useLocalManifest := game.Sync.Enabled && strings.TrimSpace(game.SavePath) != ""
		if useLocalManifest {
			manifest, err := core.BuildLocalManifest(game.SavePath, game.Sync.IncludePatterns, game.Sync.ExcludePatterns)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("build migration manifest for %s: %w", game.Name, err)
			}
			manifests[game.ID] = manifest
			for _, file := range manifest.Files {
				item := core.StorageMigrationItem{
					Kind:      "save",
					GameID:    game.ID,
					LocalPath: filepath.Join(game.SavePath, filepath.FromSlash(file.Path)),
					TargetKey: fmt.Sprintf("games/%s/objects/%s", game.ID, file.SHA256),
					SHA256:    file.SHA256,
					Size:      file.Size,
					Status:    core.MigrationItemPending,
				}
				appendMigrationItem(&items, seen, item)
			}
		}
		remoteManifest, err := sourceCatalog.LoadRemoteManifest(a.syncContext(), game.ID)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		manifestVersions[game.ID] = remoteManifest.Version
		if !useLocalManifest && len(remoteManifest.Manifest.Files) > 0 {
			manifests[game.ID] = remoteManifest.Manifest
			for _, file := range remoteManifest.Manifest.Files {
				appendMigrationItem(&items, seen, core.StorageMigrationItem{
					Kind:            "save",
					GameID:          game.ID,
					SourceAccountID: sourceObjectAccountID,
					SourceKey:       fmt.Sprintf("games/%s/objects/%s", game.ID, file.SHA256),
					TargetKey:       fmt.Sprintf("games/%s/objects/%s", game.ID, file.SHA256),
					SHA256:          file.SHA256,
					Size:            file.Size,
					Status:          core.MigrationItemPending,
				})
			}
		}

		if err := a.addCoverMigrationItem(sourceGame, game, target.ID, accountLookup, &items, seen); err != nil {
			return nil, nil, nil, nil, err
		}
		for recordIndex := range sourceGame.BackupRegistry {
			sourceRecord := sourceGame.BackupRegistry[recordIndex]
			targetRecord := &game.BackupRegistry[recordIndex]
			if sourceRecord.DeletedAt != nil || sourceRecord.PendingDelete || sourceRecord.Status == core.BackupStatusPendingDelete || sourceRecord.Status == core.BackupStatusDeleteFailed {
				continue
			}
			sourceRecord.ObjectKey = core.BackupObjectKeyForRecord(game.ID, sourceRecord)
			localPath := core.ExistingBackupLocalPathForRecord(a.store.DataDir(), game.ID, sourceRecord)
			item, err := a.migrationItemForLocalOrRemote("backup", game.ID, localPath, sourceRecord.AccountID, sourceRecord.ObjectKey, sourceRecord.ObjectKey, sourceRecord.SHA256, accountLookup)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("inventory backup %s: %w", core.BackupRecordID(sourceRecord), err)
			}
			appendMigrationItem(&items, seen, item)
			targetRecord.ObjectKey = sourceRecord.ObjectKey
			targetRecord.AccountID = target.ID
		}
		game.StorageAccountID = target.ID
		game.BackupStorageAccountID = target.ID
		if game.AutoBackupAccountID != "" {
			game.AutoBackupAccountID = target.ID
		}
	}
	return items, manifests, games, manifestVersions, nil
}

func (a *App) addCoverMigrationItem(sourceGame core.Game, targetGame *core.Game, targetAccountID string, accountLookup map[string]core.StorageAccount, items *[]core.StorageMigrationItem, seen map[string]bool) error {
	if targetGame == nil {
		return nil
	}
	sourceAccountID, sourceKey := coverCloudLocation(sourceGame)
	localPath := a.locateCoverCache(sourceGame)
	if localPath == "" && strings.TrimSpace(sourceGame.CoverLocalPath) != "" {
		if info, err := os.Stat(sourceGame.CoverLocalPath); err == nil && !info.IsDir() {
			localPath = sourceGame.CoverLocalPath
		}
	}
	if localPath == "" && sourceKey == "" {
		return nil
	}

	ext := filepath.Ext(sourceKey)
	if ext == "" {
		ext = filepath.Ext(localPath)
	}
	item, err := a.migrationItemForLocalOrRemote("cover", sourceGame.ID, localPath, sourceAccountID, sourceKey, sourceKey, "", accountLookup)
	if err != nil {
		return fmt.Errorf("inventory cover for %s: %w", sourceGame.Name, err)
	}
	item.TargetKey = fmt.Sprintf("covers/%s/%s%s", strings.TrimSpace(sourceGame.ID), strings.ToLower(item.SHA256), sanitizeCoverExtension(ext))
	appendMigrationItem(items, seen, item)
	targetGame.CoverCloudAccountID = targetAccountID
	targetGame.CoverCloudKey = item.TargetKey
	return nil
}

func (a *App) migrationItemForLocalOrRemote(kind, gameID, localPath, sourceAccountID, sourceKey, targetKey, expectedSHA string, accountLookup map[string]core.StorageAccount) (core.StorageMigrationItem, error) {
	item := core.StorageMigrationItem{
		Kind: kind, GameID: gameID, SourceAccountID: strings.TrimSpace(sourceAccountID),
		SourceKey: strings.TrimSpace(sourceKey), TargetKey: targetKey, Status: core.MigrationItemPending,
		SHA256: strings.ToLower(strings.TrimSpace(expectedSHA)),
	}
	if info, err := os.Stat(localPath); err == nil && !info.IsDir() {
		hash, hashErr := sha256FileHex(localPath)
		if hashErr == nil && (strings.TrimSpace(expectedSHA) == "" || strings.EqualFold(hash, expectedSHA)) {
			item.LocalPath = localPath
			item.SHA256 = hash
			item.Size = info.Size()
			return item, nil
		}
	}
	account, ok := accountLookup[strings.TrimSpace(sourceAccountID)]
	if !ok {
		if kind == "backup" {
			item.Status = core.MigrationItemUnavailable
			item.UnavailableReason = "源 WebDAV 连接已不存在"
			return item, nil
		}
		return core.StorageMigrationItem{}, errors.New("source storage account is unavailable")
	}
	objects, err := a.objectStoreFor(a.syncContext(), account)
	if err != nil {
		if kind == "backup" {
			item.Status = core.MigrationItemUnavailable
			item.UnavailableReason = fmt.Sprintf("源 WebDAV 连接不可用: %v", err)
			return item, nil
		}
		return core.StorageMigrationItem{}, err
	}
	item.SourceAccountID = account.ID
	if item.SourceKey == "" {
		return core.StorageMigrationItem{}, errors.New("source object key is empty")
	}
	if kind == "backup" || item.SHA256 == "" {
		migration := a.store.Snapshot().StorageMigration
		if migration == nil {
			return core.StorageMigrationItem{}, core.ErrNoStorageMigration
		}
		tempDir, pathErr := a.storageMigrationLocalPath(migration.TransactionID, "inventory")
		if pathErr != nil {
			return core.StorageMigrationItem{}, pathErr
		}
		if err := os.MkdirAll(tempDir, 0o755); err != nil {
			return core.StorageMigrationItem{}, err
		}
		temp, err := os.CreateTemp(tempDir, "migration-inventory-*")
		if err != nil {
			return core.StorageMigrationItem{}, err
		}
		tempPath := temp.Name()
		_ = temp.Close()
		if err := objects.DownloadObjectToFile(a.syncContext(), item.SourceKey, tempPath); err != nil {
			_ = os.Remove(tempPath)
			if kind == "backup" {
				item.Status = core.MigrationItemUnavailable
				item.UnavailableReason = fmt.Sprintf("无法读取源备份: %v", err)
				return item, nil
			}
			return core.StorageMigrationItem{}, err
		}
		hash, err := sha256FileHex(tempPath)
		if err != nil {
			_ = os.Remove(tempPath)
			if kind == "backup" {
				item.Status = core.MigrationItemUnavailable
				item.UnavailableReason = fmt.Sprintf("无法校验源备份: %v", err)
				return item, nil
			}
			return core.StorageMigrationItem{}, err
		}
		if item.SHA256 != "" && !strings.EqualFold(item.SHA256, hash) {
			_ = os.Remove(tempPath)
			if kind == "backup" {
				item.Status = core.MigrationItemUnavailable
				item.UnavailableReason = "源备份校验失败"
				return item, nil
			}
			return core.StorageMigrationItem{}, errors.New("source object hash mismatch")
		}
		info, err := os.Stat(tempPath)
		if err != nil {
			_ = os.Remove(tempPath)
			if kind == "backup" {
				item.Status = core.MigrationItemUnavailable
				item.UnavailableReason = fmt.Sprintf("无法读取源备份大小: %v", err)
				return item, nil
			}
			return core.StorageMigrationItem{}, err
		}
		item.LocalPath = tempPath
		item.SHA256 = hash
		item.Size = info.Size()
	}
	return item, nil
}

func appendMigrationItem(items *[]core.StorageMigrationItem, seen map[string]bool, item core.StorageMigrationItem) {
	identity := item.Kind + ":" + item.GameID + ":" + item.TargetKey
	if seen[identity] {
		return
	}
	seen[identity] = true
	*items = append(*items, item)
}

func preserveVerifiedMigrationItems(previous, current []core.StorageMigrationItem) []core.StorageMigrationItem {
	verified := make(map[string]core.StorageMigrationItem, len(previous))
	for _, item := range previous {
		if item.Status == core.MigrationItemVerified {
			verified[item.Kind+":"+item.GameID+":"+item.TargetKey] = item
		}
	}
	for index := range current {
		identity := current[index].Kind + ":" + current[index].GameID + ":" + current[index].TargetKey
		if old, ok := verified[identity]; ok && strings.EqualFold(old.SHA256, current[index].SHA256) && old.Size == current[index].Size {
			current[index].Status = core.MigrationItemVerified
			current[index].LastError = ""
		}
	}
	return current
}

func (a *App) copyStorageMigrationItems(migration core.StorageMigrationState, source, target core.StorageAccount) error {
	targetObjects, err := a.objectStoreFor(a.syncContext(), target)
	if err != nil {
		return err
	}
	stores := map[string]core.ObjectStore{}
	tempDir, err := a.storageMigrationLocalPath(migration.TransactionID, "temp")
	if err != nil {
		return err
	}
	for index, item := range migration.Items {
		if item.Status == core.MigrationItemVerified || item.Status == core.MigrationItemUnavailable || item.Discarded {
			continue
		}
		a.emitStorageSwitchProgress("copy", fmt.Sprintf("正在迁移 %s (%d/%d)...", item.Kind, index+1, len(migration.Items)), index+1, len(migration.Items))
		var sourceObjects core.ObjectStore
		if item.LocalPath == "" {
			sourceObjects = stores[item.SourceAccountID]
			if sourceObjects == nil {
				account, findErr := findAccount(a.store.Snapshot(), item.SourceAccountID)
				if findErr != nil {
					return findErr
				}
				sourceObjects, err = a.objectStoreFor(a.syncContext(), account)
				if err != nil {
					return err
				}
				stores[item.SourceAccountID] = sourceObjects
			}
		}
		if err := core.CopyMigrationObject(a.syncContext(), sourceObjects, targetObjects, item, tempDir); err != nil {
			item.Status = core.MigrationItemPending
			item.LastError = err.Error()
			_ = a.store.UpdateStorageMigrationItem(migration.TransactionID, item)
			return err
		}
		item.Status = core.MigrationItemVerified
		item.LastError = ""
		if err := a.store.UpdateStorageMigrationItem(migration.TransactionID, item); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) storageMigrationLocalPath(transactionID string, children ...string) (string, error) {
	if a.store == nil {
		return "", errors.New("store is not ready")
	}
	segments := make([]string, 0, len(children)+1)
	segments = append(segments, transactionID)
	segments = append(segments, children...)
	return core.SafeLocalChildPath(filepath.Join(a.store.DataDir(), "migrations"), segments...)
}

func (a *App) publishPreparedTarget(migration core.StorageMigrationState, target core.StorageAccount, games []core.Game, manifests map[string]core.SyncManifest) error {
	targetCatalog, err := a.catalogStoreFor(target)
	if err != nil {
		return err
	}
	if !migration.TargetBaselineCaptured {
		remoteTarget, _, loadErr := targetCatalog.LoadRemoteCatalog(a.syncContext())
		if loadErr != nil {
			return loadErr
		}
		revision, versions, tokens, handoff, baselineErr := captureTargetMigrationBaseline(a.syncContext(), targetCatalog, remoteTarget)
		if baselineErr != nil {
			return baselineErr
		}
		migration.TargetRevision = revision
		migration.TargetManifestVersion = versions
		migration.TargetManifestTokens = tokens
		migration.TargetHandoff = handoff
		migration.TargetBaselineCaptured = true
	}
	if err := revalidateTargetMigrationBaseline(a.syncContext(), targetCatalog, migration); err != nil {
		return err
	}
	prepared := storageMigrationHandoff(migration, a.store.Snapshot().Device.ID, core.StorageHandoffPrepared)
	catalog := a.migrationRemoteCatalog(target, games, prepared)
	credentials, err := prepareCatalogCredentialsForSave(a.syncContext(), targetCatalog, catalog, a.recoveryPassword)
	if err != nil {
		return err
	}
	for _, game := range games {
		manifest, ok := manifests[game.ID]
		if !ok {
			continue
		}
		expectedVersion := migration.TargetManifestVersion[game.ID]
		manifest.Version = expectedVersion + 1
		record := core.RemoteManifestRecord{GameID: game.ID, Version: manifest.Version, Manifest: manifest, UpdatedAt: time.Now(), UpdatedByDevice: a.store.Snapshot().Device.ID}
		if err := targetCatalog.SaveRemoteManifestIfVersion(a.syncContext(), record, expectedVersion); err != nil {
			return err
		}
	}

	publisher, ok := targetCatalog.(core.PreparedStorageCatalogPublisher)
	if !ok {
		return errors.New("target storage does not support prepared catalog publication")
	}
	publishedRevision, err := publisher.SavePreparedRemoteCatalogIfRevision(a.syncContext(), catalog, credentials, a.store.Snapshot().Device, migration.TargetRevision)
	if err != nil {
		return err
	}
	current, err := targetCatalog.LoadStorageHandoff(a.syncContext())
	if err != nil {
		return err
	}
	if current.State != core.StorageHandoffPrepared || !storageHandoffMatches(current, prepared) {
		return core.ErrStorageHandoffChanged
	}
	readBack, _, err := targetCatalog.LoadRemoteCatalog(a.syncContext())
	if err != nil {
		return err
	}
	if err := verifyPreparedMigrationTarget(readBack, prepared, target.ID, games); err != nil {
		if clearErr := targetCatalog.ClearPreparedStorageHandoff(a.syncContext(), prepared, migration.TargetHandoff); clearErr != nil {
			return errors.Join(err, clearErr)
		}
		return err
	}
	versions, tokens, err := verifyPublishedMigrationManifests(a.syncContext(), targetCatalog, migration, manifests)
	if err != nil {
		if clearErr := targetCatalog.ClearPreparedStorageHandoff(a.syncContext(), prepared, migration.TargetHandoff); clearErr != nil {
			return errors.Join(err, clearErr)
		}
		return err
	}
	if err := a.persistPreparedMigrationTargetBaseline(migration.TransactionID, publishedRevision, versions, tokens); err != nil && !errors.Is(err, core.ErrNoStorageMigration) {
		return err
	}
	return nil
}

func (a *App) recoverPreparedMigrationTarget(migration core.StorageMigrationState, source, target core.StorageAccount) (bool, error) {
	targetCatalog, err := a.catalogStoreFor(target)
	if err != nil {
		return false, err
	}
	current, err := targetCatalog.LoadStorageHandoff(a.syncContext())
	if err != nil {
		return false, err
	}
	prepared := storageMigrationHandoff(migration, a.store.Snapshot().Device.ID, core.StorageHandoffPrepared)
	if current.State != core.StorageHandoffPrepared || !storageHandoffMatches(current, prepared) {
		return false, nil
	}
	readBack, _, err := targetCatalog.LoadRemoteCatalog(a.syncContext())
	if err != nil {
		return false, err
	}
	if err := verifyPreparedMigrationTarget(readBack, prepared, target.ID, migration.TargetGames); err != nil {
		return false, err
	}
	if migration.TargetRevision == readBack.Revision {
		if err := a.revalidatePreparedMigrationTarget(migration, target, targetCatalog); err != nil {
			return false, err
		}
	} else {
		if err := a.revalidateMigrationSource(migration, source); err != nil {
			return false, err
		}
		manifests, err := a.rebuildPreparedMigrationManifests(migration, source)
		if err != nil {
			return false, err
		}
		versions, tokens, err := verifyPublishedMigrationManifests(a.syncContext(), targetCatalog, migration, manifests)
		if err != nil {
			return false, err
		}
		if err := a.persistPreparedMigrationTargetBaseline(migration.TransactionID, readBack.Revision, versions, tokens); err != nil {
			return false, err
		}
	}
	if err := a.store.MarkStorageMigrationPhase(migration.TransactionID, core.MigrationPhaseTargetReady); err != nil {
		return false, err
	}
	return true, nil
}

func (a *App) persistPreparedMigrationTargetBaseline(transactionID string, revision int64, versions map[string]int, tokens map[string]string) error {
	state := a.store.Snapshot()
	if state.StorageMigration == nil || state.StorageMigration.TransactionID != transactionID {
		return core.ErrNoStorageMigration
	}
	updated := *state.StorageMigration
	updated.TargetRevision = revision
	updated.TargetManifestVersion = versions
	updated.TargetManifestTokens = tokens
	return a.store.BeginStorageMigration(updated)
}

func (a *App) rebuildPreparedMigrationManifests(migration core.StorageMigrationState, source core.StorageAccount) (map[string]core.SyncManifest, error) {
	sourceCatalog, err := a.catalogStoreFor(source)
	if err != nil {
		return nil, err
	}
	manifests := make(map[string]core.SyncManifest)
	for _, game := range migration.TargetGames {
		if game.ManagementDisabled {
			continue
		}
		if game.Sync.Enabled && strings.TrimSpace(game.SavePath) != "" {
			manifest, err := core.BuildLocalManifest(game.SavePath, game.Sync.IncludePatterns, game.Sync.ExcludePatterns)
			if err != nil {
				return nil, err
			}
			if expected := migration.LocalManifestHash[game.ID]; expected == "" || manifest.Hash != expected {
				return nil, core.ErrRemoteManifestChanged
			}
			manifests[game.ID] = manifest
			continue
		}
		record, err := sourceCatalog.LoadRemoteManifest(a.syncContext(), game.ID)
		if err != nil {
			return nil, err
		}
		if record.Version != migration.SourceManifestVersion[game.ID] {
			return nil, core.ErrRemoteManifestChanged
		}
		if len(record.Manifest.Files) > 0 {
			manifests[game.ID] = record.Manifest
		}
	}
	return manifests, nil
}

func verifyPublishedMigrationManifests(ctx context.Context, targetCatalog core.CatalogStore, migration core.StorageMigrationState, manifests map[string]core.SyncManifest) (map[string]int, map[string]string, error) {
	versions, tokens, err := loadTargetManifestBaseline(ctx, targetCatalog)
	if err != nil {
		return nil, nil, err
	}
	expectedVersions := cloneIntMap(migration.TargetManifestVersion)
	if expectedVersions == nil {
		expectedVersions = make(map[string]int)
	}
	for gameID, expectedManifest := range manifests {
		expectedVersion := migration.TargetManifestVersion[gameID] + 1
		expectedVersions[gameID] = expectedVersion
		record, err := targetCatalog.LoadRemoteManifest(ctx, gameID)
		if err != nil {
			return nil, nil, err
		}
		if record.Version != expectedVersion || !migrationManifestMatches(record.Manifest, expectedManifest) {
			return nil, nil, core.ErrRemoteManifestChanged
		}
	}
	if !equalIntMap(versions, expectedVersions) {
		return nil, nil, core.ErrRemoteManifestChanged
	}
	for gameID, token := range migration.TargetManifestTokens {
		if _, published := manifests[gameID]; !published && tokens[gameID] != token {
			return nil, nil, core.ErrRemoteManifestChanged
		}
	}
	return versions, tokens, nil
}

func migrationManifestMatches(actual, expected core.SyncManifest) bool {
	if actual.Hash != expected.Hash || actual.TotalBytes != expected.TotalBytes || len(actual.Files) != len(expected.Files) {
		return false
	}
	for index := range actual.Files {
		left, right := actual.Files[index], expected.Files[index]
		if left.Path != right.Path || left.Size != right.Size || !strings.EqualFold(left.SHA256, right.SHA256) {
			return false
		}
	}
	return true
}

func (a *App) revalidatePreparedMigrationTarget(migration core.StorageMigrationState, target core.StorageAccount, targetCatalog core.CatalogStore) error {
	readBack, _, err := targetCatalog.LoadRemoteCatalog(a.syncContext())
	if err != nil {
		return err
	}
	prepared := storageMigrationHandoff(migration, a.store.Snapshot().Device.ID, core.StorageHandoffPrepared)
	if readBack.Revision != migration.TargetRevision {
		return core.ErrRemoteCatalogChanged
	}
	if err := verifyPreparedMigrationTarget(readBack, prepared, target.ID, migration.TargetGames); err != nil {
		return err
	}
	versions, tokens, err := loadTargetManifestBaseline(a.syncContext(), targetCatalog)
	if err != nil {
		return err
	}
	if !equalIntMap(versions, migration.TargetManifestVersion) || !equalStringMap(tokens, migration.TargetManifestTokens) {
		return core.ErrRemoteManifestChanged
	}
	return nil
}

func verifyPreparedMigrationTarget(readBack core.RemoteCatalog, prepared core.StorageHandoff, targetAccountID string, games []core.Game) error {
	if readBack.Handoff == nil || readBack.Handoff.State != core.StorageHandoffPrepared ||
		!storageHandoffMatches(*readBack.Handoff, prepared) || readBack.StorageGeneration != prepared.Generation {
		return errors.New("target storage did not retain the prepared handoff")
	}
	expectedManagedGames := make(map[string]bool, len(games))
	for _, game := range games {
		if !game.ManagementDisabled {
			expectedManagedGames[game.ID] = true
		}
	}
	seenManagedGames := make(map[string]bool, len(expectedManagedGames))
	for _, game := range readBack.Games {
		if game.ManagementDisabled {
			continue
		}
		if !expectedManagedGames[game.ID] {
			return fmt.Errorf("target catalog contains unexpected managed game %s", game.ID)
		}
		if game.StorageAccountID != targetAccountID || (game.CoverCloudKey != "" && game.CoverCloudAccountID != targetAccountID) {
			return fmt.Errorf("target catalog route verification failed for game %s", game.ID)
		}
		seenManagedGames[game.ID] = true
	}
	for gameID := range expectedManagedGames {
		if !seenManagedGames[gameID] {
			return fmt.Errorf("target catalog is missing managed game %s", gameID)
		}
	}
	return nil
}

func (a *App) migrationRemoteCatalog(target core.StorageAccount, games []core.Game, handoff core.StorageHandoff) core.RemoteCatalog {
	state := a.store.Snapshot()
	now := time.Now()
	accounts := make([]core.StorageAccount, 0, len(state.Accounts))
	for _, account := range state.Accounts {
		if accountRetiredByTombstone(state, account) {
			continue
		}
		account.IsPrimary = account.ID == target.ID
		account.Enabled = account.ID == target.ID
		account.CatalogUpdatedAt = now
		if account.ID == target.ID {
			account = target
			account.IsPrimary = true
			account.Enabled = true
			account.CatalogUpdatedAt = now
		}
		accounts = append(accounts, account)
	}
	for index := range games {
		games[index].CatalogUpdatedAt = now
		games[index].StorageUpdatedAt = now
	}
	handoffCopy := handoff
	return core.RemoteCatalog{
		Accounts:          accounts,
		Games:             games,
		Preferences:       remoteCatalogPreferences(state.Preferences),
		Tombstones:        activeCatalogTombstones(state),
		StorageGeneration: handoff.Generation,
		Handoff:           &handoffCopy,
	}
}

func (a *App) revalidateMigrationSource(migration core.StorageMigrationState, source core.StorageAccount) error {
	revision, err := a.loadCatalogRevision(source)
	if err != nil {
		return err
	}
	if revision != migration.SourceRevision {
		return errors.New("源存储目录在迁移期间已变化，请重试以合并最新数据")
	}
	catalog, err := a.catalogStoreFor(source)
	if err != nil {
		return err
	}
	state := a.store.Snapshot()
	for gameID, expectedVersion := range migration.SourceManifestVersion {
		record, err := catalog.LoadRemoteManifest(a.syncContext(), gameID)
		if err != nil {
			return err
		}
		if record.Version != expectedVersion {
			return fmt.Errorf("源存储中的游戏 %s 在迁移期间已变化", gameID)
		}
		if gameDeletionIsDurable(state, gameID) {
			return fmt.Errorf("游戏 %s 已在迁移期间删除，必须重建目标目录", gameID)
		}
		if expectedHash := migration.LocalManifestHash[gameID]; expectedHash != "" {
			game, findErr := findGame(state, gameID)
			if findErr != nil {
				return findErr
			}
			manifest, buildErr := core.BuildLocalManifest(game.SavePath, game.Sync.IncludePatterns, game.Sync.ExcludePatterns)
			if buildErr != nil || manifest.Hash != expectedHash {
				return fmt.Errorf("游戏 %s 的本地存档在迁移期间已变化", game.Name)
			}
		}
	}
	return nil
}

func gameDeletionIsDurable(state core.AppState, gameID string) bool {
	gameID = strings.TrimSpace(gameID)
	if _, ok := state.Tombstones.Games[gameID]; ok {
		return true
	}
	_, ok := findPendingGameCleanup(state, gameID)
	return ok
}

func (a *App) loadCatalogRevision(account core.StorageAccount) (int64, error) {
	catalog, err := a.catalogStoreFor(account)
	if err != nil {
		return 0, err
	}
	return catalog.LoadCatalogRevision(a.syncContext())
}

func storageMigrationHandoff(migration core.StorageMigrationState, deviceID, state string) core.StorageHandoff {
	handoff := core.StorageHandoff{
		TransactionID:      migration.TransactionID,
		SourceAccountID:    migration.SourceAccountID,
		TargetAccountID:    migration.TargetAccountID,
		InitiatingDeviceID: strings.TrimSpace(deviceID),
		State:              state,
		Generation:         migration.Generation,
	}
	if state == core.StorageHandoffCommitted {
		handoff.CommittedAt = time.Now()
	}
	return handoff
}

func storageHandoffMatches(left, right core.StorageHandoff) bool {
	return strings.TrimSpace(left.TransactionID) == strings.TrimSpace(right.TransactionID) &&
		strings.TrimSpace(left.SourceAccountID) == strings.TrimSpace(right.SourceAccountID) &&
		strings.TrimSpace(left.TargetAccountID) == strings.TrimSpace(right.TargetAccountID) &&
		left.Generation == right.Generation
}

func remoteStorageHandoff(catalog core.RemoteCatalog) core.StorageHandoff {
	if catalog.Handoff == nil {
		return core.StorageHandoff{}
	}
	return *catalog.Handoff
}

func storageSourceBaselineMatches(state core.AppState, current core.StorageHandoff, remoteGeneration int64) bool {
	if state.StorageGeneration == 0 && remoteGeneration == 0 && strings.TrimSpace(current.TransactionID) == "" && current.Generation == 0 {
		return true
	}
	return state.LastStorageHandoff != nil && current.State == core.StorageHandoffCommitted &&
		remoteGeneration == state.StorageGeneration && current.Generation == state.StorageGeneration &&
		storageHandoffMatches(current, *state.LastStorageHandoff)
}

func nextStorageMigrationGeneration(current, sourceBaseline, targetBaseline int64) int64 {
	next := sourceBaseline + 1
	if candidate := targetBaseline + 1; candidate > next {
		next = candidate
	}
	if current > next {
		next = current
	}
	return next
}

func migratedGamesForTarget(games []core.Game, targetAccountID string) []core.Game {
	result := append([]core.Game(nil), games...)
	for gameIndex := range result {
		game := &result[gameIndex]
		if game.ManagementDisabled {
			continue
		}
		game.StorageAccountID = targetAccountID
		game.BackupStorageAccountID = targetAccountID
		if game.AutoBackupAccountID != "" {
			game.AutoBackupAccountID = targetAccountID
		}
		if game.CoverCloudKey != "" {
			game.CoverCloudAccountID = targetAccountID
		}
		for recordIndex := range game.BackupRegistry {
			record := &game.BackupRegistry[recordIndex]
			if record.DeletedAt == nil && !record.PendingDelete {
				record.AccountID = targetAccountID
				record.ObjectKey = core.BackupObjectKeyForRecord(game.ID, *record)
			}
		}
	}
	return result
}

func (a *App) synchronizeCommittedTarget(target core.StorageAccount) error {
	state := a.store.Snapshot()
	for _, game := range state.Games {
		if game.ManagementDisabled || !game.Sync.Enabled || strings.TrimSpace(game.SavePath) == "" {
			continue
		}
		gateway, err := a.storageGatewayFor(a.syncContext(), target, target)
		if err != nil {
			return err
		}
		unlock := a.lockGameSync(game.ID)
		latest, findErr := findGame(a.store.Snapshot(), game.ID)
		if findErr != nil || latest.ManagementDisabled {
			unlock()
			continue
		}
		game = latest
		summary, anchor, syncErr := a.engine.SyncGameWithGateway(a.syncContext(), state.Device, game, gateway, "local", func(message string) {
			a.emitSyncProgress(game.ID, message)
		})
		unlock()
		if syncErr != nil {
			return syncErr
		}
		if summary.Status == "success" {
			if err := a.syncGameCover(state, game); err != nil {
				return fmt.Errorf(msgCoverSyncFailed, err)
			}
		}
		if err := a.store.UpdateGameSync(game.ID, anchor, summary); err != nil {
			return err
		}
	}
	if err := a.syncRemoteCatalog(); err != nil {
		return err
	}
	a.requeuePendingBackupOperations()
	return nil
}
