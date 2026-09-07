package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gamesync/internal/core"
)

type migrationCatalogStore struct {
	mu                         sync.Mutex
	catalog                    core.RemoteCatalog
	credentials                map[string]core.EncryptedCredentialBlob
	manifests                  map[string]core.RemoteManifestRecord
	handoff                    core.StorageHandoff
	catalogGenerationOverride  *int64
	revision                   int64
	dropCatalogGamesOnLoad     bool
	failPreparedSaveAfterWrite bool
	afterPreparedCatalogLoad   func()
	beforeRevisionHandoffSave  func()
	conditionalSaveCalls       int
}

func newMigrationCatalogStore() *migrationCatalogStore {
	return &migrationCatalogStore{credentials: map[string]core.EncryptedCredentialBlob{}, manifests: map[string]core.RemoteManifestRecord{}}
}

func (m *migrationCatalogStore) EnsureSchema(context.Context) error   { return nil }
func (m *migrationCatalogStore) ValidateAccess(context.Context) error { return nil }
func (m *migrationCatalogStore) ClearGameRecords(_ context.Context, gameID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.manifests, gameID)
	return nil
}
func (m *migrationCatalogStore) SaveRemoteCatalog(_ context.Context, catalog core.RemoteCatalog, credentials map[string]core.EncryptedCredentialBlob, _ core.DeviceInfo) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revision++
	catalog.Revision = m.revision
	if m.handoff.TransactionID != "" {
		handoff := m.handoff
		catalog.Handoff = &handoff
		catalog.StorageGeneration = handoff.Generation
	}
	m.catalog = catalog
	m.credentials = credentials
	return m.revision, nil
}
func (m *migrationCatalogStore) SaveRemoteCatalogIfRevision(_ context.Context, catalog core.RemoteCatalog, credentials map[string]core.EncryptedCredentialBlob, _ core.DeviceInfo, expected int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.revision != expected {
		return 0, core.ErrRemoteCatalogChanged
	}
	m.conditionalSaveCalls++
	m.revision++
	catalog.Revision = m.revision
	if m.handoff.TransactionID == "" {
		catalog.Handoff = nil
		catalog.StorageGeneration = 0
	} else {
		handoff := m.handoff
		catalog.Handoff = &handoff
		catalog.StorageGeneration = handoff.Generation
	}
	m.catalog = catalog
	m.credentials = credentials
	return m.revision, nil
}
func (m *migrationCatalogStore) SavePreparedRemoteCatalogIfRevision(_ context.Context, catalog core.RemoteCatalog, credentials map[string]core.EncryptedCredentialBlob, _ core.DeviceInfo, expected int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.revision != expected {
		return 0, core.ErrRemoteCatalogChanged
	}
	if catalog.Handoff == nil || catalog.Handoff.State != core.StorageHandoffPrepared || catalog.StorageGeneration != catalog.Handoff.Generation {
		return 0, core.ErrStorageHandoffChanged
	}
	m.revision++
	catalog.Revision = m.revision
	m.handoff = *catalog.Handoff
	m.catalog = catalog
	m.credentials = credentials
	if m.failPreparedSaveAfterWrite {
		return 0, errors.New("injected failure after prepared catalog write")
	}
	return m.revision, nil
}
func (m *migrationCatalogStore) LoadRemoteCatalog(context.Context) (core.RemoteCatalog, map[string]core.EncryptedCredentialBlob, error) {
	m.mu.Lock()
	catalog := m.catalog
	catalog.Revision = m.revision
	if m.handoff.TransactionID != "" {
		handoff := m.handoff
		catalog.Handoff = &handoff
		catalog.StorageGeneration = handoff.Generation
	}
	if m.catalogGenerationOverride != nil {
		catalog.StorageGeneration = *m.catalogGenerationOverride
	}
	if m.dropCatalogGamesOnLoad {
		catalog.Games = nil
	}
	credentials := m.credentials
	var afterLoad func()
	if catalog.Handoff != nil && catalog.Handoff.State == core.StorageHandoffPrepared {
		afterLoad = m.afterPreparedCatalogLoad
		m.afterPreparedCatalogLoad = nil
	}
	m.mu.Unlock()
	if afterLoad != nil {
		afterLoad()
	}
	return catalog, credentials, nil
}
func (m *migrationCatalogStore) LoadCatalogRevision(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.revision, nil
}
func (m *migrationCatalogStore) IncrementCatalogRevision(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revision++
	return m.revision, nil
}
func (m *migrationCatalogStore) LoadStorageHandoff(context.Context) (core.StorageHandoff, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.handoff, nil
}
func (m *migrationCatalogStore) SaveStorageHandoffIfGeneration(_ context.Context, handoff core.StorageHandoff, expected int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saveStorageHandoffLocked(handoff, expected)
}
func (m *migrationCatalogStore) SaveStorageHandoffIfGenerationAndRevision(_ context.Context, handoff core.StorageHandoff, expectedGeneration, expectedRevision int64) error {
	m.mu.Lock()
	beforeSave := m.beforeRevisionHandoffSave
	m.beforeRevisionHandoffSave = nil
	m.mu.Unlock()
	if beforeSave != nil {
		beforeSave()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.revision != expectedRevision {
		return core.ErrRemoteCatalogChanged
	}
	return m.saveStorageHandoffLocked(handoff, expectedGeneration)
}
func (m *migrationCatalogStore) saveStorageHandoffLocked(handoff core.StorageHandoff, expected int64) error {
	if m.handoff.Generation != expected {
		return core.ErrStorageHandoffChanged
	}
	if handoff.Generation == expected && m.handoff.TransactionID != "" && m.handoff.TransactionID != handoff.TransactionID {
		return core.ErrStorageHandoffChanged
	}
	m.handoff = handoff
	handoffCopy := handoff
	m.revision++
	m.catalog.Revision = m.revision
	m.catalog.Handoff = &handoffCopy
	m.catalog.StorageGeneration = handoff.Generation
	return nil
}
func (m *migrationCatalogStore) ClearPreparedStorageHandoff(_ context.Context, prepared core.StorageHandoff, previous core.StorageHandoff) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.handoff == previous && m.catalog.StorageGeneration == previous.Generation {
		return nil
	}
	if m.handoff.State != core.StorageHandoffPrepared || !storageHandoffMatches(m.handoff, prepared) ||
		m.catalog.StorageGeneration != prepared.Generation {
		return core.ErrStorageHandoffChanged
	}
	m.handoff = previous
	if previous.TransactionID == "" {
		m.catalog.Handoff = nil
	} else {
		copy := previous
		m.catalog.Handoff = &copy
	}
	m.catalog.StorageGeneration = previous.Generation
	m.revision++
	return nil
}
func (m *migrationCatalogStore) LoadRemoteManifest(_ context.Context, gameID string) (core.RemoteManifestRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.manifests[gameID], nil
}
func (m *migrationCatalogStore) SaveRemoteManifest(_ context.Context, record core.RemoteManifestRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.manifests[record.GameID] = record
	return nil
}
func (m *migrationCatalogStore) SaveRemoteManifestIfVersion(_ context.Context, record core.RemoteManifestRecord, expected int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.manifests[record.GameID].Version != expected {
		return errors.New("manifest changed")
	}
	m.manifests[record.GameID] = record
	return nil
}

func (m *migrationCatalogStore) ListRemoteManifestHeads(context.Context) ([]core.RemoteManifestHead, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	heads := make([]core.RemoteManifestHead, 0, len(m.manifests))
	for gameID, record := range m.manifests {
		heads = append(heads, core.RemoteManifestHead{GameID: gameID, Version: record.Version})
	}
	return heads, nil
}

type migrationObjectStore struct {
	mu            sync.Mutex
	objects       map[string][]byte
	puts          map[string]int
	putCount      int
	failPut       int
	failGetBytes  bool
	getBytesCalls int
}

