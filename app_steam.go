package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"gamesync/internal/core"
	"gamesync/internal/steam"
)

const (
	msgSteamAppIDRequired        = "Steam AppID 不能为空"
	msgSteamGameNotInstalled     = "未在本机 Steam 库中找到该游戏"
	msgSteamExecutableRequired   = "请选择启动文件"
	msgSteamExecutableInvalid    = "请选择游戏安装目录内有效的启动文件"
	msgSteamSavePathRequired     = "请选择存档目录"
	msgSteamSavePathInvalid      = "存档目录不存在、不是目录或无法读取"
	msgSteamAccountRequired      = "启用同步时请选择有效账号"
	msgSteamConflictInvalid      = "请选择有效的冲突策略"
	msgSteamAssociationAmbiguous = "检测到多个可能的管理记录，请先在游戏库中整理重复项"
	msgSteamAssociationChanged   = "Steam 游戏关联已变化，请刷新后重试"
	msgGameManagementDisabled    = "该游戏已退出本程序管理"
	msgGameManagementBusy        = "该游戏正在同步、恢复或备份，请稍后再试"
	msgGameManagementRunning     = "游戏运行中，暂时无法退出管理"
	msgGamePendingDelete         = "该游戏正在等待删除，无法更改管理状态"
)

type steamDiscoveryBackend interface {
	Discover(context.Context, []steam.ManagedGame) (steam.DiscoveryResult, error)
	ListExecutableCandidates(context.Context, string) ([]steam.ExecutableCandidate, error)
	ResolveSteamSaveDirectoryHint(context.Context, string) (string, error)
}

type ManageSteamGameRequest struct {
	AppID                     string `json:"appId"`
	ExecutablePath            string `json:"executablePath"`
	SavePath                  string `json:"savePath"`
	SyncEnabled               bool   `json:"syncEnabled"`
	StorageAccountID          string `json:"storageAccountId"`
	ConflictStrategy          string `json:"conflictStrategy"`
	ExpectedManagedGameID     string `json:"expectedManagedGameId"`
	ExpectedManagementState   string `json:"expectedManagementState"`
	ExpectedAssociationSource string `json:"expectedAssociationSource"`
}

type UnmanageSteamGameRequest struct {
	GameID string `json:"gameId"`
	AppID  string `json:"appId"`
}

func (a *App) DiscoverSteamGames() (steam.DiscoveryResult, error) {
	if err := a.ensureReady(); err != nil {
		return steam.DiscoveryResult{}, err
	}
	return a.steamBackend().Discover(a.syncContext(), steamManagedGames(a.store.Snapshot().Games))
}

func (a *App) ListSteamExecutableCandidates(appID string) ([]steam.ExecutableCandidate, error) {
	if err := a.ensureReady(); err != nil {
		return nil, err
	}
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, errors.New(msgSteamAppIDRequired)
	}
	return a.steamBackend().ListExecutableCandidates(a.syncContext(), appID)
}

func (a *App) ResolveSteamSaveDirectoryHint(appID string) (string, error) {
	if err := a.ensureReady(); err != nil {
		return "", err
	}
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return "", errors.New(msgSteamAppIDRequired)
	}
	hint, err := a.steamBackend().ResolveSteamSaveDirectoryHint(a.syncContext(), appID)
	if err != nil || hint != "" || runtime.GOOS != "linux" {
		return hint, err
	}
	found, err := a.steamBackend().Discover(a.syncContext(), nil)
	if err != nil {
		return "", err
	}
	if item, ok := findSteamDiscoveryItem(found.Items, appID); ok {
		prefix := filepath.Join(filepath.Dir(filepath.Dir(item.InstallDir)), "compatdata", item.AppID, "pfx", "drive_c", "users", "steamuser")
		if info, err := os.Stat(prefix); err == nil && info.IsDir() {
			return prefix, nil
		}
	}
	return "", nil
}

