package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gamesync/internal/core"
	"gamesync/internal/steam"
)

type fakeSteamDiscovery struct {
	result               steam.DiscoveryResult
	results              []steam.DiscoveryResult
	discoverCalls        int
	candidates           map[string][]steam.ExecutableCandidate
	saveDirectoryHints   map[string]string
	saveDirectoryHintErr error
	receivedHintAppIDs   []string
	receivedGames        []steam.ManagedGame
}

func (f *fakeSteamDiscovery) Discover(_ context.Context, games []steam.ManagedGame) (steam.DiscoveryResult, error) {
	f.receivedGames = append([]steam.ManagedGame(nil), games...)
	if f.discoverCalls < len(f.results) {
		result := f.results[f.discoverCalls]
		f.discoverCalls++
		return result, nil
	}
	f.discoverCalls++
	return f.result, nil
}

func (f *fakeSteamDiscovery) ListExecutableCandidates(_ context.Context, appID string) ([]steam.ExecutableCandidate, error) {
	return append([]steam.ExecutableCandidate(nil), f.candidates[appID]...), nil
}

func (f *fakeSteamDiscovery) ResolveSteamSaveDirectoryHint(_ context.Context, appID string) (string, error) {
	f.receivedHintAppIDs = append(f.receivedHintAppIDs, appID)
	return f.saveDirectoryHints[appID], f.saveDirectoryHintErr
}

type trackingSteamDiscovery struct {
	result steam.DiscoveryResult
	delay  time.Duration
	mu     sync.Mutex
	active int
	max    int
}

func (f *trackingSteamDiscovery) Discover(ctx context.Context, _ []steam.ManagedGame) (steam.DiscoveryResult, error) {
	f.mu.Lock()
	f.active++
	if f.active > f.max {
		f.max = f.active
	}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
	}()

	select {
	case <-ctx.Done():
		return steam.DiscoveryResult{}, ctx.Err()
	case <-time.After(f.delay):
		return f.result, nil
	}
}

func (f *trackingSteamDiscovery) ListExecutableCandidates(context.Context, string) ([]steam.ExecutableCandidate, error) {
	return nil, nil
}

func (f *trackingSteamDiscovery) ResolveSteamSaveDirectoryHint(context.Context, string) (string, error) {
	return "", nil
}

func (f *trackingSteamDiscovery) maxConcurrentDiscoveries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.max
}

func newSteamManagementTestApp(t *testing.T, item steam.DiscoveryItem) (*App, *core.Store, *fakeSteamDiscovery) {
	t.Helper()
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backend := &fakeSteamDiscovery{
		result:     steam.DiscoveryResult{Found: true, Items: []steam.DiscoveryItem{item}},
		candidates: map[string][]steam.ExecutableCandidate{},
	}
	app := NewApp()
	app.store = store
	app.steamDiscovery = backend
	return app, store, backend
}

