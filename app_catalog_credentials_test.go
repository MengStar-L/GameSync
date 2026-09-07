package main

import (
	"context"
	"testing"
	"time"

	"gamesync/internal/core"
)

func TestCatalogCredentialsIncludeAllSavedWebdavConnections(t *testing.T) {
	accounts := []core.StorageAccount{
		{ID: "primary", WebdavURL: "https://primary.example.test", WebdavUsername: "alice", WebdavPassword: "primary-password", IsPrimary: true},
		{ID: "archive", WebdavURL: "https://archive.example.test", WebdavUsername: "bob", WebdavPassword: "archive-password"},
	}
	encrypted, err := encryptCatalogCredentials(accounts, "recovery")
	if err != nil {
		t.Fatal(err)
	}
	if len(encrypted) != 2 {
		t.Fatalf("encrypted credentials omitted an account: %#v", encrypted)
	}
	public := core.RemoteCatalog{Accounts: []core.StorageAccount{
		{ID: "primary", WebdavURL: "https://primary.example.test", WebdavUsername: "alice", IsPrimary: true},
		{ID: "archive", WebdavURL: "https://archive.example.test", WebdavUsername: "bob"},
	}}
	restored, failures := decryptCatalogCredentials(public, encrypted, "recovery")
	if len(failures) != 0 || restored.Accounts[0].WebdavPassword != "primary-password" || restored.Accounts[1].WebdavPassword != "archive-password" {
		t.Fatalf("credential restore = %+v, failures = %+v", restored.Accounts, failures)
	}
}

func TestCatalogCredentialsSkipAccountsWithoutWritablePassword(t *testing.T) {
	accounts := []core.StorageAccount{
		{ID: "complete", WebdavURL: "https://complete.example.test", WebdavUsername: "alice", WebdavPassword: "secret"},
		{ID: "missing-password", WebdavURL: "https://missing.example.test", WebdavUsername: "bob"},
	}

	encrypted, err := encryptCatalogCredentials(accounts, "recovery")
	if err != nil {
		t.Fatal(err)
	}
	if len(encrypted) != 1 {
		t.Fatalf("encrypted credentials = %#v, want only complete account", encrypted)
	}
	if _, ok := encrypted["missing-password"]; ok {
		t.Fatal("account without a WebDAV password received a replacement credential blob")
	}
}