func newMigrationObjectStore() *migrationObjectStore {
	return &migrationObjectStore{objects: map[string][]byte{}, puts: map[string]int{}}
}
func (m *migrationObjectStore) PutObjectFromFile(_ context.Context, key, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putCount++
	if m.failPut > 0 && m.putCount == m.failPut {
		return errors.New("injected object upload failure")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	m.objects[key] = append([]byte(nil), content...)
	m.puts[key]++
	return nil
}
func (m *migrationObjectStore) DownloadObjectToFile(_ context.Context, key, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	content, ok := m.objects[key]
	if !ok {
		return os.ErrNotExist
	}
	return os.WriteFile(path, content, 0o600)
}
func (m *migrationObjectStore) GetObjectBytes(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getBytesCalls++
	if m.failGetBytes {
		return nil, errors.New("GetObjectBytes must not be used during migration inventory")
	}
	content, ok := m.objects[key]
	if !ok {
		return nil, os.ErrNotExist
	}
	return append([]byte(nil), content...), nil
}
func (m *migrationObjectStore) DeleteObject(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}
func (m *migrationObjectStore) ClearPrefix(_ context.Context, prefix string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key := range m.objects {
		if strings.HasPrefix(key, prefix) {
			delete(m.objects, key)
		}
	}
	return nil
}
func (m *migrationObjectStore) ClearGameFiles(ctx context.Context, gameID string) error {
	return m.ClearPrefix(ctx, "games/"+gameID+"/")
}
func (m *migrationObjectStore) FetchAccountUsageBytes(context.Context) (int64, error) { return 0, nil }
func (m *migrationObjectStore) ValidateObjectAccess(context.Context) error            { return nil }

type migrationFixture struct {
	app           *App
	source        core.StorageAccount
	sourceCatalog *migrationCatalogStore
	targetCatalog *migrationCatalogStore
	sourceObjects *migrationObjectStore
	targetObjects *migrationObjectStore
	game          core.Game
}

const (
	migrationSourceURL = "https://dav-a.example.test/remote.php/dav/files/user"
	migrationTargetURL = "https://dav-b.example.test/remote.php/dav/files/user"
	migrationThirdURL  = "https://dav-c.example.test/remote.php/dav/files/user"
)

func migrationAccount(name, serverURL string) core.StorageAccount {
	return core.StorageAccount{
		Name: name, WebdavURL: serverURL, WebdavUsername: "user", WebdavPassword: "secret", WebdavRoot: "GameSync",
	}
}

func normalizedMigrationAccount(t *testing.T, account core.StorageAccount) core.StorageAccount {
	t.Helper()
	normalized, err := core.NormalizeStorageAccount(account)
	if err != nil {
		t.Fatal(err)
	}
	return normalized
}

func newMigrationFixture(t *testing.T) migrationFixture {
	t.Helper()
	dataDir := t.TempDir()
	store, err := core.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	sourceAccount := migrationAccount("WebDAV A", migrationSourceURL)
	sourceAccount.IsPrimary = true
	sourceAccount.Enabled = true
	source, err := store.UpsertAccount(sourceAccount)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkCatalogInitialPullCompleted(); err != nil {
		t.Fatal(err)
	}
	saveDir := filepath.Join(dataDir, "save")
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(saveDir, "profile.dat"), []byte("save-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	coverPath := filepath.Join(dataDir, "cover.png")
	if err := os.WriteFile(coverPath, []byte("cover-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	deviceID := store.Snapshot().Device.ID
	backupRecord := core.BackupRecord{Filename: "backup_manual_test.zip", SourceDeviceID: deviceID, AccountID: source.ID, Type: "manual", Status: core.BackupStatusReady}
	backupPath := core.BackupLocalPathForRecord(dataDir, "game", backupRecord)
	if err := os.MkdirAll(filepath.Dir(backupPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backupPath, []byte("backup-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupHash, err := sha256FileHex(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	backupRecord.SHA256 = backupHash
	backupRecord.ObjectKey = core.BackupObjectKeyForRecord("game", backupRecord)
	game, err := store.UpsertGame(core.Game{
		ID: "game", Name: "Game", SavePath: saveDir, CoverLocalPath: coverPath,
		StorageAccountID: source.ID, Sync: core.SyncConfig{Enabled: true}, BackupRegistry: []core.BackupRecord{backupRecord},
	})
	if err != nil {
		t.Fatal(err)
	}

	sourceCatalog := newMigrationCatalogStore()
	targetCatalog := newMigrationCatalogStore()
	sourceObjects := newMigrationObjectStore()
	targetObjects := newMigrationObjectStore()
	app := NewApp()
	app.store = store
	app.baseDir = dataDir
	app.recoveryPassword = "recovery-password"
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	app.catalogStoreFn = func(account core.StorageAccount) (core.CatalogStore, error) {
		switch account.ID {
		case source.ID:
			return sourceCatalog, nil
		case target.ID:
			return targetCatalog, nil
		default:
			return nil, errors.New("unexpected WebDAV catalog namespace")
		}
	}
	app.objectStoreFn = func(_ context.Context, account core.StorageAccount) (core.ObjectStore, error) {
		switch account.ID {
		case source.ID:
			return sourceObjects, nil
		case target.ID:
			return targetObjects, nil
		default:
			return nil, errors.New("unexpected WebDAV object namespace")
		}
	}
	app.verifyStorageFn = func(_ context.Context, account core.StorageAccount) (core.StorageAccount, error) {
		normalized, err := core.NormalizeStorageAccount(account)
		if err != nil {
			return account, err
		}
		normalized.LastError = ""
		normalized.VerificationState = "valid"
		return normalized, nil
	}
	return migrationFixture{app, source, sourceCatalog, targetCatalog, sourceObjects, targetObjects, game}
}

func migrationTargetRequest() core.StorageSwitchRequest {
	target := migrationAccount("WebDAV B", migrationTargetURL)
	return core.StorageSwitchRequest{
		UseLocalData: true,
		NewAccount:   &target,
	}
}

func TestStorageMigrationRebuildsPreparedTargetAfterDurableLocalDeletion(t *testing.T) {
	fixture := newMigrationFixture(t)
	var deleteErr error
	fixture.targetCatalog.afterPreparedCatalogLoad = func() {
		deleteErr = fixture.app.store.DeleteGame(fixture.game.ID)
	}

	first, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if deleteErr != nil {
		t.Fatalf("delete during prepared publication: %v", deleteErr)
	}
	if first.Status != storageSwitchRetryable || first.TransactionID == "" {
		t.Fatalf("migration committed a stale prepared target: %+v", first)
	}
	migration := fixture.app.store.Snapshot().StorageMigration
	if migration == nil || migration.Phase != core.MigrationPhaseCopying || migration.TargetBaselineCaptured {
		t.Fatalf("durable delete did not invalidate prepared target baseline: %+v", migration)
	}
	if fixture.sourceCatalog.handoff.TransactionID != "" {
		t.Fatalf("source handoff committed before deleted game was removed from target: %+v", fixture.sourceCatalog.handoff)
	}
	if fixture.targetCatalog.handoff.TransactionID != "" || fixture.targetCatalog.catalog.StorageGeneration != 0 {
		t.Fatalf("stale prepared target was not cleared: handoff=%+v generation=%d", fixture.targetCatalog.handoff, fixture.targetCatalog.catalog.StorageGeneration)
	}

	result, err := fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{
		TransactionID:  first.TransactionID,
		ConflictChoice: "local",
	})
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("rebuilt migration result=%+v err=%v", result, err)
	}
	for _, game := range fixture.targetCatalog.catalog.Games {
		if game.ID == fixture.game.ID {
			t.Fatalf("rebuilt target catalog restored deleted game: %+v", fixture.targetCatalog.catalog.Games)
		}
	}
	if _, ok := fixture.targetCatalog.catalog.Tombstones.Games[fixture.game.ID]; !ok {
		t.Fatalf("rebuilt target catalog omitted game tombstone: %+v", fixture.targetCatalog.catalog.Tombstones)
	}
}

func TestStorageMigrationRebuildsPreparedTargetAfterDurablePathlessDeletion(t *testing.T) {
	fixture := newMigrationFixture(t)
	pathless := fixture.game
	pathless.SavePath = ""
	pathless.Sync.Enabled = false
	updated, err := fixture.app.store.UpsertGame(pathless)
	if err != nil {
		t.Fatal(err)
	}
	fixture.game = updated

	var deleteErr error
	fixture.targetCatalog.afterPreparedCatalogLoad = func() {
		deleteErr = fixture.app.store.DeleteGame(fixture.game.ID)
	}
	first, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if deleteErr != nil {
		t.Fatalf("delete pathless game during prepared publication: %v", deleteErr)
	}
	if first.Status != storageSwitchRetryable || first.TransactionID == "" {
		t.Fatalf("migration committed a stale pathless game: %+v", first)
	}
	migration := fixture.app.store.Snapshot().StorageMigration
	if migration == nil || migration.Phase != core.MigrationPhaseCopying || migration.TargetBaselineCaptured {
		t.Fatalf("pathless delete did not invalidate prepared target baseline: %+v", migration)
	}
	if fixture.sourceCatalog.handoff.TransactionID != "" || fixture.targetCatalog.handoff.TransactionID != "" {
		t.Fatalf("handoff survived pathless delete: source=%+v target=%+v", fixture.sourceCatalog.handoff, fixture.targetCatalog.handoff)
	}

	result, err := fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{
		TransactionID:  first.TransactionID,
		ConflictChoice: "local",
	})
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("rebuilt pathless migration result=%+v err=%v", result, err)
	}
	for _, game := range fixture.targetCatalog.catalog.Games {
		if game.ID == fixture.game.ID {
			t.Fatalf("rebuilt target catalog restored pathless game: %+v", fixture.targetCatalog.catalog.Games)
		}
	}
	if _, ok := fixture.targetCatalog.catalog.Tombstones.Games[fixture.game.ID]; !ok {
		t.Fatalf("rebuilt target catalog omitted pathless game tombstone: %+v", fixture.targetCatalog.catalog.Tombstones)
	}
}

func TestMigrationRemoteCatalogIncludesAllRemotePreferences(t *testing.T) {
	fixture := newMigrationFixture(t)
	prefs := fixture.app.store.Snapshot().Preferences
	prefs.AutoSyncOnLaunch = true
	prefs.StartupSyncMode = "all"
	prefs.ConflictPolicy = "remote"
	prefs.BackgroundSyncIntervalSeconds = 60
	prefs.GameCardMode = core.GameCardModeOverlayPersistent
	prefs.RawgAPIKey = "rawg-key"
	prefs.SteamGridDBAPIKey = "steam-grid-key"
	prefs.TagOrder = []string{"rpg", "action"}
	prefs.PinnedTags = []string{"favorite"}
	prefs.SidebarNavOrder = []string{"games", "settings"}
	prefs.FavoriteGames = []string{"game"}
	prefs.SyncSettingsUpdatedAt = time.Now().Add(time.Minute)
	prefs.GameCardModeUpdatedAt = time.Now().Add(2 * time.Minute)
	prefs.RawgAPIKeyUpdatedAt = time.Now().Add(3 * time.Minute)
	prefs.SteamGridDBAPIKeyUpdatedAt = time.Now().Add(4 * time.Minute)
	prefs.TagOrderUpdatedAt = time.Now().Add(5 * time.Minute)
	prefs.PinnedTagsUpdatedAt = time.Now().Add(6 * time.Minute)
	prefs.SidebarNavOrderUpdatedAt = time.Now().Add(7 * time.Minute)
	prefs.FavoriteGamesUpdatedAt = time.Now().Add(8 * time.Minute)
	prefs.GameOrderUpdatedAt = time.Now().Add(9 * time.Minute)
	if err := fixture.app.store.SavePreferences(prefs); err != nil {
		t.Fatal(err)
	}

	saved := fixture.app.store.Snapshot().Preferences
	want := &core.RemotePreferences{
		AutoSyncOnLaunch:              saved.AutoSyncOnLaunch,
		StartupSyncMode:               saved.StartupSyncMode,
		ConflictPolicy:                saved.ConflictPolicy,
		BackgroundSyncIntervalSeconds: saved.BackgroundSyncIntervalSeconds,
		SyncSettingsUpdatedAt:         saved.SyncSettingsUpdatedAt,
		GameCardMode:                  saved.GameCardMode,
		GameCardModeUpdatedAt:         saved.GameCardModeUpdatedAt,
		RawgAPIKey:                    saved.RawgAPIKey,
		SteamGridDBAPIKey:             saved.SteamGridDBAPIKey,
		RawgAPIKeyUpdatedAt:           saved.RawgAPIKeyUpdatedAt,
		SteamGridDBAPIKeyUpdatedAt:    saved.SteamGridDBAPIKeyUpdatedAt,
		TagOrder:                      saved.TagOrder,
		TagOrderUpdatedAt:             saved.TagOrderUpdatedAt,
		PinnedTags:                    saved.PinnedTags,
		PinnedTagsUpdatedAt:           saved.PinnedTagsUpdatedAt,
		SidebarNavOrder:               saved.SidebarNavOrder,
		SidebarNavOrderUpdatedAt:      saved.SidebarNavOrderUpdatedAt,
		FavoriteGames:                 saved.FavoriteGames,
		FavoriteGamesUpdatedAt:        saved.FavoriteGamesUpdatedAt,
		GameOrderUpdatedAt:            saved.GameOrderUpdatedAt,
	}
	handoff := core.StorageHandoff{Generation: 1}
	got := fixture.app.migrationRemoteCatalog(fixture.source, nil, handoff).Preferences
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("migration preferences = %#v, want %#v", got, want)
	}
}

func TestStorageMigrationNeverPublishesRetiredAccountOrCredentials(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if _, err := fixture.app.store.UpsertAccount(target); err != nil {
		t.Fatal(err)
	}
	retired := normalizedMigrationAccount(t, migrationAccount("Retired WebDAV", migrationThirdURL))
	retired.CredentialRevision = "retired-credential-revision"
	retired, err := fixture.app.store.UpsertAccount(retired)
	if err != nil {
		t.Fatal(err)
	}
	game := fixture.app.store.Snapshot().Games[0]
	game.BackupRegistry = append(game.BackupRegistry, core.BackupRecord{
		Filename:  "backup_manual_retired.zip",
		AccountID: retired.ID,
		Type:      "manual",
		Status:    core.BackupStatusReady,
	})
	if _, err := fixture.app.store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	deletedAt := time.Now().UTC()
	if !deletedAt.After(retired.CatalogUpdatedAt) {
		deletedAt = retired.CatalogUpdatedAt.Add(time.Nanosecond)
	}
	if err := fixture.app.store.MergeRemoteCatalog(core.RemoteCatalog{
		Tombstones: core.CatalogTombstones{Accounts: map[string]time.Time{retired.ID: deletedAt}},
	}); err != nil {
		t.Fatal(err)
	}
	state := fixture.app.store.Snapshot()
	retiredRetained := false
	for _, account := range state.Accounts {
		if account.ID == retired.ID {
			retiredRetained = true
			if account.Enabled || account.IsPrimary || !accountRetiredByTombstone(state, account) {
				t.Fatalf("retired cleanup account was not retained in fail-closed state: %+v", account)
			}
		}
	}
	if !retiredRetained {
		t.Fatal("retired account fixture was pruned despite its historical backup reference")
	}
	retiredBlob, err := core.EncryptAccountCredentials(retired, fixture.app.recoveryPassword)
	if err != nil {
		t.Fatal(err)
	}
	fixture.targetCatalog.credentials[retired.ID] = retiredBlob

	migration := core.StorageMigrationState{
		TransactionID:          "retired-account-publication",
		SourceAccountID:        fixture.source.ID,
		TargetAccountID:        target.ID,
		Phase:                  core.MigrationPhaseCopying,
		Generation:             1,
		TargetBaselineCaptured: true,
		TargetManifestVersion:  map[string]int{},
		TargetManifestTokens:   map[string]string{},
	}
	prepared := storageMigrationHandoff(migration, state.Device.ID, core.StorageHandoffPrepared)
	for _, account := range fixture.app.migrationRemoteCatalog(target, nil, prepared).Accounts {
		if account.ID == retired.ID {
			t.Fatalf("migration catalog retained retired account before publication: %+v", account)
		}
	}
	if err := fixture.app.publishPreparedTarget(migration, target, nil, map[string]core.SyncManifest{}); err != nil {
		t.Fatal(err)
	}
	assertNotPublished := func(stage string) {
		t.Helper()
		catalog, credentials, loadErr := fixture.targetCatalog.LoadRemoteCatalog(context.Background())
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		for _, account := range catalog.Accounts {
			if account.ID == retired.ID {
				t.Fatalf("%s catalog republished retired account: %+v", stage, account)
			}
		}
		if _, ok := credentials[retired.ID]; ok {
			t.Fatalf("%s catalog republished retired credential", stage)
		}
		if got := catalog.Tombstones.Accounts[retired.ID]; !got.Equal(deletedAt) {
			t.Fatalf("%s catalog tombstone = %v, want %v", stage, got, deletedAt)
		}
	}
	assertNotPublished("prepared")

	committed := storageMigrationHandoff(migration, state.Device.ID, core.StorageHandoffCommitted)
	if err := fixture.targetCatalog.SaveStorageHandoffIfGeneration(context.Background(), committed, migration.Generation); err != nil {
		t.Fatal(err)
	}
	assertNotPublished("committed")
	catalog, _, err := fixture.targetCatalog.LoadRemoteCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Handoff == nil || catalog.Handoff.State != core.StorageHandoffCommitted {
		t.Fatalf("target handoff did not reach committed state: %+v", catalog.Handoff)
	}
}

func TestStorageMigrationDisabledSyncUsesRemoteSaveData(t *testing.T) {
	fixture := newMigrationFixture(t)
	game := fixture.game
	game.Sync.Enabled = false
	if _, err := fixture.app.store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	remoteContent := []byte("remote-save-data")
	remoteHash := fmt.Sprintf("%x", sha256.Sum256(remoteContent))
	remoteKey := fmt.Sprintf("games/%s/objects/%s", game.ID, remoteHash)
	fixture.sourceObjects.objects[remoteKey] = remoteContent
	fixture.sourceCatalog.manifests[game.ID] = core.RemoteManifestRecord{
		GameID:  game.ID,
		Version: 7,
		Manifest: core.SyncManifest{
			Version: 7,
			Hash:    "remote-manifest",
			Files: []core.ManifestFile{{
				Path: "profile.dat", Size: int64(len(remoteContent)), SHA256: remoteHash,
			}},
			TotalBytes: int64(len(remoteContent)),
		},
	}

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("migration result=%+v err=%v", result, err)
	}
	if got := string(fixture.targetObjects.objects[remoteKey]); got != string(remoteContent) {
		t.Fatalf("migrated save object = %q, want remote content %q", got, remoteContent)
	}
	manifest := fixture.targetCatalog.manifests[game.ID].Manifest
	if manifest.Hash != "remote-manifest" || len(manifest.Files) != 1 || manifest.Files[0].SHA256 != remoteHash {
		t.Fatalf("target manifest did not come from source WebDAV: %+v", manifest)
	}
}

func TestStorageMigrationDisabledSyncWithEmptyRemoteDoesNotUseLocalSave(t *testing.T) {
	fixture := newMigrationFixture(t)
	game := fixture.game
	game.Sync.Enabled = false
	if _, err := fixture.app.store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("migration result=%+v err=%v", result, err)
	}
	if record := fixture.targetCatalog.manifests[game.ID]; record.Version != 0 || len(record.Manifest.Files) != 0 {
		t.Fatalf("empty source WebDAV unexpectedly produced a target manifest: %+v", record)
	}
	for key := range fixture.targetObjects.objects {
		if strings.HasPrefix(key, "games/"+game.ID+"/objects/") {
			t.Fatalf("local save leaked into target while sync was disabled: %s", key)
		}
	}
}

