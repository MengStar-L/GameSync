package core

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeStorageAccountUsesNamespaceIdentity(t *testing.T) {
	first, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL:  "HTTPS://DAV.Example.test:443/base/",
		WebdavRoot: "/GameSync//", WebdavUsername: "first", WebdavPassword: "one",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL:  "https://dav.example.test/base",
		WebdavRoot: "GameSync", WebdavUsername: "first", WebdavPassword: "two",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID || !strings.HasPrefix(first.ID, "webdav-") || len(first.ID) != len("webdav-")+64 {
		t.Fatalf("stable IDs = %q, %q", first.ID, second.ID)
	}
	if first.WebdavURL != "https://dav.example.test/base" || first.WebdavRoot != "GameSync" {
		t.Fatalf("normalized namespace = %q / %q", first.WebdavURL, first.WebdavRoot)
	}
	differentUser, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL:  second.WebdavURL,
		WebdavRoot: second.WebdavRoot, WebdavUsername: "second", WebdavPassword: second.WebdavPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if differentUser.ID == first.ID {
		t.Fatal("different usernames received the same WebDAV identity")
	}

	other, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL:  second.WebdavURL,
		WebdavRoot: "Other", WebdavUsername: second.WebdavUsername, WebdavPassword: second.WebdavPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if other.ID == first.ID {
		t.Fatal("different roots received the same WebDAV identity")
	}
}

func TestNormalizeStorageAccountsMarksCanonicalMetadataDirty(t *testing.T) {
	now := time.Now()
	account, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test/base", WebdavRoot: "GameSync",
	})
	if err != nil {
		t.Fatal(err)
	}
	account.WebdavURL = "HTTPS://DAV.Example.test:443/base/"
	account.WebdavRoot = "/GameSync//"

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.state.Accounts = []StorageAccount{account}
	store.state.CatalogSync.Dirty = false

	aliases := store.normalizeStorageAccountsLocked(now)
	if len(aliases) != 0 {
		t.Fatalf("canonical ID unexpectedly produced aliases: %+v", aliases)
	}
	got := store.state.Accounts[0]
	if got.WebdavURL != "https://dav.example.test/base" || got.WebdavRoot != "GameSync" {
		t.Fatalf("canonical metadata = %+v", got)
	}
	if !store.state.CatalogSync.Dirty {
		t.Fatal("canonical metadata change did not mark catalog dirty")
	}
}