func TestDecryptCatalogCredentialsFailureClearsBackupFlag(t *testing.T) {
	account := core.StorageAccount{
		ID: "account", WebdavURL: "https://dav.example.test", WebdavUsername: "user",
		WebdavPassword: "secret", CredentialsBackedUp: true,
	}
	blob, err := core.EncryptAccountCredentials(account, "correct-recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	account.WebdavPassword = ""

	decrypted, failures := decryptCatalogCredentials(
		core.RemoteCatalog{Accounts: []core.StorageAccount{account}},
		map[string]core.EncryptedCredentialBlob{account.ID: blob},
		"wrong-recovery-password",
	)
	if len(failures) != 1 {
		t.Fatalf("decrypt failures = %#v, want one", failures)
	}
	if decrypted.Accounts[0].CredentialsBackedUp {
		t.Fatalf("failed decryption retained credentialsBackedUp: %+v", decrypted.Accounts[0])
	}
}

func TestDecryptCatalogCredentialsRejectsLegacyEmptyPasswordBlob(t *testing.T) {
	account := core.StorageAccount{
		ID: "account", WebdavURL: "https://dav.example.test", WebdavUsername: "user", CredentialsBackedUp: true,
	}
	blob, err := core.EncryptAccountCredentials(account, "recovery")
	if err != nil {
		t.Fatal(err)
	}

	decrypted, failures := decryptCatalogCredentials(
		core.RemoteCatalog{Accounts: []core.StorageAccount{account}},
		map[string]core.EncryptedCredentialBlob{account.ID: blob},
		"recovery",
	)
	if len(failures) != 1 {
		t.Fatalf("empty credential package failures = %#v, want one", failures)
	}
	if decrypted.Accounts[0].CredentialsBackedUp || decrypted.Accounts[0].WebdavPassword != "" {
		t.Fatalf("empty credential package was accepted: %+v", decrypted.Accounts[0])
	}
}

func TestPrepareCatalogCredentialsForSavePreservesExistingBlobWithoutLocalPassword(t *testing.T) {
	account, err := core.NormalizeStorageAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := core.EncryptAccountCredentials(account, "recovery")
	if err != nil {
		t.Fatal(err)
	}
	account.WebdavPassword = ""
	remote := newMigrationCatalogStore()
	remote.catalog = core.RemoteCatalog{Accounts: []core.StorageAccount{account}}
	remote.credentials[account.ID] = blob

	credentials, err := prepareCatalogCredentialsForSave(
		context.Background(), remote, core.RemoteCatalog{Accounts: []core.StorageAccount{account}}, "",
	)
	if err != nil {
		t.Fatal(err)
	}
	if credentials[account.ID] != blob {
		t.Fatalf("existing credential blob was not preserved: got=%+v want=%+v", credentials[account.ID], blob)
	}
	if _, err := remote.SaveRemoteCatalog(context.Background(), core.RemoteCatalog{Accounts: []core.StorageAccount{account}}, credentials, core.DeviceInfo{}); err != nil {
		t.Fatal(err)
	}
	if remote.credentials[account.ID] != blob {
		t.Fatal("catalog save replaced the existing credential blob")
	}
}

func TestPrepareCatalogCredentialsForSaveDropsBlobFromOldCredentialRevision(t *testing.T) {
	oldAccount, err := core.NormalizeStorageAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "old-secret",
		CredentialRevision: "revision-1", CredentialsBackedUp: true,
		CatalogUpdatedAt: time.Now().Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := core.EncryptAccountCredentials(oldAccount, "recovery")
	if err != nil {
		t.Fatal(err)
	}
	currentAccount := oldAccount
	currentAccount.WebdavPassword = "new-secret"
	currentAccount.CredentialRevision = "revision-2"
	currentAccount.CredentialsBackedUp = false
	currentAccount.CatalogUpdatedAt = oldAccount.CatalogUpdatedAt.Add(time.Minute)
	remoteAccount := oldAccount
	remoteAccount.WebdavPassword = ""
	remote := newMigrationCatalogStore()
	remote.catalog = core.RemoteCatalog{Accounts: []core.StorageAccount{remoteAccount}}
	remote.credentials[oldAccount.ID] = blob

	credentials, err := prepareCatalogCredentialsForSave(
		context.Background(), remote, core.RemoteCatalog{Accounts: []core.StorageAccount{currentAccount}}, "",
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := credentials[currentAccount.ID]; exists {
		t.Fatalf("old credential revision was preserved: %+v", credentials[currentAccount.ID])
	}
}

func TestMergeAccountSecretsDoesNotApplyPasswordFromAnotherRevision(t *testing.T) {
	target := core.StorageAccount{ID: "account-1", CredentialRevision: "revision-2", CredentialsBackedUp: true}
	source := core.StorageAccount{
		ID: "account-1", WebdavPassword: "old-secret", CredentialRevision: "revision-1",
		CredentialsBackedUp: true,
	}

	mergeAccountSecrets(&target, source)

	if target.WebdavPassword != "" {
		t.Fatalf("credentials from another revision were merged: %+v", target)
	}
}

func TestPrepareCatalogCredentialsForSaveRotatesBlobWhenLocalPasswordIsAvailable(t *testing.T) {
	account, err := core.NormalizeStorageAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldBlob, err := core.EncryptAccountCredentials(account, "old-recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	remote := newMigrationCatalogStore()
	remote.catalog = core.RemoteCatalog{Accounts: []core.StorageAccount{account}}
	remote.credentials[account.ID] = oldBlob

	credentials, err := prepareCatalogCredentialsForSave(
		context.Background(), remote, core.RemoteCatalog{Accounts: []core.StorageAccount{account}}, "new-recovery-password",
	)
	if err != nil {
		t.Fatal(err)
	}
	newBlob := credentials[account.ID]
	if newBlob == oldBlob {
		t.Fatal("credential blob was not rotated")
	}
	publicAccount := account
	publicAccount.WebdavPassword = ""
	restored, err := core.DecryptAccountCredentials(publicAccount, newBlob, "new-recovery-password")
	if err != nil || restored.WebdavPassword != "secret" {
		t.Fatalf("rotated credential could not be decrypted: account=%+v err=%v", restored, err)
	}
	if _, err := core.DecryptAccountCredentials(publicAccount, newBlob, "old-recovery-password"); err == nil {
		t.Fatal("rotated credential still decrypts with old recovery password")
	}
}

func TestPrepareCatalogCredentialsForSaveRejectsUnreadableBlobWithoutLocalPassword(t *testing.T) {
	account, err := core.NormalizeStorageAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := core.EncryptAccountCredentials(account, "correct-recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	account.WebdavPassword = ""
	remote := newMigrationCatalogStore()
	remote.catalog = core.RemoteCatalog{Accounts: []core.StorageAccount{account}}
	remote.credentials[account.ID] = blob
	remote.revision = 7

	if _, err := prepareCatalogCredentialsForSave(
		context.Background(), remote, core.RemoteCatalog{Accounts: []core.StorageAccount{account}}, "wrong-recovery-password",
	); err == nil {
		t.Fatal("unreadable preserved credential blob was accepted")
	}
	if remote.revision != 7 || remote.credentials[account.ID] != blob {
		t.Fatalf("credential preparation mutated remote state: revision=%d credentials=%+v", remote.revision, remote.credentials)
	}
}

func TestLocalCatalogAheadOfRemoteIncludesAllSynchronizedPreferenceGroups(t *testing.T) {
	now := time.Now().UTC()
	remote := core.RemoteCatalog{Preferences: &core.RemotePreferences{
		SyncSettingsUpdatedAt:      now,
		GameCardModeUpdatedAt:      now,
		RawgAPIKeyUpdatedAt:        now,
		SteamGridDBAPIKeyUpdatedAt: now,
	}}
	for _, update := range []func(*core.Preferences){
		func(prefs *core.Preferences) { prefs.SyncSettingsUpdatedAt = now.Add(time.Second) },
		func(prefs *core.Preferences) { prefs.GameCardModeUpdatedAt = now.Add(time.Second) },
		func(prefs *core.Preferences) { prefs.RawgAPIKeyUpdatedAt = now.Add(time.Second) },
		func(prefs *core.Preferences) { prefs.SteamGridDBAPIKeyUpdatedAt = now.Add(time.Second) },
	} {
		state := core.AppState{}
		update(&state.Preferences)
		if !localCatalogAheadOfRemote(state, remote) {
			t.Fatal("newer synchronized preference group was not detected")
		}
	}
}

func TestLocalCatalogAheadOfRemoteIncludesSteamIntegrationClock(t *testing.T) {
	remoteTime := time.Unix(20, 0).UTC()
	localTime := time.Unix(30, 0).UTC()
	state := core.AppState{Games: []core.Game{{
		ID: "game-1", Name: "Game", SteamAppID: "42", ManagementDisabled: true,
		SteamIntegrationUpdatedAt: localTime, CatalogUpdatedAt: localTime,
	}}}
	remote := core.RemoteCatalog{Games: []core.Game{{
		ID: "game-1", Name: "Game", SteamAppID: "42",
		SteamIntegrationUpdatedAt: remoteTime, CatalogUpdatedAt: remoteTime,
	}}}

	if !localCatalogAheadOfRemote(state, remote) {
		t.Fatal("newer Steam integration group was not detected")
	}
	remote.Games[0].ManagementDisabled = true
	remote.Games[0].SteamIntegrationUpdatedAt = localTime
	remote.Games[0].CatalogUpdatedAt = localTime
	if localCatalogAheadOfRemote(state, remote) {
		t.Fatal("equal Steam integration group was reported as ahead")
	}
}

func TestPrepareCatalogForOrdinaryMergePreservesLocalPrimary(t *testing.T) {
	local := core.AppState{Accounts: []core.StorageAccount{{
		ID: "old", WebdavURL: "https://old.example.test", WebdavUsername: "user", WebdavPassword: "password",
		IsPrimary: true, Enabled: true,
	}}}
	remote := core.RemoteCatalog{Accounts: []core.StorageAccount{
		{ID: "old", WebdavURL: "https://old.example.test", WebdavUsername: "user", IsPrimary: false, Enabled: false},
		{ID: "new", WebdavURL: "https://new.example.test", WebdavUsername: "u", IsPrimary: true, Enabled: true},
	}}
	prepared, _ := prepareCatalogForOrdinaryMerge(local, remote, nil, "")
	if !prepared.Accounts[0].IsPrimary || !prepared.Accounts[0].Enabled {
		t.Fatalf("local primary was demoted: %+v", prepared.Accounts[0])
	}
	if prepared.Accounts[1].IsPrimary || prepared.Accounts[1].Enabled {
		t.Fatalf("unusable remote primary was accepted: %+v", prepared.Accounts[1])
	}
}

func TestNormalizeRemoteStorageIdentityBeforeCredentialMerge(t *testing.T) {
	localAccount, err := core.NormalizeStorageAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "current-user", WebdavPassword: "current-password", IsPrimary: true, Enabled: true,
		CredentialRevision: "revision-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	remote := core.RemoteCatalog{Accounts: []core.StorageAccount{{
		ID: "legacy-random-id", WebdavURL: "HTTPS://DAV.EXAMPLE.TEST:443/root/",
		WebdavRoot: "/GameSync/", WebdavUsername: "current-user", IsPrimary: true, Enabled: true,
		CredentialRevision: "revision-1",
	}}}
	legacyAccount := remote.Accounts[0]
	legacyAccount.WebdavPassword = "current-password"
	blob, err := core.EncryptAccountCredentials(legacyAccount, "recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	blob.BoundAccountID = "" // Simulate a package written before the binding field existed.
	encrypted := map[string]core.EncryptedCredentialBlob{
		"legacy-random-id": blob,
	}

	normalized, normalizedCredentials := normalizeRemoteCatalogForMerge(remote, encrypted)
	if len(normalized.Accounts) != 1 || normalized.Accounts[0].ID != localAccount.ID {
		t.Fatalf("normalized accounts = %+v", normalized.Accounts)
	}
	normalizedBlob := normalizedCredentials[localAccount.ID]
	if normalizedBlob.BoundAccountID != legacyAccount.ID {
		t.Fatalf("normalized credentials = %+v", normalizedCredentials)
	}
	restored, err := core.DecryptAccountCredentials(normalized.Accounts[0], normalizedBlob, "recovery-password")
	if err != nil || restored.WebdavPassword != legacyAccount.WebdavPassword {
		t.Fatalf("normalized credential restore = %+v, err = %v", restored, err)
	}
	prepared, failures := prepareCatalogForOrdinaryMerge(
		core.AppState{Accounts: []core.StorageAccount{localAccount}}, normalized, nil, "",
	)
	if len(failures) != 0 || prepared.Accounts[0].WebdavPassword != "current-password" || !prepared.Accounts[0].Enabled {
		t.Fatalf("prepared account = %+v, failures = %+v", prepared.Accounts[0], failures)
	}
}

func TestStaleClientCannotReplaceRemoteCredentialRevisionWithoutRecoveryPassword(t *testing.T) {
	staleAccount, err := core.NormalizeStorageAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavRoot: "GameSync",
		WebdavUsername: "user", WebdavPassword: "old-secret", IsPrimary: true, Enabled: true,
		CredentialRevision: "revision-1", VerificationState: "valid",
	})
	if err != nil {
		t.Fatal(err)
	}
	staleStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	staleAccount, err = staleStore.UpsertAccount(staleAccount)
	if err != nil {
		t.Fatal(err)
	}

	remote := newMigrationCatalogStore()
	currentStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	currentAccount := staleAccount
	currentAccount.WebdavPassword = "new-secret"
	currentAccount.CredentialRevision = "revision-2"
	currentAccount.CredentialsBackedUp = false
	if _, err := currentStore.UpsertAccount(currentAccount); err != nil {
		t.Fatal(err)
	}
	if err := currentStore.MarkCatalogSynced(0); err != nil {
		t.Fatal(err)
	}
	currentClient := NewApp()
	currentClient.store = currentStore
	currentClient.recoveryPassword = "recovery-password"
	currentClient.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return remote, nil }
	if err := currentClient.syncRemoteCatalog(); err != nil {
		t.Fatal(err)
	}

	remote.mu.Lock()
	for index := range remote.catalog.Accounts {
		remote.catalog.Accounts[index].WebdavPassword = ""
	}
	remoteAccount := remote.catalog.Accounts[0]
	remoteBlob := remote.credentials[remoteAccount.ID]
	remote.mu.Unlock()
	if remoteAccount.CredentialRevision != currentAccount.CredentialRevision || remoteBlob.AccountRevision != currentAccount.CredentialRevision {
		t.Fatalf("current client did not publish revision-2 credentials: account=%+v blob=%+v", remoteAccount, remoteBlob)
	}

	staleClient := NewApp()
	staleClient.store = staleStore
	staleClient.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return remote, nil }

	if _, err := staleClient.pullRemoteCatalog(); err != nil {
		t.Fatal(err)
	}
	stale := staleStore.Snapshot().Accounts[0]
	if stale.CredentialRevision != staleAccount.CredentialRevision || stale.WebdavPassword != staleAccount.WebdavPassword {
		t.Fatalf("pull unexpectedly adopted unavailable credentials: %+v", stale)
	}

	remote.mu.Lock()
	savesBefore := remote.conditionalSaveCalls
	revisionBefore := remote.revision
	remote.mu.Unlock()
	if err := staleClient.syncRemoteCatalog(); err == nil {
		t.Fatal("stale client overwrote a current remote credential revision")
	}
	remote.mu.Lock()
	savesAfter := remote.conditionalSaveCalls
	revisionAfter := remote.revision
	remoteAccountAfter := remote.catalog.Accounts[0]
	remoteBlobAfter := remote.credentials[remoteAccount.ID]
	remote.mu.Unlock()
	if savesAfter != savesBefore || revisionAfter != revisionBefore {
		t.Fatalf("remote catalog was mutated: saves=%d revision=%d", savesAfter, revisionAfter)
	}
	if remoteAccountAfter != remoteAccount {
		t.Fatalf("remote account row changed: got=%+v want=%+v", remoteAccountAfter, remoteAccount)
	}
	if remoteBlobAfter != remoteBlob {
		t.Fatalf("remote credential blob changed: got=%+v want=%+v", remoteBlobAfter, remoteBlob)
	}
}

func TestDifferentWebdavUsernameDoesNotReuseLocalPassword(t *testing.T) {
	localAccount, err := core.NormalizeStorageAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "alice", WebdavPassword: "alice-password", IsPrimary: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	remote := core.RemoteCatalog{Accounts: []core.StorageAccount{{
		ID: "legacy-bob", WebdavURL: localAccount.WebdavURL,
		WebdavRoot: localAccount.WebdavRoot, WebdavUsername: "bob", IsPrimary: true, Enabled: true,
	}}}
	normalized, _ := normalizeRemoteCatalogForMerge(remote, nil)
	if len(normalized.Accounts) != 1 || normalized.Accounts[0].ID == localAccount.ID {
		t.Fatalf("different WebDAV users shared an identity: %+v", normalized.Accounts)
	}
	prepared, _ := prepareCatalogForOrdinaryMerge(core.AppState{Accounts: []core.StorageAccount{localAccount}}, normalized, nil, "")
	if prepared.Accounts[0].WebdavPassword != "" || prepared.Accounts[0].Enabled {
		t.Fatalf("different WebDAV user reused local credentials: %+v", prepared.Accounts[0])
	}
}