func TestBuildStorageMigrationInventoryPreservesDisabledGameRoutes(t *testing.T) {
	fixture := newMigrationFixture(t)
	state := fixture.app.store.Snapshot()
	source, err := findAccount(state, fixture.game.StorageAccountID)
	if err != nil {
		t.Fatal(err)
	}
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	archivedSave := filepath.Join(fixture.app.store.DataDir(), "archived-save")
	if err := os.MkdirAll(archivedSave, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archivedSave, "profile.dat"), []byte("archived"), 0o600); err != nil {
		t.Fatal(err)
	}
	archived, err := fixture.app.store.UpsertGame(core.Game{
		ID: "archived", Name: "Archived", SavePath: archivedSave,
		ManagementDisabled: true, SteamAppID: "123",
		StorageAccountID: source.ID, BackupStorageAccountID: source.ID, AutoBackupAccountID: source.ID,
		CoverCloudAccountID: source.ID, CoverCloudKey: "covers/archived.jpg",
		Anchor:         core.SyncAnchor{StorageAccountID: source.ID},
		BackupRegistry: []core.BackupRecord{{Filename: "backup.zip", AccountID: source.ID, ObjectKey: "backups/backup.zip", Status: core.BackupStatusReady}},
	})
	if err != nil {
		t.Fatal(err)
	}

	items, manifests, games, versions, err := fixture.app.buildStorageMigrationInventory(fixture.app.store.Snapshot(), source, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.GameID == archived.ID {
			t.Fatalf("disabled game produced migration item: %+v", item)
		}
	}
	if _, ok := manifests[archived.ID]; ok {
		t.Fatal("disabled game produced migration manifest")
	}
	if _, ok := versions[archived.ID]; ok {
		t.Fatal("disabled game loaded remote manifest version")
	}
	var got core.Game
	for _, game := range games {
		if game.ID == archived.ID {
			got = game
		}
	}
	if got.ID == "" {
		t.Fatal("disabled game was removed from target catalog")
	}
	if got.StorageAccountID != source.ID || got.BackupStorageAccountID != source.ID || got.AutoBackupAccountID != source.ID || got.CoverCloudAccountID != source.ID || got.Anchor.StorageAccountID != source.ID || got.BackupRegistry[0].AccountID != source.ID {
		t.Fatalf("disabled game routes were rewritten: %+v", got)
	}
}

func TestBuildStorageMigrationInventoryAggregatesUnavailableBackups(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	game, err := findGame(fixture.app.store.Snapshot(), fixture.game.ID)
	if err != nil {
		t.Fatal(err)
	}
	game.BackupRegistry = []core.BackupRecord{
		{Filename: "backup_manual_one.zip", ObjectKey: "backups/game/device-a/backup_manual_one.zip", AccountID: "missing-a", Type: "manual", Status: core.BackupStatusReady},
		{Filename: "backup_manual_two.zip", ObjectKey: "backups/game/device-b/backup_manual_two.zip", AccountID: "missing-b", Type: "manual", Status: core.BackupStatusReady},
	}
	game.BackupLocations = map[string]string{}
	if _, err := fixture.app.store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	if err := fixture.app.store.BeginStorageMigration(core.StorageMigrationState{TransactionID: "unavailable-inventory", SourceAccountID: fixture.source.ID, TargetAccountID: target.ID}); err != nil {
		t.Fatal(err)
	}

	items, _, _, _, err := fixture.app.buildStorageMigrationInventory(fixture.app.store.Snapshot(), fixture.source, target)
	if err != nil {
		t.Fatal(err)
	}
	unavailable := unavailableMigrationBackups(items)
	if len(unavailable) != 2 {
		t.Fatalf("unavailable backups = %+v, want both records", unavailable)
	}
}

func TestBuildStorageMigrationInventoryAggregatesUnreadableBackupObjects(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	game, err := findGame(fixture.app.store.Snapshot(), fixture.game.ID)
	if err != nil {
		t.Fatal(err)
	}
	game.BackupRegistry = []core.BackupRecord{
		{Filename: "backup_manual_missing_one.zip", ObjectKey: "backups/game/device-a/backup_manual_missing_one.zip", AccountID: fixture.source.ID, Type: "manual", Status: core.BackupStatusReady, SHA256: strings.Repeat("a", 64)},
		{Filename: "backup_manual_missing_two.zip", ObjectKey: "backups/game/device-b/backup_manual_missing_two.zip", AccountID: fixture.source.ID, Type: "manual", Status: core.BackupStatusReady, SHA256: strings.Repeat("b", 64)},
	}
	game.BackupLocations = map[string]string{}
	if _, err := fixture.app.store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	if err := fixture.app.store.BeginStorageMigration(core.StorageMigrationState{TransactionID: "unreadable-inventory", SourceAccountID: fixture.source.ID, TargetAccountID: target.ID}); err != nil {
		t.Fatal(err)
	}

	items, _, _, _, err := fixture.app.buildStorageMigrationInventory(fixture.app.store.Snapshot(), fixture.source, target)
	if err != nil {
		t.Fatal(err)
	}
	unavailable := unavailableMigrationBackups(items)
	if len(unavailable) != 2 {
		t.Fatalf("unreadable backups = %+v, want both records", unavailable)
	}
	for _, item := range unavailable {
		if item.UnavailableReason == "" {
			t.Fatalf("unreadable backup is missing a reason: %+v", item)
		}
	}
}