func (a *App) ManageSteamGame(request ManageSteamGameRequest) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()
	a.steamManageMu.Lock()
	defer a.steamManageMu.Unlock()

	request.AppID = strings.TrimSpace(request.AppID)
	request.ExecutablePath = strings.TrimSpace(request.ExecutablePath)
	request.SavePath = strings.TrimSpace(request.SavePath)
	request.StorageAccountID = strings.TrimSpace(request.StorageAccountID)
	request.ConflictStrategy = strings.ToLower(strings.TrimSpace(request.ConflictStrategy))
	request.ExpectedManagedGameID = strings.TrimSpace(request.ExpectedManagedGameID)
	request.ExpectedManagementState = strings.TrimSpace(request.ExpectedManagementState)
	request.ExpectedAssociationSource = strings.TrimSpace(request.ExpectedAssociationSource)
	if request.AppID == "" {
		return core.DashboardSnapshot{}, errors.New(msgSteamAppIDRequired)
	}
	if request.ExecutablePath == "" {
		return core.DashboardSnapshot{}, errors.New(msgSteamExecutableRequired)
	}
	if request.SavePath == "" {
		return core.DashboardSnapshot{}, errors.New(msgSteamSavePathRequired)
	}
	if !validSteamConflictStrategy(request.ConflictStrategy) {
		return core.DashboardSnapshot{}, errors.New(msgSteamConflictInvalid)
	}
	if !validSteamManagementExpectation(request) {
		return core.DashboardSnapshot{}, errors.New(msgSteamAssociationChanged)
	}

	state := a.store.Snapshot()
	if request.SyncEnabled {
		account, accountErr := findAccount(state, request.StorageAccountID)
		if accountErr != nil || !account.Enabled {
			return core.DashboardSnapshot{}, errors.New(msgSteamAccountRequired)
		}
	}

	result, err := a.steamBackend().Discover(a.syncContext(), steamManagedGames(state.Games))
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	item, ok := findSteamDiscoveryItem(result.Items, request.AppID)
	if !ok {
		return core.DashboardSnapshot{}, errors.New(msgSteamGameNotInstalled)
	}
	if !steamManagementExpectationMatchesItem(request, item) {
		return core.DashboardSnapshot{}, errors.New(msgSteamAssociationChanged)
	}
	executablePath, err := validateSteamExecutable(request.ExecutablePath, item.InstallDir)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	savePath, err := validateSteamSaveDirectory(request.SavePath)
	if err == nil && runtime.GOOS == "linux" {
		savePath, err = core.PortableSaveDirectory(savePath, a.store.DataDir())
	}
	if err != nil {
		return core.DashboardSnapshot{}, err
	}

	state = a.store.Snapshot()
	if request.SyncEnabled {
		account, accountErr := findAccount(state, request.StorageAccountID)
		if accountErr != nil || !account.Enabled {
			return core.DashboardSnapshot{}, errors.New(msgSteamAccountRequired)
		}
	}
	game, existing, err := steamManagementTarget(state, item)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	if !steamManagementExpectationMatchesTarget(request, game, existing) {
		return core.DashboardSnapshot{}, errors.New(msgSteamAssociationChanged)
	}
	if existing != nil {
		unlock := a.lockGameSync(existing.ID)
		defer unlock()

		state = a.store.Snapshot()
		if request.SyncEnabled {
			account, accountErr := findAccount(state, request.StorageAccountID)
			if accountErr != nil || !account.Enabled {
				return core.DashboardSnapshot{}, errors.New(msgSteamAccountRequired)
			}
		}
		latestResult, discoverErr := a.steamBackend().Discover(a.syncContext(), steamManagedGames(state.Games))
		if discoverErr != nil {
			return core.DashboardSnapshot{}, discoverErr
		}
		latestItem, found := findSteamDiscoveryItem(latestResult.Items, request.AppID)
		if !found {
			return core.DashboardSnapshot{}, errors.New(msgSteamGameNotInstalled)
		}
		if !steamManagementExpectationMatchesItem(request, latestItem) {
			return core.DashboardSnapshot{}, errors.New(msgSteamAssociationChanged)
		}
		executablePath, err = validateSteamExecutable(request.ExecutablePath, latestItem.InstallDir)
		if err != nil {
			return core.DashboardSnapshot{}, err
		}
		item = latestItem
		game, existing, err = steamManagementTarget(state, item)
		if err != nil {
			return core.DashboardSnapshot{}, err
		}
		if !steamManagementExpectationMatchesTarget(request, game, existing) {
			return core.DashboardSnapshot{}, errors.New(msgSteamAssociationChanged)
		}
	}
	if existing == nil {
		game = core.Game{
			ID:   core.NewID(),
			Name: item.Name,
			Sync: core.DefaultSyncConfig(),
		}
	}
	if strings.TrimSpace(game.Name) == "" {
		game.Name = item.Name
	}
	if strings.TrimSpace(game.CoverPath) == "" {
		game.CoverPath = item.CoverPath
	}
	game.InstallPath = executablePath
	game.SavePath = savePath
	game.IsSteam = true
	game.SteamAppID = request.AppID
	game.ManagementDisabled = false
	game.Sync.Enabled = request.SyncEnabled
	game.Sync.ConflictStrategy = request.ConflictStrategy
	game.StorageAccountID = request.StorageAccountID

	coverWarning, err := a.prepareAndPersistCover(&game, existing, state)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	stored, err := a.store.UpsertGame(game)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	if err := a.refreshGameSyncTracking(stored, false); err != nil && a.ctx != nil {
		// Tracking failure must not roll back a fully validated catalog write.
		a.emitRuntimeEvent("sync:tracking_error", map[string]string{"gameId": stored.ID, "error": err.Error()})
	}
	a.updateCoverIndexForGame(stored)
	if coverWarning != "" {
		a.emitRuntimeEvent("cover:warning", map[string]string{"gameId": stored.ID, "message": coverWarning})
	}
	a.queueRemoteCatalogSync("Steam game managed")
	return a.snapshot()
}

