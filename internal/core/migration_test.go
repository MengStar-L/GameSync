package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type memoryObjectStore struct {
	objects map[string][]byte
}

func newMemoryObjectStore() *memoryObjectStore {
	return &memoryObjectStore{objects: map[string][]byte{}}
}

func (m *memoryObjectStore) PutObjectFromFile(_ context.Context, key, path string) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	m.objects[key] = append([]byte(nil), content...)
	return nil
}

func (m *memoryObjectStore) DownloadObjectToFile(_ context.Context, key, path string) error {
	content, ok := m.objects[key]
	if !ok {
		return os.ErrNotExist
	}
	return os.WriteFile(path, content, 0o600)
}

func (m *memoryObjectStore) GetObjectBytes(_ context.Context, key string) ([]byte, error) {
	content, ok := m.objects[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), content...), nil
}

func (m *memoryObjectStore) DeleteObject(_ context.Context, key string) error {
	delete(m.objects, key)
	return nil
}

func (m *memoryObjectStore) ClearPrefix(_ context.Context, prefix string) error {
	for key := range m.objects {
		if strings.HasPrefix(key, prefix) {
			delete(m.objects, key)
		}
	}
	return nil
}

func (m *memoryObjectStore) ClearGameFiles(ctx context.Context, gameID string) error {
	return m.ClearPrefix(ctx, "games/"+gameID+"/")
}

func (m *memoryObjectStore) FetchAccountUsageBytes(context.Context) (int64, error) { return 0, nil }
func (m *memoryObjectStore) ValidateObjectAccess(context.Context) error            { return nil }

func TestStorageMigrationPersistsAndCannotCancelAfterSourceCommit(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	migration := StorageMigrationState{
		TransactionID:   "tx-1",
		SourceAccountID: "source",
		TargetAccountID: "target",
		Items:           []StorageMigrationItem{{Kind: "cover", GameID: "g", TargetKey: "covers/g/hash.jpg", SHA256: "abc"}},
	}
	if err := store.BeginStorageMigration(migration); err != nil {
		t.Fatal(err)
	}
	item := migration.Items[0]
	item.Status = MigrationItemVerified
	if err := store.UpdateStorageMigrationItem("tx-1", item); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase("tx-1", MigrationPhaseTargetReady); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase("tx-1", MigrationPhaseSourceCommitted); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	state := reopened.Snapshot()
	if state.StorageMigration == nil || state.StorageMigration.Items[0].Status != MigrationItemVerified {
		t.Fatalf("migration state did not survive restart: %+v", state.StorageMigration)
	}
	if err := reopened.CancelStorageMigration("tx-1"); !errors.Is(err, ErrStorageMigrationCommitted) {
		t.Fatalf("cancel after commit error = %v", err)
	}
}

