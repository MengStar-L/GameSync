package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrNoStorageMigration        = errors.New("no storage migration is active")
	ErrStorageMigrationChanged   = errors.New("storage migration changed")
	ErrStorageMigrationCommitted = errors.New("storage migration is already committed")
)

func validateStorageHandoff(handoff StorageHandoff) error {
	handoff.TransactionID = strings.TrimSpace(handoff.TransactionID)
	handoff.SourceAccountID = strings.TrimSpace(handoff.SourceAccountID)
	handoff.TargetAccountID = strings.TrimSpace(handoff.TargetAccountID)
	if handoff.TransactionID == "" || handoff.SourceAccountID == "" || handoff.TargetAccountID == "" {
		return errors.New("storage handoff identifiers are incomplete")
	}
	if _, err := SafeLocalPathSegment(handoff.TransactionID, "storage handoff transaction ID"); err != nil {
		return err
	}
	if handoff.State != StorageHandoffPrepared && handoff.State != StorageHandoffCommitted {
		return errors.New("storage handoff state is invalid")
	}
	if handoff.Generation == 0 {
		return ErrStorageHandoffChanged
	}
	return nil
}

func storageHandoffIdentityMatches(left, right StorageHandoff) bool {
	return strings.TrimSpace(left.TransactionID) == strings.TrimSpace(right.TransactionID) &&
		strings.TrimSpace(left.SourceAccountID) == strings.TrimSpace(right.SourceAccountID) &&
		strings.TrimSpace(left.TargetAccountID) == strings.TrimSpace(right.TargetAccountID) &&
		left.Generation == right.Generation
}

func validateStorageHandoffUpdate(current *StorageHandoff, currentGeneration int64, next StorageHandoff, expectedGeneration int64) error {
	if err := validateStorageHandoff(next); err != nil {
		return err
	}
	if expectedGeneration < 0 || currentGeneration != expectedGeneration {
		return ErrStorageHandoffChanged
	}
	if current == nil {
		if next.Generation <= currentGeneration {
			return ErrStorageHandoffChanged
		}
		return nil
	}
	if err := validateStorageHandoff(*current); err != nil || current.Generation != currentGeneration {
		return ErrStorageHandoffChanged
	}

	sameIdentity := storageHandoffIdentityMatches(*current, next)
	switch current.State {
	case StorageHandoffPrepared:
		// Prepared is a transaction lock. Only that exact transaction may be
		// replayed or promoted to committed, regardless of generation.
		if !sameIdentity {
			return ErrStorageHandoffChanged
		}
		return nil
	case StorageHandoffCommitted:
		if sameIdentity {
			if next.State != StorageHandoffCommitted {
				return ErrStorageHandoffChanged
			}
			return nil
		}
		if strings.TrimSpace(current.TransactionID) == strings.TrimSpace(next.TransactionID) || next.Generation <= currentGeneration {
			return ErrStorageHandoffChanged
		}
		return nil
	default:
		return ErrStorageHandoffChanged
	}
}

func (s *Store) BeginStorageMigration(migration StorageMigrationState) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	migration.TransactionID = strings.TrimSpace(migration.TransactionID)
	migration.SourceAccountID = strings.TrimSpace(migration.SourceAccountID)
	migration.TargetAccountID = strings.TrimSpace(migration.TargetAccountID)
	if migration.TransactionID == "" || migration.SourceAccountID == "" || migration.TargetAccountID == "" {
		return errors.New("storage migration identifiers are incomplete")
	}
	if _, err := SafeLocalPathSegment(migration.TransactionID, "storage migration transaction ID"); err != nil {
		return err
	}
	if err := validateStateLocalPathIDs(AppState{StorageMigration: &migration}); err != nil {
		return err
	}
	if s.state.StorageMigration != nil && s.state.StorageMigration.TransactionID != migration.TransactionID {
		return ErrStorageMigrationChanged
	}
	if migration.Phase == "" {
		migration.Phase = MigrationPhaseCopying
	}
	if migration.Generation <= s.state.StorageGeneration {
		migration.Generation = s.state.StorageGeneration + 1
	}
	for index := range migration.Items {
		migration.Items[index] = normalizeStorageMigrationItem(migration.Items[index])
	}
	migration.UpdatedAt = time.Now()
	copy := migration
	s.state.StorageMigration = &copy
	return s.saveLocked()
}