func TestBuildStorageMigrationInventoryStreamsBackupWithoutSHA(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	game, err := findGame(fixture.app.store.Snapshot(), fixture.game.ID)
	if err != nil {
		t.Fatal(err)
	}
	record := core.BackupRecord{
		Filename: "backup_manual_legacy.zip", ObjectKey: "backups/game/device-old/backup_manual_legacy.zip",
		AccountID: fixture.source.ID, SourceDeviceID: "device-old", Type: "manual", Status: core.BackupStatusReady,
	}
	game.BackupRegistry = []core.BackupRecord{record}
	game.BackupLocations = map[string]string{}
	if _, err := fixture.app.store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	fixture.sourceObjects.objects[record.ObjectKey] = bytes.Repeat([]byte("migration-stream"), 128*1024)
	fixture.sourceObjects.failGetBytes = true
	if err := fixture.app.store.BeginStorageMigration(core.StorageMigrationState{TransactionID: "stream-inventory", SourceAccountID: fixture.source.ID, TargetAccountID: target.ID}); err != nil {
		t.Fatal(err)
	}

	items, _, _, _, err := fixture.app.buildStorageMigrationInventory(fixture.app.store.Snapshot(), fixture.source, target)
	if err != nil {
		t.Fatal(err)
	}
	var backup *core.StorageMigrationItem
	for index := range items {
		if items[index].Kind == "backup" {
			backup = &items[index]
			break
		}
	}
	if backup == nil || backup.SHA256 == "" || backup.Size == 0 || backup.LocalPath == "" {
		t.Fatalf("streamed backup inventory is incomplete: %+v", backup)
	}
	if fixture.sourceObjects.getBytesCalls != 0 {
		t.Fatalf("GetObjectBytes was called %d times", fixture.sourceObjects.getBytesCalls)
	}
}

func TestMigratedGamesForTargetPreservesDisabledGameRoutes(t *testing.T) {
	active := core.Game{ID: "active", StorageAccountID: "source", BackupStorageAccountID: "source"}
	archived := core.Game{
		ID: "archived", ManagementDisabled: true,
		StorageAccountID: "source", BackupStorageAccountID: "source", AutoBackupAccountID: "source",
		CoverCloudAccountID: "source", CoverCloudKey: "covers/archived.jpg",
		BackupRegistry: []core.BackupRecord{{Filename: "backup.zip", AccountID: "source", ObjectKey: "backups/backup.zip"}},
	}

	got := migratedGamesForTarget([]core.Game{active, archived}, "target")
	if got[0].StorageAccountID != "target" {
		t.Fatalf("managed game was not routed to target: %+v", got[0])
	}
	if got[1].StorageAccountID != "source" || got[1].BackupStorageAccountID != "source" || got[1].AutoBackupAccountID != "source" || got[1].CoverCloudAccountID != "source" || got[1].BackupRegistry[0].AccountID != "source" {
		t.Fatalf("disabled game routes changed: %+v", got[1])
	}
}

func TestStorageMigrationCopiesAllObjectsAndCommitsBothEnds(t *testing.T) {
	fixture := newMigrationFixture(t)
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchCompleted {
		t.Fatalf("switch result = %+v", result)
	}
	state := fixture.app.store.Snapshot()
	primary, err := findPrimaryAccount(state)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if err != nil || primary.ID != target.ID {
		t.Fatalf("primary = %+v, %v", primary, err)
	}
	if primary.LastError != "" || primary.VerificationState != "valid" {
		t.Fatalf("migrated WebDAV primary retained an error: %+v", primary)
	}
	source, err := findAccount(state, fixture.source.ID)
	if err != nil || source.IsPrimary || source.Enabled {
		t.Fatalf("source WebDAV connection was not retained as inactive: %+v, %v", source, err)
	}
	if state.StorageMigration != nil || state.StorageGeneration != 1 {
		t.Fatalf("migration was not finalized: %+v", state.StorageMigration)
	}
	if fixture.sourceCatalog.handoff.State != core.StorageHandoffCommitted || fixture.targetCatalog.handoff.State != core.StorageHandoffCommitted {
		t.Fatalf("handoffs source=%+v target=%+v", fixture.sourceCatalog.handoff, fixture.targetCatalog.handoff)
	}
	if len(fixture.targetObjects.objects) != 3 {
		t.Fatalf("target objects = %v", fixture.targetObjects.objects)
	}
	game, err := findGame(state, fixture.game.ID)
	if err != nil {
		t.Fatal(err)
	}
	if game.CoverCloudAccountID != primary.ID || !strings.Contains(game.CoverCloudKey, "/") {
		t.Fatalf("cover route = %s %s", game.CoverCloudAccountID, game.CoverCloudKey)
	}
	if game.BackupRegistry[0].AccountID != primary.ID || game.BackupRegistry[0].ObjectKey == "" {
		t.Fatalf("backup route = %+v", game.BackupRegistry[0])
	}
}

