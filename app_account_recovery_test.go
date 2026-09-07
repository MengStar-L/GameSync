package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gamesync/internal/core"
)

type failingCatalogLoadStore struct {
	*migrationCatalogStore
	err error
}

type failingHandoffLoadStore struct {
	*migrationCatalogStore
	err error
}

func acceptAccountVerification(t *testing.T, app *App) {
	t.Helper()
	app.verifyStorageFn = func(_ context.Context, account core.StorageAccount) (core.StorageAccount, error) {
		normalized, err := core.NormalizeStorageAccount(account)
		if err != nil {
			return account, err
		}
		now := time.Now()
		normalized.LastVerifiedAt = &now
		normalized.LastError = ""
		normalized.VerificationState = "valid"
		return normalized, nil
	}
}

func (s *failingCatalogLoadStore) LoadRemoteCatalog(context.Context) (core.RemoteCatalog, map[string]core.EncryptedCredentialBlob, error) {
	return core.RemoteCatalog{}, nil, s.err
}

func (s *failingHandoffLoadStore) LoadStorageHandoff(context.Context) (core.StorageHandoff, error) {
	return core.StorageHandoff{}, s.err
}

func TestSaveAccountRejectsDifferentWebdavNamespaceWithoutRemoteRead(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(core.StorageAccount{
		ID: "primary", Enabled: true, IsPrimary: true,
		WebdavURL: "https://old.example.test", WebdavUsername: "user", WebdavPassword: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	remoteCalls := 0
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) {
		remoteCalls++
		return nil, errors.New("injected 502")
	}

	account.WebdavURL = "https://new.example.test"
	_, err = app.SaveAccount(account)
	if err == nil || !strings.Contains(err.Error(), "迁移 WebDAV") {
		t.Fatalf("save error = %v", err)
	}
	if remoteCalls != 0 {
		t.Fatalf("old primary was contacted %d times", remoteCalls)
	}
	saved, err := findAccount(store.Snapshot(), account.ID)
	if err != nil || saved.WebdavURL == account.WebdavURL {
		t.Fatalf("saved account=%+v err=%v", saved, err)
	}
}

func TestSaveAccountPreservesServerOwnedStateAndExistingPassword(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(core.StorageAccount{
		Name: "WebDAV 主连接", Enabled: true, IsPrimary: true,
		WebdavURL: "https://dav.example.test/root", WebdavRoot: "GameSync",
		WebdavUsername: "user", WebdavPassword: "existing-password",
		VerificationState: "valid", UsedBytes: 42, CredentialsBackedUp: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	acceptAccountVerification(t, app)

	snapshot, err := app.SaveAccount(core.StorageAccount{
		ID: account.ID, Name: "重命名连接", WebdavURL: account.WebdavURL,
		WebdavRoot: account.WebdavRoot, WebdavUsername: account.WebdavUsername,
	})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := findAccount(snapshot.State, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.IsPrimary || !saved.Enabled || saved.WebdavPassword != "existing-password" {
		t.Fatalf("server-owned account state changed: %+v", saved)
	}
	if saved.VerificationState != "valid" || saved.UsedBytes != 42 || !saved.CredentialsBackedUp {
		t.Fatalf("verification metadata changed: %+v", saved)
	}
}

func TestSaveAccountTreatsCanonicalNewRequestCollisionAsExistingEdit(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	existing, err := store.UpsertAccount(core.StorageAccount{
		Name: "WebDAV 主连接", Enabled: true, IsPrimary: true,
		WebdavURL: "https://dav.example.test:443/root", WebdavRoot: "GameSync",
		WebdavUsername: "user", WebdavPassword: "existing-password",
		VerificationState: "valid", UsedBytes: 42, CredentialRevision: "revision-old", CredentialsBackedUp: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	acceptAccountVerification(t, app)

	snapshot, err := app.SaveAccount(core.StorageAccount{
		// The add form has no ID, but this spelling normalizes to the existing
		// connection's canonical namespace.
		WebdavURL: "https://DAV.EXAMPLE.TEST/root/", WebdavRoot: "/GameSync/",
		WebdavUsername: " user ", WebdavPassword: "existing-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.State.Accounts) != 1 {
		t.Fatalf("canonical collision created/replaced the wrong account set: %+v", snapshot.State.Accounts)
	}
	saved := snapshot.State.Accounts[0]
	if saved.ID != existing.ID || !saved.IsPrimary || !saved.Enabled {
		t.Fatalf("canonical collision disabled the existing primary: %+v", saved)
	}
	if saved.CredentialRevision != "revision-old" || !saved.CredentialsBackedUp || saved.UsedBytes != 42 {
		t.Fatalf("idempotent account edit lost durable credential state: %+v", saved)
	}
}

func TestWebdavCatalogCannotPushBeforeInitialPull(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAccount(core.StorageAccount{
		Enabled: true, IsPrimary: true,
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "password",
	}); err != nil {
		t.Fatal(err)
	}
	catalog := newMigrationCatalogStore()
	app := NewApp()
	app.store = store
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return catalog, nil }

	if err := app.syncRemoteCatalog(); err == nil || !strings.Contains(err.Error(), "首次拉取") {
		t.Fatalf("push error = %v", err)
	}
	if catalog.revision != 0 {
		t.Fatalf("remote catalog was overwritten at revision %d", catalog.revision)
	}
	if _, err := app.pullRemoteCatalog(); err != nil {
		t.Fatal(err)
	}
	if !store.Snapshot().CatalogSync.InitialPullCompleted {
		t.Fatal("successful empty catalog pull was not recorded")
	}
}

func TestFailedInitialWebdavPullKeepsLocalStateAndDoesNotPush(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAccount(core.StorageAccount{
		Enabled: true, IsPrimary: true,
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "password",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(core.Game{ID: "local-game", Name: "Local Game"}); err != nil {
		t.Fatal(err)
	}
	remote := &failingCatalogLoadStore{migrationCatalogStore: newMigrationCatalogStore(), err: errors.New("injected offline")}
	app := NewApp()
	app.store = store
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return remote, nil }

	if _, err := app.pullRemoteCatalog(); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("pull error = %v", err)
	}
	state := store.Snapshot()
	if state.CatalogSync.InitialPullCompleted || remote.revision != 0 || len(state.Games) != 1 || state.Games[0].ID != "local-game" {
		t.Fatalf("failed pull changed local/remote state: local=%+v revision=%d", state, remote.revision)
	}
}

func TestCatalogPullWithCredentialDecryptFailureDoesNotMergeOrEnablePush(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(core.StorageAccount{
		Enabled: true, IsPrimary: true,
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "local-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := core.EncryptAccountCredentials(account, "correct-recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	remote := newMigrationCatalogStore()
	publicAccount := account
	publicAccount.WebdavPassword = ""
	publicAccount.CredentialsBackedUp = true
	remote.catalog = core.RemoteCatalog{
		Accounts: []core.StorageAccount{publicAccount},
		Games:    []core.Game{{ID: "remote-game", Name: "Remote Game"}},
	}
	remote.credentials[account.ID] = blob
	remote.revision = 1

	app := NewApp()
	app.store = store
	app.recoveryPassword = "wrong-recovery-password"
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return remote, nil }

	if _, err := app.pullRemoteCatalog(); err == nil || !strings.Contains(err.Error(), msgRecoveryPasswordDecryptFailed) {
		t.Fatalf("pull error = %v", err)
	}
	state := store.Snapshot()
	if state.CatalogSync.InitialPullCompleted {
		t.Fatal("failed credential decryption completed the initial pull")
	}
	if len(state.Games) != 0 {
		t.Fatalf("failed credential decryption merged remote games: %+v", state.Games)
	}
	if remote.revision != 1 {
		t.Fatalf("failed credential decryption wrote remote catalog revision %d", remote.revision)
	}
}

func TestSaveAccountStoresAdditionalWebdavConnectionDisabled(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAccount(core.StorageAccount{
		Enabled: true, IsPrimary: true, WebdavURL: "https://primary.example.test",
		WebdavUsername: "primary", WebdavPassword: "primary-password",
	}); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	acceptAccountVerification(t, app)
	snapshot, err := app.SaveAccount(core.StorageAccount{
		WebdavURL:      "https://archive.example.test",
		WebdavUsername: "archive", WebdavPassword: "archive-password", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.State.Accounts) != 2 {
		t.Fatalf("saved accounts = %+v", snapshot.State.Accounts)
	}
	for _, account := range snapshot.State.Accounts {
		if account.WebdavURL == "https://archive.example.test" && (account.Enabled || account.IsPrimary) {
			t.Fatalf("additional connection became active: %+v", account)
		}
	}
}

func TestSaveAccountDoesNotPersistFailedWebdavCandidate(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.verifyStorageFn = func(_ context.Context, account core.StorageAccount) (core.StorageAccount, error) {
		account.LastError = "认证失败"
		return account, errors.New("认证失败")
	}

	_, err = app.SaveAccount(core.StorageAccount{
		WebdavURL: "https://bad.example.test", WebdavUsername: "user", WebdavPassword: "bad-password",
	})
	if err == nil {
		t.Fatal("expected verification failure")
	}
	if len(store.Snapshot().Accounts) != 0 {
		t.Fatalf("failed WebDAV candidate was persisted: %+v", store.Snapshot().Accounts)
	}
}

func TestSaveAccountFailedPasswordEditKeepsExistingCredentials(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	existing, err := store.UpsertAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "working-password",
		VerificationState: "valid", CredentialRevision: "revision-old", CredentialsBackedUp: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.verifyStorageFn = func(_ context.Context, account core.StorageAccount) (core.StorageAccount, error) {
		account.LastError = "401 Unauthorized"
		return account, errors.New(account.LastError)
	}

	_, err = app.SaveAccount(core.StorageAccount{
		ID: existing.ID, WebdavURL: existing.WebdavURL, WebdavRoot: existing.WebdavRoot,
		WebdavUsername: existing.WebdavUsername, WebdavPassword: "wrong-password",
	})
	if err == nil {
		t.Fatal("expected password verification failure")
	}
	saved, findErr := findAccount(store.Snapshot(), existing.ID)
	if findErr != nil {
		t.Fatal(findErr)
	}
	if saved.WebdavPassword != "working-password" || saved.CredentialRevision != "revision-old" || !saved.CredentialsBackedUp || saved.VerificationState != "valid" {
		t.Fatalf("failed edit changed the saved account: %+v", saved)
	}
}

func TestSaveAccountPasswordChangeCreatesNewCredentialRevision(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	existing, err := store.UpsertAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "old-password",
		VerificationState: "valid", CredentialRevision: "revision-old", CredentialsBackedUp: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	acceptAccountVerification(t, app)

	snapshot, err := app.SaveAccount(core.StorageAccount{
		ID: existing.ID, WebdavURL: existing.WebdavURL, WebdavRoot: existing.WebdavRoot,
		WebdavUsername: existing.WebdavUsername, WebdavPassword: "new-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	saved, findErr := findAccount(snapshot.State, existing.ID)
	if findErr != nil {
		t.Fatal(findErr)
	}
	if saved.CredentialRevision == "" || saved.CredentialRevision == "revision-old" || saved.CredentialsBackedUp {
		t.Fatalf("password change retained stale credential backup state: %+v", saved)
	}
}

func TestVerifyAccountKeepsConnectivityValidWhenCatalogRestoreFails(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "password", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	remote := &failingCatalogLoadStore{migrationCatalogStore: newMigrationCatalogStore(), err: errors.New("catalog unavailable")}
	app := NewApp()
	app.store = store
	acceptAccountVerification(t, app)
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return remote, nil }

	snapshot, err := app.VerifyAccount(account.ID)
	if err != nil {
		t.Fatalf("connectivity success was rejected because catalog recovery failed: %v", err)
	}
	verified, findErr := findAccount(snapshot.State, account.ID)
	if findErr != nil || verified.VerificationState != "valid" || verified.LastError != "" {
		t.Fatalf("verified connection was not retained: account=%+v err=%v", verified, findErr)
	}
	if !strings.Contains(snapshot.State.RecoveryStatus.LastRecoveryError, "catalog unavailable") {
		t.Fatalf("catalog recovery failure was not reported separately: %+v", snapshot.State.RecoveryStatus)
	}
}

func TestVerifyAccountKeepsConnectivityValidWhenHandoffPreflightFails(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.UpsertAccount(core.StorageAccount{
		WebdavURL: "https://dav.example.test", WebdavUsername: "user", WebdavPassword: "password", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	remote := &failingHandoffLoadStore{migrationCatalogStore: newMigrationCatalogStore(), err: errors.New("handoff catalog unavailable")}
	app := NewApp()
	app.store = store
	acceptAccountVerification(t, app)
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) { return remote, nil }

	snapshot, err := app.VerifyAccount(account.ID)
	if err != nil {
		t.Fatalf("connectivity success was rejected by handoff preflight: %v", err)
	}
	verified, findErr := findAccount(snapshot.State, account.ID)
	if findErr != nil || verified.VerificationState != "valid" || verified.LastError != "" {
		t.Fatalf("verified connection was not retained: account=%+v err=%v", verified, findErr)
	}
	if !strings.Contains(snapshot.State.RecoveryStatus.LastRecoveryError, "handoff catalog unavailable") {
		t.Fatalf("handoff recovery failure was not reported separately: %+v", snapshot.State.RecoveryStatus)
	}
}

func TestSaveAccountRejectsMutationDuringStorageMigration(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(core.StorageAccount{
		ID: "source", Enabled: true, IsPrimary: true,
		WebdavURL: "https://source.example.test", WebdavUsername: "user", WebdavPassword: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.UpsertAccount(core.StorageAccount{
		ID: "target", Enabled: false,
		WebdavURL: "https://target.example.test", WebdavUsername: "user", WebdavPassword: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BeginStorageMigration(core.StorageMigrationState{
		TransactionID: "tx", SourceAccountID: source.ID, TargetAccountID: target.ID,
	}); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	source.WebdavURL = "https://changed.example.test"
	if _, err := app.SaveAccount(source); !errors.Is(err, errStorageMigrationInProgress) {
		t.Fatalf("save error = %v", err)
	}
	saved, err := findAccount(store.Snapshot(), source.ID)
	if err != nil || saved.WebdavURL == source.WebdavURL {
		t.Fatalf("account changed during migration: %+v, %v", saved, err)
	}
}

func TestSetRecoveryPasswordDoesNotResumeStorageMigrationInBackground(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := store.UpsertAccount(core.StorageAccount{
		Enabled: true, IsPrimary: true,
		WebdavURL: "https://source.example.test", WebdavUsername: "user", WebdavPassword: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.UpsertAccount(core.StorageAccount{
		WebdavURL: "https://target.example.test", WebdavUsername: "user", WebdavPassword: "password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BeginStorageMigration(core.StorageMigrationState{
		TransactionID: "tx-password", SourceAccountID: source.ID, TargetAccountID: target.ID,
	}); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.store = store
	remoteCall := make(chan struct{}, 1)
	app.catalogStoreFn = func(core.StorageAccount) (core.CatalogStore, error) {
		select {
		case remoteCall <- struct{}{}:
		default:
		}
		return nil, errors.New("unexpected background migration")
	}

	snapshot, err := app.SetRecoveryPassword("recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.State.StorageMigration == nil || snapshot.State.StorageMigration.TransactionID != "tx-password" {
		t.Fatalf("recovery password changed migration state: %+v", snapshot.State.StorageMigration)
	}
	select {
	case <-remoteCall:
		t.Fatal("setting a recovery password resumed the migration in the background")
	case <-time.After(150 * time.Millisecond):
	}
	state := store.Snapshot()
	if state.StorageMigration == nil || state.StorageMigration.TransactionID != "tx-password" || state.StorageMigration.LastError != "" {
		t.Fatalf("background work mutated the pending migration: %+v", state.StorageMigration)
	}
}

func TestSetRecoveryPasswordWaitsForRemoteOperationOwnership(t *testing.T) {
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.recoveryPassword = "old-password"
	app.remoteOpsMu.RLock()

	done := make(chan error, 1)
	go func() {
		_, err := app.SetRecoveryPassword("new-password")
		done <- err
	}()

	select {
	case err := <-done:
		app.remoteOpsMu.RUnlock()
		t.Fatalf("password update crossed active remote operation: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if app.recoveryPassword != "old-password" || store.Snapshot().RecoveryStatus.HasRecoveryPassword {
		app.remoteOpsMu.RUnlock()
		t.Fatalf("password changed before ownership transfer: memory=%q status=%+v", app.recoveryPassword, store.Snapshot().RecoveryStatus)
	}

	app.remoteOpsMu.RUnlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("password update did not resume after remote operation completed")
	}
	if app.recoveryPassword != "new-password" || !store.Snapshot().RecoveryStatus.HasRecoveryPassword {
		t.Fatalf("password update was not committed atomically: memory=%q status=%+v", app.recoveryPassword, store.Snapshot().RecoveryStatus)
	}
}

func TestSetRecoveryPasswordWriteFailureKeepsPreviousMemoryState(t *testing.T) {
	dataDir := t.TempDir()
	store, err := core.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.store = store
	app.recoveryPassword = "old-password"
	if err := os.RemoveAll(dataDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataDir, []byte("block state directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := app.SetRecoveryPassword("new-password"); err == nil {
		t.Fatal("password update succeeded despite an unwritable state path")
	}
	status := store.Snapshot().RecoveryStatus
	if app.recoveryPassword != "old-password" || status.HasRecoveryPassword {
		t.Fatalf("failed update left memory and recovery status inconsistent: memory=%q status=%+v", app.recoveryPassword, status)
	}
}