func steamTestPaths(t *testing.T) (string, string, string) {
	t.Helper()
	installDir := filepath.Join(t.TempDir(), "steamapps", "common", "Test Game")
	saveDir := filepath.Join(t.TempDir(), "saves")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(saveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(installDir, "test-game.exe")
	if err := os.WriteFile(executable, []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}
	return installDir, executable, saveDir
}

func manageSteamRequestForItem(item steam.DiscoveryItem, executablePath, savePath string) ManageSteamGameRequest {
	return ManageSteamGameRequest{
		AppID:                     item.AppID,
		ExecutablePath:            executablePath,
		SavePath:                  savePath,
		ConflictStrategy:          "manual",
		ExpectedManagedGameID:     item.ManagedGameID,
		ExpectedManagementState:   item.ManagementState,
		ExpectedAssociationSource: item.AssociationSource,
	}
}

func findSteamTestGame(t *testing.T, state core.AppState, appID string) core.Game {
	t.Helper()
	for _, game := range state.Games {
		if game.SteamAppID == appID {
			return game
		}
	}
	t.Fatalf("Steam game %s was not persisted", appID)
	return core.Game{}
}

func TestDiscoverSteamGamesPassesReadOnlyCatalogProjection(t *testing.T) {
	installDir, executable, _ := steamTestPaths(t)
	app, store, backend := newSteamManagementTestApp(t, steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
	})
	stored, err := store.UpsertGame(core.Game{
		ID: "legacy", Name: "Legacy", InstallPath: executable, IsSteam: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := app.DiscoverSteamGames(); err != nil {
		t.Fatal(err)
	}
	if len(backend.receivedGames) != 1 || backend.receivedGames[0].ID != stored.ID ||
		backend.receivedGames[0].Name != stored.Name || backend.receivedGames[0].InstallPath != executable ||
		!backend.receivedGames[0].IsSteam {
		t.Fatalf("discovery projection = %+v", backend.receivedGames)
	}
	if got := store.Snapshot().Games[0]; got.SteamAppID != "" {
		t.Fatalf("read-only discovery mutated catalog: %+v", got)
	}
}

func TestResolveSteamSaveDirectoryHintTrimsAndDelegates(t *testing.T) {
	app, _, backend := newSteamManagementTestApp(t, steam.DiscoveryItem{AppID: "42"})
	want := filepath.Join(t.TempDir(), "userdata", "7", "42", "remote")
	backend.saveDirectoryHints = map[string]string{"42": want}

	got, err := app.ResolveSteamSaveDirectoryHint(" 42 ")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
	if len(backend.receivedHintAppIDs) != 1 || backend.receivedHintAppIDs[0] != "42" {
		t.Fatalf("received AppIDs = %#v, want [42]", backend.receivedHintAppIDs)
	}
}

func TestResolveSteamSaveDirectoryHintRejectsEmptyAppIDWithoutBackendCall(t *testing.T) {
	app, _, backend := newSteamManagementTestApp(t, steam.DiscoveryItem{})

	_, err := app.ResolveSteamSaveDirectoryHint("   ")
	if err == nil || err.Error() != msgSteamAppIDRequired {
		t.Fatalf("err = %v, want %q", err, msgSteamAppIDRequired)
	}
	if len(backend.receivedHintAppIDs) != 0 {
		t.Fatalf("backend received empty AppID: %#v", backend.receivedHintAppIDs)
	}
}

func TestManageSteamGameCreatesConfiguredRecord(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	item := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", AppType: "game", InstallDir: installDir,
		ManagementState: steam.ManagementStateNone, AssociationSource: steam.AssociationSourceNone,
	}
	app, store, _ := newSteamManagementTestApp(t, item)

	request := manageSteamRequestForItem(item, executable, saveDir)
	snapshot, err := app.ManageSteamGame(request)
	if err != nil {
		t.Fatal(err)
	}
	game := findSteamTestGame(t, snapshot.State, "42")
	if game.Name != "Test Game" || game.InstallPath != executable || game.SavePath != saveDir ||
		!game.IsSteam || game.ManagementDisabled || game.Sync.Enabled {
		t.Fatalf("managed game = %+v", game)
	}
	if game.SteamIntegrationUpdatedAt.IsZero() {
		t.Fatal("Steam integration timestamp was not set")
	}
	if len(store.Snapshot().Games) != 1 {
		t.Fatalf("stored games = %d", len(store.Snapshot().Games))
	}
}

func TestManageSteamGameAttachesUniqueLegacyRecordWithoutNameMatching(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	item := steam.DiscoveryItem{
		AppID: "42", Name: "Manifest Name", AppType: "game", InstallDir: installDir,
		ManagedGameID: "legacy", ManagementState: steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceLegacyPath,
	}
	app, store, _ := newSteamManagementTestApp(t, item)
	legacy, err := store.UpsertGame(core.Game{
		ID: "legacy", Name: "User Chosen Name", InstallPath: executable, SavePath: saveDir,
		IsSteam: true, PlayTime: 55,
	})
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := app.ManageSteamGame(manageSteamRequestForItem(item, executable, saveDir))
	if err != nil {
		t.Fatal(err)
	}
	got := findSteamTestGame(t, snapshot.State, "42")
	if got.ID != legacy.ID || got.Name != "User Chosen Name" || got.PlayTime != 55 {
		t.Fatalf("legacy record was not attached intact: %+v", got)
	}
}

func TestManageSteamGameCompletesLegacyNameRecordWithoutCreatingDuplicate(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	item := steam.DiscoveryItem{
		AppID:             "42",
		Name:              "Test Game",
		InstallDir:        installDir,
		ManagedGameID:     "manual",
		ManagementState:   steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceLegacyName,
	}
	app, store, _ := newSteamManagementTestApp(t, item)
	legacy, err := store.UpsertGame(core.Game{
		ID:       "manual",
		Name:     "  test   GAME ",
		IsSteam:  true,
		PlayTime: 55,
		Tags:     []string{"existing"},
	})
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := app.ManageSteamGame(manageSteamRequestForItem(item, executable, saveDir))
	if err != nil {
		t.Fatal(err)
	}
	got := findSteamTestGame(t, snapshot.State, "42")
	if got.ID != legacy.ID || got.PlayTime != 55 || len(got.Tags) != 1 || got.Tags[0] != "existing" {
		t.Fatalf("legacy-name record was not reused intact: %+v", got)
	}
	if got.SteamIntegrationUpdatedAt.IsZero() {
		t.Fatal("completed Steam configuration has no integration timestamp")
	}
	if len(store.Snapshot().Games) != 1 {
		t.Fatalf("configuration created duplicate records: %d", len(store.Snapshot().Games))
	}
}

func TestManageSteamGameRejectsStaleExpectedAssociationWithoutCreatingDuplicate(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	currentItem := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
		ManagementState: steam.ManagementStateNone, AssociationSource: steam.AssociationSourceNone,
	}
	app, store, _ := newSteamManagementTestApp(t, currentItem)
	if _, err := store.UpsertGame(core.Game{
		ID: "manual", Name: "Renamed Game", IsSteam: true,
	}); err != nil {
		t.Fatal(err)
	}
	staleItem := currentItem
	staleItem.ManagedGameID = "manual"
	staleItem.ManagementState = steam.ManagementStateManaged
	staleItem.AssociationSource = steam.AssociationSourceLegacyName

	_, err := app.ManageSteamGame(manageSteamRequestForItem(staleItem, executable, saveDir))
	if err == nil || err.Error() != msgSteamAssociationChanged {
		t.Fatalf("err = %v, want %q", err, msgSteamAssociationChanged)
	}
	state := store.Snapshot()
	if len(state.Games) != 1 || state.Games[0].ID != "manual" || state.Games[0].SteamAppID != "" {
		t.Fatalf("stale submission mutated catalog: %+v", state.Games)
	}
}