func (s *Store) UpdateStorageMigrationItem(transactionID string, item StorageMigrationItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	migration, err := s.storageMigrationLocked(transactionID)
	if err != nil {
		return err
	}
	item = normalizeStorageMigrationItem(item)
	if item.GameID != "" {
		if err := ValidateGameID(item.GameID); err != nil {
			return err
		}
	}
	for index := range migration.Items {
		if storageMigrationItemID(migration.Items[index]) == storageMigrationItemID(item) {
			migration.Items[index] = item
			migration.UpdatedAt = time.Now()
			return s.saveLocked()
		}
	}
	migration.Items = append(migration.Items, item)
	migration.UpdatedAt = time.Now()
	return s.saveLocked()
}

func (s *Store) PauseStorageMigration(transactionID, gameID, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	migration, err := s.storageMigrationLocked(transactionID)
	if err != nil {
		return err
	}
	if migration.Phase == MigrationPhaseSourceCommitted || migration.Phase == MigrationPhaseLocalCommitted {
		return ErrStorageMigrationCommitted
	}
	gameID = strings.TrimSpace(gameID)
	if gameID != "" {
		if err := ValidateGameID(gameID); err != nil {
			return err
		}
	}
	migration.ConflictGameID = gameID
	migration.LastError = strings.TrimSpace(message)
	migration.UpdatedAt = time.Now()
	return s.saveLocked()
}

func (s *Store) MarkStorageMigrationPhase(transactionID, phase string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	migration, err := s.storageMigrationLocked(transactionID)
	if err != nil {
		return err
	}
	if !validMigrationTransition(migration.Phase, phase) {
		return fmt.Errorf("invalid storage migration transition %s -> %s", migration.Phase, phase)
	}
	migration.Phase = phase
	migration.ConflictGameID = ""
	migration.LastError = ""
	migration.UpdatedAt = time.Now()
	return s.saveLocked()
}

func (s *Store) UpdateStorageMigrationTargetRevision(transactionID string, revision int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	migration, err := s.storageMigrationLocked(transactionID)
	if err != nil {
		return err
	}
	migration.TargetRevision = revision
	migration.UpdatedAt = time.Now()
	return s.saveLocked()
}

func (s *Store) MarkStorageMigrationCancelPending(transactionID, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	migration, err := s.storageMigrationLocked(transactionID)
	if err != nil {
		return err
	}
	if migration.Phase == MigrationPhaseSourceCommitted || migration.Phase == MigrationPhaseLocalCommitted {
		return ErrStorageMigrationCommitted
	}
	if migration.Phase != MigrationPhaseCopying && migration.Phase != MigrationPhaseTargetReady && migration.Phase != MigrationPhaseCancelPending {
		return fmt.Errorf("storage migration is not prepared for target cleanup")
	}
	migration.Phase = MigrationPhaseCancelPending
	migration.LastError = strings.TrimSpace(message)
	migration.UpdatedAt = time.Now()
	return s.saveLocked()
}

func (s *Store) CancelStorageMigration(transactionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	migration, err := s.storageMigrationLocked(transactionID)
	if err != nil {
		return err
	}
	if migration.Phase == MigrationPhaseSourceCommitted || migration.Phase == MigrationPhaseLocalCommitted {
		return ErrStorageMigrationCommitted
	}
	s.state.StorageMigration = nil
	return s.saveLocked()
}

func (s *Store) FinishStorageMigration(transactionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	migration, err := s.storageMigrationLocked(transactionID)
	if err != nil {
		return err
	}
	if migration.Phase != MigrationPhaseLocalCommitted {
		return errors.New("storage migration is not locally committed")
	}
	s.state.StorageMigration = nil
	return s.saveLocked()
}

