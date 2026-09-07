package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestStoreProtectsSecretsAtRestAndExportsPlaintextBackup(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	secrets := []string{
		"webdav-password-secret",
		"rawg-api-key-secret",
		"steamgriddb-api-key-secret",
	}

	store.mu.Lock()
	store.state.Accounts = []StorageAccount{{
		ID:               "account-1",
		Name:             "Primary",
		WebdavURL:        "https://dav.example.test",
		WebdavUsername:   "user",
		WebdavPassword:   secrets[0],
		WebdavRoot:       "GameSync",
		IsPrimary:        true,
		Enabled:          true,
		CatalogUpdatedAt: now,
	}}
	store.state.Preferences.RawgAPIKey = secrets[1]
	store.state.Preferences.SteamGridDBAPIKey = secrets[2]
	err = store.saveLocked()
	store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if bytes.Contains(content, []byte(secret)) {
			t.Fatalf("state file contains plaintext secret %q", secret)
		}
	}
	if !bytes.Contains(content, []byte(protectedSecretPrefix)) {
		t.Fatalf("state file does not contain protected secret marker: %s", string(content))
	}

	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	state := reloaded.Snapshot()
	if got := state.Accounts[0].WebdavPassword; got != secrets[0] {
		t.Fatalf("WebDAV password did not round-trip: %q", got)
	}
	if got := state.Preferences.RawgAPIKey; got != secrets[1] {
		t.Fatalf("rawg key did not round-trip: %q", got)
	}
	if got := state.Preferences.SteamGridDBAPIKey; got != secrets[2] {
		t.Fatalf("steamgriddb key did not round-trip: %q", got)
	}

	exported, err := reloaded.ExportState()
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if !bytes.Contains(exported, []byte(secret)) {
			t.Fatalf("export omitted plaintext secret %q", secret)
		}
	}
	var backup PortableBackup
	if err := json.Unmarshal(exported, &backup); err != nil {
		t.Fatal(err)
	}
	if backup.FormatVersion != PortableBackupFormatVersion ||
		backup.State.Accounts[0].WebdavPassword != secrets[0] ||
		backup.State.Preferences.RawgAPIKey != secrets[1] ||
		backup.State.Preferences.SteamGridDBAPIKey != secrets[2] {
		t.Fatalf("exported backup did not preserve secrets: %+v", backup.State.Accounts[0])
	}
}