func TestManageSteamGameRechecksAssociationSourceAfterLockingExistingRecord(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	legacyNameItem := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
		ManagedGameID: "manual", ManagementState: steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceLegacyName,
	}
	appIDItem := legacyNameItem
	appIDItem.AssociationSource = steam.AssociationSourceAppID
	app, store, backend := newSteamManagementTestApp(t, legacyNameItem)
	backend.results = []steam.DiscoveryResult{
		{Found: true, Items: []steam.DiscoveryItem{legacyNameItem}},
		{Found: true, Items: []steam.DiscoveryItem{appIDItem}},
	}
	if _, err := store.UpsertGame(core.Game{ID: "manual", Name: "Test Game", IsSteam: true}); err != nil {
		t.Fatal(err)
	}

	_, err := app.ManageSteamGame(manageSteamRequestForItem(legacyNameItem, executable, saveDir))
	if err == nil || err.Error() != msgSteamAssociationChanged {
		t.Fatalf("err = %v, want %q", err, msgSteamAssociationChanged)
	}
	got := store.Snapshot().Games[0]
	if got.ID != "manual" || got.SteamAppID != "" || got.InstallPath != "" || got.SavePath != "" {
		t.Fatalf("source change was overwritten: %+v", got)
	}
}

func TestManageSteamGameSerializesConcurrentNewJoins(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	item := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
		ManagementState: steam.ManagementStateNone, AssociationSource: steam.AssociationSourceNone,
	}
	store, err := core.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backend := &trackingSteamDiscovery{
		result: steam.DiscoveryResult{Found: true, Items: []steam.DiscoveryItem{item}},
		delay:  50 * time.Millisecond,
	}
	app := NewApp()
	app.store = store
	app.steamDiscovery = backend
	request := manageSteamRequestForItem(item, executable, saveDir)
	start := make(chan struct{})
	errors := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, manageErr := app.ManageSteamGame(request)
			errors <- manageErr
		}()
	}
	close(start)

	successes := 0
	associationChanges := 0
	for range 2 {
		manageErr := <-errors
		switch {
		case manageErr == nil:
			successes++
		case manageErr.Error() == msgSteamAssociationChanged:
			associationChanges++
		default:
			t.Fatalf("unexpected concurrent manage error: %v", manageErr)
		}
	}
	if successes != 1 || associationChanges != 1 {
		t.Fatalf("successes/association changes = %d/%d, want 1/1", successes, associationChanges)
	}
	if backend.maxConcurrentDiscoveries() != 1 {
		t.Fatalf("concurrent discoveries = %d, want serialized management", backend.maxConcurrentDiscoveries())
	}
	if len(store.Snapshot().Games) != 1 {
		t.Fatalf("concurrent join created %d games, want 1", len(store.Snapshot().Games))
	}
}