func TestPublishPreparedTargetRotatesCredentialsWhenLocalPasswordIsAvailable(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if _, err := fixture.app.store.UpsertAccount(target); err != nil {
		t.Fatal(err)
	}
	blob, err := core.EncryptAccountCredentials(target, "correct-recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	publicTarget := target
	publicTarget.WebdavPassword = ""
	publicTarget.CredentialsBackedUp = true
	fixture.targetCatalog.catalog = core.RemoteCatalog{Accounts: []core.StorageAccount{publicTarget}}
	fixture.targetCatalog.credentials[target.ID] = blob
	fixture.targetCatalog.revision = 4
	fixture.app.recoveryPassword = "new-recovery-password"

	migration := core.StorageMigrationState{
		TransactionID: "credential-rotation", SourceAccountID: fixture.source.ID,
		TargetAccountID: target.ID, Generation: 1,
	}
	games := []core.Game{{ID: "published", Name: "Published", StorageAccountID: target.ID}}
	manifests := map[string]core.SyncManifest{"published": {}}
	if err := fixture.app.publishPreparedTarget(migration, target, games, manifests); err != nil {
		t.Fatal(err)
	}
	rotated := fixture.targetCatalog.credentials[target.ID]
	if rotated == blob {
		t.Fatal("target credential blob was not rotated")
	}
	restored, err := core.DecryptAccountCredentials(publicTarget, rotated, "new-recovery-password")
	if err != nil || restored.WebdavPassword != target.WebdavPassword {
		t.Fatalf("rotated target credential = %+v, err = %v", restored, err)
	}
	if len(fixture.targetCatalog.manifests) != 1 || fixture.targetCatalog.handoff.TransactionID != migration.TransactionID {
		t.Fatalf("migration was not published: manifests=%+v handoff=%+v", fixture.targetCatalog.manifests, fixture.targetCatalog.handoff)
	}
}

func TestPublishPreparedTargetDoesNotOverwriteCredentialsAfterDecryptFailure(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if _, err := fixture.app.store.UpsertAccount(target); err != nil {
		t.Fatal(err)
	}
	blob, err := core.EncryptAccountCredentials(target, "correct-recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	publicTarget := target
	publicTarget.WebdavPassword = ""
	publicTarget.CredentialsBackedUp = true
	fixture.targetCatalog.catalog = core.RemoteCatalog{Accounts: []core.StorageAccount{publicTarget}}
	fixture.targetCatalog.credentials[target.ID] = blob
	fixture.targetCatalog.revision = 4
	fixture.app.recoveryPassword = "wrong-recovery-password"

	migration := core.StorageMigrationState{
		TransactionID: "credential-guard", SourceAccountID: fixture.source.ID,
		TargetAccountID: target.ID, Generation: 1,
	}
	games := []core.Game{{ID: "not-published", Name: "Not Published"}}
	manifests := map[string]core.SyncManifest{"not-published": {}}
	if err := fixture.app.publishPreparedTarget(migration, publicTarget, games, manifests); err == nil || !strings.Contains(err.Error(), msgRecoveryPasswordDecryptFailed) {
		t.Fatalf("publish error = %v", err)
	}
	if fixture.targetCatalog.revision != 4 {
		t.Fatalf("failed decryption advanced target revision to %d", fixture.targetCatalog.revision)
	}
	if fixture.targetCatalog.credentials[target.ID] != blob {
		t.Fatal("failed decryption replaced the target credential blob")
	}
	if len(fixture.targetCatalog.manifests) != 0 || fixture.targetCatalog.handoff.TransactionID != "" {
		t.Fatalf("failed decryption partially published migration: manifests=%+v handoff=%+v", fixture.targetCatalog.manifests, fixture.targetCatalog.handoff)
	}
}

func TestStorageMigrationResumeSkipsVerifiedObjects(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetObjects.failPut = 2
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchRetryable {
		t.Fatalf("initial result = %+v", result)
	}
	migration := fixture.app.store.Snapshot().StorageMigration
	if migration == nil {
		t.Fatal("migration state was not persisted")
	}
	var verifiedKey string
	for _, item := range migration.Items {
		if item.Status == core.MigrationItemVerified {
			verifiedKey = item.TargetKey
			break
		}
	}
	if verifiedKey == "" || fixture.targetObjects.puts[verifiedKey] != 1 {
		t.Fatalf("verified object before resume = %q, puts=%v", verifiedKey, fixture.targetObjects.puts)
	}
	fixture.targetObjects.failPut = 0
	result, err = fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{TransactionID: migration.TransactionID, ConflictChoice: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchCompleted {
		t.Fatalf("resume result = %+v", result)
	}
	if fixture.targetObjects.puts[verifiedKey] != 1 {
		t.Fatalf("verified object was uploaded again: %v", fixture.targetObjects.puts)
	}
}

func TestStorageMigrationTargetDataRequiresExplicitLocalChoiceOrCancel(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.catalog = core.RemoteCatalog{Games: []core.Game{{ID: "remote-game", Name: "Remote"}}}
	request := migrationTargetRequest()
	request.UseLocalData = false
	result, err := fixture.app.SwitchStoragePrimary(request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchPaused || result.TransactionID == "" {
		t.Fatalf("paused result = %+v", result)
	}
	primary, err := findPrimaryAccount(fixture.app.store.Snapshot())
	if err != nil || primary.ID != fixture.source.ID {
		t.Fatalf("primary changed before explicit choice: %+v, %v", primary, err)
	}
	if _, err := fixture.app.CancelStorageMigration(result.TransactionID); err != nil {
		t.Fatal(err)
	}
	state := fixture.app.store.Snapshot()
	if state.StorageMigration != nil {
		t.Fatalf("migration was not canceled: %+v", state.StorageMigration)
	}
	primary, err = findPrimaryAccount(state)
	if err != nil || primary.ID != fixture.source.ID {
		t.Fatalf("cancel changed primary: %+v, %v", primary, err)
	}
}

func TestStorageMigrationExplicitLocalChoiceUsesGenerationAboveTargetBaseline(t *testing.T) {
	fixture := newMigrationFixture(t)
	previous := core.StorageHandoff{
		TransactionID: "target-previous", SourceAccountID: "target-old-source", TargetAccountID: "target-old-target",
		State: core.StorageHandoffCommitted, Generation: 5,
	}
	fixture.targetCatalog.handoff = previous
	fixture.targetCatalog.catalog.Handoff = &previous
	fixture.targetCatalog.catalog.StorageGeneration = previous.Generation

	request := migrationTargetRequest()
	request.UseLocalData = false
	paused, err := fixture.app.SwitchStoragePrimary(request)
	if err != nil {
		t.Fatal(err)
	}
	if paused.Status != storageSwitchPaused || paused.TransactionID == "" {
		t.Fatalf("initial result = %+v", paused)
	}
	if got := fixture.app.store.Snapshot().StorageMigration; got == nil || !got.TargetBaselineCaptured || !got.TargetChanged {
		t.Fatalf("target baseline was not persisted before confirmation: %+v", got)
	}

	result, err := fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{
		TransactionID: paused.TransactionID, ConflictChoice: "local",
	})
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("resume result=%+v err=%v", result, err)
	}
	state := fixture.app.store.Snapshot()
	if state.StorageGeneration != previous.Generation+1 {
		t.Fatalf("storage generation = %d, want %d", state.StorageGeneration, previous.Generation+1)
	}
	if fixture.sourceCatalog.handoff.Generation != previous.Generation+1 || fixture.targetCatalog.handoff.Generation != previous.Generation+1 {
		t.Fatalf("handoff generations: source=%+v target=%+v", fixture.sourceCatalog.handoff, fixture.targetCatalog.handoff)
	}
}

func TestStorageMigrationExplicitLocalChoiceRejectsTargetChangeAfterPrompt(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.catalog = core.RemoteCatalog{Games: []core.Game{{ID: "remote-game", Name: "Remote"}}}
	request := migrationTargetRequest()
	request.UseLocalData = false
	paused, err := fixture.app.SwitchStoragePrimary(request)
	if err != nil || paused.Status != storageSwitchPaused {
		t.Fatalf("initial result=%+v err=%v", paused, err)
	}
	baseline := fixture.app.store.Snapshot().StorageMigration
	if baseline == nil || !baseline.TargetBaselineCaptured {
		t.Fatalf("target baseline was not captured: %+v", baseline)
	}
	fixture.targetCatalog.mu.Lock()
	fixture.targetCatalog.revision++
	fixture.targetCatalog.catalog.Revision = fixture.targetCatalog.revision
	fixture.targetCatalog.catalog.Games = append(fixture.targetCatalog.catalog.Games, core.Game{ID: "concurrent", Name: "Concurrent"})
	fixture.targetCatalog.mu.Unlock()

	result, err := fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{
		TransactionID: paused.TransactionID, ConflictChoice: "local",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchTargetChanged {
		t.Fatalf("resume result = %+v, want target_changed", result)
	}
	state := fixture.app.store.Snapshot()
	if state.StorageGeneration != 0 || fixture.sourceCatalog.handoff.TransactionID != "" || fixture.targetObjects.putCount != 0 {
		t.Fatalf("changed target was overwritten: generation=%d source=%+v puts=%d", state.StorageGeneration, fixture.sourceCatalog.handoff, fixture.targetObjects.putCount)
	}
}

func TestStorageMigrationFailsClosedWhenExplicitGameRouteIsMissing(t *testing.T) {
	fixture := newMigrationFixture(t)
	orphan, err := fixture.app.store.UpsertAccount(migrationAccount("Orphan WebDAV", migrationThirdURL))
	if err != nil {
		t.Fatal(err)
	}
	game := fixture.game
	game.StorageAccountID = orphan.ID
	if _, err := fixture.app.store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	state := fixture.app.store.Snapshot()
	accounts := make([]core.StorageAccount, 0, len(state.Accounts))
	for _, account := range state.Accounts {
		if account.ID != orphan.ID {
			accounts = append(accounts, account)
		}
	}
	state.Accounts = accounts
	got, err := findGame(state, game.ID)
	if err != nil || got.StorageAccountID != orphan.ID {
		t.Fatalf("fixture did not retain the explicit orphaned route: game=%+v err=%v", got, err)
	}

	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	_, _, _, _, err = fixture.app.buildStorageMigrationInventory(state, fixture.source, target)
	if err == nil || !strings.Contains(err.Error(), "存档存储路由不可用") {
		t.Fatalf("migration error = %v", err)
	}
	if fixture.targetObjects.putCount != 0 || fixture.sourceCatalog.handoff.State == core.StorageHandoffCommitted {
		t.Fatalf("missing explicit route was silently redirected: puts=%d handoff=%+v", fixture.targetObjects.putCount, fixture.sourceCatalog.handoff)
	}
}

func TestPublishPreparedTargetRejectsChangedTargetCatalogBaseline(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if _, err := fixture.app.store.UpsertAccount(target); err != nil {
		t.Fatal(err)
	}
	fixture.targetCatalog.catalog = core.RemoteCatalog{Games: []core.Game{{ID: "concurrent", Name: "Concurrent"}}}
	fixture.targetCatalog.revision = 1
	migration := core.StorageMigrationState{
		TransactionID: "target-catalog-race", SourceAccountID: fixture.source.ID, TargetAccountID: target.ID,
		Generation: 1, TargetBaselineCaptured: true, TargetRevision: 0,
		TargetManifestVersion: map[string]int{}, TargetManifestTokens: map[string]string{},
	}

	err := fixture.app.publishPreparedTarget(migration, target, []core.Game{{ID: "migration", Name: "Migration"}}, map[string]core.SyncManifest{})
	if !errors.Is(err, core.ErrRemoteCatalogChanged) {
		t.Fatalf("publish error = %v, want ErrRemoteCatalogChanged", err)
	}
	if len(fixture.targetCatalog.catalog.Games) != 1 || fixture.targetCatalog.catalog.Games[0].ID != "concurrent" {
		t.Fatalf("concurrent target catalog was overwritten: %+v", fixture.targetCatalog.catalog)
	}
}

func TestPublishPreparedTargetRejectsChangedTargetManifestSet(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if _, err := fixture.app.store.UpsertAccount(target); err != nil {
		t.Fatal(err)
	}
	fixture.targetCatalog.manifests["concurrent"] = core.RemoteManifestRecord{GameID: "concurrent", Version: 1, Manifest: core.SyncManifest{Hash: "other"}}
	migration := core.StorageMigrationState{
		TransactionID: "target-manifest-race", SourceAccountID: fixture.source.ID, TargetAccountID: target.ID,
		Generation: 1, TargetBaselineCaptured: true, TargetRevision: 0,
		TargetManifestVersion: map[string]int{}, TargetManifestTokens: map[string]string{},
	}

	err := fixture.app.publishPreparedTarget(migration, target, []core.Game{{ID: "migration", Name: "Migration"}}, map[string]core.SyncManifest{})
	if !errors.Is(err, core.ErrRemoteManifestChanged) {
		t.Fatalf("publish error = %v, want ErrRemoteManifestChanged", err)
	}
}

func TestCancelTargetReadyMigrationClearsPreparedTargetHandoff(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if _, err := fixture.app.store.UpsertAccount(target); err != nil {
		t.Fatal(err)
	}
	previous := core.StorageHandoff{
		TransactionID: "old", SourceAccountID: "old-source", TargetAccountID: fixture.source.ID,
		State: core.StorageHandoffCommitted, Generation: 1,
	}
	if err := fixture.app.store.FollowStorageHandoff(fixture.source, fixture.app.store.Snapshot().Games, previous); err != nil {
		t.Fatal(err)
	}
	migration := core.StorageMigrationState{
		TransactionID: "cancel-prepared", SourceAccountID: fixture.source.ID, TargetAccountID: target.ID,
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

	if _, err := fixture.app.CancelStorageMigration(migration.TransactionID); err != nil {
		t.Fatal(err)
	}
	if fixture.targetCatalog.handoff.TransactionID != previous.TransactionID || fixture.targetCatalog.handoff.Generation != previous.Generation {
		t.Fatalf("prepared target handoff was not restored: %+v", fixture.targetCatalog.handoff)
	}
	if fixture.app.store.Snapshot().StorageMigration != nil {
		t.Fatal("local migration state was retained after successful cleanup")
	}
}

func TestStorageMigrationTargetNonGameDataRequiresExplicitLocalChoice(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name    string
		prepare func(*migrationCatalogStore)
	}{
		{name: "account", prepare: func(store *migrationCatalogStore) {
			store.catalog.Accounts = []core.StorageAccount{{ID: "remote-account"}}
		}},
		{name: "credentials", prepare: func(store *migrationCatalogStore) {
			store.credentials["remote-account"] = core.EncryptedCredentialBlob{Ciphertext: "existing"}
		}},
		{name: "preferences", prepare: func(store *migrationCatalogStore) {
			store.catalog.Preferences = &core.RemotePreferences{}
		}},
		{name: "tombstones", prepare: func(store *migrationCatalogStore) {
			store.catalog.Tombstones = core.CatalogTombstones{Games: map[string]time.Time{"deleted-game": now}}
		}},
		{name: "handoff", prepare: func(store *migrationCatalogStore) {
			handoff := core.StorageHandoff{
				TransactionID: "existing-handoff", SourceAccountID: "existing-source", TargetAccountID: "existing-target",
				Generation: 1, State: core.StorageHandoffPrepared,
			}
			store.catalog.Handoff = &handoff
			store.catalog.StorageGeneration = handoff.Generation
		}},
		{name: "storage-generation", prepare: func(store *migrationCatalogStore) {
			store.catalog.StorageGeneration = 1
		}},
		{name: "revision", prepare: func(store *migrationCatalogStore) {
			store.revision = 1
		}},
		{name: "manifest-only", prepare: func(store *migrationCatalogStore) {
			store.manifests["remote-game"] = core.RemoteManifestRecord{GameID: "remote-game", Version: 1}
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newMigrationFixture(t)
			test.prepare(fixture.targetCatalog)
			request := migrationTargetRequest()
			request.UseLocalData = false
			result, err := fixture.app.SwitchStoragePrimary(request)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != storageSwitchPaused || result.TransactionID == "" || result.ConflictGameID == "" {
				t.Fatalf("paused result = %+v", result)
			}
			if fixture.targetObjects.putCount != 0 {
				t.Fatalf("target objects were copied before explicit choice: %d", fixture.targetObjects.putCount)
			}
			if fixture.sourceCatalog.handoff.State == core.StorageHandoffCommitted {
				t.Fatalf("source handoff committed before explicit choice: %+v", fixture.sourceCatalog.handoff)
			}
		})
	}
}

func TestStorageMigrationEmptyTargetSchemaIsNotBusinessData(t *testing.T) {
	store := newMigrationCatalogStore()
	hasData, err := targetStorageHasBusinessData(context.Background(), store, core.RemoteCatalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hasData {
		t.Fatal("empty target schema was treated as existing business data")
	}
}

func TestStorageMigrationMissingManagedGameReadbackDoesNotCommitSourceHandoff(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.dropCatalogGamesOnLoad = true

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchRetryable || !strings.Contains(result.Message, "missing managed game") {
		t.Fatalf("migration result = %+v", result)
	}
	if fixture.sourceCatalog.handoff.State == core.StorageHandoffCommitted {
		t.Fatalf("source handoff committed after incomplete target readback: %+v", fixture.sourceCatalog.handoff)
	}
	state := fixture.app.store.Snapshot()
	primary, findErr := findPrimaryAccount(state)
	if findErr != nil || primary.ID != fixture.source.ID {
		t.Fatalf("primary changed after incomplete target readback: primary=%+v err=%v", primary, findErr)
	}
}

func TestRemoteDeviceFollowsCommittedStorageHandoff(t *testing.T) {
	fixture := newMigrationFixture(t)
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("prepare migration: result=%+v err=%v", result, err)
	}
	fixture.targetCatalog.mu.Lock()
	prepared := fixture.targetCatalog.handoff
	prepared.State = core.StorageHandoffPrepared
	prepared.CommittedAt = time.Time{}
	fixture.targetCatalog.handoff = prepared
	fixture.targetCatalog.catalog.Handoff = &prepared
	targetRevisionBeforeFollow := fixture.targetCatalog.revision
	fixture.targetCatalog.mu.Unlock()

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	finalState := fixture.app.store.Snapshot()
	source, err := findAccount(finalState, fixture.source.ID)
	if err != nil {
		t.Fatal(err)
	}
	source.Enabled = true
	source.IsPrimary = true
	if _, err := followerStore.UpsertAccount(source); err != nil {
		t.Fatal(err)
	}
	followerGame := fixture.game
	followerGame.StorageAccountID = source.ID
	if _, err := followerStore.UpsertGame(followerGame); err != nil {
		t.Fatal(err)
	}

	follower := NewApp()
	follower.store = followerStore
	follower.recoveryPassword = "recovery-password"
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn
	finish, err := follower.beginRemoteOperation()
	if err != nil {
		t.Fatal(err)
	}
	finish()
	state := followerStore.Snapshot()
	primary, err := findPrimaryAccount(state)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if err != nil || primary.ID != target.ID || state.StorageGeneration != 1 {
		t.Fatalf("follower primary=%+v generation=%d err=%v", primary, state.StorageGeneration, err)
	}
	fixture.targetCatalog.mu.Lock()
	targetRevisionAfterFollow := fixture.targetCatalog.revision
	fixture.targetCatalog.mu.Unlock()
	if targetRevisionAfterFollow != targetRevisionBeforeFollow+1 {
		t.Fatalf("target revision after prepared handoff follow = %d, want %d", targetRevisionAfterFollow, targetRevisionBeforeFollow+1)
	}
	if state.CatalogSync.LastKnownRevision != targetRevisionAfterFollow {
		t.Fatalf("follower catalog revision = %d, want committed target revision %d", state.CatalogSync.LastKnownRevision, targetRevisionAfterFollow)
	}
}

func TestRemoteDeviceRejectsForeignCommittedTargetHandoff(t *testing.T) {
	fixture := newMigrationFixture(t)
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("prepare migration: result=%+v err=%v", result, err)
	}
	original := fixture.sourceCatalog.handoff
	foreign := fixture.targetCatalog.handoff
	foreign.TransactionID = "foreign-target-transaction"
	foreign.SourceAccountID = "foreign-source"
	foreign.Generation++
	fixture.targetCatalog.handoff = foreign
	fixture.targetCatalog.catalog.Handoff = &foreign
	fixture.targetCatalog.catalog.StorageGeneration = foreign.Generation

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := findAccount(fixture.app.store.Snapshot(), fixture.source.ID)
	if err != nil {
		t.Fatal(err)
	}
	source.Enabled = true
	source.IsPrimary = true
	if _, err := followerStore.UpsertAccount(source); err != nil {
		t.Fatal(err)
	}
	follower := NewApp()
	follower.store = followerStore
	follower.recoveryPassword = "recovery-password"
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn

	if _, err := follower.beginRemoteOperation(); !errors.Is(err, errPendingStorageHandoff) {
		t.Fatalf("foreign target handoff error = %v, want pending handoff", err)
	}
	state := followerStore.Snapshot()
	primary, findErr := findPrimaryAccount(state)
	if findErr != nil || primary.ID != source.ID || state.StorageGeneration != 0 {
		t.Fatalf("foreign target handoff was followed: primary=%+v generation=%d err=%v sourceHandoff=%+v", primary, state.StorageGeneration, findErr, original)
	}
}

func TestRemoteDeviceRejectsSameGenerationForeignCommittedHandoff(t *testing.T) {
	fixture := newMigrationFixture(t)
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("prepare migration: result=%+v err=%v", result, err)
	}

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := findAccount(fixture.app.store.Snapshot(), fixture.source.ID)
	if err != nil {
		t.Fatal(err)
	}
	source.Enabled = true
	source.IsPrimary = true
	if _, err := followerStore.UpsertAccount(source); err != nil {
		t.Fatal(err)
	}
	// The local state is already at generation 1, but records a different
	// handoff. A same-generation remote commit must not be silently ignored.
	localHandoff := core.StorageHandoff{
		TransactionID: "local-foreign-transaction", SourceAccountID: source.ID,
		TargetAccountID: source.ID, State: core.StorageHandoffCommitted, Generation: 1,
	}
	if err := followerStore.FollowStorageHandoff(source, nil, localHandoff); err != nil {
		t.Fatal(err)
	}

	follower := NewApp()
	follower.store = followerStore
	follower.recoveryPassword = "recovery-password"
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn
	if _, err := follower.beginRemoteOperation(); !errors.Is(err, errPendingStorageHandoff) {
		t.Fatalf("same-generation foreign handoff error = %v, want pending handoff", err)
	}
	state := followerStore.Snapshot()
	primary, findErr := findPrimaryAccount(state)
	if findErr != nil || primary.ID != source.ID || state.StorageGeneration != 1 {
		t.Fatalf("same-generation foreign handoff changed local state: primary=%+v generation=%d err=%v", primary, state.StorageGeneration, findErr)
	}
}

func TestRemoteDeviceRejectsSourceCatalogGenerationMismatch(t *testing.T) {
	fixture := newMigrationFixture(t)
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("prepare migration: result=%+v err=%v", result, err)
	}
	wrongGeneration := fixture.sourceCatalog.handoff.Generation + 1
	fixture.sourceCatalog.catalogGenerationOverride = &wrongGeneration

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := findAccount(fixture.app.store.Snapshot(), fixture.source.ID)
	if err != nil {
		t.Fatal(err)
	}
	source.Enabled = true
	source.IsPrimary = true
	if _, err := followerStore.UpsertAccount(source); err != nil {
		t.Fatal(err)
	}
	follower := NewApp()
	follower.store = followerStore
	follower.recoveryPassword = "recovery-password"
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn

	if _, err := follower.beginRemoteOperation(); !errors.Is(err, errPendingStorageHandoff) {
		t.Fatalf("source catalog generation mismatch error = %v, want pending handoff", err)
	}
	state := followerStore.Snapshot()
	primary, findErr := findPrimaryAccount(state)
	if findErr != nil || primary.ID != source.ID || state.StorageGeneration != 0 {
		t.Fatalf("source catalog generation mismatch changed local state: primary=%+v generation=%d err=%v", primary, state.StorageGeneration, findErr)
	}
}