func TestNormalizeStorageAccountsRepointsLegacyReferences(t *testing.T) {
	now := time.Now()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.state.Accounts = []StorageAccount{
		{ID: "legacy-local", WebdavURL: "https://dav.example.test/root/", WebdavRoot: "GameSync", WebdavUsername: "user", WebdavPassword: "password", IsPrimary: true, Enabled: true, VerificationState: "valid", CatalogUpdatedAt: now},
		{ID: "legacy-remote", WebdavURL: "https://DAV.example.test:443/root", WebdavRoot: "/GameSync/", WebdavUsername: "user", IsPrimary: false, Enabled: false, VerificationState: "invalid", CatalogUpdatedAt: now.Add(-time.Hour)},
	}
	store.state.Games = []Game{{
		ID: "game", StorageAccountID: "legacy-local", AutoBackupAccountID: "legacy-remote",
		BackupStorageAccountID: "legacy-remote", CoverCloudAccountID: "legacy-remote",
		CoverPath:       remoteCoverReference("legacy-remote", "covers/game/hash.jpg"),
		CoverSourceType: "local_file",
		CoverSource:     remoteCoverReference("legacy-remote", "covers/game/hash.jpg"),
		Anchor:          SyncAnchor{StorageAccountID: "legacy-local"},
		BackupLocations: map[string]string{"save.zip": "legacy-remote"},
		BackupRegistry:  []BackupRecord{{Filename: "save.zip", AccountID: "legacy-remote"}},
	}}
	store.state.Activities = []SyncActivity{{ID: "activity", AccountID: "legacy-remote"}}
	store.state.LastStorageHandoff = &StorageHandoff{SourceAccountID: "legacy-local", TargetAccountID: "legacy-remote"}
	store.state.StorageMigration = &StorageMigrationState{
		SourceAccountID: "legacy-local", TargetAccountID: "legacy-remote",
		Items:       []StorageMigrationItem{{SourceAccountID: "legacy-remote"}},
		TargetGames: []Game{{ID: "target", CoverCloudAccountID: "legacy-remote", StorageAccountID: "legacy-local"}},
	}
	store.ensureTombstonesLocked()

	aliases := store.normalizeStorageAccountsLocked(now)
	if len(store.state.Accounts) != 1 {
		t.Fatalf("accounts = %+v", store.state.Accounts)
	}
	canonical := store.state.Accounts[0]
	if canonical.ID == "legacy-local" || canonical.ID == "legacy-remote" || canonical.WebdavPassword != "password" || !canonical.IsPrimary || !canonical.Enabled {
		t.Fatalf("canonical account = %+v", canonical)
	}
	if aliases["legacy-local"] != canonical.ID || aliases["legacy-remote"] != canonical.ID {
		t.Fatalf("aliases = %+v", aliases)
	}

	game := store.state.Games[0]
	for name, value := range map[string]string{
		"storage": game.StorageAccountID, "auto": game.AutoBackupAccountID,
		"backup": game.BackupStorageAccountID, "cover": game.CoverCloudAccountID,
		"anchor": game.Anchor.StorageAccountID, "location": game.BackupLocations["save.zip"],
		"record": game.BackupRegistry[0].AccountID, "activity": store.state.Activities[0].AccountID,
		"handoff-source":   store.state.LastStorageHandoff.SourceAccountID,
		"handoff-target":   store.state.LastStorageHandoff.TargetAccountID,
		"migration-source": store.state.StorageMigration.SourceAccountID,
		"migration-target": store.state.StorageMigration.TargetAccountID,
		"migration-item":   store.state.StorageMigration.Items[0].SourceAccountID,
		"target-storage":   store.state.StorageMigration.TargetGames[0].StorageAccountID,
		"target-cover":     store.state.StorageMigration.TargetGames[0].CoverCloudAccountID,
	} {
		if value != canonical.ID {
			t.Errorf("%s reference = %q, want %q", name, value, canonical.ID)
		}
	}
	wantCoverReference := remoteCoverReference(canonical.ID, "covers/game/hash.jpg")
	if game.CoverPath != wantCoverReference || game.CoverSource != wantCoverReference {
		t.Fatalf("portable cover references = %q, %q, want %q", game.CoverPath, game.CoverSource, wantCoverReference)
	}
	if _, ok := store.state.Tombstones.Accounts[canonical.ID]; ok {
		t.Fatal("canonical account was tombstoned")
	}
	if _, ok := store.state.Tombstones.Accounts["legacy-local"]; !ok {
		t.Fatal("legacy local ID was not tombstoned")
	}
	if _, ok := store.state.Tombstones.Accounts["legacy-remote"]; !ok {
		t.Fatal("legacy remote ID was not tombstoned")
	}
}