func (s *Store) CommitStorageMigration(transactionID string, target StorageAccount, games []Game, handoff StorageHandoff) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := validateGameIDs(games, "storage migration commit"); err != nil {
		return err
	}

	migration, err := s.storageMigrationLocked(transactionID)
	if err != nil {
		return err
	}
	if migration.Phase != MigrationPhaseSourceCommitted {
		return fmt.Errorf("storage migration is not source-committed")
	}
	expectedHandoff := StorageHandoff{
		TransactionID: migration.TransactionID, SourceAccountID: migration.SourceAccountID,
		TargetAccountID: migration.TargetAccountID, Generation: migration.Generation,
	}
	if handoff.State != StorageHandoffCommitted || !storageHandoffIdentityMatches(handoff, expectedHandoff) {
		return errors.New("storage handoff does not match migration")
	}
	if strings.TrimSpace(target.ID) != migration.TargetAccountID {
		return errors.New("storage migration target account changed")
	}

	now := time.Now()
	for index := range s.state.Accounts {
		if s.state.Accounts[index].ID == target.ID {
			continue
		}
		if s.state.Accounts[index].IsPrimary || s.state.Accounts[index].Enabled {
			s.state.Accounts[index].IsPrimary = false
			s.state.Accounts[index].Enabled = false
			s.state.Accounts[index].CatalogUpdatedAt = now
		}
	}
	target.IsPrimary = true
	target.Enabled = true
	target.CatalogUpdatedAt = now
	replaced := false
	for index := range s.state.Accounts {
		if s.state.Accounts[index].ID == target.ID {
			s.state.Accounts[index] = target
			replaced = true
			break
		}
	}
	if !replaced {
		s.state.Accounts = append(s.state.Accounts, target)
	}

	s.state.Games = s.gamesForStorageTransitionLocked(cloneState(AppState{Games: games}).Games, target.ID)
	for index := range s.state.Games {
		game := &s.state.Games[index]
		if game.ManagementDisabled {
			continue
		}
		game.StorageAccountID = target.ID
		game.BackupStorageAccountID = target.ID
		if strings.TrimSpace(game.AutoBackupAccountID) != "" {
			game.AutoBackupAccountID = target.ID
		}
		game.Anchor.StorageAccountID = target.ID
		game.StorageUpdatedAt = now
		normalizeGameCatalogTimestamps(game, now)
	}
	handoffCopy := handoff
	s.state.StorageGeneration = handoff.Generation
	s.state.LastStorageHandoff = &handoffCopy
	migration.Phase = MigrationPhaseLocalCommitted
	migration.UpdatedAt = now
	s.state.CatalogSync.Dirty = true
	s.state.CatalogSync.InitialPullCompleted = true
	s.state.CatalogSync.LastKnownRevision = migration.TargetRevision
	s.state.CatalogSync.LastQueuedAt = &now
	s.normalizeAccountsLocked()
	s.reorderAccountsLocked()
	s.assignAccountNamesLocked()
	return s.saveLocked()
}

func (s *Store) FollowStorageHandoff(target StorageAccount, games []Game, handoff StorageHandoff) error {
	return s.followStorageHandoff(target, games, handoff, -1)
}

func (s *Store) FollowStorageHandoffAtRevision(target StorageAccount, games []Game, handoff StorageHandoff, targetRevision int64) error {
	return s.followStorageHandoff(target, games, handoff, targetRevision)
}