func (a *App) UnmanageSteamGame(request UnmanageSteamGameRequest) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()
	a.steamManageMu.Lock()
	defer a.steamManageMu.Unlock()

	request.GameID = strings.TrimSpace(request.GameID)
	request.AppID = strings.TrimSpace(request.AppID)
	if request.GameID == "" {
		return core.DashboardSnapshot{}, errors.New(msgGameIDRequired)
	}
	if request.AppID == "" {
		return core.DashboardSnapshot{}, errors.New(msgSteamAppIDRequired)
	}

	state := a.store.Snapshot()
	result, err := a.steamBackend().Discover(a.syncContext(), steamManagedGames(state.Games))
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	item, ok := findSteamDiscoveryItem(result.Items, request.AppID)
	if !ok {
		return core.DashboardSnapshot{}, errors.New(msgSteamGameNotInstalled)
	}
	game, _, err := steamManagementTarget(state, item)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	if game.ID == "" || game.ID != request.GameID {
		return core.DashboardSnapshot{}, errors.New(msgSteamAssociationChanged)
	}
	if a.isGameRunning(game.ID) {
		return core.DashboardSnapshot{}, errors.New(msgGameManagementRunning)
	}
	if a.isGamePendingDelete(game.ID) {
		return core.DashboardSnapshot{}, errors.New(msgGamePendingDelete)
	}
	if a.isGameBackupQueueBusy(game.ID) {
		return core.DashboardSnapshot{}, errors.New(msgGameManagementBusy)
	}
	unlock, locked := a.tryLockGameSync(game.ID)
	if !locked {
		return core.DashboardSnapshot{}, errors.New(msgGameManagementBusy)
	}
	defer unlock()

	latest, err := findGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	if a.isGameRunning(game.ID) {
		return core.DashboardSnapshot{}, errors.New(msgGameManagementRunning)
	}
	if a.isGameBackupQueueBusy(game.ID) {
		return core.DashboardSnapshot{}, errors.New(msgGameManagementBusy)
	}
	if strings.TrimSpace(latest.SteamAppID) != "" && !steam.AppIDsEqual(latest.SteamAppID, request.AppID) {
		return core.DashboardSnapshot{}, errors.New(msgSteamAssociationChanged)
	}
	latest.SteamAppID = request.AppID
	latest.ManagementDisabled = true
	if _, err := a.store.UpsertGame(latest); err != nil {
		return core.DashboardSnapshot{}, err
	}
	a.removeGameSyncTracking(latest.ID)
	a.clearUnmanagedRuntimeState(latest.ID)
	a.queueRemoteCatalogSync("Steam game unmanaged")
	a.emitStateUpdated()
	return a.snapshot()
}

func (a *App) steamBackend() steamDiscoveryBackend {
	if a.steamDiscovery == nil {
		a.steamDiscovery = steam.NewDiscoveryService()
	}
	return a.steamDiscovery
}

func steamManagedGames(games []core.Game) []steam.ManagedGame {
	result := make([]steam.ManagedGame, 0, len(games))
	for _, game := range games {
		result = append(result, steam.ManagedGame{
			ID:                 game.ID,
			Name:               game.Name,
			SteamAppID:         game.SteamAppID,
			InstallPath:        game.InstallPath,
			IsSteam:            game.IsSteam,
			ManagementDisabled: game.ManagementDisabled,
		})
	}
	return result
}