func TestManageSteamGameReusesLegacyPathRecordWhenOldExecutableIsMissing(t *testing.T) {
	installDir, oldExecutable, saveDir := steamTestPaths(t)
	if err := os.Remove(oldExecutable); err != nil {
		t.Fatal(err)
	}
	replacementExecutable := filepath.Join(installDir, "replacement.exe")
	if err := os.WriteFile(replacementExecutable, []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
		ManagedGameID: "legacy", ManagementState: steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceLegacyPath,
	}
	app, store, _ := newSteamManagementTestApp(t, item)
	legacy, err := store.UpsertGame(core.Game{
		ID: "legacy", Name: "Test Game", InstallPath: oldExecutable, IsSteam: true, PlayTime: 21,
	})
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := app.ManageSteamGame(manageSteamRequestForItem(item, replacementExecutable, saveDir))
	if err != nil {
		t.Fatal(err)
	}
	got := findSteamTestGame(t, snapshot.State, "42")
	if got.ID != legacy.ID || got.PlayTime != 21 || got.InstallPath != replacementExecutable {
		t.Fatalf("legacy path record was not reused: %+v", got)
	}
	if len(store.Snapshot().Games) != 1 {
		t.Fatalf("missing old executable created a duplicate: %d", len(store.Snapshot().Games))
	}
}

func TestSteamManagementTargetNormalizesAppID(t *testing.T) {
	item := steam.DiscoveryItem{AppID: "42"}
	state := core.AppState{Games: []core.Game{{ID: "existing", IsSteam: true, SteamAppID: "00042"}}}

	game, existing, err := steamManagementTarget(state, item)
	if err != nil {
		t.Fatal(err)
	}
	if existing == nil || game.ID != "existing" {
		t.Fatalf("normalized AppID did not reuse existing record: %+v, %v", game, existing)
	}
}