func (s *Store) followStorageHandoff(target StorageAccount, games []Game, handoff StorageHandoff, targetRevision int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := validateGameIDs(games, "storage handoff"); err != nil {
		return err
	}

	if handoff.State != StorageHandoffCommitted || handoff.Generation <= s.state.StorageGeneration {
		return ErrStorageHandoffChanged
	}
	if strings.TrimSpace(target.ID) == "" || target.ID != handoff.TargetAccountID {
		return errors.New("storage handoff target account is invalid")
	}

	now := time.Now()
	for index := range s.state.Accounts {
		if s.state.Accounts[index].ID == target.ID {
			continue
		}
		if s.state.Accounts[index].IsPrimary || s.state.Accounts[index].Enabled {
			s.state.Accounts[index].IsPrimary = false
			s.state.Accounts[index].Enabled = false
			s.state.Accounts[index].CatalogUpdatedAt = now
		}
	}
	target.IsPrimary = true
	target.Enabled = true
	target.CatalogUpdatedAt = now
	replaced := false
	for index := range s.state.Accounts {
		if s.state.Accounts[index].ID == target.ID {
			s.state.Accounts[index] = target
			replaced = true
			break
		}
	}
	if !replaced {
		s.state.Accounts = append(s.state.Accounts, target)
	}

	s.state.Games = s.gamesForStorageTransitionLocked(cloneState(AppState{Games: games}).Games, target.ID)
	for index := range s.state.Games {
		game := &s.state.Games[index]
		if game.ManagementDisabled {
			continue
		}
		game.StorageAccountID = target.ID
		game.BackupStorageAccountID = target.ID
		if strings.TrimSpace(game.AutoBackupAccountID) != "" {
			game.AutoBackupAccountID = target.ID
		}
		game.Anchor.StorageAccountID = target.ID
		game.StorageUpdatedAt = now
		normalizeGameCatalogTimestamps(game, now)
	}
	handoffCopy := handoff
	s.state.StorageGeneration = handoff.Generation
	s.state.LastStorageHandoff = &handoffCopy
	s.state.CatalogSync.Dirty = true
	s.state.CatalogSync.InitialPullCompleted = true
	if targetRevision >= 0 {
		s.state.CatalogSync.LastKnownRevision = targetRevision
	}
	s.state.CatalogSync.LastQueuedAt = &now
	s.normalizeAccountsLocked()
	s.reorderAccountsLocked()
	s.assignAccountNamesLocked()
	return s.saveLocked()
}

// gamesForStorageTransitionLocked keeps terminal local deletes stronger than a
// stale migration snapshot. A pending cleanup that targets the new account must
// also repeat every remote step there, even if it already completed on the old
// account.
func (s *Store) gamesForStorageTransitionLocked(games []Game, targetAccountID string) []Game {
	deletedGameIDs := make(map[string]bool, len(s.state.Tombstones.Games)+len(s.state.PendingGameCleanups))
	tombstonedGameIDs := make(map[string]bool, len(s.state.Tombstones.Games))
	incomingGameIDs := make(map[string]bool, len(games))
	for _, game := range games {
		incomingGameIDs[strings.TrimSpace(game.ID)] = true
	}
	for gameID := range s.state.Tombstones.Games {
		gameID = strings.TrimSpace(gameID)
		deletedGameIDs[gameID] = true
		tombstonedGameIDs[gameID] = true
	}

	targetAccountID = strings.TrimSpace(targetAccountID)
	for index := range s.state.PendingGameCleanups {
		cleanup := &s.state.PendingGameCleanups[index]
		gameID := strings.TrimSpace(cleanup.GameID)
		deletedGameIDs[gameID] = true
		if !incomingGameIDs[gameID] && !tombstonedGameIDs[gameID] {
			continue
		}
		cleanup.CatalogAccountID = targetAccountID
		cleanup.StorageAccountID = targetAccountID
		cleanup.CoverAccountID = targetAccountID
		cleanup.BackupAccountIDs = []string{targetAccountID}
		cleanup.TombstoneConfirmed = false
		cleanup.CatalogRecordsCleared = false
		cleanup.SaveObjectsCleared = false
		cleanup.CoverObjectsCleared = false
		cleanup.BackupObjectsCleared = map[string]bool{}
	}

	filtered := make([]Game, 0, len(games))
	for _, game := range games {
		if deletedGameIDs[strings.TrimSpace(game.ID)] {
			continue
		}
		filtered = append(filtered, game)
	}
	return filtered
}