func TestNormalizeStorageAccountsDoesNotMergeDifferentUsersOrGuessAmbiguousAlias(t *testing.T) {
	now := time.Now()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const legacyID = "legacy-shared-id"
	store.state.Accounts = []StorageAccount{
		{ID: legacyID, WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync", WebdavUsername: "alice", WebdavPassword: "a", IsPrimary: true, Enabled: true},
		{ID: legacyID, WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync", WebdavUsername: "bob", WebdavPassword: "b", Enabled: true},
	}
	store.state.Games = []Game{{
		ID: "game", BackupRegistry: []BackupRecord{{Filename: "save.zip", AccountID: legacyID}},
	}}
	store.ensureTombstonesLocked()

	aliases := store.normalizeStorageAccountsLocked(now)
	if len(store.state.Accounts) != 2 || store.state.Accounts[0].ID == store.state.Accounts[1].ID {
		t.Fatalf("different WebDAV users were merged: %+v", store.state.Accounts)
	}
	if aliases[legacyID] != "" {
		t.Fatalf("ambiguous legacy alias was guessed: %+v", aliases)
	}
	if got := store.state.Games[0].BackupRegistry[0].AccountID; got != legacyID {
		t.Fatalf("ambiguous backup route was repointed to %q", got)
	}
}

func TestMergeRemoteCatalogAppliesWebdavAliasesToLocalReferencesBeforeMerge(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "user", WebdavPassword: "password", IsPrimary: true, Enabled: true,
		CatalogUpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	const legacyID = "legacy-remote-account"
	record := BackupRecord{
		Filename: "save.zip", AccountID: legacyID, ObjectKey: "backups/game/device/save.zip",
		Type: "manual", CreatedAt: now, Status: BackupStatusReady,
	}
	game := Game{
		ID: "game", Name: "Game", StorageAccountID: legacyID, AutoBackupAccountID: legacyID,
		BackupStorageAccountID: legacyID, CoverCloudAccountID: legacyID,
		CoverPath:        remoteCoverReference(legacyID, "covers/game/hash.jpg"),
		CoverSource:      remoteCoverReference(legacyID, "covers/game/hash.jpg"),
		CoverCloudKey:    "covers/game/hash.jpg",
		Anchor:           SyncAnchor{StorageAccountID: legacyID},
		BackupLocations:  map[string]string{"save.zip": legacyID},
		BackupRegistry:   []BackupRecord{record},
		CatalogUpdatedAt: now, MetadataUpdatedAt: now, StorageUpdatedAt: now,
	}
	remoteGame := cloneState(AppState{Games: []Game{game}}).Games[0]
	store.state.Accounts = []StorageAccount{canonical}
	store.state.Games = []Game{game}
	store.state.Activities = []SyncActivity{{ID: "activity", AccountID: legacyID}}
	store.state.LastStorageHandoff = &StorageHandoff{SourceAccountID: legacyID, TargetAccountID: legacyID}
	store.state.StorageMigration = &StorageMigrationState{
		SourceAccountID: legacyID, TargetAccountID: legacyID,
		Items:       []StorageMigrationItem{{SourceAccountID: legacyID}},
		TargetGames: []Game{game},
	}
	store.ensureTombstonesLocked()

	remoteAccount := canonical
	remoteAccount.ID = legacyID
	remoteAccount.WebdavURL = "HTTPS://DAV.Example.test:443/root/"
	remoteAccount.WebdavRoot = "/GameSync/"
	remoteAccount.WebdavPassword = ""
	remoteAccount.CatalogUpdatedAt = now.Add(time.Minute)
	if err := store.MergeRemoteCatalog(RemoteCatalog{
		Accounts: []StorageAccount{remoteAccount},
		Games:    []Game{remoteGame},
	}); err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	state := reloaded.Snapshot()
	got := state.Games[0]
	for name, value := range map[string]string{
		"storage": got.StorageAccountID, "auto": got.AutoBackupAccountID,
		"backup": got.BackupStorageAccountID, "cover": got.CoverCloudAccountID,
		"anchor": got.Anchor.StorageAccountID, "location": got.BackupLocations[record.Filename],
		"record": got.BackupRegistry[0].AccountID, "activity": state.Activities[0].AccountID,
		"handoff-source":   state.LastStorageHandoff.SourceAccountID,
		"handoff-target":   state.LastStorageHandoff.TargetAccountID,
		"migration-source": state.StorageMigration.SourceAccountID,
		"migration-target": state.StorageMigration.TargetAccountID,
		"migration-item":   state.StorageMigration.Items[0].SourceAccountID,
		"target-storage":   state.StorageMigration.TargetGames[0].StorageAccountID,
		"target-record":    state.StorageMigration.TargetGames[0].BackupRegistry[0].AccountID,
	} {
		if value != canonical.ID {
			t.Errorf("%s reference = %q, want %q", name, value, canonical.ID)
		}
	}
	wantCover := remoteCoverReference(canonical.ID, game.CoverCloudKey)
	if got.CoverPath != wantCover || got.CoverSource != wantCover {
		t.Fatalf("cover references = %q, %q, want %q", got.CoverPath, got.CoverSource, wantCover)
	}
}

func TestMergeRemoteCatalogDoesNotGuessTombstonedOrphanAccountAlias(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "user", WebdavPassword: "password", IsPrimary: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	const orphanID = "removed-account-without-alias"
	store.state.Accounts = []StorageAccount{canonical}
	store.state.Games = []Game{{
		ID: "game", Name: "Game", StorageAccountID: canonical.ID, BackupStorageAccountID: canonical.ID,
		BackupLocations: map[string]string{"save.zip": orphanID},
		BackupRegistry:  []BackupRecord{{Filename: "save.zip", AccountID: orphanID, Type: "manual", CreatedAt: now, Status: BackupStatusReady}},
	}}
	store.ensureTombstonesLocked()
	store.state.Tombstones.Accounts[orphanID] = now

	if err := store.MergeRemoteCatalog(RemoteCatalog{Accounts: []StorageAccount{canonical}}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.Snapshot().Games[0]
	if got.BackupRegistry[0].AccountID != orphanID || got.BackupLocations["save.zip"] != orphanID {
		t.Fatalf("orphan route was guessed from tombstone: %+v", got.BackupRegistry[0])
	}
}

func TestMergeRemoteCatalogDoesNotReviveDeletedCanonicalAccountFromOldLegacyIdentity(t *testing.T) {
	remoteUpdatedAt := time.Now().Add(-2 * time.Hour).UTC()
	deletedAt := remoteUpdatedAt.Add(time.Hour)
	canonical, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "user", WebdavPassword: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.ensureTombstonesLocked()
	store.state.Tombstones.Accounts[canonical.ID] = deletedAt

	legacy := canonical
	legacy.ID = "legacy-webdav-id"
	legacy.WebdavURL = "HTTPS://DAV.EXAMPLE.TEST:443/root/"
	legacy.WebdavRoot = "/GameSync/"
	legacy.CatalogUpdatedAt = remoteUpdatedAt
	if err := store.MergeRemoteCatalog(RemoteCatalog{Accounts: []StorageAccount{legacy}}); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if len(state.Accounts) != 0 {
		t.Fatalf("stale legacy account revived deleted canonical identity: %+v", state.Accounts)
	}
	if got := state.Tombstones.Accounts[canonical.ID]; !got.Equal(deletedAt) {
		t.Fatalf("canonical tombstone changed from %v to %v", deletedAt, got)
	}
}

func TestNormalizeRemoteWebdavIdentityPreservesNewerCanonicalTombstone(t *testing.T) {
	updatedAt := time.Now().Add(-time.Hour).UTC()
	deletedAt := updatedAt.Add(30 * time.Minute)
	canonical, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy := canonical
	legacy.ID = "legacy-webdav-id"
	legacy.CatalogUpdatedAt = updatedAt

	normalized, _ := NormalizeRemoteCatalogWebdavIdentities(RemoteCatalog{
		Accounts: []StorageAccount{legacy},
		Tombstones: CatalogTombstones{
			Accounts: map[string]time.Time{canonical.ID: deletedAt},
		},
	}, time.Now())
	if got, ok := normalized.Tombstones.Accounts[canonical.ID]; !ok || !got.Equal(deletedAt) {
		t.Fatalf("canonical tombstone was discarded: %+v", normalized.Tombstones.Accounts)
	}
}

func TestRepointStorageAccountLockedUsesCompleteAliasRepoint(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const oldID = "old-account"
	const newID = "new-account"
	game := Game{
		ID: "game", StorageAccountID: oldID, AutoBackupAccountID: oldID,
		BackupStorageAccountID: oldID, CoverCloudAccountID: oldID,
		CoverPath:       remoteCoverReference(oldID, "covers/game/hash.jpg"),
		CoverSource:     remoteCoverReference(oldID, "covers/game/hash.jpg"),
		Anchor:          SyncAnchor{StorageAccountID: oldID},
		BackupLocations: map[string]string{"save.zip": oldID},
		BackupRegistry:  []BackupRecord{{Filename: "save.zip", AccountID: oldID}},
	}
	store.state.Games = []Game{game}
	store.state.Activities = []SyncActivity{{ID: "activity", AccountID: oldID}}
	store.state.LastStorageHandoff = &StorageHandoff{SourceAccountID: oldID, TargetAccountID: oldID}
	store.state.StorageMigration = &StorageMigrationState{
		SourceAccountID: oldID, TargetAccountID: oldID,
		Items:       []StorageMigrationItem{{SourceAccountID: oldID}},
		TargetGames: []Game{game},
	}

	store.repointStorageAccountLocked(oldID, newID)

	got := store.state.Games[0]
	for name, value := range map[string]string{
		"storage": got.StorageAccountID, "auto": got.AutoBackupAccountID,
		"backup": got.BackupStorageAccountID, "cover": got.CoverCloudAccountID,
		"anchor": got.Anchor.StorageAccountID, "location": got.BackupLocations["save.zip"],
		"record": got.BackupRegistry[0].AccountID, "activity": store.state.Activities[0].AccountID,
		"handoff-source":   store.state.LastStorageHandoff.SourceAccountID,
		"handoff-target":   store.state.LastStorageHandoff.TargetAccountID,
		"migration-source": store.state.StorageMigration.SourceAccountID,
		"migration-target": store.state.StorageMigration.TargetAccountID,
		"migration-item":   store.state.StorageMigration.Items[0].SourceAccountID,
		"target-storage":   store.state.StorageMigration.TargetGames[0].StorageAccountID,
		"target-record":    store.state.StorageMigration.TargetGames[0].BackupRegistry[0].AccountID,
	} {
		if value != newID {
			t.Errorf("%s reference = %q, want %q", name, value, newID)
		}
	}
	if aliases := store.AccountAliases(); aliases[oldID] != newID {
		t.Fatalf("remembered aliases = %+v", aliases)
	}
	wantCover := remoteCoverReference(newID, "covers/game/hash.jpg")
	if got.CoverPath != wantCover || got.CoverSource != wantCover {
		t.Fatalf("cover references = %q, %q, want %q", got.CoverPath, got.CoverSource, wantCover)
	}
}

func TestNormalizeStorageAccountsRepairsCoverReferenceAfterLegacyAccountRemoval(t *testing.T) {
	now := time.Now()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "user", WebdavPassword: "password", IsPrimary: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	objectKey := "covers/game/hash.jpg"
	legacyReference := remoteCoverReference("removed-legacy-account", objectKey)
	store.state.Accounts = []StorageAccount{canonical}
	store.state.Games = []Game{{
		ID: "game", CoverPath: legacyReference, CoverSource: legacyReference,
		CoverCloudAccountID: canonical.ID, CoverCloudKey: objectKey,
	}}
	store.state.CatalogSync.Dirty = false

	aliases := store.normalizeStorageAccountsLocked(now)
	if len(aliases) != 0 {
		t.Fatalf("aliases = %+v, want none after legacy account removal", aliases)
	}
	want := remoteCoverReference(canonical.ID, objectKey)
	game := store.state.Games[0]
	if game.CoverPath != want || game.CoverSource != want {
		t.Fatalf("portable cover references = %q, %q, want %q", game.CoverPath, game.CoverSource, want)
	}
	if !store.state.CatalogSync.Dirty {
		t.Fatal("cover reference repair did not mark catalog dirty")
	}
	store.state.CatalogSync.Dirty = false
	store.normalizeStorageAccountsLocked(now.Add(time.Minute))
	if store.state.CatalogSync.Dirty {
		t.Fatal("idempotent cover reference normalization marked catalog dirty again")
	}
}

func TestNormalizeStorageAccountsDisablesOtherNamespaces(t *testing.T) {
	now := time.Now()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.state.Accounts = []StorageAccount{
		{ID: "primary", WebdavURL: "https://dav.example.test", WebdavRoot: "GameSync", WebdavUsername: "u", WebdavPassword: "p", IsPrimary: true, Enabled: true},
		{ID: "other", WebdavURL: "https://dav.example.test", WebdavRoot: "Other", WebdavUsername: "u", WebdavPassword: "p", Enabled: true},
	}
	store.normalizeStorageAccountsLocked(now)
	if len(store.state.Accounts) != 2 {
		t.Fatalf("accounts were deleted: %+v", store.state.Accounts)
	}
	for _, account := range store.state.Accounts {
		if account.IsPrimary {
			if !account.Enabled {
				t.Fatalf("primary namespace was disabled: %+v", account)
			}
			continue
		}
		if account.Enabled || account.LastError != msgWebdavDifferentNamespace {
			t.Fatalf("other namespace was not marked for migration: %+v", account)
		}
	}
}

func TestMergeSameWebdavAccountKeepsVerifiedCredentialPair(t *testing.T) {
	verifiedAt := time.Now().Add(-time.Hour)
	merged := mergeSameStorageAccount(
		StorageAccount{
			WebdavUsername: "verified-user", WebdavPassword: "verified-password",
			VerificationState: "valid", LastVerifiedAt: &verifiedAt, CatalogUpdatedAt: time.Now().Add(-2 * time.Hour),
		},
		StorageAccount{
			WebdavUsername: "unverified-user", VerificationState: "invalid", CatalogUpdatedAt: time.Now(),
		},
	)
	if merged.WebdavUsername != "verified-user" || merged.WebdavPassword != "verified-password" || merged.VerificationState != "valid" {
		t.Fatalf("verified credentials were split during merge: %+v", merged)
	}
}

func TestMergeRemoteCatalogDoesNotMatchDifferentWebdavUsernames(t *testing.T) {
	now := time.Now().UTC()
	local, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "alice", WebdavPassword: "alice-password",
		IsPrimary: true, Enabled: true, CatalogUpdatedAt: now.Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	remote, err := NormalizeStorageAccount(StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "bob",
		IsPrimary:      true, Enabled: true, CatalogUpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.state.Accounts = []StorageAccount{local}
	store.state.Games = []Game{{ID: "game", StorageAccountID: local.ID}}

	if err := store.MergeRemoteCatalog(RemoteCatalog{Accounts: []StorageAccount{remote}}); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if len(state.Accounts) != 2 {
		t.Fatalf("different WebDAV users were merged: %+v", state.Accounts)
	}
	if state.Games[0].StorageAccountID != local.ID {
		t.Fatalf("local WebDAV references were repointed to another username: %+v", state.Games[0])
	}
	seen := map[string]bool{}
	for _, account := range state.Accounts {
		seen[account.ID] = true
	}
	if !seen[local.ID] || !seen[remote.ID] {
		t.Fatalf("distinct WebDAV identities were not preserved: %+v", state.Accounts)
	}
}