func TestUnmanageSteamGameNormalizesAppID(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	item := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
		ManagedGameID: "existing", ManagementState: steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceAppID,
	}
	app, store, _ := newSteamManagementTestApp(t, item)
	stored, err := store.UpsertGame(core.Game{
		ID: "existing", Name: "Test Game", InstallPath: executable, SavePath: saveDir,
		IsSteam: true, SteamAppID: "00042",
	})
	if err != nil {
		t.Fatal(err)
	}

	snapshot, err := app.UnmanageSteamGame(UnmanageSteamGameRequest{GameID: stored.ID, AppID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	got := findSteamTestGame(t, snapshot.State, "42")
	if !got.ManagementDisabled || got.ID != stored.ID {
		t.Fatalf("normalized AppID unmanage = %+v", got)
	}
}

func TestSteamManagementTargetRejectsChangedLegacyNameAssociation(t *testing.T) {
	item := steam.DiscoveryItem{
		AppID:             "42",
		Name:              "Test Game",
		ManagedGameID:     "missing",
		ManagementState:   steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceLegacyName,
	}
	state := core.AppState{Games: []core.Game{{
		ID: "other", Name: "test game", IsSteam: true,
	}}}

	_, _, err := steamManagementTarget(state, item)
	if err == nil || err.Error() != msgSteamAssociationChanged {
		t.Fatalf("err = %v, want %q", err, msgSteamAssociationChanged)
	}
}

func TestSteamManagementTargetRejectsHigherPriorityRecordReplacingLegacyNameAssociation(t *testing.T) {
	installDir, executable, _ := steamTestPaths(t)
	item := steam.DiscoveryItem{
		AppID:             "42",
		Name:              "Test Game",
		InstallDir:        installDir,
		ManagedGameID:     "manual",
		ManagementState:   steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceLegacyName,
	}
	tests := []struct {
		name  string
		other core.Game
	}{
		{name: "App ID", other: core.Game{ID: "other", IsSteam: true, SteamAppID: "42"}},
		{name: "install path", other: core.Game{ID: "other", IsSteam: true, InstallPath: executable}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := core.AppState{Games: []core.Game{
				{ID: "manual", Name: "Test Game", IsSteam: true},
				test.other,
			}}
			_, _, err := steamManagementTarget(state, item)
			if err == nil || err.Error() != msgSteamAssociationChanged {
				t.Fatalf("err = %v, want %q", err, msgSteamAssociationChanged)
			}
		})
	}
}

func TestSteamManagementTargetRejectsAmbiguousLegacyNameAssociation(t *testing.T) {
	item := steam.DiscoveryItem{
		AppID:             "42",
		Name:              "Test Game",
		ManagedGameID:     "one",
		ManagementState:   steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceLegacyName,
	}
	state := core.AppState{Games: []core.Game{
		{ID: "one", Name: "Test Game", IsSteam: true},
		{ID: "two", Name: "test game", IsSteam: true},
	}}

	_, _, err := steamManagementTarget(state, item)
	if err == nil || err.Error() != msgSteamAssociationAmbiguous {
		t.Fatalf("err = %v, want %q", err, msgSteamAssociationAmbiguous)
	}
}