func TestStorePreservesWebdavPasswordWhitespace(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	firstPassword := " first secret "
	first, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://first.example.test", WebdavUsername: "user", WebdavPassword: firstPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.WebdavPassword != firstPassword {
		t.Fatalf("upserted password = %q, want exact input", first.WebdavPassword)
	}

	secondPassword := " second secret "
	second, err := store.SwitchPrimaryStorage(StorageAccount{
		WebdavURL: "https://second.example.test", WebdavUsername: "user", WebdavPassword: secondPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.WebdavPassword != secondPassword {
		t.Fatalf("switched password = %q, want exact input", second.WebdavPassword)
	}

	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	accounts := reloaded.Snapshot().Accounts
	passwords := map[string]string{}
	for _, account := range accounts {
		passwords[account.ID] = account.WebdavPassword
	}
	if passwords[first.ID] != firstPassword || passwords[second.ID] != secondPassword {
		t.Fatalf("reloaded passwords changed: first=%q second=%q", passwords[first.ID], passwords[second.ID])
	}
}

func TestMergeRemoteCatalogAdoptsOnlyDecryptedCredentialRevision(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local, err := store.UpsertAccount(StorageAccount{
		Name: "Primary", WebdavURL: "https://dav.example.test", WebdavUsername: "user",
		WebdavPassword: "old-secret", WebdavRoot: "GameSync", CredentialRevision: "revision-old",
		CredentialsBackedUp: true, VerificationState: "valid", IsPrimary: true, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	remoteUpdatedAt := local.CatalogUpdatedAt.Add(time.Minute)
	publicOnly := local
	publicOnly.WebdavPassword = ""
	publicOnly.CredentialRevision = "revision-new"
	publicOnly.CatalogUpdatedAt = remoteUpdatedAt
	if err := store.MergeRemoteCatalog(RemoteCatalog{Accounts: []StorageAccount{publicOnly}}); err != nil {
		t.Fatal(err)
	}
	afterPublic := store.Snapshot().Accounts[0]
	if afterPublic.CredentialRevision != "revision-old" || afterPublic.WebdavPassword != "old-secret" {
		t.Fatalf("public catalog invalidated local credentials: %+v", afterPublic)
	}

	decrypted := publicOnly
	decrypted.WebdavPassword = "new-secret"
	decrypted.CredentialsBackedUp = true
	decrypted.VerificationState = "pending"
	decrypted.CatalogUpdatedAt = remoteUpdatedAt.Add(time.Minute)
	if err := store.MergeRemoteCatalog(RemoteCatalog{Accounts: []StorageAccount{decrypted}}); err != nil {
		t.Fatal(err)
	}
	afterDecrypt := store.Snapshot().Accounts[0]
	if afterDecrypt.CredentialRevision != "revision-new" || afterDecrypt.WebdavPassword != "new-secret" || !afterDecrypt.CredentialsBackedUp {
		t.Fatalf("decrypted credential revision was not adopted: %+v", afterDecrypt)
	}
}

// B7（M1 后端半区）：偏好列表字段按客户端快照基线做 CAS，陈旧整包不得覆盖新值
func TestSavePreferencesRejectsStaleListBaseline(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	fresh := store.Snapshot().Preferences
	fresh.FavoriteGames = []string{"game-new"}
	if err := store.SavePreferences(fresh); err != nil {
		t.Fatal(err)
	}
	current := store.Snapshot().Preferences
	if len(current.FavoriteGames) != 1 || current.FavoriteGames[0] != "game-new" {
		t.Fatalf("favorite games not saved: %v", current.FavoriteGames)
	}

	// 客户端基线早于当前 → 保留当前值不覆盖
	stale := current
	stale.FavoriteGames = []string{"game-stale"}
	stale.FavoriteGamesUpdatedAt = current.FavoriteGamesUpdatedAt.Add(-time.Minute)
	if err := store.SavePreferences(stale); err != nil {
		t.Fatal(err)
	}
	after := store.Snapshot().Preferences
	if len(after.FavoriteGames) != 1 || after.FavoriteGames[0] != "game-new" {
		t.Fatalf("stale baseline overwrote favorites: %v", after.FavoriteGames)
	}
	if !after.FavoriteGamesUpdatedAt.Equal(current.FavoriteGamesUpdatedAt) {
		t.Fatalf("stale baseline bumped favorites timestamp")
	}

	// 基线不早于当前 → 真实新改动被接受并盖新时间戳
	update := store.Snapshot().Preferences
	update.PinnedTags = []string{"rpg"}
	if err := store.SavePreferences(update); err != nil {
		t.Fatal(err)
	}
	final := store.Snapshot().Preferences
	if len(final.PinnedTags) != 1 || final.PinnedTags[0] != "rpg" {
		t.Fatalf("fresh baseline change rejected: %v", final.PinnedTags)
	}
}

// B6（M6）：本地墓碑存在且列表无此游戏时，UpsertGame 拒绝保存复活幽灵
func TestUpsertGameRejectsResurrectingDeletedGame(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game := Game{ID: "game-1", Name: "Game", SavePath: `C:\Saves`}
	if _, err := store.UpsertGame(game); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGame("game-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(game); err == nil {
		t.Fatalf("expected resurrection of deleted game to be rejected")
	}
	// 未删除的游戏正常保存不受影响
	if _, err := store.UpsertGame(Game{ID: "game-2", Name: "Other", SavePath: `C:\Saves2`}); err != nil {
		t.Fatal(err)
	}
}

func TestUpsertGameAllowsEmptyPaths(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	game, err := store.UpsertGame(Game{Name: "Pathless"})
	if err != nil {
		t.Fatalf("upsert pathless game: %v", err)
	}
	if game.InstallPath != "" || game.SavePath != "" {
		t.Fatalf("pathless game gained local paths: install=%q save=%q", game.InstallPath, game.SavePath)
	}
	if !game.Sync.Enabled || game.Sync.ConflictStrategy != "manual" {
		t.Fatalf("pathless game did not receive default sync config: %+v", game.Sync)
	}
}

// B3（M4）：拉取合并时远端 RuntimeUpdatedAt 为零不得回填获胜，本地游玩记录保留
func TestMergeGameFieldsRemoteZeroRuntimeNeverWins(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	newer := time.Now()
	played := newer
	local := Game{
		ID: "game-1", Name: "Game",
		PlayTime: 120, LastPlayed: &played,
		MetadataUpdatedAt: base, TagsUpdatedAt: base, SyncConfigUpdatedAt: base,
		StorageUpdatedAt: base, RuntimeUpdatedAt: newer, CatalogUpdatedAt: newer,
	}
	remote := Game{
		ID: "game-1", Name: "Game",
		PlayTime:          30,
		MetadataUpdatedAt: base, TagsUpdatedAt: base, SyncConfigUpdatedAt: base,
		StorageUpdatedAt: base,
		// 远端旧格式：RuntimeUpdatedAt 清零但整条 CatalogUpdatedAt 晚于本地
		CatalogUpdatedAt: newer.Add(time.Minute),
	}
	merged := mergeGameFields(local, remote)
	if merged.PlayTime != 120 {
		t.Fatalf("remote zero-runtime overwrote local playtime: %v", merged.PlayTime)
	}
	if !merged.RuntimeUpdatedAt.Equal(newer) {
		t.Fatalf("runtime timestamp regressed: %s", merged.RuntimeUpdatedAt)
	}
}

// B6（M6）：GameEditTimestamp 不含 Runtime，纯 playtime 写入不抬高编辑时间
func TestGameEditTimestampExcludesRuntime(t *testing.T) {
	edit := time.Now().Add(-time.Hour)
	runtime := time.Now()
	integration := edit.Add(time.Minute)
	game := Game{
		MetadataUpdatedAt: edit, TagsUpdatedAt: edit.Add(-time.Minute),
		SyncConfigUpdatedAt: edit.Add(-2 * time.Minute), StorageUpdatedAt: edit.Add(-3 * time.Minute),
		SteamIntegrationUpdatedAt: integration,
		RuntimeUpdatedAt:          runtime, CatalogUpdatedAt: runtime,
	}
	if got := GameEditTimestamp(game); !got.Equal(integration) {
		t.Fatalf("edit timestamp should include Steam integration and exclude runtime: got %s want %s", got, integration)
	}
	// 四组全零（旧数据）回退 CatalogUpdatedAt
	legacy := Game{CatalogUpdatedAt: runtime}
	if got := GameEditTimestamp(legacy); !got.Equal(runtime) {
		t.Fatalf("legacy fallback failed: got %s", got)
	}
}

func TestMergeGameFieldsSteamIntegrationUsesDedicatedClock(t *testing.T) {
	local := Game{
		ID: "game-1", Name: "Local title", SteamAppID: "10",
		SteamIntegrationUpdatedAt: time.Unix(20, 0),
		MetadataUpdatedAt:         time.Unix(20, 0),
		CatalogUpdatedAt:          time.Unix(20, 0),
	}
	remote := Game{
		ID: "game-1", Name: "Remote title", SteamAppID: "20", ManagementDisabled: true,
		SteamIntegrationUpdatedAt: time.Unix(10, 0),
		MetadataUpdatedAt:         time.Unix(30, 0),
		CatalogUpdatedAt:          time.Unix(30, 0),
	}

	merged := mergeGameFields(local, remote)
	if merged.SteamAppID != local.SteamAppID || merged.ManagementDisabled {
		t.Fatalf("newer metadata overwrote Steam integration state: %+v", merged)
	}
	if merged.Name != remote.Name {
		t.Fatalf("newer metadata was not merged independently: %+v", merged)
	}

	remote.SteamIntegrationUpdatedAt = time.Unix(40, 0)
	merged = mergeGameFields(local, remote)
	if merged.SteamAppID != remote.SteamAppID || !merged.ManagementDisabled {
		t.Fatalf("newer Steam integration state was not merged: %+v", merged)
	}
}

func TestApplyGameChangeTimestampsAdvancesOnlySteamIntegrationClock(t *testing.T) {
	base := time.Unix(20, 0)
	current := Game{
		ID: "game-1", Name: "Game", SteamAppID: "10",
		MetadataUpdatedAt: base, SteamIntegrationUpdatedAt: base, CatalogUpdatedAt: base,
	}
	next := current
	next.ManagementDisabled = true
	now := time.Unix(40, 0)

	applyGameChangeTimestamps(&next, current, now)
	if !next.SteamIntegrationUpdatedAt.Equal(now) {
		t.Fatalf("Steam integration clock = %s, want %s", next.SteamIntegrationUpdatedAt, now)
	}
	if !next.MetadataUpdatedAt.Equal(base) {
		t.Fatalf("Steam-only edit advanced metadata clock: %s", next.MetadataUpdatedAt)
	}
	if !next.CatalogUpdatedAt.Equal(now) {
		t.Fatalf("catalog clock omitted Steam integration edit: %s", next.CatalogUpdatedAt)
	}
}

func TestApplyGameChangeTimestampsRejectsStaleSteamIntegrationState(t *testing.T) {
	current := Game{
		ID: "game-1", Name: "Game", SteamAppID: "10", ManagementDisabled: true,
		SteamIntegrationUpdatedAt: time.Unix(40, 0), CatalogUpdatedAt: time.Unix(40, 0),
	}
	stale := current
	stale.ManagementDisabled = false
	stale.SteamIntegrationUpdatedAt = time.Unix(20, 0)

	applyGameChangeTimestamps(&stale, current, time.Unix(60, 0))
	if !stale.ManagementDisabled || stale.SteamAppID != current.SteamAppID {
		t.Fatalf("stale writer reactivated management state: %+v", stale)
	}
	if !stale.SteamIntegrationUpdatedAt.Equal(current.SteamIntegrationUpdatedAt) {
		t.Fatalf("stale writer changed integration clock: %s", stale.SteamIntegrationUpdatedAt)
	}
}

// 存储切换：SwitchPrimaryStorage 一次锁内原子完成旧账号停用、新账号入主、
// 游戏重挂与锚点清零（含 PendingRemoteCleanups）
func TestSwitchPrimaryStorageAtomicRepoint(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	oldAccount, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://source.example.test", WebdavUsername: "user", WebdavPassword: "pass", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	lastSync := SyncSummary{Status: "success", SyncedAt: time.Now()}
	game, err := store.UpsertGame(Game{
		Name: "Game", SavePath: `C:\Saves`,
		StorageAccountID: oldAccount.ID, BackupStorageAccountID: oldAccount.ID,
		AutoBackupAccountID: oldAccount.ID,
		Anchor: SyncAnchor{
			LastRemoteVersion: 3,
			LastManifest:      SyncManifest{Version: 3, Hash: "manifest-hash"},
			StorageAccountID:  oldAccount.ID,
			PendingRemoteCleanups: []PendingRemoteCleanup{
				{SHA256: "stale-object", ReplacedAt: time.Now()},
			},
		},
		LastSync: &lastSync,
		LaunchRestoreOverride: &LaunchRestoreOverride{
			Filename: "backup_manual_1.zip", Active: true, RestoredAt: time.Now(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	archived, err := store.UpsertGame(Game{
		Name: "Archived", ManagementDisabled: true, SteamAppID: "42",
		StorageAccountID: oldAccount.ID, BackupStorageAccountID: oldAccount.ID,
		AutoBackupAccountID: oldAccount.ID,
		Anchor:              SyncAnchor{StorageAccountID: oldAccount.ID, LastRemoteVersion: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	beforeStorageAt := game.StorageUpdatedAt

	newAccount, err := store.SwitchPrimaryStorage(StorageAccount{
		WebdavURL:      "https://dav.example.com/dav",
		WebdavUsername: "user", WebdavPassword: "pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	if newAccount.ID == "" || newAccount.ID == oldAccount.ID {
		t.Fatalf("new account id invalid: %q", newAccount.ID)
	}
	if !newAccount.IsPrimary || !newAccount.Enabled {
		t.Fatalf("new account not primary/enabled: %+v", newAccount)
	}

	state := store.Snapshot()
	var oldSaved *StorageAccount
	for index := range state.Accounts {
		if state.Accounts[index].ID == oldAccount.ID {
			oldSaved = &state.Accounts[index]
		}
	}
	if oldSaved == nil {
		t.Fatalf("old account record was not retained")
	}
	if oldSaved.Enabled || oldSaved.IsPrimary {
		t.Fatalf("old account not deactivated: %+v", oldSaved)
	}
	if !oldSaved.CatalogUpdatedAt.After(oldAccount.CatalogUpdatedAt) {
		t.Fatalf("old account CatalogUpdatedAt did not advance")
	}

	var saved, savedArchived Game
	for _, candidate := range state.Games {
		switch candidate.ID {
		case game.ID:
			saved = candidate
		case archived.ID:
			savedArchived = candidate
		}
	}
	if saved.StorageAccountID != newAccount.ID ||
		saved.BackupStorageAccountID != newAccount.ID ||
		saved.AutoBackupAccountID != newAccount.ID {
		t.Fatalf("game not repointed to new account: %+v", saved)
	}
	if saved.Anchor.LastManifest.Hash != "" || saved.Anchor.LastRemoteVersion != 0 ||
		saved.Anchor.StorageAccountID != "" || len(saved.Anchor.PendingRemoteCleanups) != 0 {
		t.Fatalf("anchor not fully reset: %+v", saved.Anchor)
	}
	if saved.LastSync != nil {
		t.Fatalf("last sync not cleared: %+v", saved.LastSync)
	}
	if saved.LaunchRestoreOverride != nil {
		t.Fatalf("launch restore override not cleared: %+v", saved.LaunchRestoreOverride)
	}
	if !saved.StorageUpdatedAt.After(beforeStorageAt) {
		t.Fatalf("game StorageUpdatedAt did not advance")
	}
	if savedArchived.StorageAccountID != oldAccount.ID || savedArchived.BackupStorageAccountID != oldAccount.ID || savedArchived.AutoBackupAccountID != oldAccount.ID || savedArchived.Anchor.StorageAccountID != oldAccount.ID || savedArchived.Anchor.LastRemoteVersion != 2 {
		t.Fatalf("management-disabled game was repointed by legacy storage switch: %+v", savedArchived)
	}
	if !state.CatalogSync.Dirty {
		t.Fatalf("catalog not marked dirty after switch")
	}
	beforeRejectedDelete := store.Snapshot()
	if err := store.DeleteAccount(oldAccount.ID); !errors.Is(err, ErrDeleteReferencedAccount) {
		t.Fatalf("DeleteAccount(old source) error = %v, want referenced-account error", err)
	}
	if !reflect.DeepEqual(store.Snapshot(), beforeRejectedDelete) {
		t.Fatalf("deleting old source changed state while disabled game still referenced it")
	}
}

// 存储切换：新账号配置不完整时校验失败，本地状态不得有任何改动
func TestSwitchPrimaryStorageRejectsIncompleteAccountWithoutSideEffects(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	oldAccount, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://source.example.test", WebdavUsername: "user", WebdavPassword: "pass", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.SwitchPrimaryStorage(StorageAccount{
		WebdavURL: "https://dav.example.com/dav",
	}); err == nil {
		t.Fatalf("expected incomplete webdav account to be rejected")
	}

	state := store.Snapshot()
	if len(state.Accounts) != 1 {
		t.Fatalf("account list changed after rejected switch: %d", len(state.Accounts))
	}
	if !state.Accounts[0].IsPrimary || !state.Accounts[0].Enabled || state.Accounts[0].ID != oldAccount.ID {
		t.Fatalf("old primary account mutated after rejected switch: %+v", state.Accounts[0])
	}
}

func TestSwitchPrimaryStorageReusesExistingAccount(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	oldAccount, err := store.UpsertAccount(StorageAccount{
		WebdavURL: "https://source.example.test", WebdavUsername: "user", WebdavPassword: "pass", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	targetAccount, err := store.UpsertAccount(StorageAccount{
		WebdavURL:      "https://dav.example.com/dav",
		WebdavUsername: "user", WebdavPassword: "pass", Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertGame(Game{
		Name: "Game", SavePath: `C:\Saves`, StorageAccountID: oldAccount.ID,
		BackupStorageAccountID: oldAccount.ID,
	}); err != nil {
		t.Fatal(err)
	}

	switched, err := store.SwitchPrimaryStorage(targetAccount)
	if err != nil {
		t.Fatal(err)
	}
	if switched.ID != targetAccount.ID {
		t.Fatalf("existing account id was not reused: got %q want %q", switched.ID, targetAccount.ID)
	}

	state := store.Snapshot()
	if len(state.Accounts) != 2 {
		t.Fatalf("switch created a duplicate account: %+v", state.Accounts)
	}
	if state.Games[0].StorageAccountID != targetAccount.ID || state.Games[0].BackupStorageAccountID != targetAccount.ID {
		t.Fatalf("game was not repointed to reused account: %+v", state.Games[0])
	}
	for _, account := range state.Accounts {
		switch account.ID {
		case oldAccount.ID:
			if account.Enabled || account.IsPrimary {
				t.Fatalf("old account remained active: %+v", account)
			}
		case targetAccount.ID:
			if !account.Enabled || !account.IsPrimary {
				t.Fatalf("target account was not activated: %+v", account)
			}
		}
	}
}

func TestMergeGameFieldsMergesCoverIndependently(t *testing.T) {
	local := Game{
		ID:                "game-1",
		Name:              "Local title",
		CoverCloudKey:     "covers/game-1/old.jpg",
		CoverUpdatedAt:    time.Unix(10, 0),
		MetadataUpdatedAt: time.Unix(30, 0),
		CatalogUpdatedAt:  time.Unix(30, 0),
	}
	remote := Game{
		ID:                  "game-1",
		Name:                "Stale title",
		CoverCloudAccountID: "webdav",
		CoverCloudKey:       "covers/game-1/new.jpg",
		CoverUpdatedAt:      time.Unix(40, 0),
		MetadataUpdatedAt:   time.Unix(20, 0),
		CatalogUpdatedAt:    time.Unix(40, 0),
	}

	merged := mergeGameFields(local, remote)
	if merged.Name != local.Name {
		t.Fatalf("newer local metadata was overwritten: %+v", merged)
	}
	if merged.CoverCloudKey != remote.CoverCloudKey || merged.CoverCloudAccountID != remote.CoverCloudAccountID {
		t.Fatalf("newer remote cover was not merged: %+v", merged)
	}
	if !merged.CatalogUpdatedAt.Equal(remote.CoverUpdatedAt) {
		t.Fatalf("cover clock was omitted from catalog clock: %v", merged.CatalogUpdatedAt)
	}
}

func TestApplyGameChangeTimestampsKeepsMetadataClockForCoverOnlyChange(t *testing.T) {
	metadataAt := time.Unix(20, 0)
	current := Game{
		ID:                "game-1",
		Name:              "Game",
		CoverCloudKey:     "covers/game-1/old.jpg",
		CoverUpdatedAt:    time.Unix(10, 0),
		MetadataUpdatedAt: metadataAt,
		CatalogUpdatedAt:  metadataAt,
	}
	next := current
	next.CoverCloudKey = "covers/game-1/new.jpg"
	now := time.Unix(40, 0)

	applyGameChangeTimestamps(&next, current, now)
	if !next.MetadataUpdatedAt.Equal(metadataAt) {
		t.Fatalf("cover-only edit advanced metadata clock: %v", next.MetadataUpdatedAt)
	}
	if !next.CoverUpdatedAt.Equal(now) {
		t.Fatalf("cover-only edit did not advance cover clock: %v", next.CoverUpdatedAt)
	}
}

func TestMergeBackupRegistriesUsesDeviceAndFilename(t *testing.T) {
	created := time.Unix(20, 0)
	merged := mergeBackupRegistries(
		[]BackupRecord{{Filename: "backup.zip", SourceDeviceID: "device-a", CreatedAt: created}},
		[]BackupRecord{{Filename: "backup.zip", SourceDeviceID: "device-b", CreatedAt: created}},
	)
	if len(merged) != 2 {
		t.Fatalf("different-device backups were collapsed: %+v", merged)
	}
	if BackupRecordID(merged[0]) == BackupRecordID(merged[1]) {
		t.Fatalf("different-device backups have the same identity: %+v", merged)
	}
	legacy := BackupRecord{Filename: "legacy.zip"}
	if got := BackupRecordID(legacy); got != "legacy:legacy.zip" {
		t.Fatalf("legacy backup identity = %q", got)
	}
}

func TestMergeBackupRegistriesKeepsDeletionTombstoneOverStaleReadyRecord(t *testing.T) {
	created := time.Unix(20, 0)
	deleted := time.Unix(30, 0)
	identity := BackupRecord{Filename: "backup.zip", SourceDeviceID: "device-a", CreatedAt: created}
	tombstone := identity
	tombstone.DeletedAt = &deleted
	stale := identity
	stale.Status = BackupStatusReady

	merged := mergeBackupRegistries([]BackupRecord{tombstone}, []BackupRecord{stale})
	if len(merged) != 1 || merged[0].DeletedAt == nil || !merged[0].DeletedAt.Equal(deleted) {
		t.Fatalf("stale ready record resurrected tombstone: %+v", merged)
	}
}

func TestNormalizedBackupRegistryKeepsTombstoneRegardlessOfDuplicateOrder(t *testing.T) {
	deleted := time.Unix(30, 0)
	ready := BackupRecord{Filename: "backup.zip", SourceDeviceID: "device-a", Status: BackupStatusReady}
	tombstone := ready
	tombstone.DeletedAt = &deleted

	for _, records := range [][]BackupRecord{{tombstone, ready}, {ready, tombstone}} {
		normalized := normalizedBackupRegistry(records)
		if len(normalized) != 1 || normalized[0].DeletedAt == nil {
			t.Fatalf("duplicate normalization discarded tombstone: %+v", normalized)
		}
	}
}

func TestBackupRetryMetadataPersistsAcrossStoreReload(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	nextRetry := time.Unix(1_700_000_000, 0).UTC()
	record := BackupRecord{
		Filename: "backup.zip", SourceDeviceID: "device", AccountID: "dav",
		Status: BackupStatusUploadFailed, RetryCount: 3, NextRetryAt: &nextRetry,
	}
	game, err := store.UpsertGame(Game{ID: "game", Name: "Game", BackupRegistry: []BackupRecord{record}})
	if err != nil {
		t.Fatal(err)
	}

	reloaded, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	var persisted BackupRecord
	for _, candidate := range reloaded.Snapshot().Games {
		if candidate.ID == game.ID && len(candidate.BackupRegistry) == 1 {
			persisted = candidate.BackupRegistry[0]
		}
	}
	if persisted.RetryCount != 3 || persisted.NextRetryAt == nil || !persisted.NextRetryAt.Equal(nextRetry) {
		t.Fatalf("retry metadata did not survive reload: %+v", persisted)
	}
}