func TestResumeSourceCommittedMigrationRejectsMismatchedTargetCommit(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*core.StorageHandoff)
	}{
		{name: "source", mutate: func(handoff *core.StorageHandoff) { handoff.SourceAccountID = "foreign-source" }},
		{name: "target", mutate: func(handoff *core.StorageHandoff) { handoff.TargetAccountID = "foreign-target" }},
		{name: "generation", mutate: func(handoff *core.StorageHandoff) { handoff.Generation++ }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newMigrationFixture(t)
			target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
			if _, err := fixture.app.store.UpsertAccount(target); err != nil {
				t.Fatal(err)
			}
			migration := core.StorageMigrationState{
				TransactionID: "source-committed-identity", SourceAccountID: fixture.source.ID, TargetAccountID: target.ID,
				Phase: core.MigrationPhaseSourceCommitted, Generation: 1,
			}
			if err := fixture.app.store.BeginStorageMigration(migration); err != nil {
				t.Fatal(err)
			}
			current := storageMigrationHandoff(migration, fixture.app.store.Snapshot().Device.ID, core.StorageHandoffCommitted)
			test.mutate(&current)
			fixture.targetCatalog.handoff = current
			fixture.targetCatalog.catalog.Handoff = &current
			fixture.targetCatalog.catalog.StorageGeneration = current.Generation

			result, err := fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{TransactionID: migration.TransactionID})
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != storageSwitchRetryable || !strings.Contains(result.Message, core.ErrStorageHandoffChanged.Error()) {
				t.Fatalf("resume result = %+v", result)
			}
			state := fixture.app.store.Snapshot()
			primary, findErr := findPrimaryAccount(state)
			if findErr != nil || primary.ID != fixture.source.ID || state.StorageMigration == nil || state.StorageMigration.Phase != core.MigrationPhaseSourceCommitted {
				t.Fatalf("mismatched target commit changed local route: primary=%+v migration=%+v err=%v", primary, state.StorageMigration, findErr)
			}
		})
	}
}