func TestUnmanageAndRejoinSteamGamePreservesIdentityAndHistory(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	item := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", AppType: "game", InstallDir: installDir,
		ManagedGameID: "existing", ManagementState: steam.ManagementStateManaged,
		AssociationSource: steam.AssociationSourceAppID,
	}
	app, store, backend := newSteamManagementTestApp(t, item)
	stored, err := store.UpsertGame(core.Game{
		ID: "existing", Name: "Original Name", InstallPath: executable, SavePath: saveDir,
		IsSteam: true, SteamAppID: "42", PlayTime: 120,
		BackupRegistry: []core.BackupRecord{{Filename: "backup.zip", Status: core.BackupStatusReady}},
	})
	if err != nil {
		t.Fatal(err)
	}

	unmanaged, err := app.UnmanageSteamGame(UnmanageSteamGameRequest{GameID: stored.ID, AppID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	archived := findSteamTestGame(t, unmanaged.State, "42")
	if !archived.ManagementDisabled || archived.ID != stored.ID || archived.PlayTime != 120 || len(archived.BackupRegistry) != 1 {
		t.Fatalf("archived game lost history: %+v", archived)
	}
	if _, deleted := unmanaged.State.Tombstones.Games[stored.ID]; deleted {
		t.Fatal("unmanage created a game tombstone")
	}

	item.ManagementState = steam.ManagementStateHistorical
	backend.result.Items[0] = item
	rejoined, err := app.ManageSteamGame(manageSteamRequestForItem(item, executable, saveDir))
	if err != nil {
		t.Fatal(err)
	}
	active := findSteamTestGame(t, rejoined.State, "42")
	if active.ManagementDisabled || active.ID != stored.ID || active.PlayTime != 120 || len(active.BackupRegistry) != 1 {
		t.Fatalf("rejoined game did not reuse history: %+v", active)
	}
	if len(store.Snapshot().Games) != 1 {
		t.Fatalf("rejoin created a duplicate record: %d", len(store.Snapshot().Games))
	}
}

func TestManageSteamGameRejectsExecutableOutsideInstallDirectory(t *testing.T) {
	installDir, _, saveDir := steamTestPaths(t)
	outsideDir := t.TempDir()
	outsideExecutable := filepath.Join(outsideDir, "outside.exe")
	if err := os.WriteFile(outsideExecutable, []byte("test"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
		ManagementState: steam.ManagementStateNone, AssociationSource: steam.AssociationSourceNone,
	}
	app, store, _ := newSteamManagementTestApp(t, item)

	_, err := app.ManageSteamGame(manageSteamRequestForItem(item, outsideExecutable, saveDir))
	if err == nil {
		t.Fatal("outside executable was accepted")
	}
	if len(store.Snapshot().Games) != 0 {
		t.Fatal("failed validation mutated the catalog")
	}
}

func TestManageSteamGameRequiresEnabledAccountOnlyWhenSyncIsEnabled(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	item := steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
		ManagementState: steam.ManagementStateNone, AssociationSource: steam.AssociationSourceNone,
	}
	app, _, _ := newSteamManagementTestApp(t, item)

	request := manageSteamRequestForItem(item, executable, saveDir)
	request.SyncEnabled = true
	request.StorageAccountID = "missing"
	_, err := app.ManageSteamGame(request)
	if err == nil {
		t.Fatal("sync with a missing account was accepted")
	}
}

func TestUnmanageSteamGameRejectsRunningGame(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	app, store, _ := newSteamManagementTestApp(t, steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
	})
	stored, err := store.UpsertGame(core.Game{
		ID: "running", Name: "Test Game", InstallPath: executable, SavePath: saveDir,
		IsSteam: true, SteamAppID: "42",
	})
	if err != nil {
		t.Fatal(err)
	}
	app.markGameRunning(stored.ID, true)

	if _, err := app.UnmanageSteamGame(UnmanageSteamGameRequest{GameID: stored.ID, AppID: "42"}); err == nil {
		t.Fatal("running game was unmanaged")
	}
	if findSteamTestGame(t, store.Snapshot(), "42").ManagementDisabled {
		t.Fatal("running-game refusal changed management state")
	}
}

func TestUnmanageSteamGameRejectsBusyGame(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	app, store, _ := newSteamManagementTestApp(t, steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
	})
	stored, err := store.UpsertGame(core.Game{
		ID: "busy", Name: "Test Game", InstallPath: executable, SavePath: saveDir,
		IsSteam: true, SteamAppID: "42",
	})
	if err != nil {
		t.Fatal(err)
	}
	unlock := app.lockGameSync(stored.ID)
	defer unlock()

	if _, err := app.UnmanageSteamGame(UnmanageSteamGameRequest{GameID: stored.ID, AppID: "42"}); err == nil {
		t.Fatal("busy game was unmanaged")
	}
	if findSteamTestGame(t, store.Snapshot(), "42").ManagementDisabled {
		t.Fatal("busy-game refusal changed management state")
	}
}

func TestUnmanageSteamGameRejectsQueuedBackupWork(t *testing.T) {
	installDir, executable, saveDir := steamTestPaths(t)
	app, store, _ := newSteamManagementTestApp(t, steam.DiscoveryItem{
		AppID: "42", Name: "Test Game", InstallDir: installDir,
	})
	stored, err := store.UpsertGame(core.Game{
		ID: "queued", Name: "Test Game", InstallPath: executable, SavePath: saveDir,
		IsSteam: true, SteamAppID: "42",
	})
	if err != nil {
		t.Fatal(err)
	}
	request := queuedBackupUpload{GameID: stored.ID, BackupID: "backup", AccountID: "account"}
	app.backupUploadMu.Lock()
	app.backupUploadSet[queuedBackupUploadKey(request.GameID, request.BackupID)] = request
	app.backupUploadMu.Unlock()

	if _, err := app.UnmanageSteamGame(UnmanageSteamGameRequest{GameID: stored.ID, AppID: "42"}); err == nil {
		t.Fatal("game with queued backup work was unmanaged")
	}
	if findSteamTestGame(t, store.Snapshot(), "42").ManagementDisabled {
		t.Fatal("queued-backup refusal changed management state")
	}
}