func (s *Store) storageMigrationLocked(transactionID string) (*StorageMigrationState, error) {
	if s.state.StorageMigration == nil {
		return nil, ErrNoStorageMigration
	}
	transactionID = strings.TrimSpace(transactionID)
	if _, err := SafeLocalPathSegment(transactionID, "storage migration transaction ID"); err != nil {
		return nil, err
	}
	if s.state.StorageMigration.TransactionID != transactionID {
		return nil, ErrStorageMigrationChanged
	}
	return s.state.StorageMigration, nil
}

func validMigrationTransition(current, next string) bool {
	if current == next {
		return true
	}
	switch current {
	case MigrationPhaseCopying:
		return next == MigrationPhaseTargetReady
	case MigrationPhaseTargetReady:
		return next == MigrationPhaseSourceCommitted
	case MigrationPhaseCancelPending:
		return next == MigrationPhaseSourceCommitted
	case MigrationPhaseSourceCommitted:
		return next == MigrationPhaseLocalCommitted
	default:
		return false
	}
}

func normalizeStorageMigrationItem(item StorageMigrationItem) StorageMigrationItem {
	item.Kind = strings.TrimSpace(item.Kind)
	item.GameID = strings.TrimSpace(item.GameID)
	item.SourceAccountID = strings.TrimSpace(item.SourceAccountID)
	item.SourceKey = strings.TrimSpace(item.SourceKey)
	item.LocalPath = strings.TrimSpace(item.LocalPath)
	item.TargetKey = strings.TrimSpace(item.TargetKey)
	item.SHA256 = strings.ToLower(strings.TrimSpace(item.SHA256))
	item.Status = strings.TrimSpace(item.Status)
	item.LastError = strings.TrimSpace(item.LastError)
	item.UnavailableReason = strings.TrimSpace(item.UnavailableReason)
	if item.Status == "" {
		item.Status = MigrationItemPending
	}
	return item
}

func storageMigrationItemID(item StorageMigrationItem) string {
	return strings.TrimSpace(item.Kind) + ":" + strings.TrimSpace(item.GameID) + ":" + strings.TrimSpace(item.TargetKey)
}

func CopyMigrationObject(ctx context.Context, source ObjectStore, target ObjectStore, item StorageMigrationItem, tempDir string) error {
	item = normalizeStorageMigrationItem(item)
	if target == nil || item.TargetKey == "" || item.SHA256 == "" {
		return errors.New("migration object target or hash is incomplete")
	}
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return err
	}

	sourcePath := item.LocalPath
	if sourcePath == "" {
		if source == nil || item.SourceKey == "" {
			return errors.New("migration object source is incomplete")
		}
		temp, err := os.CreateTemp(tempDir, "migration-source-*")
		if err != nil {
			return err
		}
		sourcePath = temp.Name()
		_ = temp.Close()
		defer os.Remove(sourcePath)
		if err := source.DownloadObjectToFile(ctx, item.SourceKey, sourcePath); err != nil {
			return err
		}
	}
	if err := verifyMigrationFile(sourcePath, item); err != nil {
		return err
	}
	if err := target.PutObjectFromFile(ctx, item.TargetKey, sourcePath); err != nil {
		return err
	}

	verified, err := os.CreateTemp(tempDir, "migration-target-*")
	if err != nil {
		return err
	}
	verifiedPath := verified.Name()
	_ = verified.Close()
	defer os.Remove(verifiedPath)
	if err := target.DownloadObjectToFile(ctx, item.TargetKey, verifiedPath); err != nil {
		return err
	}
	if err := verifyMigrationFile(verifiedPath, item); err != nil {
		return fmt.Errorf("verify target migration object: %w", err)
	}
	return nil
}

func verifyMigrationFile(path string, item StorageMigrationItem) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if item.Size > 0 && info.Size() != item.Size {
		return fmt.Errorf("migration object size mismatch: got %d want %d", info.Size(), item.Size)
	}
	hash, err := sha256File(filepath.Clean(path))
	if err != nil {
		return err
	}
	if !strings.EqualFold(hash, item.SHA256) {
		return fmt.Errorf("migration object sha256 mismatch")
	}
	return nil
}