func TestResumeSourceCommittedMigrationRejectsTargetCatalogGenerationMismatch(t *testing.T) {
	fixture := newMigrationFixture(t)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if _, err := fixture.app.store.UpsertAccount(target); err != nil {
		t.Fatal(err)
	}
	migration := core.StorageMigrationState{
		TransactionID: "source-committed-catalog-generation", SourceAccountID: fixture.source.ID,
		TargetAccountID: target.ID, Phase: core.MigrationPhaseSourceCommitted, Generation: 1,
	}
	if err := fixture.app.store.BeginStorageMigration(migration); err != nil {
		t.Fatal(err)
	}
	handoff := storageMigrationHandoff(migration, fixture.app.store.Snapshot().Device.ID, core.StorageHandoffCommitted)
	fixture.targetCatalog.handoff = handoff
	fixture.targetCatalog.catalog.Handoff = &handoff
	wrongGeneration := int64(handoff.Generation + 1)
	fixture.targetCatalog.catalogGenerationOverride = &wrongGeneration

	result, err := fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{TransactionID: migration.TransactionID})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchRetryable || !strings.Contains(result.Message, core.ErrStorageHandoffChanged.Error()) {
		t.Fatalf("resume result = %+v", result)
	}
	state := fixture.app.store.Snapshot()
	primary, findErr := findPrimaryAccount(state)
	if findErr != nil || primary.ID != fixture.source.ID || state.StorageMigration == nil || state.StorageMigration.Phase != core.MigrationPhaseSourceCommitted {
		t.Fatalf("target catalog generation mismatch changed local route: primary=%+v migration=%+v err=%v", primary, state.StorageMigration, findErr)
	}
}

func TestRemoteDeviceDoesNotFollowHandoffWithoutRecoveryPassword(t *testing.T) {
	fixture := newMigrationFixture(t)
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("prepare migration: result=%+v err=%v", result, err)
	}

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := findAccount(fixture.app.store.Snapshot(), fixture.source.ID)
	if err != nil {
		t.Fatal(err)
	}
	source.Enabled = true
	source.IsPrimary = true
	if _, err := followerStore.UpsertAccount(source); err != nil {
		t.Fatal(err)
	}
	follower := NewApp()
	follower.store = followerStore
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn

	if _, err := follower.beginRemoteOperation(); !errors.Is(err, errPendingStorageHandoff) {
		t.Fatalf("missing password error = %v", err)
	}
	primary, err := findPrimaryAccount(followerStore.Snapshot())
	if err != nil || primary.ID != source.ID || followerStore.Snapshot().StorageGeneration != 0 {
		t.Fatalf("source primary changed without password: %+v, %v", primary, err)
	}
}

func TestRemoteDeviceRejectsUnverifiableChainedStorageHandoffs(t *testing.T) {
	fixture := newMigrationFixture(t)
	thirdCatalog := newMigrationCatalogStore()
	thirdObjects := newMigrationObjectStore()
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	third := normalizedMigrationAccount(t, migrationAccount("WebDAV C", migrationThirdURL))
	fixture.app.catalogStoreFn = func(account core.StorageAccount) (core.CatalogStore, error) {
		switch account.ID {
		case fixture.source.ID:
			return fixture.sourceCatalog, nil
		case target.ID:
			return fixture.targetCatalog, nil
		case third.ID:
			return thirdCatalog, nil
		default:
			return nil, errors.New("unexpected WebDAV catalog namespace")
		}
	}
	fixture.app.objectStoreFn = func(_ context.Context, account core.StorageAccount) (core.ObjectStore, error) {
		switch account.ID {
		case fixture.source.ID:
			return fixture.sourceObjects, nil
		case target.ID:
			return fixture.targetObjects, nil
		case third.ID:
			return thirdObjects, nil
		default:
			return nil, errors.New("unexpected WebDAV object namespace")
		}
	}

	first, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || first.Status != storageSwitchCompleted {
		t.Fatalf("A to B migration: result=%+v err=%v", first, err)
	}
	thirdRequest := migrationAccount("WebDAV C", migrationThirdURL)
	second, err := fixture.app.SwitchStoragePrimary(core.StorageSwitchRequest{UseLocalData: true, NewAccount: &thirdRequest})
	if err != nil || second.Status != storageSwitchCompleted {
		t.Fatalf("B to C migration: result=%+v err=%v", second, err)
	}
	if fixture.sourceCatalog.handoff.Generation != 1 || fixture.targetCatalog.handoff.Generation != 2 || thirdCatalog.handoff.Generation != 2 {
		t.Fatalf("unexpected handoff generations: A=%+v B=%+v C=%+v", fixture.sourceCatalog.handoff, fixture.targetCatalog.handoff, thirdCatalog.handoff)
	}

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	finalState := fixture.app.store.Snapshot()
	source, err := findAccount(finalState, fixture.source.ID)
	if err != nil {
		t.Fatal(err)
	}
	source.Enabled = true
	source.IsPrimary = true
	if _, err := followerStore.UpsertAccount(source); err != nil {
		t.Fatal(err)
	}
	followerGame := fixture.game
	followerGame.StorageAccountID = source.ID
	if _, err := followerStore.UpsertGame(followerGame); err != nil {
		t.Fatal(err)
	}

	follower := NewApp()
	follower.store = followerStore
	follower.recoveryPassword = "recovery-password"
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn
	if _, err := follower.beginRemoteOperation(); !errors.Is(err, errPendingStorageHandoff) {
		t.Fatalf("unverifiable chain error = %v, want pending handoff", err)
	}

	state := followerStore.Snapshot()
	primary, err := findPrimaryAccount(state)
	if err != nil || primary.ID != source.ID || state.StorageGeneration != 0 {
		t.Fatalf("unverifiable chain changed local route: primary=%+v generation=%d err=%v", primary, state.StorageGeneration, err)
	}
	if state.LastStorageHandoff != nil {
		t.Fatalf("unverifiable chain was recorded locally: %+v", state.LastStorageHandoff)
	}
}

func TestStorageSwitchFollowsCommittedHandoffBeforeStartingAnotherMigration(t *testing.T) {
	fixture := newMigrationFixture(t)
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("prepare migration: result=%+v err=%v", result, err)
	}

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := findAccount(fixture.app.store.Snapshot(), fixture.source.ID)
	if err != nil {
		t.Fatal(err)
	}
	source.Enabled = true
	source.IsPrimary = true
	if _, err := followerStore.UpsertAccount(source); err != nil {
		t.Fatal(err)
	}

	follower := NewApp()
	follower.store = followerStore
	follower.recoveryPassword = "recovery-password"
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn

	result, err = follower.SwitchStoragePrimary(migrationTargetRequest())
	if err == nil || !strings.Contains(err.Error(), msgStorageSwitchSameNamespace) {
		t.Fatalf("switch after pending handoff: result=%+v err=%v", result, err)
	}
	state := followerStore.Snapshot()
	primary, findErr := findPrimaryAccount(state)
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))
	if findErr != nil || primary.ID != target.ID || state.StorageGeneration != 1 {
		t.Fatalf("pending handoff was not followed first: primary=%+v generation=%d err=%v", primary, state.StorageGeneration, findErr)
	}
	if state.StorageMigration != nil {
		t.Fatalf("started a stale migration after following handoff: %+v", state.StorageMigration)
	}
}

func TestStorageSwitchDoesNotBypassCommittedHandoffWithoutRecoveryPassword(t *testing.T) {
	fixture := newMigrationFixture(t)
	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("prepare migration: result=%+v err=%v", result, err)
	}

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := findAccount(fixture.app.store.Snapshot(), fixture.source.ID)
	if err != nil {
		t.Fatal(err)
	}
	source.Enabled = true
	source.IsPrimary = true
	if _, err := followerStore.UpsertAccount(source); err != nil {
		t.Fatal(err)
	}

	follower := NewApp()
	follower.store = followerStore
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn

	result, err = follower.SwitchStoragePrimary(migrationTargetRequest())
	if !errors.Is(err, errPendingStorageHandoff) || !strings.Contains(err.Error(), msgRecoveryPasswordRequired) {
		t.Fatalf("switch without recovery password: result=%+v err=%v", result, err)
	}
	state := followerStore.Snapshot()
	primary, findErr := findPrimaryAccount(state)
	if findErr != nil || primary.ID != source.ID || state.StorageGeneration != 0 {
		t.Fatalf("source changed without recovery password: primary=%+v generation=%d err=%v", primary, state.StorageGeneration, findErr)
	}
	if state.StorageMigration != nil || len(state.Accounts) != 1 {
		t.Fatalf("created stale migration state without recovery password: migration=%+v accounts=%+v", state.StorageMigration, state.Accounts)
	}
}

func TestStorageMigrationRecoversPreparedTargetAfterAmbiguousWriteFailure(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.failPreparedSaveAfterWrite = true

	first, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != storageSwitchRetryable || first.TransactionID == "" {
		t.Fatalf("initial result = %+v", first)
	}
	prepared := fixture.targetCatalog.handoff
	if prepared.State != core.StorageHandoffPrepared || prepared.TransactionID != first.TransactionID {
		t.Fatalf("target did not retain the prepared transaction: %+v", prepared)
	}
	if migration := fixture.app.store.Snapshot().StorageMigration; migration == nil || migration.Phase != core.MigrationPhaseCopying {
		t.Fatalf("local crash window was not reproduced: %+v", migration)
	}

	fixture.targetCatalog.failPreparedSaveAfterWrite = false
	result, err := fixture.app.ResumeStorageMigration(core.StorageMigrationResumeRequest{TransactionID: first.TransactionID})
	if err != nil || result.Status != storageSwitchCompleted {
		t.Fatalf("resume result=%+v err=%v", result, err)
	}
	state := fixture.app.store.Snapshot()
	if state.StorageMigration != nil || state.StorageGeneration != prepared.Generation {
		t.Fatalf("prepared transaction was not recovered exactly: migration=%+v generation=%d", state.StorageMigration, state.StorageGeneration)
	}
	if fixture.targetCatalog.handoff.State != core.StorageHandoffCommitted || fixture.targetCatalog.handoff.TransactionID != prepared.TransactionID || fixture.targetCatalog.handoff.Generation != prepared.Generation {
		t.Fatalf("recovered target handoff = %+v, want committed identity %+v", fixture.targetCatalog.handoff, prepared)
	}
}

func TestCancelStorageMigrationClearsPreparedTargetAfterAmbiguousWriteFailure(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.failPreparedSaveAfterWrite = true

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchRetryable || result.TransactionID == "" {
		t.Fatalf("initial result = %+v", result)
	}
	migration := fixture.app.store.Snapshot().StorageMigration
	if migration == nil || migration.Phase != core.MigrationPhaseCopying || !migration.TargetBaselineCaptured {
		t.Fatalf("ambiguous copying state was not persisted: %+v", migration)
	}
	if fixture.targetCatalog.handoff.State != core.StorageHandoffPrepared {
		t.Fatalf("target did not retain prepared handoff: %+v", fixture.targetCatalog.handoff)
	}

	if _, err := fixture.app.CancelStorageMigration(result.TransactionID); err != nil {
		t.Fatal(err)
	}
	if state := fixture.app.store.Snapshot(); state.StorageMigration != nil {
		t.Fatalf("local migration was not canceled: %+v", state.StorageMigration)
	}
	if fixture.targetCatalog.handoff.TransactionID != "" || fixture.targetCatalog.catalog.StorageGeneration != 0 {
		t.Fatalf("ambiguous prepared target was not cleared: handoff=%+v generation=%d", fixture.targetCatalog.handoff, fixture.targetCatalog.catalog.StorageGeneration)
	}
}