func TestCommitStorageMigrationSwitchesAtomically(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://source.example.test", WebdavUsername: "u", WebdavPassword: "p", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "u", WebdavPassword: "p",
	})
	if err != nil {
		t.Fatal(err)
	}
	game, err := store.UpsertGame(Game{Name: "Game", SavePath: t.TempDir(), StorageAccountID: source.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BeginStorageMigration(StorageMigrationState{TransactionID: "tx", SourceAccountID: source.ID, TargetAccountID: target.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase("tx", MigrationPhaseTargetReady); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase("tx", MigrationPhaseSourceCommitted); err != nil {
		t.Fatal(err)
	}
	handoff := StorageHandoff{TransactionID: "tx", SourceAccountID: source.ID, TargetAccountID: target.ID, State: StorageHandoffCommitted, Generation: 1}
	if err := store.CommitStorageMigration("tx", target, []Game{game}, handoff); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if state.StorageGeneration != 1 || state.Games[0].StorageAccountID != target.ID || state.Games[0].Anchor.StorageAccountID != target.ID {
		t.Fatalf("local migration commit was incomplete: %+v", state)
	}
	primary, ok := store.PrimaryAccount()
	if !ok || primary.ID != target.ID {
		t.Fatalf("primary account = %+v, %v", primary, ok)
	}
}

func TestCommitStorageMigrationRequiresExactHandoffIdentity(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*StorageHandoff)
	}{
		{name: "transaction", mutate: func(handoff *StorageHandoff) { handoff.TransactionID = "foreign-transaction" }},
		{name: "source", mutate: func(handoff *StorageHandoff) { handoff.SourceAccountID = "foreign-source" }},
		{name: "target", mutate: func(handoff *StorageHandoff) { handoff.TargetAccountID = "foreign-target" }},
		{name: "generation", mutate: func(handoff *StorageHandoff) { handoff.Generation++ }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			source, err := store.UpsertAccount(StorageAccount{
				WebdavURL: "https://source.example.test", WebdavUsername: "u", WebdavPassword: "p", Enabled: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			target, err := store.UpsertAccount(StorageAccount{
				WebdavURL: "https://target.example.test", WebdavUsername: "u", WebdavPassword: "p",
			})
			if err != nil {
				t.Fatal(err)
			}
			migration := StorageMigrationState{
				TransactionID: "exact-handoff", SourceAccountID: source.ID, TargetAccountID: target.ID, Generation: 4,
			}
			if err := store.BeginStorageMigration(migration); err != nil {
				t.Fatal(err)
			}
			if err := store.MarkStorageMigrationPhase(migration.TransactionID, MigrationPhaseTargetReady); err != nil {
				t.Fatal(err)
			}
			if err := store.MarkStorageMigrationPhase(migration.TransactionID, MigrationPhaseSourceCommitted); err != nil {
				t.Fatal(err)
			}
			handoff := StorageHandoff{
				TransactionID: migration.TransactionID, SourceAccountID: source.ID, TargetAccountID: target.ID,
				State: StorageHandoffCommitted, Generation: migration.Generation,
			}
			test.mutate(&handoff)
			if err := store.CommitStorageMigration(migration.TransactionID, target, nil, handoff); err == nil {
				t.Fatal("mismatched handoff was accepted")
			}
			primary, ok := store.PrimaryAccount()
			if !ok || primary.ID != source.ID || store.Snapshot().StorageGeneration != 0 {
				t.Fatalf("mismatched handoff changed local route: primary=%+v generation=%d", primary, store.Snapshot().StorageGeneration)
			}
		})
	}
}

func TestCommitStorageMigrationResetsCatalogRevisionToTarget(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(StorageAccount{WebdavURL: "https://source.example.test", WebdavUsername: "u", WebdavPassword: "p", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.UpsertAccount(StorageAccount{WebdavURL: "https://target.example.test", WebdavUsername: "u", WebdavPassword: "p"})
	if err != nil {
		t.Fatal(err)
	}
	store.state.CatalogSync.LastKnownRevision = 50
	migration := StorageMigrationState{TransactionID: "revision-switch", SourceAccountID: source.ID, TargetAccountID: target.ID, TargetRevision: 2}
	if err := store.BeginStorageMigration(migration); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase(migration.TransactionID, MigrationPhaseTargetReady); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase(migration.TransactionID, MigrationPhaseSourceCommitted); err != nil {
		t.Fatal(err)
	}
	handoff := StorageHandoff{TransactionID: migration.TransactionID, SourceAccountID: source.ID, TargetAccountID: target.ID, State: StorageHandoffCommitted, Generation: 1}
	if err := store.CommitStorageMigration(migration.TransactionID, target, nil, handoff); err != nil {
		t.Fatal(err)
	}
	if got := store.Snapshot().CatalogSync.LastKnownRevision; got != 2 {
		t.Fatalf("catalog revision = %d, want target revision 2", got)
	}
}

func TestCommitStorageMigrationPreservesDisabledGameRouting(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://source.example.test", WebdavUsername: "u", WebdavPassword: "p", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "u", WebdavPassword: "p",
	})
	if err != nil {
		t.Fatal(err)
	}
	active, err := store.UpsertGame(Game{Name: "Active", StorageAccountID: source.ID, BackupStorageAccountID: source.ID})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := store.UpsertGame(Game{
		Name: "Archived", ManagementDisabled: true, SteamAppID: "123",
		StorageAccountID: source.ID, BackupStorageAccountID: source.ID, AutoBackupAccountID: source.ID,
		CoverCloudAccountID: source.ID, CoverCloudKey: "covers/archived.jpg",
		Anchor:         SyncAnchor{StorageAccountID: source.ID},
		BackupRegistry: []BackupRecord{{Filename: "backup.zip", AccountID: source.ID, ObjectKey: "backups/backup.zip"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BeginStorageMigration(StorageMigrationState{TransactionID: "tx-disabled", SourceAccountID: source.ID, TargetAccountID: target.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase("tx-disabled", MigrationPhaseTargetReady); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase("tx-disabled", MigrationPhaseSourceCommitted); err != nil {
		t.Fatal(err)
	}
	handoff := StorageHandoff{TransactionID: "tx-disabled", SourceAccountID: source.ID, TargetAccountID: target.ID, State: StorageHandoffCommitted, Generation: 1}
	if err := store.CommitStorageMigration("tx-disabled", target, []Game{active, disabled}, handoff); err != nil {
		t.Fatal(err)
	}

	state := store.Snapshot()
	byName := map[string]Game{}
	for _, game := range state.Games {
		byName[game.Name] = game
	}
	if byName["Active"].StorageAccountID != target.ID {
		t.Fatalf("active game was not migrated: %+v", byName["Active"])
	}
	archived := byName["Archived"]
	if archived.StorageAccountID != source.ID || archived.BackupStorageAccountID != source.ID || archived.AutoBackupAccountID != source.ID || archived.CoverCloudAccountID != source.ID || archived.Anchor.StorageAccountID != source.ID || archived.BackupRegistry[0].AccountID != source.ID {
		t.Fatalf("disabled game routing changed during migration: %+v", archived)
	}
}

func TestCommitStorageMigrationDoesNotRestoreLocallyDeletedGames(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://source.example.test", WebdavUsername: "u", WebdavPassword: "p", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://target.example.test", WebdavUsername: "u", WebdavPassword: "p",
	})
	if err != nil {
		t.Fatal(err)
	}

	deletedAt := time.Now().UTC()
	store.state.Tombstones.Games["tombstoned"] = deletedAt
	store.state.PendingGameCleanups = append(store.state.PendingGameCleanups, PendingGameCleanup{
		GameID: "cleanup-pending", DeletedAt: deletedAt,
		CatalogAccountID: source.ID, StorageAccountID: source.ID, CoverAccountID: source.ID,
		BackupAccountIDs: []string{source.ID}, BackupObjectsCleared: map[string]bool{source.ID: true},
		TombstoneConfirmed: true, CatalogRecordsCleared: true, SaveObjectsCleared: true,
		CoverObjectsCleared: true, LocalArtifactsCleared: true,
	})
	staleGames := []Game{
		{ID: "active", Name: "Active", StorageAccountID: source.ID},
		{ID: "tombstoned", Name: "Deleted by tombstone", StorageAccountID: source.ID},
		{ID: "cleanup-pending", Name: "Deleted with pending cleanup", StorageAccountID: source.ID},
	}
	migration := StorageMigrationState{
		TransactionID: "tx-local-deletes", SourceAccountID: source.ID, TargetAccountID: target.ID,
	}
	if err := store.BeginStorageMigration(migration); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase(migration.TransactionID, MigrationPhaseTargetReady); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkStorageMigrationPhase(migration.TransactionID, MigrationPhaseSourceCommitted); err != nil {
		t.Fatal(err)
	}
	handoff := StorageHandoff{
		TransactionID: migration.TransactionID, SourceAccountID: source.ID, TargetAccountID: target.ID,
		State: StorageHandoffCommitted, Generation: 1,
	}
	if err := store.CommitStorageMigration(migration.TransactionID, target, staleGames, handoff); err != nil {
		t.Fatal(err)
	}

	state := store.Snapshot()
	if len(state.Games) != 1 || state.Games[0].ID != "active" {
		t.Fatalf("migration restored locally deleted games: %+v", state.Games)
	}
	if _, ok := state.Tombstones.Games["tombstoned"]; !ok || len(state.PendingGameCleanups) != 1 {
		t.Fatalf("migration changed local deletion barriers: tombstones=%+v cleanups=%+v", state.Tombstones.Games, state.PendingGameCleanups)
	}
	assertCleanupRetargeted(t, state.PendingGameCleanups[0], target.ID)
}

func TestFollowStorageHandoffPreservesDisabledGameRouting(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://source.example.test", WebdavUsername: "u", WebdavPassword: "p", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "u", WebdavPassword: "p",
	})
	if err != nil {
		t.Fatal(err)
	}
	active := Game{ID: "active", Name: "Active", StorageAccountID: source.ID, BackupStorageAccountID: source.ID}
	archived := Game{
		ID: "archived", Name: "Archived", ManagementDisabled: true,
		StorageAccountID: source.ID, BackupStorageAccountID: source.ID,
		Anchor: SyncAnchor{StorageAccountID: source.ID},
	}
	handoff := StorageHandoff{TransactionID: "tx-follow", SourceAccountID: source.ID, TargetAccountID: target.ID, State: StorageHandoffCommitted, Generation: 1}
	if err := store.FollowStorageHandoff(target, []Game{active, archived}, handoff); err != nil {
		t.Fatal(err)
	}

	state := store.Snapshot()
	byID := map[string]Game{}
	for _, game := range state.Games {
		byID[game.ID] = game
	}
	if byID[active.ID].StorageAccountID != target.ID {
		t.Fatalf("managed game did not follow handoff: %+v", byID[active.ID])
	}
	if byID[archived.ID].StorageAccountID != source.ID || byID[archived.ID].BackupStorageAccountID != source.ID || byID[archived.ID].Anchor.StorageAccountID != source.ID {
		t.Fatalf("management-disabled game followed object routing: %+v", byID[archived.ID])
	}
}

func TestFollowStorageHandoffDoesNotRestoreLocallyDeletedGames(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://source.example.test", WebdavUsername: "u", WebdavPassword: "p", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://target.example.test", WebdavUsername: "u", WebdavPassword: "p",
	})
	if err != nil {
		t.Fatal(err)
	}

	deletedAt := time.Now().UTC()
	store.state.Tombstones.Games["tombstoned"] = deletedAt
	store.state.PendingGameCleanups = append(store.state.PendingGameCleanups, PendingGameCleanup{
		GameID: "cleanup-pending", DeletedAt: deletedAt,
		CatalogAccountID: source.ID, StorageAccountID: source.ID, CoverAccountID: source.ID,
		BackupAccountIDs: []string{source.ID}, BackupObjectsCleared: map[string]bool{source.ID: true},
		TombstoneConfirmed: true, CatalogRecordsCleared: true, SaveObjectsCleared: true,
		CoverObjectsCleared: true, LocalArtifactsCleared: true,
	})
	staleGames := []Game{
		{ID: "active", Name: "Active", StorageAccountID: source.ID},
		{ID: "tombstoned", Name: "Deleted by tombstone", StorageAccountID: source.ID},
		{ID: "cleanup-pending", Name: "Deleted with pending cleanup", StorageAccountID: source.ID},
	}
	handoff := StorageHandoff{
		TransactionID: "tx-follow-local-deletes", SourceAccountID: source.ID, TargetAccountID: target.ID,
		State: StorageHandoffCommitted, Generation: 1,
	}
	if err := store.FollowStorageHandoff(target, staleGames, handoff); err != nil {
		t.Fatal(err)
	}

	state := store.Snapshot()
	if len(state.Games) != 1 || state.Games[0].ID != "active" {
		t.Fatalf("handoff restored locally deleted games: %+v", state.Games)
	}
	if _, ok := state.Tombstones.Games["tombstoned"]; !ok || len(state.PendingGameCleanups) != 1 {
		t.Fatalf("handoff changed local deletion barriers: tombstones=%+v cleanups=%+v", state.Tombstones.Games, state.PendingGameCleanups)
	}
	assertCleanupRetargeted(t, state.PendingGameCleanups[0], target.ID)
}

func assertCleanupRetargeted(t *testing.T, cleanup PendingGameCleanup, targetAccountID string) {
	t.Helper()
	if cleanup.CatalogAccountID != targetAccountID || cleanup.StorageAccountID != targetAccountID || cleanup.CoverAccountID != targetAccountID {
		t.Fatalf("cleanup routes were not moved to target %q: %+v", targetAccountID, cleanup)
	}
	if len(cleanup.BackupAccountIDs) != 1 || cleanup.BackupAccountIDs[0] != targetAccountID {
		t.Fatalf("cleanup backup routes were not moved to target %q: %+v", targetAccountID, cleanup.BackupAccountIDs)
	}
	if cleanup.TombstoneConfirmed || cleanup.CatalogRecordsCleared || cleanup.SaveObjectsCleared || cleanup.CoverObjectsCleared || len(cleanup.BackupObjectsCleared) != 0 {
		t.Fatalf("cleanup retained remote completion state after retarget: %+v", cleanup)
	}
	if !cleanup.LocalArtifactsCleared {
		t.Fatal("cleanup lost completed local-artifact state during retarget")
	}
}

func TestCopyMigrationObjectVerifiesTarget(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "source.bin")
	content := []byte("verified migration data")
	if err := os.WriteFile(sourcePath, content, 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := sha256File(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	target := newMemoryObjectStore()
	item := StorageMigrationItem{LocalPath: sourcePath, TargetKey: "objects/hash", SHA256: hash, Size: int64(len(content))}
	if err := CopyMigrationObject(context.Background(), nil, target, item, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if string(target.objects[item.TargetKey]) != string(content) {
		t.Fatalf("target content = %q", target.objects[item.TargetKey])
	}
}
