package core

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestDeleteAccountRejectsUnsafeDeletionWithoutStateChanges(t *testing.T) {
	tests := []struct {
		name    string
		target  string
		mutate  func(*AppState, string)
		wantErr error
	}{
		{
			name:   "primary account",
			target: "primary",
			mutate: func(state *AppState, accountID string) {
				state.Tombstones = CatalogTombstones{}
			},
			wantErr: ErrDeletePrimaryAccount,
		},
		{
			name:    "enabled secondary account",
			mutate:  func(state *AppState, accountID string) { state.Accounts[1].Enabled = true },
			wantErr: ErrDeleteEnabledAccount,
		},
		{
			name: "game storage route",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", StorageAccountID: accountID}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "game automatic backup route",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", AutoBackupAccountID: accountID}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "game backup storage route",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", BackupStorageAccountID: accountID}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "game backup location",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", BackupLocations: map[string]string{"backup.zip": accountID}}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "ready backup registry record",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", BackupRegistry: []BackupRecord{{AccountID: accountID, Status: BackupStatusReady}}}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "pending delete backup registry record",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", BackupRegistry: []BackupRecord{{AccountID: accountID, Status: BackupStatusPendingDelete}}}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "delete failed backup registry record",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", BackupRegistry: []BackupRecord{{AccountID: accountID, Status: BackupStatusDeleteFailed}}}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "pending delete compatibility flag",
			mutate: func(state *AppState, accountID string) {
				deletedAt := time.Now()
				state.Games = []Game{{ID: "game", BackupRegistry: []BackupRecord{{AccountID: accountID, PendingDelete: true, DeletedAt: &deletedAt}}}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "cover cloud route",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", CoverCloudAccountID: accountID}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "cover path route",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", CoverPath: "gamesynccover://" + accountID + "/covers/game.jpg"}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "sync anchor route",
			mutate: func(state *AppState, accountID string) {
				state.Games = []Game{{ID: "game", Anchor: SyncAnchor{StorageAccountID: accountID}}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "migration source",
			mutate: func(state *AppState, accountID string) {
				state.StorageMigration = &StorageMigrationState{SourceAccountID: accountID}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "migration target",
			mutate: func(state *AppState, accountID string) {
				state.StorageMigration = &StorageMigrationState{TargetAccountID: accountID}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "migration item source",
			mutate: func(state *AppState, accountID string) {
				state.StorageMigration = &StorageMigrationState{Items: []StorageMigrationItem{{SourceAccountID: accountID}}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "migration target game",
			mutate: func(state *AppState, accountID string) {
				state.StorageMigration = &StorageMigrationState{TargetGames: []Game{{ID: "game", StorageAccountID: accountID}}}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "last handoff source",
			mutate: func(state *AppState, accountID string) {
				state.LastStorageHandoff = &StorageHandoff{SourceAccountID: accountID}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
		{
			name: "last handoff target",
			mutate: func(state *AppState, accountID string) {
				state.LastStorageHandoff = &StorageHandoff{TargetAccountID: accountID}
			},
			wantErr: ErrDeleteReferencedAccount,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := newAccountDeletionTestStore(t)
			targetID := "secondary"
			if test.target != "" {
				targetID = test.target
			}

			store.mu.Lock()
			if test.mutate != nil {
				test.mutate(&store.state, targetID)
			}
			if err := store.saveLocked(); err != nil {
				store.mu.Unlock()
				t.Fatal(err)
			}
			store.mu.Unlock()

			beforeState := store.Snapshot()
			beforeFile, err := os.ReadFile(store.path)
			if err != nil {
				t.Fatal(err)
			}

			err = store.DeleteAccount(targetID)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("DeleteAccount() error = %v, want %v", err, test.wantErr)
			}
			if !reflect.DeepEqual(store.Snapshot(), beforeState) {
				t.Fatalf("rejected deletion changed in-memory state")
			}
			afterFile, err := os.ReadFile(store.path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(afterFile, beforeFile) {
				t.Fatalf("rejected deletion changed persisted state")
			}
		})
	}
}

func TestDeleteAccountAllowsUnreferencedDisabledSecondary(t *testing.T) {
	store := newAccountDeletionTestStore(t)
	deletedAt := time.Now()
	store.mu.Lock()
	store.state.Games = []Game{{
		ID: "game",
		BackupRegistry: []BackupRecord{{
			AccountID: "secondary",
			Status:    BackupStatusReady,
			DeletedAt: &deletedAt,
		}},
	}}
	store.mu.Unlock()

	if err := store.DeleteAccount("secondary"); err != nil {
		t.Fatal(err)
	}

	state := store.Snapshot()
	if len(state.Accounts) != 1 || state.Accounts[0].ID != "primary" {
		t.Fatalf("accounts after deletion = %+v", state.Accounts)
	}
	if !state.Accounts[0].IsPrimary || !state.Accounts[0].Enabled {
		t.Fatalf("remaining primary lost its invariant: %+v", state.Accounts[0])
	}
	if _, ok := state.Tombstones.Accounts["secondary"]; !ok {
		t.Fatalf("deleted account tombstone was not recorded")
	}
	if got := state.Games[0].BackupRegistry[0].AccountID; got != "secondary" {
		t.Fatalf("completed backup history was rewritten: %q", got)
	}
}

func newAccountDeletionTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.state.Accounts = []StorageAccount{
		{ID: "primary", Name: "Primary", IsPrimary: true, Enabled: true},
		{ID: "secondary", Name: "Secondary", Enabled: false},
	}
	store.mu.Unlock()
	return store
}