func TestStorageMigrationClearsPreparedTargetBeforeRestartingAfterSourceChange(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.afterPreparedCatalogLoad = func() {
		fixture.sourceCatalog.mu.Lock()
		defer fixture.sourceCatalog.mu.Unlock()
		fixture.sourceCatalog.revision++
		fixture.sourceCatalog.catalog.Revision = fixture.sourceCatalog.revision
	}

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchRetryable || result.TransactionID == "" {
		t.Fatalf("migration result = %+v, want retryable", result)
	}
	migration := fixture.app.store.Snapshot().StorageMigration
	if migration == nil || migration.Phase != core.MigrationPhaseCopying {
		t.Fatalf("source change did not restart copying: %+v", migration)
	}
	if fixture.sourceCatalog.handoff.TransactionID != "" {
		t.Fatalf("source was committed after source changed: %+v", fixture.sourceCatalog.handoff)
	}
	if fixture.targetCatalog.handoff.TransactionID != "" || fixture.targetCatalog.catalog.StorageGeneration != 0 {
		t.Fatalf("prepared target survived copying downgrade: handoff=%+v generation=%d", fixture.targetCatalog.handoff, fixture.targetCatalog.catalog.StorageGeneration)
	}

	if _, err := fixture.app.CancelStorageMigration(result.TransactionID); err != nil {
		t.Fatal(err)
	}
	if fixture.app.store.Snapshot().StorageMigration != nil {
		t.Fatal("cleaned migration could not be canceled")
	}
}

func TestStorageMigrationSourceCommitRejectsCatalogWriteAfterFinalRevalidation(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.sourceCatalog.beforeRevisionHandoffSave = func() {
		fixture.sourceCatalog.mu.Lock()
		defer fixture.sourceCatalog.mu.Unlock()
		fixture.sourceCatalog.revision++
		fixture.sourceCatalog.catalog.Revision = fixture.sourceCatalog.revision
		fixture.sourceCatalog.catalog.Games = append(fixture.sourceCatalog.catalog.Games, core.Game{ID: "concurrent", Name: "Concurrent"})
	}

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchRetryable || result.TransactionID == "" {
		t.Fatalf("migration result = %+v, want retryable", result)
	}
	migration := fixture.app.store.Snapshot().StorageMigration
	if migration == nil || migration.Phase != core.MigrationPhaseTargetReady {
		t.Fatalf("revision conflict did not remain safely cancellable: %+v", migration)
	}
	if fixture.sourceCatalog.handoff.TransactionID != "" || fixture.sourceCatalog.catalog.StorageGeneration != 0 {
		t.Fatalf("stale target snapshot was committed at source: handoff=%+v generation=%d", fixture.sourceCatalog.handoff, fixture.sourceCatalog.catalog.StorageGeneration)
	}
	foundConcurrent := false
	for _, game := range fixture.sourceCatalog.catalog.Games {
		foundConcurrent = foundConcurrent || game.ID == "concurrent"
	}
	if !foundConcurrent {
		t.Fatalf("concurrent source catalog write was lost: %+v", fixture.sourceCatalog.catalog.Games)
	}

	if _, err := fixture.app.CancelStorageMigration(result.TransactionID); err != nil {
		t.Fatal(err)
	}
	if fixture.targetCatalog.handoff.TransactionID != "" || fixture.app.store.Snapshot().StorageMigration != nil {
		t.Fatalf("revision-conflicted migration was not cleanly canceled: target=%+v migration=%+v", fixture.targetCatalog.handoff, fixture.app.store.Snapshot().StorageMigration)
	}
}

func TestStorageMigrationRejectsTargetCatalogChangeAfterPreparedPublication(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.afterPreparedCatalogLoad = func() {
		fixture.targetCatalog.mu.Lock()
		defer fixture.targetCatalog.mu.Unlock()
		fixture.targetCatalog.revision++
		fixture.targetCatalog.catalog.Revision = fixture.targetCatalog.revision
		fixture.targetCatalog.catalog.Games = append(fixture.targetCatalog.catalog.Games, core.Game{ID: "concurrent", Name: "Concurrent"})
	}

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchTargetChanged {
		t.Fatalf("migration result = %+v, want target_changed", result)
	}
	state := fixture.app.store.Snapshot()
	if state.StorageGeneration != 0 || fixture.sourceCatalog.handoff.TransactionID != "" {
		t.Fatalf("source was committed after prepared target changed: generation=%d handoff=%+v", state.StorageGeneration, fixture.sourceCatalog.handoff)
	}
	if fixture.targetCatalog.handoff.TransactionID != "" || fixture.targetCatalog.catalog.StorageGeneration != 0 {
		t.Fatalf("prepared target lock was not safely cleared: handoff=%+v generation=%d", fixture.targetCatalog.handoff, fixture.targetCatalog.catalog.StorageGeneration)
	}
}

func TestStorageMigrationRejectsTargetManifestChangeAfterPreparedPublication(t *testing.T) {
	fixture := newMigrationFixture(t)
	fixture.targetCatalog.afterPreparedCatalogLoad = func() {
		fixture.targetCatalog.mu.Lock()
		defer fixture.targetCatalog.mu.Unlock()
		record := fixture.targetCatalog.manifests[fixture.game.ID]
		record.Version++
		record.Manifest.Version = record.Version
		record.Manifest.Hash = "concurrent-manifest"
		fixture.targetCatalog.manifests[fixture.game.ID] = record
	}

	result, err := fixture.app.SwitchStoragePrimary(migrationTargetRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != storageSwitchTargetChanged {
		t.Fatalf("migration result = %+v, want target_changed", result)
	}
	state := fixture.app.store.Snapshot()
	if state.StorageGeneration != 0 || fixture.sourceCatalog.handoff.TransactionID != "" {
		t.Fatalf("source was committed after prepared manifest changed: generation=%d handoff=%+v", state.StorageGeneration, fixture.sourceCatalog.handoff)
	}
	if fixture.targetCatalog.handoff.TransactionID != "" || fixture.targetCatalog.catalog.StorageGeneration != 0 {
		t.Fatalf("prepared target lock was not safely cleared: handoff=%+v generation=%d", fixture.targetCatalog.handoff, fixture.targetCatalog.catalog.StorageGeneration)
	}
}

func TestStorageMigrationInventoryRejectsEmptyExplicitSaveRouteForRemoteManifest(t *testing.T) {
	fixture := newMigrationFixture(t)
	state := fixture.app.store.Snapshot()
	state.Games[0].Sync.Enabled = false
	state.Games[0].StorageAccountID = ""
	fixture.sourceCatalog.manifests[state.Games[0].ID] = core.RemoteManifestRecord{
		GameID:   state.Games[0].ID,
		Version:  1,
		Manifest: core.SyncManifest{Files: []core.ManifestFile{{Path: "profile.dat", SHA256: strings.Repeat("a", 64), Size: 4}}},
	}
	target := normalizedMigrationAccount(t, migrationAccount("WebDAV B", migrationTargetURL))

	_, _, _, _, err := fixture.app.buildStorageMigrationInventory(state, fixture.source, target)
	if err == nil || !strings.Contains(err.Error(), "存档存储路由") {
		t.Fatalf("empty explicit save route error = %v", err)
	}
}

func TestRemoteDeviceRejectsRemoteStorageGenerationRollback(t *testing.T) {
	fixture := newMigrationFixture(t)
	stale := core.StorageHandoff{
		TransactionID: "stale-transaction", SourceAccountID: fixture.source.ID, TargetAccountID: fixture.source.ID,
		State: core.StorageHandoffCommitted, Generation: 1,
	}
	fixture.sourceCatalog.handoff = stale
	fixture.sourceCatalog.catalog.Handoff = &stale
	fixture.sourceCatalog.catalog.StorageGeneration = stale.Generation

	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := followerStore.UpsertAccount(fixture.source)
	if err != nil {
		t.Fatal(err)
	}
	if err := followerStore.FollowStorageHandoff(source, nil, stale); err != nil {
		t.Fatal(err)
	}
	newer := stale
	newer.TransactionID = "newer-local-transaction"
	newer.Generation = 2
	if err := followerStore.FollowStorageHandoff(source, nil, newer); err != nil {
		t.Fatal(err)
	}
	follower := NewApp()
	follower.store = followerStore
	follower.recoveryPassword = fixture.app.recoveryPassword
	follower.catalogStoreFn = fixture.app.catalogStoreFn
	follower.objectStoreFn = fixture.app.objectStoreFn
	follower.verifyStorageFn = fixture.app.verifyStorageFn

	if _, err := follower.beginRemoteOperation(); !errors.Is(err, errPendingStorageHandoff) {
		t.Fatalf("remote generation rollback error = %v, want pending handoff", err)
	}
	state := followerStore.Snapshot()
	if state.StorageGeneration != newer.Generation || state.LastStorageHandoff == nil || !storageHandoffMatches(*state.LastStorageHandoff, newer) {
		t.Fatalf("remote rollback changed local state: generation=%d handoff=%+v", state.StorageGeneration, state.LastStorageHandoff)
	}
}

func TestRemoteDeviceRejectsRemoteStorageHandoffRemoval(t *testing.T) {
	fixture := newMigrationFixture(t)
	committed := core.StorageHandoff{
		TransactionID: "local-transaction", SourceAccountID: fixture.source.ID, TargetAccountID: fixture.source.ID,
		State: core.StorageHandoffCommitted, Generation: 1,
	}
	followerStore, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source, err := followerStore.UpsertAccount(fixture.source)
	if err != nil {
		t.Fatal(err)
	}
	if err := followerStore.FollowStorageHandoff(source, nil, committed); err != nil {
		t.Fatal(err)
	}
	fixture.sourceCatalog.handoff = core.StorageHandoff{}
	fixture.sourceCatalog.catalog.Handoff = nil
	fixture.sourceCatalog.catalog.StorageGeneration = 0
	follower := NewApp()
	follower.store = followerStore
	follower.catalogStoreFn = fixture.app.catalogStoreFn

	if _, err := follower.beginRemoteOperation(); !errors.Is(err, errPendingStorageHandoff) {
		t.Fatalf("removed handoff error = %v, want pending handoff", err)
	}
	state := followerStore.Snapshot()
	if state.StorageGeneration != committed.Generation || state.LastStorageHandoff == nil || !storageHandoffMatches(*state.LastStorageHandoff, committed) {
		t.Fatalf("removed handoff changed local state: generation=%d handoff=%+v", state.StorageGeneration, state.LastStorageHandoff)
	}
}