func findSteamDiscoveryItem(items []steam.DiscoveryItem, appID string) (steam.DiscoveryItem, bool) {
	for _, item := range items {
		if steam.AppIDsEqual(item.AppID, appID) {
			return item, true
		}
	}
	return steam.DiscoveryItem{}, false
}

func steamManagementTarget(state core.AppState, item steam.DiscoveryItem) (core.Game, *core.Game, error) {
	legacyNameManagedID := ""
	if item.AssociationSource == steam.AssociationSourceLegacyName {
		legacyNameManagedID = strings.TrimSpace(item.ManagedGameID)
		if legacyNameManagedID == "" {
			return core.Game{}, nil, errors.New(msgSteamAssociationChanged)
		}
	}

	exact := make([]core.Game, 0, 1)
	for _, game := range state.Games {
		if steam.AppIDsEqual(game.SteamAppID, item.AppID) {
			exact = append(exact, game)
		}
	}
	if len(exact) > 1 {
		return core.Game{}, nil, errors.New(msgSteamAssociationAmbiguous)
	}
	if len(exact) == 1 {
		game := exact[0]
		if legacyNameManagedID != "" && game.ID != legacyNameManagedID {
			return core.Game{}, nil, errors.New(msgSteamAssociationChanged)
		}
		return game, &game, nil
	}

	legacy := make([]core.Game, 0, 1)
	for _, game := range state.Games {
		if game.ManagementDisabled || !game.IsSteam || strings.TrimSpace(game.SteamAppID) != "" || strings.TrimSpace(game.InstallPath) == "" {
			continue
		}
		if steam.PathWithinAssociationDirectory(game.InstallPath, item.InstallDir) {
			legacy = append(legacy, game)
		}
	}
	if len(legacy) > 1 {
		return core.Game{}, nil, errors.New(msgSteamAssociationAmbiguous)
	}
	if len(legacy) == 1 {
		game := legacy[0]
		if legacyNameManagedID != "" && game.ID != legacyNameManagedID {
			return core.Game{}, nil, errors.New(msgSteamAssociationChanged)
		}
		return game, &game, nil
	}

	if legacyNameManagedID == "" {
		return core.Game{}, nil, nil
	}
	name := steam.NormalizeAssociationName(item.Name)
	if name == "" {
		return core.Game{}, nil, errors.New(msgSteamAssociationChanged)
	}

	legacyName := make([]core.Game, 0, 1)
	for _, game := range state.Games {
		if game.ManagementDisabled || !game.IsSteam || strings.TrimSpace(game.SteamAppID) != "" || strings.TrimSpace(game.InstallPath) != "" {
			continue
		}
		if steam.NormalizeAssociationName(game.Name) == name {
			legacyName = append(legacyName, game)
		}
	}
	if len(legacyName) > 1 {
		return core.Game{}, nil, errors.New(msgSteamAssociationAmbiguous)
	}
	if len(legacyName) != 1 || legacyName[0].ID != legacyNameManagedID {
		return core.Game{}, nil, errors.New(msgSteamAssociationChanged)
	}
	game := legacyName[0]
	return game, &game, nil
}

func validateSteamExecutable(path string, installDir string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New(msgSteamExecutableRequired)
	}
	absolute, err := filepath.Abs(path)
	if err != nil || !steam.IsGameExecutable(absolute) || !pathWithinDirectory(absolute, installDir) {
		return "", errors.New(msgSteamExecutableInvalid)
	}
	info, err := os.Stat(absolute)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return "", errors.New(msgSteamExecutableInvalid)
	}
	return filepath.Clean(absolute), nil
}

func validateSteamSaveDirectory(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New(msgSteamSavePathRequired)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", errors.New(msgSteamSavePathInvalid)
	}
	info, err := os.Stat(absolute)
	if err != nil || !info.IsDir() {
		return "", errors.New(msgSteamSavePathInvalid)
	}
	directory, err := os.Open(absolute)
	if err != nil {
		return "", errors.New(msgSteamSavePathInvalid)
	}
	_, readErr := directory.Readdirnames(1)
	closeErr := directory.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return "", errors.New(msgSteamSavePathInvalid)
	}
	if closeErr != nil {
		return "", fmt.Errorf("%s: %w", msgSteamSavePathInvalid, closeErr)
	}
	return filepath.Clean(absolute), nil
}

func pathWithinDirectory(path string, directory string) bool {
	path, ok := canonicalExistingPath(path)
	if !ok {
		return false
	}
	directory, ok = canonicalExistingPath(directory)
	if !ok {
		return false
	}
	relative, err := filepath.Rel(directory, path)
	if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return false
	}
	if runtime.GOOS == "windows" {
		canonical := filepath.Clean(directory + string(filepath.Separator) + relative)
		return strings.EqualFold(canonical, filepath.Clean(path))
	}
	return true
}

func canonicalExistingPath(path string) (string, bool) {
	absolute, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", false
	}
	return filepath.Clean(resolved), true
}

func validSteamConflictStrategy(value string) bool {
	switch value {
	case "manual", "local", "remote", "cloud":
		return true
	default:
		return false
	}
}

func validSteamManagementExpectation(request ManageSteamGameRequest) bool {
	switch request.ExpectedManagementState {
	case steam.ManagementStateNone:
		return request.ExpectedManagedGameID == "" && request.ExpectedAssociationSource == steam.AssociationSourceNone
	case steam.ManagementStateManaged:
		if request.ExpectedManagedGameID == "" {
			return false
		}
		switch request.ExpectedAssociationSource {
		case steam.AssociationSourceAppID, steam.AssociationSourceLegacyPath, steam.AssociationSourceLegacyName:
			return true
		default:
			return false
		}
	case steam.ManagementStateHistorical:
		return request.ExpectedManagedGameID != "" && request.ExpectedAssociationSource == steam.AssociationSourceAppID
	default:
		return false
	}
}

func steamManagementExpectationMatchesItem(request ManageSteamGameRequest, item steam.DiscoveryItem) bool {
	return request.ExpectedManagedGameID == strings.TrimSpace(item.ManagedGameID) &&
		request.ExpectedManagementState == strings.TrimSpace(item.ManagementState) &&
		request.ExpectedAssociationSource == strings.TrimSpace(item.AssociationSource)
}

func steamManagementExpectationMatchesTarget(request ManageSteamGameRequest, game core.Game, existing *core.Game) bool {
	switch request.ExpectedManagementState {
	case steam.ManagementStateNone:
		return existing == nil
	case steam.ManagementStateManaged:
		return existing != nil && game.ID == request.ExpectedManagedGameID && !game.ManagementDisabled
	case steam.ManagementStateHistorical:
		return existing != nil && game.ID == request.ExpectedManagedGameID && game.ManagementDisabled
	default:
		return false
	}
}

func requireManagedGame(game core.Game) error {
	if game.ManagementDisabled {
		return errors.New(msgGameManagementDisabled)
	}
	return nil
}

func findManagedGame(state core.AppState, gameID string) (core.Game, error) {
	game, err := findGame(state, gameID)
	if err != nil {
		return core.Game{}, err
	}
	if err := requireManagedGame(game); err != nil {
		return core.Game{}, err
	}
	return game, nil
}

func (a *App) tryLockGameSync(gameID string) (func(), bool) {
	a.syncGameMu.Lock()
	if a.syncGameLocks == nil {
		a.syncGameLocks = make(map[string]*sync.Mutex)
	}
	lock := a.syncGameLocks[gameID]
	if lock == nil {
		lock = &sync.Mutex{}
		a.syncGameLocks[gameID] = lock
	}
	a.syncGameMu.Unlock()
	if !lock.TryLock() {
		return nil, false
	}
	return lock.Unlock, true
}

func (a *App) isGameRunning(gameID string) bool {
	a.runningGamesMu.Lock()
	defer a.runningGamesMu.Unlock()
	return a.runningGames[gameID]
}

func (a *App) isGamePendingDelete(gameID string) bool {
	a.deleteGameMu.Lock()
	defer a.deleteGameMu.Unlock()
	_, pending := a.deleteGamePending[gameID]
	return pending
}

func (a *App) isGameBackupQueueBusy(gameID string) bool {
	a.backupUploadMu.Lock()
	for _, request := range a.backupUploadSet {
		if request.GameID == gameID {
			a.backupUploadMu.Unlock()
			return true
		}
	}
	a.backupUploadMu.Unlock()

	a.backupDeleteMu.Lock()
	defer a.backupDeleteMu.Unlock()
	for _, request := range a.backupDeleteSet {
		if request.GameID == gameID {
			return true
		}
	}
	return false
}

func (a *App) clearUnmanagedRuntimeState(gameID string) {
	a.clearCoverRetry(gameID)
	a.runningGamesMu.Lock()
	delete(a.runningGames, gameID)
	a.runningGamesMu.Unlock()
	a.backgroundSyncMu.Lock()
	delete(a.backgroundDeferredGames, gameID)
	a.backgroundSyncMu.Unlock()
}
