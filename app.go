package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"gamesync/internal/core"
	"gamesync/internal/steam"

	wailsruntime "gamesync/internal/desktop"
)

type App struct {
	ctx                      context.Context
	store                    *core.Store
	engine                   *core.Engine
	recoveryPassword         string
	baseDir                  string
	savedWindowState         windowState
	windowStateLoaded        bool
	tray                     trayController
	windowIconMu             sync.Mutex
	windowIconCleanup        func()
	catalogSyncMu            sync.Mutex
	catalogSyncTimer         *time.Timer
	catalogRetryTimer        *time.Timer
	catalogSyncActive        bool
	catalogSyncQueued        bool
	lastSyncError            string
	lastSyncErrorAt          time.Time
	coverRetryMu             sync.Mutex
	coverRetryTimers         map[string]*time.Timer
	coverRetryAttempts       map[string]int
	coverRetryDelayFn        func(int) time.Duration
	coverRetryStopped        bool
	runtimeEventFn           func(string, any)
	deleteQueueOnce          sync.Once
	deleteGameMu             sync.Mutex
	deleteGameQueue          chan queuedGameDelete
	deleteGamePending        map[string]queuedGameDelete
	backupUploadOnce         sync.Once
	backupUploadMu           sync.Mutex
	backupUploadQueue        chan queuedBackupUpload
	backupUploadSet          map[string]queuedBackupUpload
	backupDeleteOnce         sync.Once
	backupDeleteMu           sync.Mutex
	backupDeleteQueue        chan queuedBackupDelete
	backupDeleteSet          map[string]queuedBackupDelete
	backupTombstoneConfirmFn func(string, string) error
	backupRetryMu            sync.Mutex
	backupRetryTimer         backgroundTimer
	backupRetryAfterFn       func(time.Duration, func()) backgroundTimer
	backupRetryNowFn         func() time.Time
	backupRetryStopped       bool
	syncCoordinatorMu        sync.RWMutex
	backgroundSyncMu         sync.Mutex
	backgroundSyncTimer      backgroundTimer
	backgroundSyncActive     bool
	backgroundSyncQueued     bool
	backgroundSyncStarted    bool
	backgroundSyncStopped    bool
	backgroundSyncScheduleID uint64
	backgroundSyncAfterFn    func(time.Duration, func()) backgroundTimer
	backgroundDeferredTimer  backgroundTimer
	backgroundDeferredGames  map[string]bool
	runningGameIDsFn         func([]core.Game) map[string]bool
	runningGamesMu           sync.Mutex
	runningGames             map[string]bool
	stopSteamWatch           context.CancelFunc
	stopLaunchService        func()
	steamLaunchBusy          sync.Map
	steamLaunchBlocked       sync.Map
	steamStarted             sync.Map
	steamRetryBusy           sync.Map
	steamNotify              func(string, string)
	silentStart              bool
	updateCheckMu            sync.Mutex
	updateCheckTimer         backgroundTimer
	updateCheckRun           *updateCheckRun
	updateCheckState         core.UpdateCheckState
	updateCheckStarted       bool
	updateCheckStopped       bool
	updateCheckAfterFn       func(time.Duration, func()) backgroundTimer
	updateCheckFn            func(context.Context) (core.UpdateCheckResult, error)
	migrationCleanupMu       sync.Mutex
	migrationCleanupTimer    backgroundTimer
	migrationCleanupAfterFn  func(time.Duration, func()) backgroundTimer
	migrationCleanupStopped  bool
	migrationCleanupTxID     string
	migrationCleanupAttempts int
	migrationCleanupID       uint64
	syncInfraMu              sync.Mutex
	deviceIndex              *core.DeviceIndexStore
	saveChangeTracker        *core.SaveChangeTracker
	syncGameMu               sync.Mutex
	syncGameLocks            map[string]*sync.Mutex
	switchStorageMu          sync.Mutex
	switchStorageBusy        bool
	remoteOpsMu              sync.RWMutex
	handoffMu                sync.Mutex
	catalogStoreFn           func(core.StorageAccount) (core.CatalogStore, error)
	objectStoreFn            func(context.Context, core.StorageAccount) (core.ObjectStore, error)
	verifyStorageFn          func(context.Context, core.StorageAccount) (core.StorageAccount, error)
	steamManageMu            sync.Mutex
	steamDiscovery           steamDiscoveryBackend
}

type queuedGameDelete struct {
	GameID   string
	GameName string
}

type queuedBackupDelete struct {
	GameID   string
	BackupID string
}

type queuedBackupUpload struct {
	GameID    string
	BackupID  string
	AccountID string
}

func queuedBackupUploadKey(gameID string, backupID string) string {
	return strings.TrimSpace(gameID) + "::" + strings.TrimSpace(backupID)
}

func queuedBackupDeleteKey(gameID string, backupID string) string {
	return strings.TrimSpace(gameID) + "::" + strings.TrimSpace(backupID)
}

const (
	coverReferenceScheme string = "gamesynccover"
	coverSourceRemoteURL        = "remote_url"
	coverSourceLocalFile        = "local_file"
)

const (
	msgRecoveryPasswordRequired         = "恢复密码不能为空"
	msgPrimaryAccountNotConfigured      = "尚未配置主 WebDAV 连接"
	msgRecoveryPasswordDecryptFailed    = "当前恢复密码无法解密该账号凭据"
	msgGameIDRequired                   = "游戏 ID 不能为空"
	msgSyncPreparing                    = "正在准备同步存档，请稍候..."
	msgWailsRuntimeNotReady             = "Wails 运行环境尚未就绪"
	titlePickFile                       = "选择文件"
	titlePickFolder                     = "选择文件夹"
	msgTargetPathRequired               = "目标路径不能为空"
	msgTargetPathNotFound               = "目标路径不存在: %w"
	msgCoverSourceReadFailed            = "读取封面来源失败: %s"
	msgLocalCoverReadFailed             = "读取本地封面失败: %w"
	msgCreateCoverDownloadRequestFailed = "创建封面下载请求失败: %w"
	msgDownloadCoverFailed              = "下载封面失败: %w"
	msgDownloadCoverStatusFailed        = "下载封面失败: HTTP %d"
	msgReadCoverDataFailed              = "读取封面数据失败: %w"
	msgDownloadCloudCoverFailed         = "从云端下载封面失败: %w"
	msgCreateCoverCacheDirFailed        = "创建封面缓存目录失败: %w"
	msgWriteCoverCacheFailed            = "写入封面缓存失败: %w"
	msgCoverLocalOnlyMissingCache       = "封面仅已保存到本地，因为缺少本地缓存文件"
	msgCoverLocalOnlyNoCloudAccount     = "封面已保存到本地，但尚未上传到云端，其他客户端暂时无法使用"
	msgCoverLocalOnlyPrimaryUnavailable = "封面已保存到本地，但主账号不可用，暂时无法上传云端"
	msgCoverLocalOnlyGatewayInitFailed  = "封面已保存到本地，但云端网关初始化失败: %v"
	msgCoverLocalOnlyUploadFailed       = "封面已保存到本地，但上传云端失败: %v"
	msgCoverSyncFailed                  = "存档已同步，但封面同步失败: %v"
	msgCoverSyncing                     = "正在同步游戏封面..."
	msgNoUsableStorageAccount           = "当前没有可用的 WebDAV 连接"
	msgParseCoverReferenceFailed        = "解析封面引用失败: %w"
	msgUnsupportedCoverReference        = "不支持的封面引用: %s"
	msgInvalidCoverReference            = "封面引用无效: %s"
	msgResolveBaseDirFailed             = "获取程序目录失败: %w"
	msgTrayIconNotFound                 = "未找到托盘图标资源: resource/im1.png"
	msgCatalogSyncQueued                = "已加入后台同步队列"
	msgCatalogSyncQueuedNext            = "后台同步仍在进行，已排队等待下一轮"
	msgCatalogSyncRunning               = "正在同步云端目录"
	msgCatalogSyncRetrying              = "后台同步失败，30 秒后重试"
	msgCatalogSyncSucceeded             = "云端目录已同步"
	msgAutoBackupName                   = "自动游戏存档"
	msgAccountIDNotFound                = "未找到对应的 WebDAV 连接 ID"
	msgAccountNotFound                  = "未找到对应的 WebDAV 连接"
	msgGameNotFound                     = "未找到对应游戏"
	msgNoBackupGateways                 = "没有可用的备份存储连接（%s）"
	msgNoBackupAccounts                 = "没有可用的 WebDAV 备份连接"
	msgLocalBackupRetained              = "%w；本地备份已保留在 %s"
	msgUploadBackupFailed               = "上传备份到云端失败: %w"
	msgExportAppBackupFailed            = "导出配置备份失败: %w"
	titleChooseBackupSavePath           = "选择备份保存位置"
	titleChooseBackupFile               = "选择备份文件"
	labelJSONBackupFile                 = "JSON 备份文件"
	msgWriteBackupFileFailed            = "写入备份文件失败: %w"
	msgReadBackupFileFailed             = "读取备份文件失败: %w"
	msgStorageSwitchBusy                = "WebDAV 迁移正在进行中，请稍候"
	msgStorageSwitchTargetRequired      = "请选择一个已有连接或填写一个新连接"
	msgStorageSwitchSameNamespace       = "目标 WebDAV 空间不能与当前主连接相同"
	msgStorageSwitchTargetRetired       = "目标 WebDAV 连接已被删除，请先重新添加并验证后再迁移"
	msgStorageSwitchVerifying           = "正在验证目标 WebDAV 的连通性与可写性..."
	msgStorageSwitchVerifyFailed        = "目标 WebDAV 验证失败: %s"
	msgStorageSwitchDone                = "WebDAV 迁移完成"
	msgWebdavInitialPullRequired        = "WebDAV 云端目录尚未完成首次拉取；本地内容已保留，将在连接恢复后重试"
	msgWebdavDifferentNamespace         = "服务器地址、根目录或用户名已变化；请使用“迁移 WebDAV”完整切换存储空间"
)

func NewApp() *App {
	return &App{
		engine:            core.NewEngine(),
		deleteGameQueue:   make(chan queuedGameDelete, 16),
		deleteGamePending: make(map[string]queuedGameDelete),
		backupUploadQueue: make(chan queuedBackupUpload, 32),
		backupUploadSet:   make(map[string]queuedBackupUpload),
		backupDeleteQueue: make(chan queuedBackupDelete, 32),
		backupDeleteSet:   make(map[string]queuedBackupDelete),
		backupRetryAfterFn: func(delay time.Duration, callback func()) backgroundTimer {
			return time.AfterFunc(delay, callback)
		},
		syncGameLocks:      make(map[string]*sync.Mutex),
		coverRetryTimers:   make(map[string]*time.Timer),
		coverRetryAttempts: make(map[string]int),
		coverRetryDelayFn:  coverRetryDelay,
		backgroundSyncAfterFn: func(delay time.Duration, callback func()) backgroundTimer {
			return time.AfterFunc(delay, callback)
		},
		updateCheckAfterFn: func(delay time.Duration, callback func()) backgroundTimer {
			return time.AfterFunc(delay, callback)
		},
		migrationCleanupAfterFn: func(delay time.Duration, callback func()) backgroundTimer {
			return time.AfterFunc(delay, callback)
		},
		backgroundDeferredGames: make(map[string]bool),
		runningGameIDsFn:        core.RunningGameIDs,
		runningGames:            make(map[string]bool),
		catalogStoreFn:          newCatalogStore,
		objectStoreFn:           newObjectStore,
		verifyStorageFn:         verifyStorageAccount,
		steamDiscovery:          steam.NewDiscoveryService(),
	}
}

func (a *App) startup(ctx context.Context) {
	a.startDesktop(ctx, true)
}

func (a *App) startDesktop(ctx context.Context, automaticSync bool) {
	a.ctx = ctx
	if err := a.ensureReady(); err != nil {
		wailsruntime.LogErrorf(ctx, "startup failed: %v", err)
		return
	}
	if err := a.recoverInterruptedBackupRestores(); err != nil {
		wailsruntime.LogErrorf(ctx, "recover interrupted backup restores failed: %v", err)
	}
	if err := a.startSyncTracking(); err != nil {
		wailsruntime.LogErrorf(ctx, "start save change tracking failed: %v", err)
	}
	a.startStorageMigrationCleanupScheduler()
	a.startDeleteWorker()
	a.requeuePendingGameCleanups()
	a.startBackupUploadWorker()
	a.startBackupDeleteWorker()
	if err := a.restoreWindowState(); err != nil {
		wailsruntime.LogErrorf(ctx, "restore window state failed: %v", err)
	}
	if err := a.startTray(); err != nil {
		wailsruntime.LogErrorf(ctx, "start tray failed: %v", err)
	}
	if a.store != nil {
		state := a.store.Snapshot()
		needsInitialWebdavPull := false
		if _, err := findPrimaryAccount(state); err == nil {
			needsInitialWebdavPull = !state.CatalogSync.InitialPullCompleted
		}
		if a.store.HasPendingCatalogSync() || needsInitialWebdavPull {
			a.queueRemoteCatalogSync("startup pending")
		}
	}
	// 上传/删除队列为纯内存队列，重启后从注册表重入未完成任务（M9）。
	go a.requeuePendingBackupOperations()
	go a.verifyAccounts(false)
	if automaticSync {
		if runtime.GOOS != "linux" || os.Getenv("GAMESYNC_STEAM_INTEGRATION") == "1" {
			a.startSteamWatch(ctx)
			a.stopLaunchService = a.startLaunchService(ctx, true)
		}
		a.startBackgroundSyncScheduler()
	}
	a.startUpdateCheckScheduler()
}

func (a *App) recoverInterruptedBackupRestores() error {
	if a.store == nil {
		return nil
	}
	seen := make(map[string]bool)
	var failures []error
	for _, game := range a.store.Snapshot().Games {
		savePath := strings.TrimSpace(game.SavePath)
		if savePath == "" {
			continue
		}
		absolute, err := filepath.Abs(savePath)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", game.Name, err))
			continue
		}
		if seen[absolute] {
			continue
		}
		seen[absolute] = true
		if _, err := core.RecoverInterruptedSaveChanges(absolute); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", game.Name, err))
		}
	}
	return errors.Join(failures...)
}

func (a *App) startDeleteWorker() {
	a.deleteQueueOnce.Do(func() {
		go a.runDeleteWorker()
	})
}

func (a *App) startBackupUploadWorker() {
	a.backupUploadOnce.Do(func() {
		go a.runBackupUploadWorker()
	})
}

func (a *App) startBackupDeleteWorker() {
	a.backupDeleteOnce.Do(func() {
		go a.runBackupDeleteWorker()
	})
}

func (a *App) domReady(ctx context.Context) {
	a.ctx = ctx
	a.applyWindowIcon(ctx)
	if !a.silentStart || a.tray == nil {
		wailsruntime.WindowShow(ctx)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		a.applyWindowIcon(ctx)
	}()
}

func (a *App) shutdown(ctx context.Context) {
	if a.stopLaunchService != nil {
		a.stopLaunchService()
	}
	if a.stopSteamWatch != nil {
		a.stopSteamWatch()
	}
	a.ctx = ctx
	a.stopBackgroundSyncScheduler()
	a.stopUpdateCheckScheduler()
	a.stopBackupRetryScheduler()
	a.stopStorageMigrationCleanupScheduler()
	a.closeSyncTracking()
	a.stopCoverRetries()
	if err := a.saveCurrentWindowState(); err != nil {
		wailsruntime.LogErrorf(ctx, "save window state failed: %v", err)
	}
	if a.tray != nil {
		a.tray.Close()
		a.tray = nil
	}
	a.releaseWindowIcon()
	a.catalogSyncMu.Lock()
	if a.catalogSyncTimer != nil {
		a.catalogSyncTimer.Stop()
		a.catalogSyncTimer = nil
	}
	if a.catalogRetryTimer != nil {
		a.catalogRetryTimer.Stop()
		a.catalogRetryTimer = nil
	}
	a.catalogSyncMu.Unlock()
}

func (a *App) beforeClose(ctx context.Context) bool {
	a.ctx = ctx
	if err := a.saveCurrentWindowState(); err != nil {
		wailsruntime.LogErrorf(ctx, "pre-close save window state failed: %v", err)
	}
	return false
}

func (a *App) Bootstrap() (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	if !a.silentStart {
		go a.pullRemoteCatalogInBackground("bootstrap")
	}
	return a.snapshot()
}

func (a *App) GetAppInfo() (core.AppInfo, error) {
	if err := a.ensureReady(); err != nil {
		return core.AppInfo{}, err
	}
	return core.CurrentAppInfo(), nil
}

func (a *App) CheckForUpdates() (core.UpdateCheckResult, error) {
	if err := a.ensureReady(); err != nil {
		return core.UpdateCheckResult{}, err
	}
	return a.runUpdateCheck(a.syncContext())
}

func (a *App) DownloadUpdate(request core.UpdateDownloadRequest) (core.UpdateDownloadResult, error) {
	if err := a.ensureReady(); err != nil {
		return core.UpdateDownloadResult{}, err
	}
	updater := core.NewUpdater(core.UpdateOptions{
		DataDir: a.store.DataDir(),
	})
	return updater.Download(a.syncContext(), request)
}

func (a *App) ApplyUpdateAndRestart(download core.UpdateDownloadResult) error {
	if err := a.ensureReady(); err != nil {
		return err
	}
	executablePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable path: %w", err)
	}
	updater := core.NewUpdater(core.UpdateOptions{
		DataDir: a.store.DataDir(),
	})
	if err := updater.ApplyAndRestart(download, executablePath); err != nil {
		return err
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		wailsruntime.Quit(a.ctx)
	}()
	return nil
}

func (a *App) SaveAccount(account core.StorageAccount) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginLocalAccountMutation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	finished := false
	defer func() {
		if !finished {
			finish()
		}
	}()
	state := a.store.Snapshot()
	requestedID := strings.TrimSpace(account.ID)
	var existing *core.StorageAccount
	for index := range state.Accounts {
		if state.Accounts[index].ID == requestedID {
			copy := state.Accounts[index]
			existing = &copy
			break
		}
	}
	if requestedID != "" && existing == nil {
		return core.DashboardSnapshot{}, errors.New(msgAccountNotFound)
	}
	normalized, normalizeErr := core.NormalizeStorageAccount(account)
	if normalizeErr != nil {
		return core.DashboardSnapshot{}, normalizeErr
	}
	account = normalized
	if existing != nil && account.ID != existing.ID {
		return core.DashboardSnapshot{}, errors.New(msgWebdavDifferentNamespace)
	}
	// New-account requests do not carry an ID, but WebDAV IDs are derived from
	// the canonical namespace. Detect a canonical collision before deciding
	// primary/enabled state so re-adding the same connection is an idempotent
	// edit rather than an overwrite with "new secondary" defaults.
	if existing == nil {
		for index := range state.Accounts {
			if state.Accounts[index].ID != account.ID {
				continue
			}
			copy := state.Accounts[index]
			existing = &copy
			break
		}
	}
	if existing != nil {
		account.IsPrimary = existing.IsPrimary
		account.Enabled = existing.Enabled
		account.UsedBytes = existing.UsedBytes
		if strings.TrimSpace(account.WebdavPassword) == "" {
			account.WebdavPassword = existing.WebdavPassword
		}
	} else if len(state.Accounts) > 0 {
		account.IsPrimary = false
		account.Enabled = false
	} else {
		account.IsPrimary = true
		account.Enabled = true
	}
	passwordChanged := existing == nil || account.WebdavPassword != existing.WebdavPassword
	if passwordChanged {
		account.CredentialRevision = core.NewID()
		account.CredentialsBackedUp = false
	} else {
		account.CredentialRevision = existing.CredentialRevision
		account.CredentialsBackedUp = existing.CredentialsBackedUp
	}
	account.VerificationState = "pending"
	account.LastVerifiedAt = nil
	account.LastError = ""
	verified, verifyErr := a.verifyStorageAccountFor(a.syncContext(), account)
	if verifyErr != nil || strings.TrimSpace(verified.LastError) != "" {
		if verifyErr != nil {
			return core.DashboardSnapshot{}, verifyErr
		}
		return core.DashboardSnapshot{}, errors.New(strings.TrimSpace(verified.LastError))
	}
	verified.ID = account.ID
	verified.Name = account.Name
	verified.WebdavURL = account.WebdavURL
	verified.WebdavUsername = account.WebdavUsername
	verified.WebdavPassword = account.WebdavPassword
	verified.WebdavRoot = account.WebdavRoot
	verified.IsPrimary = account.IsPrimary
	verified.Enabled = account.Enabled
	verified.VerificationState = "valid"
	verified.LastError = ""
	verified.CredentialRevision = account.CredentialRevision
	verified.CredentialsBackedUp = account.CredentialsBackedUp
	if verified.LastVerifiedAt == nil {
		now := time.Now()
		verified.LastVerifiedAt = &now
	}
	account = verified
	firstAccount := len(state.Accounts) == 0
	if _, err := a.store.UpsertAccount(account); err != nil {
		return core.DashboardSnapshot{}, err
	}
	if firstAccount {
		if err := a.store.ResetCatalogInitialPull(); err != nil {
			return core.DashboardSnapshot{}, err
		}
	}
	if passwordChanged {
		_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			status.PendingCredentialBackup = true
		})
	}
	finished = true
	finish()
	// Account changes are the wake-up event for locally retained backups that
	// could not be routed when they were created. These records have no timer.
	a.requeuePendingBackupOperations()
	a.queueRemoteCatalogSync("account save")
	return a.snapshot()
}

func (a *App) SetRecoveryPassword(password string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	password = strings.TrimSpace(password)
	if password == "" {
		return core.DashboardSnapshot{}, errors.New(msgRecoveryPasswordRequired)
	}
	a.remoteOpsMu.Lock()
	previousStatus := a.store.Snapshot().RecoveryStatus
	if err := a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
		status.HasRecoveryPassword = true
		status.LastRecoveryError = ""
	}); err != nil {
		_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			*status = previousStatus
		})
		a.remoteOpsMu.Unlock()
		return core.DashboardSnapshot{}, err
	}
	a.recoveryPassword = password
	a.remoteOpsMu.Unlock()
	a.queueRemoteCatalogSync("recovery password update")
	return a.snapshot()
}

func (a *App) RestoreFromPrimary(password string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()
	return a.restoreFromPrimary(password, true)
}

func (a *App) restoreFromPrimary(password string, verifyAfter bool) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	password = strings.TrimSpace(password)

	primary, ok := a.store.PrimaryAccount()
	if !ok {
		return core.DashboardSnapshot{}, errors.New(msgPrimaryAccountNotConfigured)
	}
	catalogStore, err := a.catalogStoreFor(primary)
	if err != nil {
		_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			status.LastRecoveryError = err.Error()
		})
		return core.DashboardSnapshot{}, err
	}
	catalog, encrypted, err := catalogStore.LoadRemoteCatalog(a.syncContext())
	if err != nil {
		_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			status.LastRecoveryError = err.Error()
		})
		return core.DashboardSnapshot{}, err
	}
	catalog, encrypted = normalizeRemoteCatalogForMerge(catalog, encrypted)
	credentialsCurrent := catalogCredentialsAreCurrent(catalog.Accounts, encrypted)

	catalog, failures := prepareCatalogForOrdinaryMerge(a.store.Snapshot(), catalog, encrypted, password)
	if len(failures) > 0 {
		_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			status.LastRecoveryError = msgRecoveryPasswordDecryptFailed
		})
		return core.DashboardSnapshot{}, catalogCredentialFailure(failures)
	}

	if err := a.mergeRemoteCatalog(catalog); err != nil {
		return core.DashboardSnapshot{}, err
	}
	if err := a.store.MarkCatalogInitialPullCompleted(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
		status.PendingCredentialBackup = !credentialsCurrent
		status.LastRecoveryError = ""
	})
	if verifyAfter {
		go a.verifyAccounts(false)
	}
	return a.snapshot()
}

func (a *App) mergeRemoteCatalog(catalog core.RemoteCatalog) error {
	beforeState := a.store.Snapshot()
	before := beforeState.Preferences.BackgroundSyncIntervalSeconds
	if err := a.store.MergeRemoteCatalog(catalog); err != nil {
		return err
	}
	afterState := a.store.Snapshot()
	after := afterState.Preferences.BackgroundSyncIntervalSeconds
	if before != after {
		a.resetBackgroundSyncScheduler()
	}
	previouslyDisabled := make(map[string]bool, len(beforeState.Games))
	for _, game := range beforeState.Games {
		previouslyDisabled[game.ID] = game.ManagementDisabled
	}
	for _, game := range afterState.Games {
		if game.ManagementDisabled {
			a.clearCoverRetry(game.ID)
			a.removeGameSyncTracking(game.ID)
			a.markGameRunning(game.ID, false)
			a.backgroundSyncMu.Lock()
			delete(a.backgroundDeferredGames, game.ID)
			a.backgroundSyncMu.Unlock()
			continue
		}
		if previouslyDisabled[game.ID] {
			if err := a.refreshGameSyncTracking(game, false); err != nil && a.ctx != nil {
				wailsruntime.LogWarningf(a.ctx, "refresh save tracking after remote manage failed for %s: %v", game.ID, err)
			}
		}
	}
	if hasWaitingBackupRoute(afterState.Games) && len(writableObjectAccounts(afterState)) > 0 {
		a.requeuePendingBackupOperations()
	}
	return nil
}

func (a *App) VerifyAccount(accountID string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	// Connection verification is a local account-state mutation, not a catalog
	// sync. Do not require catalog.json to be readable before probing WebDAV:
	// otherwise a catalog recovery failure would incorrectly mark a reachable
	// connection as invalid. The handoff/catalog restore is attempted separately
	// after the verified state has been persisted.
	finish, err := a.beginLocalAccountMutation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	finished := false
	defer func() {
		if !finished {
			finish()
		}
	}()

	account, err := findAccount(a.store.Snapshot(), accountID)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}

	verifiedAccount, verifyErr := a.verifyStorageAccountFor(a.syncContext(), account)
	if verifyErr != nil && strings.TrimSpace(verifiedAccount.LastError) == "" {
		verifiedAccount.LastError = verifyErr.Error()
	}
	verifiedAccount.IsPrimary = account.IsPrimary
	verifiedAccount.Enabled = account.Enabled
	verifiedAccount.CredentialsBackedUp = account.CredentialsBackedUp
	verifiedAccount.CredentialRevision = account.CredentialRevision
	verificationState := "valid"
	if verifiedAccount.LastError != "" {
		verificationState = "invalid"
	}
	// 只回写验证结果字段（M2）；验证结果不改动目录配置，也无需触发目录推送
	if err := a.store.UpdateAccountVerification(
		account.ID,
		verificationState,
		verifiedAccount.LastVerifiedAt,
		verifiedAccount.LastError,
		verifiedAccount.UsedBytes,
		verifiedAccount.CredentialsBackedUp,
	); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finished = true
	finish()
	if verifyErr != nil || verifiedAccount.LastError != "" {
		if verifyErr != nil {
			return a.snapshotWithError(verifyErr)
		}
		return a.snapshotWithError(errors.New(verifiedAccount.LastError))
	}
	if verifiedAccount.IsPrimary && verifiedAccount.LastError == "" {
		finishRemote, remoteErr := a.beginRemoteOperation()
		if remoteErr != nil {
			_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
				status.LastRecoveryError = remoteErr.Error()
			})
			return a.snapshot()
		}
		snapshot, err := a.restoreFromPrimary("", false)
		finishRemote()
		if err != nil {
			if a.ctx != nil {
				wailsruntime.LogErrorf(a.ctx, "restore secondary accounts after primary verify failed: %v", err)
			}
			return a.snapshot()
		}
		go a.verifyAccounts(false)
		return snapshot, nil
	}
	return a.snapshot()
}

func (a *App) DeleteAccount(accountID string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()
	if err := a.store.DeleteAccount(accountID); err != nil {
		return core.DashboardSnapshot{}, err
	}
	a.queueRemoteCatalogSync("account delete")
	return a.snapshot()
}

// emitStorageSwitchProgress 广播存储切换进度事件（契约：storage:switch_progress）。
// upload 阶段 current/total 为游戏序号/总数，其余阶段为 0/0。
func (a *App) emitStorageSwitchProgress(stage string, message string, current int, total int) {
	a.emitRuntimeEvent("storage:switch_progress", map[string]any{
		"stage":   stage,
		"message": message,
		"current": current,
		"total":   total,
	})
}

func (a *App) SaveGame(game core.Game) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()
	if strings.TrimSpace(game.ID) == "" {
		game.ID = core.NewID()
	}
	if err := core.ValidateGameID(game.ID); err != nil {
		return core.DashboardSnapshot{}, err
	}
	unlock := a.lockGameSync(game.ID)
	defer unlock()
	state := a.store.Snapshot()
	var existing *core.Game
	for index := range state.Games {
		if state.Games[index].ID == game.ID {
			copy := state.Games[index]
			existing = &copy
			break
		}
	}
	if existing != nil {
		if err := requireManagedGame(*existing); err != nil {
			return core.DashboardSnapshot{}, err
		}
		game = mergeEditableGameInput(*existing, game)
	} else {
		game.SteamAppID = ""
		game.ManagementDisabled = false
		game.SteamIntegrationUpdatedAt = time.Time{}
	}
	if runtime.GOOS == "linux" && game.SavePath != "" && (existing == nil || game.SavePath != existing.SavePath) {
		path, err := core.PortableSaveDirectory(game.SavePath, a.store.DataDir())
		if err != nil {
			return core.DashboardSnapshot{}, err
		}
		game.SavePath = path
	}
	coverWarning, err := a.prepareAndPersistCover(&game, existing, state)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	storedGame, err := a.store.UpsertGame(game)
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	if err := a.refreshGameSyncTracking(storedGame, false); err != nil {
		if a.ctx != nil {
			wailsruntime.LogWarningf(a.ctx, "refresh save tracking after game save failed: %v", err)
		}
	}
	a.updateCoverIndexForGame(storedGame)
	if coverWarning != "" {
		a.emitRuntimeEvent("cover:warning", map[string]string{
			"gameId":  game.ID,
			"message": coverWarning,
		})
	}
	a.queueRemoteCatalogSync("game save")
	return a.snapshot()
}

func mergeEditableGameInput(current core.Game, incoming core.Game) core.Game {
	merged := current
	merged.ID = current.ID
	merged.Name = incoming.Name
	merged.InstallPath = incoming.InstallPath
	merged.SavePath = incoming.SavePath
	merged.CoverPath = incoming.CoverPath
	merged.CoverSourceType = incoming.CoverSourceType
	merged.CoverSource = incoming.CoverSource
	merged.CoverLocalPath = incoming.CoverLocalPath
	merged.CoverCloudAccountID = incoming.CoverCloudAccountID
	merged.CoverCloudKey = incoming.CoverCloudKey
	merged.CoverMimeType = incoming.CoverMimeType
	merged.CoverUpdatedAt = incoming.CoverUpdatedAt
	merged.Description = incoming.Description
	merged.Released = incoming.Released
	merged.Rating = incoming.Rating
	merged.RatingTop = incoming.RatingTop
	merged.Metacritic = incoming.Metacritic
	merged.Genres = incoming.Genres
	merged.Platforms = incoming.Platforms
	merged.IsSteam = incoming.IsSteam
	merged.Developers = incoming.Developers
	merged.Publishers = incoming.Publishers
	merged.Website = incoming.Website
	merged.RawgID = incoming.RawgID
	merged.RawgSlug = incoming.RawgSlug
	merged.RawgURL = incoming.RawgURL
	merged.RawgTags = incoming.RawgTags
	merged.Tags = incoming.Tags
	if strings.TrimSpace(incoming.StorageAccountID) != "" {
		merged.StorageAccountID = incoming.StorageAccountID
	}
	merged.Sync = incoming.Sync
	return merged
}

func (a *App) ResolveCoverSource(identifier string) (string, error) {
	if err := a.ensureReady(); err != nil {
		return "", err
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return "", nil
	}
	state := a.store.Snapshot()
	for _, game := range state.Games {
		if game.ID == identifier {
			source, err := a.resolveGameCoverSource(game)
			if err != nil && a.ctx != nil {
				wailsruntime.LogErrorf(a.ctx, "resolve cover source failed for %s: %v", game.ID, err)
			}
			return source, err
		}
	}
	if isDirectCoverSource(identifier) {
		return identifier, nil
	}
	if isCoverReference(identifier) {
		finish, err := a.beginRemoteOperation()
		if err != nil {
			return "", err
		}
		defer finish()
		data, err := a.loadCoverReferenceBytes(identifier)
		if err != nil {
			return "", err
		}
		return dataURLForBytes(identifier, data), nil
	}
	localPath := normalizeLocalCoverPath(identifier)
	data, err := os.ReadFile(localPath)
	if err != nil {
		return "", err
	}
	return dataURLForBytes(localPath, data), nil
}

func (a *App) prepareAndPersistCover(game *core.Game, existing *core.Game, state core.AppState) (string, error) {
	if game == nil {
		return "", errors.New("game is nil")
	}

	coverPath := strings.TrimSpace(game.CoverPath)
	if coverPath == "" {
		game.CoverSourceType = ""
		game.CoverSource = ""
		game.CoverLocalPath = ""
		game.CoverCloudAccountID = ""
		game.CoverCloudKey = ""
		game.CoverMimeType = ""
		game.CoverUpdatedAt = time.Time{}
		return "", nil
	}

	if existing != nil && strings.TrimSpace(existing.CoverPath) == coverPath {
		game.CoverUpdatedAt = existing.CoverUpdatedAt
		if strings.TrimSpace(game.CoverSourceType) == "" {
			game.CoverSourceType = existing.CoverSourceType
		}
		if strings.TrimSpace(game.CoverSource) == "" {
			game.CoverSource = existing.CoverSource
		}
		if strings.TrimSpace(game.CoverLocalPath) == "" {
			game.CoverLocalPath = existing.CoverLocalPath
		}
		if strings.TrimSpace(game.CoverCloudAccountID) == "" {
			game.CoverCloudAccountID = existing.CoverCloudAccountID
		}
		if strings.TrimSpace(game.CoverCloudKey) == "" {
			game.CoverCloudKey = existing.CoverCloudKey
		}
		if strings.TrimSpace(game.CoverMimeType) == "" {
			game.CoverMimeType = existing.CoverMimeType
		}
	}

	sourceType, source := inferCoverSource(game.CoverPath, game.CoverSourceType, game.CoverSource, existing)
	game.CoverPath = source
	game.CoverSourceType = sourceType
	game.CoverSource = source

	localPath, mimeType, err := a.ensureCoverCached(*game, existing)
	if err != nil {
		return "", err
	}
	game.CoverLocalPath = localPath
	if mimeType != "" {
		game.CoverMimeType = mimeType
	}
	if existing != nil && shouldReuseExistingCoverReference(state, *game, *existing) {
		game.CoverCloudAccountID = existing.CoverCloudAccountID
		game.CoverCloudKey = existing.CoverCloudKey
		return "", nil
	}

	accountID, objectKey, warning := a.tryUploadCoverToCloud(state, *game, localPath)
	if accountID != "" && objectKey != "" {
		game.CoverCloudAccountID = accountID
		game.CoverCloudKey = objectKey
		if existing == nil || existing.CoverCloudAccountID != accountID || existing.CoverCloudKey != objectKey {
			game.CoverUpdatedAt = time.Now()
		}
		_ = a.writeCoverCacheMetadata(*game, localPath)
		return warning, nil
	}

	if existing != nil &&
		strings.TrimSpace(existing.CoverSourceType) == strings.TrimSpace(game.CoverSourceType) &&
		strings.TrimSpace(existing.CoverSource) == strings.TrimSpace(game.CoverSource) &&
		strings.TrimSpace(existing.CoverCloudAccountID) != "" &&
		strings.TrimSpace(existing.CoverCloudKey) != "" {
		game.CoverCloudAccountID = existing.CoverCloudAccountID
		game.CoverCloudKey = existing.CoverCloudKey
	}

	return warning, nil
}

func shouldReuseExistingCoverReference(state core.AppState, game, existing core.Game) bool {
	if strings.TrimSpace(existing.CoverSourceType) != strings.TrimSpace(game.CoverSourceType) ||
		strings.TrimSpace(existing.CoverSource) != strings.TrimSpace(game.CoverSource) ||
		strings.TrimSpace(existing.CoverCloudAccountID) == "" ||
		strings.TrimSpace(existing.CoverCloudKey) == "" {
		return false
	}
	target, ok := selectCoverStorageAccount(state, game)
	if ok && target.ID != strings.TrimSpace(existing.CoverCloudAccountID) {
		return false
	}
	expectedHash := coverFingerprintFromObjectKey(existing.CoverCloudKey)
	if expectedHash == "" || strings.TrimSpace(game.CoverLocalPath) == "" {
		return false
	}
	actualHash, err := sha256FileHex(game.CoverLocalPath)
	return err == nil && strings.EqualFold(actualHash, expectedHash)
}

func (a *App) syncGameCover(state core.AppState, game core.Game) error {
	latest, err := findManagedGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return err
	}
	game.ManagementDisabled = latest.ManagementDisabled
	game.SteamAppID = latest.SteamAppID
	game.SteamIntegrationUpdatedAt = latest.SteamIntegrationUpdatedAt
	if strings.TrimSpace(game.CoverPath) == "" &&
		strings.TrimSpace(game.CoverSource) == "" &&
		strings.TrimSpace(game.CoverLocalPath) == "" {
		return nil
	}
	updated := game
	if strings.TrimSpace(updated.CoverPath) == "" {
		updated.CoverPath = firstNonEmpty(updated.CoverSource, updated.CoverLocalPath)
	}
	warning, err := a.prepareAndPersistCover(&updated, &game, state)
	if err != nil {
		return err
	}
	if strings.TrimSpace(warning) != "" {
		return errors.New(warning)
	}
	_, err = a.store.UpsertGame(updated)
	return err
}

func (a *App) resolveGameCoverSource(game core.Game) (string, error) {
	if strings.TrimSpace(game.CoverPath) == "" &&
		strings.TrimSpace(game.CoverLocalPath) == "" &&
		strings.TrimSpace(game.CoverCloudKey) == "" {
		return "", nil
	}

	var lastErr error
	if source, found, err := a.resolveCachedGameCover(game); found {
		return source, nil
	} else if err != nil {
		lastErr = err
	}

	if localSource := normalizeLocalCoverPath(firstNonEmpty(game.CoverSource, game.CoverPath)); localSource != "" && !isDirectCoverSource(localSource) && !isCoverReference(localSource) {
		if localPath, mimeType, err := a.copyLocalCoverToCache(game.ID, localSource); err == nil {
			_ = a.writeCoverCacheMetadata(game, localPath)
			a.persistResolvedCoverCache(game.ID, localPath, mimeType)
			data, readErr := os.ReadFile(localPath)
			if readErr == nil {
				return dataURLForBytes(localPath, data), nil
			}
			lastErr = readErr
		} else if data, err := os.ReadFile(localSource); err == nil {
			return dataURLForBytes(localSource, data), nil
		} else if lastErr == nil {
			lastErr = err
		}
	}

	if strings.EqualFold(strings.TrimSpace(game.CoverSourceType), coverSourceRemoteURL) {
		localPath, mimeType, err := a.downloadRemoteCoverToCache(game.ID, firstNonEmpty(game.CoverSource, game.CoverPath))
		if err == nil {
			_ = a.writeCoverCacheMetadata(game, localPath)
			a.persistResolvedCoverCache(game.ID, localPath, mimeType)
			if mimeType != "" {
				game.CoverMimeType = mimeType
			}
			data, readErr := os.ReadFile(localPath)
			if readErr == nil {
				return dataURLForBytes(localPath, data), nil
			}
			lastErr = readErr
		} else {
			lastErr = err
		}
	}

	accountID, objectKey := coverCloudLocation(game)
	if accountID != "" && objectKey != "" {
		finish, err := a.beginRemoteOperation()
		if err != nil {
			return "", err
		}
		defer finish()

		if current, findErr := findGame(a.store.Snapshot(), game.ID); findErr == nil {
			game = current
		}
		if source, found, cacheErr := a.resolveCachedGameCover(game); found {
			return source, nil
		} else if cacheErr != nil {
			lastErr = cacheErr
		}
		accountID, objectKey = coverCloudLocation(game)
		if accountID == "" || objectKey == "" {
			if lastErr != nil {
				return "", lastErr
			}
			return "", nil
		}
		localPath, mimeType, err := a.downloadCloudCoverToCache(game.ID, accountID, objectKey)
		if err == nil {
			_ = a.writeCoverCacheMetadata(game, localPath)
			a.persistResolvedCoverCache(game.ID, localPath, mimeType)
			data, readErr := os.ReadFile(localPath)
			if readErr == nil {
				return dataURLForBytes(localPath, data), nil
			}
			lastErr = readErr
		} else if lastErr == nil {
			lastErr = err
		}
	}

	if lastErr != nil {
		return "", lastErr
	}
	return "", nil
}

func (a *App) resolveCachedGameCover(game core.Game) (string, bool, error) {
	cachedPath := a.locateCoverCache(game)
	if cachedPath == "" {
		return "", false, nil
	}
	fresh, repairMetadata := coverCacheFreshnessForGame(game, cachedPath)
	if !fresh {
		return "", false, errors.New("cover cache is stale")
	}
	if repairMetadata {
		if err := a.writeCoverCacheMetadata(game, cachedPath); err != nil && a.ctx != nil {
			wailsruntime.LogWarningf(a.ctx, "repair cover cache metadata failed for %s: %v", game.ID, err)
		}
	}
	data, err := os.ReadFile(cachedPath)
	if err != nil {
		return "", false, err
	}
	a.persistResolvedCoverCache(game.ID, cachedPath, game.CoverMimeType)
	return dataURLForBytes(cachedPath, data), true, nil
}

func coverCacheFreshnessForGame(game core.Game, cachedPath string) (fresh bool, repairMetadata bool) {
	if strings.TrimSpace(cachedPath) == "" {
		return false, false
	}
	if accountID, objectKey := coverCloudLocation(game); accountID != "" && objectKey != "" {
		expectedHash := coverFingerprintFromObjectKey(objectKey)
		content, err := os.ReadFile(cachedPath + ".json")
		if err == nil {
			var metadata coverCacheMetadata
			if json.Unmarshal(content, &metadata) == nil &&
				metadata.AccountID == accountID && metadata.ObjectKey == objectKey &&
				metadata.CoverUpdatedAt.Equal(game.CoverUpdatedAt) {
				if metadata.SHA256 == "" {
					if expectedHash == "" {
						return true, false
					}
				} else {
					hash, hashErr := sha256FileHex(cachedPath)
					if hashErr == nil && strings.EqualFold(hash, metadata.SHA256) &&
						(expectedHash == "" || strings.EqualFold(hash, expectedHash)) {
						return true, false
					}
				}
			}
		}
		if expectedHash != "" {
			hash, hashErr := sha256FileHex(cachedPath)
			matched := hashErr == nil && strings.EqualFold(hash, expectedHash)
			return matched, matched
		}
		if !strings.Contains(filepath.Base(objectKey), "cover.") {
			return false, false
		}
	}
	if strings.TrimSpace(game.CoverSourceType) != coverSourceRemoteURL && game.CoverUpdatedAt.IsZero() {
		return true, false
	}
	if game.CoverUpdatedAt.IsZero() {
		return true, false
	}
	info, err := os.Stat(cachedPath)
	if err != nil {
		return false, false
	}
	return !info.ModTime().Before(game.CoverUpdatedAt.Add(-5 * time.Second)), false
}

func (a *App) DeleteGame(gameID string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()
	unlock := a.lockGameSync(gameID)

	state := a.store.Snapshot()
	deleteErr := a.store.DeleteGame(gameID)
	unlock()
	if deleteErr != nil {
		return core.DashboardSnapshot{}, deleteErr
	}
	a.removeGameSyncTracking(gameID)
	if err := a.cleanupDeletedGameRemote(state, gameID); err != nil {
		wailsruntime.LogErrorf(a.ctx, "cleanup deleted game %s failed: %v", gameID, err)
		if cleanup, ok := findPendingGameCleanup(a.store.Snapshot(), gameID); ok {
			a.schedulePendingGameCleanup(cleanup)
		}
	}
	return a.snapshot()
}

func (a *App) RequestDeleteGame(gameID string) error {
	if err := a.ensureReady(); err != nil {
		return err
	}

	gameID = strings.TrimSpace(gameID)
	if gameID == "" {
		return errors.New(msgGameIDRequired)
	}

	a.deleteGameMu.Lock()
	if _, exists := a.deleteGamePending[gameID]; exists {
		request := a.deleteGamePending[gameID]
		a.deleteGameMu.Unlock()
		a.emitRuntimeEvent("game:delete_queued", map[string]string{
			"id":   request.GameID,
			"name": request.GameName,
		})
		return nil
	}
	a.deleteGameMu.Unlock()

	unlock := a.lockGameSync(gameID)
	state := a.store.Snapshot()
	game, gameErr := findGame(state, gameID)
	request := queuedGameDelete{GameID: gameID}
	newlyDeleted := false
	if gameErr == nil {
		request.GameName = game.Name
		if err := a.store.DeleteGame(gameID); err != nil {
			unlock()
			return err
		}
		newlyDeleted = true
	} else if cleanup, ok := findPendingGameCleanup(state, gameID); ok {
		request.GameName = cleanup.GameName
	} else {
		unlock()
		return gameErr
	}
	unlock()

	if newlyDeleted {
		a.removeGameSyncTracking(gameID)
	}
	a.emitRuntimeEvent("game:delete_queued", map[string]string{
		"id":   request.GameID,
		"name": request.GameName,
	})
	if newlyDeleted {
		a.emitRuntimeEvent("game:delete_succeeded", map[string]string{"id": request.GameID})
		a.emitStateUpdated()
	}

	a.startDeleteWorker()
	a.enqueueGameDelete(request)
	return nil
}

func (a *App) runDeleteWorker() {
	for request := range a.deleteGameQueue {
		a.processQueuedGameDelete(request)
	}
}

func (a *App) enqueueGameDelete(request queuedGameDelete) {
	request.GameID = strings.TrimSpace(request.GameID)
	if request.GameID == "" {
		return
	}
	a.deleteGameMu.Lock()
	if _, exists := a.deleteGamePending[request.GameID]; exists {
		a.deleteGameMu.Unlock()
		return
	}
	a.deleteGamePending[request.GameID] = request
	a.deleteGameMu.Unlock()
	a.deleteGameQueue <- request
}

func (a *App) enqueuePendingGameCleanup(request queuedGameDelete) {
	request.GameID = strings.TrimSpace(request.GameID)
	if request.GameID == "" {
		return
	}
	a.deleteGameMu.Lock()
	if _, exists := a.deleteGamePending[request.GameID]; exists {
		a.deleteGameMu.Unlock()
		return
	}
	a.deleteGamePending[request.GameID] = request
	a.deleteGameMu.Unlock()
	go func() {
		defer a.finishQueuedGameDelete(request.GameID)
		a.resumePendingGameCleanup(request)
	}()
}

func (a *App) processQueuedGameDelete(request queuedGameDelete) {
	if err := a.ensureReady(); err != nil {
		a.finishQueuedGameDelete(request.GameID)
		a.emitRuntimeEvent("game:delete_failed", map[string]string{
			"id":    request.GameID,
			"error": err.Error(),
			"stage": "local_delete",
		})
		return
	}
	finishRemote, remoteErr := a.beginRemoteOperation()
	if remoteErr != nil {
		a.finishQueuedGameDelete(request.GameID)
		a.emitRuntimeEvent("game:delete_failed", map[string]string{"id": request.GameID, "error": remoteErr.Error(), "stage": "handoff"})
		time.AfterFunc(30*time.Second, func() { a.enqueueGameDelete(request) })
		return
	}
	defer finishRemote()
	unlock := a.lockGameSync(request.GameID)
	gameLockHeld := true
	defer func() {
		if gameLockHeld {
			unlock()
		}
	}()

	stateBeforeDelete := a.store.Snapshot()
	_, gameExistsErr := findGame(stateBeforeDelete, request.GameID)
	_, cleanupExists := findPendingGameCleanup(stateBeforeDelete, request.GameID)
	newlyDeleted := gameExistsErr == nil
	if !newlyDeleted && !cleanupExists {
		a.finishQueuedGameDelete(request.GameID)
		a.emitRuntimeEvent("game:delete_failed", map[string]string{
			"id":    request.GameID,
			"error": msgGameNotFound,
			"stage": "local_delete",
		})
		a.emitStateUpdated()
		return
	}
	if newlyDeleted {
		if err := a.store.DeleteGame(request.GameID); err != nil {
			a.finishQueuedGameDelete(request.GameID)
			a.emitRuntimeEvent("game:delete_failed", map[string]string{
				"id":    request.GameID,
				"error": err.Error(),
				"stage": "local_delete",
			})
			// 删除失败恢复：推送最新快照让前端把乐观移除的条目复原（B1）
			a.emitStateUpdated()
			return
		}
		a.removeGameSyncTracking(request.GameID)
		a.emitRuntimeEvent("game:delete_succeeded", map[string]string{
			"id": request.GameID,
		})
		// 本地删除成功必须刷新前端快照，否则已删游戏在下次重渲染时以幽灵条目复现（M6）
		a.emitStateUpdated()
	}
	unlock()
	gameLockHeld = false

	if err := a.cleanupDeletedGameRemote(stateBeforeDelete, request.GameID); err != nil {
		wailsruntime.LogErrorf(a.ctx, "cleanup deleted game %s failed: %v", request.GameID, err)
		a.emitRuntimeEvent("game:delete_failed", map[string]string{
			"id":    request.GameID,
			"error": err.Error(),
			"stage": "remote_cleanup",
		})
		a.emitStateUpdated()
		if cleanup, ok := findPendingGameCleanup(a.store.Snapshot(), request.GameID); ok {
			a.schedulePendingGameCleanup(cleanup)
		}
	}

	a.finishQueuedGameDelete(request.GameID)
}

func (a *App) finishQueuedGameDelete(gameID string) {
	a.deleteGameMu.Lock()
	delete(a.deleteGamePending, gameID)
	a.deleteGameMu.Unlock()
}

func (a *App) enqueueBackupUpload(request queuedBackupUpload) {
	request.GameID = strings.TrimSpace(request.GameID)
	request.BackupID = strings.TrimSpace(request.BackupID)
	request.AccountID = strings.TrimSpace(request.AccountID)
	if request.GameID == "" || request.BackupID == "" || request.AccountID == "" {
		return
	}
	key := queuedBackupUploadKey(request.GameID, request.BackupID)
	a.backupUploadMu.Lock()
	if _, exists := a.backupUploadSet[key]; exists {
		a.backupUploadMu.Unlock()
		return
	}
	a.backupUploadSet[key] = request
	a.backupUploadMu.Unlock()
	select {
	case a.backupUploadQueue <- request:
	default:
		go func() { a.backupUploadQueue <- request }()
	}
}

func (a *App) finishQueuedBackupUpload(gameID string, backupID string) {
	a.backupUploadMu.Lock()
	delete(a.backupUploadSet, queuedBackupUploadKey(gameID, backupID))
	a.backupUploadMu.Unlock()
}

func (a *App) runBackupUploadWorker() {
	for request := range a.backupUploadQueue {
		a.processQueuedBackupUpload(request)
	}
}

func (a *App) processQueuedBackupUpload(request queuedBackupUpload) {
	defer a.finishQueuedBackupUpload(request.GameID, request.BackupID)
	defer a.scheduleBackupRetryFromState()

	if err := a.ensureReady(); err != nil {
		return
	}
	state := a.store.Snapshot()
	game, err := findGame(state, request.GameID)
	if err != nil {
		return
	}
	record, _, ok := findBackupRecord(game, request.BackupID)
	if !ok || normalizeBackupRecord(record).Status != core.BackupStatusPendingUpload ||
		!backupUploadOwnedByDevice(record, state.Device.ID) {
		return
	}
	finishRemote, remoteErr := a.beginRemoteOperation()
	if remoteErr != nil {
		if game, err := findGame(a.store.Snapshot(), request.GameID); err == nil {
			unlock := a.lockGameSync(request.GameID)
			a.markBackupUploadFailed(game, request.BackupID, remoteErr.Error(), true)
			unlock()
		}
		return
	}
	defer finishRemote()
	unlock := a.lockGameSync(request.GameID)
	gameLocked := true
	defer func() {
		if gameLocked {
			unlock()
		}
	}()
	state = a.store.Snapshot()
	game, err = findGame(state, request.GameID)
	if err != nil {
		return
	}
	if err := requireManagedGame(game); err != nil {
		return
	}
	record, _, ok = findBackupRecord(game, request.BackupID)
	if !ok || record.DeletedAt != nil {
		return
	}
	record = normalizeBackupRecord(record)
	if record.Status != core.BackupStatusPendingUpload || !backupUploadOwnedByDevice(record, state.Device.ID) {
		return
	}

	backupPath := core.ExistingBackupLocalPathForRecord(a.store.DataDir(), game.ID, record)
	info, statErr := os.Stat(backupPath)
	if statErr != nil {
		a.markBackupUploadFailed(game, request.BackupID, statErr.Error(), false)
		return
	}

	account, err := findAccount(a.store.Snapshot(), request.AccountID)
	if err != nil || !hasUsableObjectAccount(account) {
		if err == nil {
			err = fmt.Errorf("WebDAV 连接 %s 当前不可用于备份上传", request.AccountID)
		}
		a.markBackupUploadFailed(game, request.BackupID, err.Error(), true)
		return
	}
	state = a.store.Snapshot()
	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		a.markBackupUploadFailed(game, request.BackupID, err.Error(), true)
		return
	}
	gateway, err := a.storageGatewayFor(a.syncContext(), primaryAccount, account)
	if err != nil {
		a.markBackupUploadFailed(game, request.BackupID, err.Error(), true)
		return
	}

	remoteKey := core.BackupObjectKeyForRecord(game.ID, record)
	if err := gateway.Objects.PutObjectFromFile(a.syncContext(), remoteKey, backupPath); err != nil {
		a.markBackupUploadFailed(game, request.BackupID, err.Error(), true)
		return
	}
	game, err = findManagedGame(a.store.Snapshot(), request.GameID)
	if err != nil {
		return
	}
	record, _, ok = findBackupRecord(game, request.BackupID)
	if !ok || record.DeletedAt != nil {
		return
	}
	record = normalizeBackupRecord(record)
	if record.Status != core.BackupStatusPendingUpload ||
		!backupUploadOwnedByDevice(record, a.store.Snapshot().Device.ID) {
		return
	}
	record.AccountID = request.AccountID
	record.ObjectKey = remoteKey
	if record.CreatedAt.IsZero() {
		record.CreatedAt = info.ModTime()
	}
	record.Status = core.BackupStatusReady
	record.PendingDelete = false
	record.LastError = ""
	record.LastDeleteError = ""
	record.DeleteRetryAt = nil
	record.RetryCount = 0
	record.NextRetryAt = nil
	upsertBackupRecord(&game, record)
	queuedDeletes := []string(nil)
	if record.Type == "auto" {
		// 新 auto 备份 ready 后，先持久化旧记录墓碑，再由删除队列清理对象与本地 ZIP。
		queuedDeletes = cleanupOlderAutoBackupArtifacts(&game, record, a.store.DataDir())
	}
	if record.Type != "auto" {
		game.BackupStorageAccountID = request.AccountID
	}
	if _, err := a.store.UpsertGame(game); err != nil {
		wailsruntime.LogErrorf(a.ctx, "persist backup upload success %s/%s failed: %v", request.GameID, request.BackupID, err)
		return
	}
	unlock()
	gameLocked = false
	a.queueRemoteCatalogSync("backup upload success")
	a.emitStateUpdated()
	if len(queuedDeletes) > 0 {
		a.startBackupDeleteWorker()
	}
	for _, backupID := range queuedDeletes {
		a.enqueueBackupDelete(queuedBackupDelete{GameID: game.ID, BackupID: backupID})
	}
	a.emitRuntimeEvent("game:backup_upload_succeeded", map[string]string{
		"id":       request.GameID,
		"filename": record.Filename,
		"backupId": request.BackupID,
	})
	if record.Type == "auto" {
		a.emitRuntimeEvent("game:backup_success", request.GameID)
	}
}

func (a *App) enqueueBackupDelete(request queuedBackupDelete) {
	request.GameID = strings.TrimSpace(request.GameID)
	request.BackupID = strings.TrimSpace(request.BackupID)
	if request.GameID == "" || request.BackupID == "" {
		return
	}
	key := queuedBackupDeleteKey(request.GameID, request.BackupID)
	a.backupDeleteMu.Lock()
	if _, exists := a.backupDeleteSet[key]; exists {
		a.backupDeleteMu.Unlock()
		return
	}
	a.backupDeleteSet[key] = request
	a.backupDeleteMu.Unlock()
	select {
	case a.backupDeleteQueue <- request:
	default:
		go func() { a.backupDeleteQueue <- request }()
	}
}

func (a *App) finishQueuedBackupDelete(gameID string, backupID string) {
	a.backupDeleteMu.Lock()
	delete(a.backupDeleteSet, queuedBackupDeleteKey(gameID, backupID))
	a.backupDeleteMu.Unlock()
}

func (a *App) runBackupDeleteWorker() {
	for request := range a.backupDeleteQueue {
		a.processQueuedBackupDelete(request)
	}
}

func (a *App) processQueuedBackupDelete(request queuedBackupDelete) {
	defer a.finishQueuedBackupDelete(request.GameID, request.BackupID)
	defer a.scheduleBackupRetryFromState()

	if err := a.ensureReady(); err != nil {
		return
	}
	finishRemote, remoteErr := a.beginRemoteOperation()
	if remoteErr != nil {
		if game, err := findGame(a.store.Snapshot(), request.GameID); err == nil {
			unlock := a.lockGameSync(request.GameID)
			a.markBackupDeleteFailed(game, request.BackupID, remoteErr.Error())
			unlock()
		}
		return
	}
	defer finishRemote()
	unlock := a.lockGameSync(request.GameID)
	gameLocked := true
	defer func() {
		if gameLocked {
			unlock()
		}
	}()
	game, err := findGame(a.store.Snapshot(), request.GameID)
	if err != nil {
		return
	}
	if err := requireManagedGame(game); err != nil {
		return
	}
	record, _, ok := findBackupRecord(game, request.BackupID)
	if !ok {
		return
	}
	record = normalizeBackupRecord(record)
	if record.Status != core.BackupStatusPendingDelete {
		return
	}
	if record.DeletedAt == nil {
		now := time.Now().UTC()
		record.DeletedAt = &now
		upsertBackupRecord(&game, record)
		if _, err := a.store.UpsertGame(game); err != nil {
			wailsruntime.LogErrorf(a.ctx, "persist backup tombstone %s/%s failed: %v", request.GameID, request.BackupID, err)
			return
		}
		a.queueRemoteCatalogSync("backup delete tombstone")
	}

	unlock()
	gameLocked = false
	if err := a.confirmBackupTombstoneRemote(request.GameID, request.BackupID); err != nil {
		unlock = a.lockGameSync(request.GameID)
		gameLocked = true
		if latest, findErr := findGame(a.store.Snapshot(), request.GameID); findErr == nil {
			a.markBackupDeleteFailed(latest, request.BackupID, fmt.Sprintf("同步备份删除墓碑失败: %v", err))
		}
		return
	}
	unlock = a.lockGameSync(request.GameID)
	gameLocked = true
	game, err = findManagedGame(a.store.Snapshot(), request.GameID)
	if err != nil {
		return
	}
	record, _, ok = findBackupRecord(game, request.BackupID)
	if !ok {
		return
	}
	record = normalizeBackupRecord(record)
	if record.Status != core.BackupStatusPendingDelete || record.DeletedAt == nil {
		return
	}

	gateways, gatewayErr := a.getBackupGateways(a.syncContext(), game)
	if gatewayErr != nil {
		routedAccountID := strings.TrimSpace(record.AccountID)
		if routedAccountID == "" || gateways[routedAccountID] == nil || gateways[routedAccountID].Objects == nil {
			a.markBackupDeleteFailed(game, request.BackupID, gatewayErr.Error())
			return
		}
	}
	game, err = findManagedGame(a.store.Snapshot(), request.GameID)
	if err != nil {
		return
	}
	record, _, ok = findBackupRecord(game, request.BackupID)
	if !ok || normalizeBackupRecord(record).Status != core.BackupStatusPendingDelete {
		return
	}
	bm := core.NewBackupManager(a.engine)
	if err := bm.DeleteBackup(a.syncContext(), game, request.BackupID, a.store.DataDir(), gateways); err != nil {
		a.markBackupDeleteFailed(game, request.BackupID, err.Error())
		return
	}
	if err := a.finalizeBackupDeletion(game, normalizeBackupRecord(record)); err != nil {
		wailsruntime.LogErrorf(a.ctx, "finalize backup deletion %s/%s failed: %v", request.GameID, request.BackupID, err)
		return
	}
	a.emitRuntimeEvent("game:backup_delete_succeeded", map[string]string{
		"id":       request.GameID,
		"filename": record.Filename,
		"backupId": request.BackupID,
	})
}

func (a *App) confirmBackupTombstoneRemote(gameID string, backupID string) error {
	if a.backupTombstoneConfirmFn != nil {
		return a.backupTombstoneConfirmFn(gameID, backupID)
	}
	a.syncCoordinatorMu.Lock()
	defer a.syncCoordinatorMu.Unlock()
	if _, err := a.pullRemoteCatalog(); err != nil {
		return err
	}
	if err := a.syncRemoteCatalog(); err != nil {
		return err
	}

	state := a.store.Snapshot()
	primary, err := findPrimaryAccount(state)
	if err != nil {
		return err
	}
	catalogStore, err := a.catalogStoreFor(primary)
	if err != nil {
		return err
	}
	catalog, _, err := catalogStore.LoadRemoteCatalog(a.syncContext())
	if err != nil {
		return err
	}
	for _, game := range catalog.Games {
		if game.ID != gameID {
			continue
		}
		record, _, ok := findBackupRecord(game, backupID)
		if ok && record.DeletedAt != nil {
			return nil
		}
		break
	}
	return errors.New("远端目录尚未确认备份删除墓碑")
}

func (a *App) markBackupUploadFailed(game core.Game, backupID string, uploadErr string, retryable bool) {
	state := a.store.Snapshot()
	latest, err := findManagedGame(state, game.ID)
	if err != nil {
		return
	}
	game = latest
	record, _, ok := findBackupRecord(game, backupID)
	if !ok {
		return
	}
	record = normalizeBackupRecord(record)
	if !backupUploadOwnedByDevice(record, state.Device.ID) {
		return
	}
	record.Status = core.BackupStatusUploadFailed
	record.PendingDelete = false
	record.LastError = strings.TrimSpace(uploadErr)
	record.LastDeleteError = ""
	record.DeleteRetryAt = nil
	if retryable {
		record.RetryCount++
		next := a.backupRetryNow().Add(backupRetryDelay(record.RetryCount))
		record.NextRetryAt = &next
	} else {
		record.NextRetryAt = nil
	}
	upsertBackupRecord(&game, record)
	if _, err := a.store.UpsertGame(game); err == nil {
		a.queueRemoteCatalogSync("backup upload failed")
		a.emitStateUpdated()
		a.emitRuntimeEvent("game:backup_upload_failed", map[string]string{
			"id":       game.ID,
			"filename": record.Filename,
			"backupId": backupID,
			"error":    record.LastError,
		})
		if record.Type == "auto" {
			a.emitRuntimeEvent("game:backup_error", map[string]string{"id": game.ID, "error": record.LastError})
		}
		a.scheduleBackupRetryFromState()
	}
}

func (a *App) markBackupDeleteFailed(game core.Game, backupID string, deleteErr string) {
	latest, err := findManagedGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return
	}
	game = latest
	record, _, ok := findBackupRecord(game, backupID)
	if !ok {
		return
	}
	record = normalizeBackupRecord(record)
	record.Status = core.BackupStatusDeleteFailed
	record.PendingDelete = false
	record.LastError = strings.TrimSpace(deleteErr)
	record.LastDeleteError = record.LastError
	record.RetryCount++
	next := a.backupRetryNow().Add(backupRetryDelay(record.RetryCount))
	record.NextRetryAt = &next
	record.DeleteRetryAt = &next
	upsertBackupRecord(&game, record)
	if _, err := a.store.UpsertGame(game); err == nil {
		a.queueRemoteCatalogSync("backup delete failed")
		a.emitStateUpdated()
		a.emitRuntimeEvent("game:backup_delete_failed", map[string]string{
			"id":       game.ID,
			"filename": record.Filename,
			"backupId": backupID,
			"error":    record.LastError,
		})
		a.scheduleBackupRetryFromState()
	}
}

func sameBackupRecordVersion(current core.BackupRecord, expected core.BackupRecord) bool {
	current = normalizeBackupRecord(current)
	expected = normalizeBackupRecord(expected)
	return core.BackupRecordID(current) == core.BackupRecordID(expected) &&
		current.CreatedAt.Equal(expected.CreatedAt) &&
		current.ObjectKey == expected.ObjectKey &&
		current.AccountID == expected.AccountID &&
		current.SHA256 == expected.SHA256 &&
		current.Status == expected.Status &&
		timePointersEqual(current.DeletedAt, expected.DeletedAt)
}

func timePointersEqual(left *time.Time, right *time.Time) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Equal(*right)
}

func (a *App) finalizeBackupDeletion(game core.Game, expected core.BackupRecord) error {
	latest, err := findManagedGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return err
	}
	game = latest
	backupID := core.BackupRecordID(expected)
	record, _, exists := findBackupRecord(game, backupID)
	if exists && record.DeletedAt != nil &&
		record.Status != core.BackupStatusPendingDelete &&
		record.Status != core.BackupStatusDeleteFailed && !record.PendingDelete {
		return nil
	}
	if exists && !sameBackupRecordVersion(record, expected) {
		return errors.New("备份记录已发生变化，已取消删除收尾")
	}
	if exists {
		expected = record
	}
	expected = normalizeBackupRecord(expected)
	if expected.DeletedAt == nil {
		now := time.Now().UTC()
		expected.DeletedAt = &now
	}
	expected.Status = core.BackupStatusReady
	expected.PendingDelete = false
	expected.DeleteRetryAt = nil
	expected.RetryCount = 0
	expected.NextRetryAt = nil
	expected.LastError = ""
	expected.LastDeleteError = ""
	upsertBackupRecord(&game, expected)
	if _, err := a.store.UpsertGame(game); err != nil {
		return err
	}
	a.queueRemoteCatalogSync("backup route delete")
	a.emitStateUpdated()
	return nil
}

func (a *App) cleanupDeletedGameRemote(state core.AppState, gameID string) error {
	_ = state // The durable cleanup journal owns the original routing snapshot.
	return a.processPendingGameCleanup(gameID)
}

func (a *App) cleanupDeletedGameCover(state core.AppState, game core.Game) error {
	coverAccountID, _ := coverCloudLocation(game)
	if coverAccountID == "" {
		return nil
	}

	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		return err
	}
	coverAccount, err := findAccount(state, coverAccountID)
	if err != nil {
		return err
	}
	gateway, err := newSplitStorageGateway(a.syncContext(), primaryAccount, coverAccount)
	if err != nil {
		return err
	}
	return gateway.Objects.ClearPrefix(a.syncContext(), fmt.Sprintf("covers/%s/", strings.TrimSpace(game.ID)))
}

func (a *App) cleanupDeletedGameLocalArtifacts(gameID string) error {
	if a.store == nil {
		return nil
	}
	var errs []string
	for _, root := range []string{
		filepath.Join(a.store.DataDir(), "covers"),
		filepath.Join(a.store.DataDir(), "backups"),
	} {
		target, err := core.SafeLocalChildPath(root, gameID)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if err := os.RemoveAll(target); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (a *App) ReorderGames(gameIDs []string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()
	if err := a.store.ReorderGames(gameIDs); err != nil {
		return core.DashboardSnapshot{}, err
	}
	a.queueRemoteCatalogSync("game reorder")
	return a.snapshot()
}

func (a *App) UpdateTagOrder(tags []string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()

	prefs := a.store.Snapshot().Preferences
	prefs.TagOrder = tags
	if err := a.store.SavePreferences(prefs); err != nil {
		return core.DashboardSnapshot{}, err
	}
	a.queueRemoteCatalogSync("tag order update")

	return a.snapshot()
}

func (a *App) UpdateSidebarNavOrder(items []string) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()

	prefs := a.store.Snapshot().Preferences
	prefs.SidebarNavOrder = items
	if err := a.store.SavePreferences(prefs); err != nil {
		return core.DashboardSnapshot{}, err
	}
	a.queueRemoteCatalogSync("sidebar nav order update")

	return a.snapshot()
}

func (a *App) SavePreferences(preferences core.Preferences) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	if err := a.store.SavePreferences(preferences); err != nil {
		finish()
		return core.DashboardSnapshot{}, err
	}
	finish()
	a.resetBackgroundSyncScheduler()
	a.queueRemoteCatalogSync("preferences save")
	return a.snapshot()
}

func (a *App) SearchRAWGGames(query string) ([]core.RAWGSearchResult, error) {
	if err := a.ensureReady(); err != nil {
		return nil, err
	}

	client, err := core.NewRAWGClient(a.store.Snapshot().Preferences.RawgAPIKey)
	if err != nil {
		return nil, err
	}
	return client.SearchGames(a.syncContext(), query)
}

func (a *App) GetRAWGGame(rawgID int) (core.RAWGGameDetails, error) {
	if err := a.ensureReady(); err != nil {
		return core.RAWGGameDetails{}, err
	}

	client, err := core.NewRAWGClient(a.store.Snapshot().Preferences.RawgAPIKey)
	if err != nil {
		return core.RAWGGameDetails{}, err
	}
	return client.GetGameDetails(a.syncContext(), rawgID)
}

func (a *App) SearchSteamGridDBGames(query string) ([]core.SteamGridDBSearchResult, error) {
	if err := a.ensureReady(); err != nil {
		return nil, err
	}

	client, err := core.NewSteamGridDBClient(a.store.Snapshot().Preferences.SteamGridDBAPIKey)
	if err != nil {
		return nil, err
	}
	return client.SearchGames(a.syncContext(), query)
}

func (a *App) RunSync(request core.SyncRunRequest) (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	defer finish()
	return a.runSyncUnlocked(request)
}

func (a *App) runSyncUnlocked(request core.SyncRunRequest) (core.DashboardSnapshot, error) {
	result, err := a.runSyncBatch([]core.SyncRunRequest{request})
	if err != nil {
		return core.DashboardSnapshot{}, err
	}
	return result.Snapshot, nil
}

func (a *App) lockGameSync(gameID string) func() {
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

	lock.Lock()
	return lock.Unlock
}

func resolveSyncConflictChoice(game core.Game, preferences core.Preferences, explicitChoice string) string {
	choice := strings.ToLower(strings.TrimSpace(explicitChoice))
	switch choice {
	case "local", "remote", "cloud":
		return choice
	}
	policy := strings.ToLower(strings.TrimSpace(game.Sync.ConflictStrategy))
	if policy == "" || policy == "manual" {
		policy = strings.ToLower(strings.TrimSpace(preferences.ConflictPolicy))
	}
	switch policy {
	case "local", "remote", "cloud":
		return policy
	default:
		return ""
	}
}

func (a *App) PrepareGameLaunch(gameID string, conflictChoice string) (map[string]any, error) {
	if err := a.ensureReady(); err != nil {
		return nil, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return nil, err
	}
	defer finish()

	gameID = strings.TrimSpace(gameID)
	if gameID == "" {
		return nil, errors.New(msgGameIDRequired)
	}

	state := a.store.Snapshot()
	game, err := findManagedGame(state, gameID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(game.SavePath) != "" {
		if _, err := core.RecoverInterruptedSaveChanges(game.SavePath); err != nil {
			return nil, fmt.Errorf("recover interrupted backup restore: %w", err)
		}
	}
	_, storageAccount, err := findGameAndAccount(state, gameID)
	if err != nil {
		return nil, err
	}
	if hasActiveLaunchRestoreOverride(game, state.Device.ID) {
		snapshot, snapErr := a.snapshot()
		if snapErr != nil {
			return nil, snapErr
		}
		return map[string]any{
			"status":   "ready",
			"reason":   "launch_restore_override",
			"message":  "当前将以手动恢复后的本地存档启动，本次不会用云端最新自动存档覆盖。",
			"snapshot": snapshot,
		}, nil
	}
	autoRestoreMessage, autoRestoreSnapshot, autoRestoreErr := a.prepareLatestAutoBackupForLaunch(game)
	if autoRestoreErr != nil {
		return nil, autoRestoreErr
	}
	if autoRestoreSnapshot == nil {
		freshState := a.store.Snapshot()
		refreshedGame, refreshedErr := findManagedGame(freshState, gameID)
		if refreshedErr != nil {
			return nil, refreshedErr
		}
		_, refreshedAccount, refreshedErr := findGameAndAccount(freshState, gameID)
		if refreshedErr != nil {
			return nil, refreshedErr
		}
		game = refreshedGame
		storageAccount = refreshedAccount
		state = freshState
	}
	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		return nil, err
	}
	gateway, err := newSplitStorageGateway(a.syncContext(), primaryAccount, storageAccount)
	if err != nil {
		return nil, err
	}

	inspection, err := core.InspectLaunchSync(a.syncContext(), game, gateway)
	if err != nil {
		return nil, err
	}
	resolvedConflictChoice := resolveSyncConflictChoice(game, state.Preferences, conflictChoice)

	if inspection.Status == "conflict" {
		if strings.TrimSpace(resolvedConflictChoice) == "" {
			snapshot, snapErr := a.snapshot()
			if snapErr != nil {
				return nil, snapErr
			}
			return map[string]any{
				"status":   "needs_choice",
				"reason":   inspection.Status,
				"message":  inspection.Message,
				"snapshot": snapshot,
			}, nil
		}
	}

	if inspection.Status == "cloud_newer" ||
		inspection.Status == "local_newer" ||
		inspection.Status == "merge_needed" ||
		inspection.Status == "conflict" ||
		strings.TrimSpace(conflictChoice) != "" {
		snapshot, syncErr := a.runSyncUnlocked(core.SyncRunRequest{
			GameID:         gameID,
			ConflictChoice: resolvedConflictChoice,
		})
		if syncErr != nil {
			return nil, syncErr
		}
		if updatedGame, findErr := findGame(snapshot.State, gameID); findErr == nil && updatedGame.LastSync != nil && updatedGame.LastSync.Status == "conflict" {
			return map[string]any{
				"status":   "needs_choice",
				"reason":   "conflict",
				"message":  updatedGame.LastSync.Message,
				"snapshot": snapshot,
			}, nil
		}
		if updatedGame, findErr := findGame(snapshot.State, gameID); findErr == nil && updatedGame.LastSync != nil && updatedGame.LastSync.Status == "failed" {
			return map[string]any{
				"status":   "failed",
				"reason":   inspection.Status,
				"message":  updatedGame.LastSync.Message,
				"snapshot": snapshot,
			}, nil
		}
		message := inspection.Message
		if updatedGame, findErr := findGame(snapshot.State, gameID); findErr == nil && updatedGame.LastSync != nil && strings.TrimSpace(updatedGame.LastSync.Message) != "" {
			message = updatedGame.LastSync.Message
		}
		if strings.TrimSpace(autoRestoreMessage) != "" {
			message = autoRestoreMessage
		}
		return map[string]any{
			"status":   "ready",
			"reason":   inspection.Status,
			"message":  message,
			"snapshot": snapshot,
		}, nil
	}

	if autoRestoreSnapshot != nil {
		return map[string]any{
			"status":   "ready",
			"reason":   inspection.Status,
			"message":  autoRestoreMessage,
			"snapshot": *autoRestoreSnapshot,
		}, nil
	}

	snapshot, err := a.snapshot()
	if err != nil {
		return nil, err
	}
	message := inspection.Message
	if strings.TrimSpace(autoRestoreMessage) != "" {
		message = autoRestoreMessage
	}
	return map[string]any{
		"status":   "ready",
		"reason":   inspection.Status,
		"message":  message,
		"snapshot": snapshot,
	}, nil
}

func (a *App) PickFolder(request core.PathDialogRequest) (string, error) {
	if a.ctx == nil {
		return "", errors.New(msgWailsRuntimeNotReady)
	}

	return wailsruntime.OpenDirectoryDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title:            dialogTitle(request.Title, titlePickFolder),
		DefaultDirectory: dialogDefaultDirectory(request.DefaultDirectory),
	})
}

func (a *App) PickFile(request core.PathDialogRequest) (string, error) {
	if a.ctx == nil {
		return "", errors.New(msgWailsRuntimeNotReady)
	}

	return wailsruntime.OpenFileDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title:            dialogTitle(request.Title, titlePickFile),
		DefaultDirectory: dialogDefaultDirectory(request.DefaultDirectory),
	})
}

func dialogTitle(title string, fallback string) string {
	if title = strings.TrimSpace(title); title != "" {
		return title
	}
	return fallback
}

func dialogDefaultDirectory(candidate string) string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return ""
	}

	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		return candidate
	}

	parent := filepath.Dir(candidate)
	if parent == "" || parent == "." || parent == candidate {
		return ""
	}
	if info, err := os.Stat(parent); err == nil && info.IsDir() {
		return parent
	}
	return ""
}

func (a *App) OpenPath(target string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New(msgTargetPathRequired)
	}
	if _, err := os.Stat(target); err != nil {
		return fmt.Errorf(msgTargetPathNotFound, err)
	}

	var command *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		command = exec.Command("explorer", target)
	case "darwin":
		command = exec.Command("open", target)
	default:
		command = exec.Command("xdg-open", target)
	}

	return command.Start()
}

func inferCoverSource(coverPath string, coverSourceType string, coverSource string, existing *core.Game) (string, string) {
	coverPath = strings.TrimSpace(coverPath)
	coverSourceType = strings.TrimSpace(coverSourceType)
	coverSource = strings.TrimSpace(coverSource)
	coverChanged := existing != nil && coverPath != "" && !strings.EqualFold(coverPath, strings.TrimSpace(existing.CoverPath))

	if coverChanged {
		if coverSource == "" || strings.EqualFold(coverSource, strings.TrimSpace(existing.CoverSource)) {
			coverSource = coverPath
		}
		if coverSourceType == "" || strings.EqualFold(coverSourceType, strings.TrimSpace(existing.CoverSourceType)) {
			switch {
			case isDirectCoverSource(coverPath):
				coverSourceType = coverSourceRemoteURL
			case isCoverReference(coverPath):
				if strings.TrimSpace(existing.CoverSourceType) != "" {
					coverSourceType = strings.TrimSpace(existing.CoverSourceType)
				}
			default:
				coverSourceType = coverSourceLocalFile
			}
		}
	}

	if coverSourceType == "" {
		switch {
		case isDirectCoverSource(coverPath):
			coverSourceType = coverSourceRemoteURL
		case coverPath != "":
			coverSourceType = coverSourceLocalFile
		}
	}
	if coverSource == "" {
		coverSource = coverPath
	}
	if isCoverReference(coverPath) && existing != nil {
		if coverSourceType == "" {
			coverSourceType = strings.TrimSpace(existing.CoverSourceType)
		}
		if coverSource == coverPath && strings.TrimSpace(existing.CoverSource) != "" {
			coverSource = strings.TrimSpace(existing.CoverSource)
		}
	}
	if strings.EqualFold(coverSourceType, coverSourceLocalFile) && !isCoverReference(coverSource) {
		coverSource = normalizeLocalCoverPath(coverSource)
	}
	return coverSourceType, coverSource
}

func (a *App) ensureCoverCached(game core.Game, existing *core.Game) (string, string, error) {
	if !coverSourceChanged(game, existing) {
		if cachedPath := a.locateCoverCache(game); cachedPath != "" {
			sourceIsLocalFile := strings.EqualFold(strings.TrimSpace(game.CoverSourceType), coverSourceLocalFile)
			localSourceIsReference := sourceIsLocalFile && isCoverReference(firstNonEmpty(game.CoverSource, game.CoverPath))
			fresh := !sourceIsLocalFile
			repairMetadata := false
			if localSourceIsReference {
				fresh, repairMetadata = coverCacheFreshnessForGame(game, cachedPath)
			}
			if fresh {
				mimeType, err := detectFileMimeType(cachedPath)
				if err == nil {
					if repairMetadata {
						if metadataErr := a.writeCoverCacheMetadata(game, cachedPath); metadataErr != nil && a.ctx != nil {
							wailsruntime.LogWarningf(a.ctx, "repair cover cache metadata failed for %s: %v", game.ID, metadataErr)
						}
					}
					return cachedPath, mimeType, nil
				}
			}
		}
	}

	sourceType := strings.TrimSpace(game.CoverSourceType)
	source := strings.TrimSpace(game.CoverSource)
	if source == "" {
		source = strings.TrimSpace(game.CoverPath)
	}

	switch {
	case strings.EqualFold(sourceType, coverSourceRemoteURL) && isDirectCoverSource(source):
		return a.downloadRemoteCoverToCache(game.ID, source)
	case isCoverReference(source):
		accountID, objectKey, err := parseCoverReference(source)
		if err != nil {
			return "", "", err
		}
		return a.downloadCloudCoverToCache(game.ID, accountID, objectKey)
	default:
		source = normalizeLocalCoverPath(source)
		if source == "" && existing != nil {
			source = normalizeLocalCoverPath(firstNonEmpty(existing.CoverSource, existing.CoverPath))
		}
		if source == "" {
			return "", "", errors.New("cover source is empty")
		}
		if _, err := os.Stat(source); err == nil {
			return a.copyLocalCoverToCache(game.ID, source)
		}
		if cachedPath := a.locateCoverCache(game); cachedPath != "" {
			mimeType, err := detectFileMimeType(cachedPath)
			if err == nil {
				return cachedPath, mimeType, nil
			}
		}
		if accountID, objectKey := coverCloudLocation(game); accountID != "" && objectKey != "" {
			return a.downloadCloudCoverToCache(game.ID, accountID, objectKey)
		}
		if existing != nil {
			if accountID, objectKey := coverCloudLocation(*existing); accountID != "" && objectKey != "" {
				return a.downloadCloudCoverToCache(game.ID, accountID, objectKey)
			}
		}
		return "", "", fmt.Errorf(msgCoverSourceReadFailed, source)
	}
}

func hasActiveLaunchRestoreOverride(game core.Game, deviceID string) bool {
	override := game.LaunchRestoreOverride
	if override == nil || !override.Active {
		return false
	}
	if strings.TrimSpace(override.Filename) == "" {
		return false
	}
	return strings.TrimSpace(override.SourceDeviceID) == strings.TrimSpace(deviceID)
}

// backupRecordIsNewer 判断 candidate 是否比 current 更新：
// 优先比较存档清单世代 SourceManifestGeneratedAt（不受跨设备墙钟偏差影响），仅在双方都缺失时退回 CreatedAt。
func backupRecordIsNewer(candidate core.BackupRecord, current core.BackupRecord) bool {
	switch {
	case !candidate.SourceManifestGeneratedAt.IsZero() && !current.SourceManifestGeneratedAt.IsZero():
		if !candidate.SourceManifestGeneratedAt.Equal(current.SourceManifestGeneratedAt) {
			return candidate.SourceManifestGeneratedAt.After(current.SourceManifestGeneratedAt)
		}
		return candidate.CreatedAt.After(current.CreatedAt)
	case !candidate.SourceManifestGeneratedAt.IsZero():
		return true
	case !current.SourceManifestGeneratedAt.IsZero():
		return false
	default:
		return candidate.CreatedAt.After(current.CreatedAt)
	}
}

func latestReadyAutoBackupRecord(game core.Game) (core.BackupRecord, bool) {
	var latest core.BackupRecord
	found := false
	for _, rawRecord := range game.BackupRegistry {
		record := normalizeBackupRecord(rawRecord)
		if !strings.EqualFold(record.Type, "auto") {
			continue
		}
		if record.DeletedAt != nil || record.PendingDelete || record.Status != core.BackupStatusReady {
			continue
		}
		if !found || backupRecordIsNewer(record, latest) {
			latest = record
			found = true
		}
	}
	return latest, found
}

func (a *App) currentManifestMatchesLatestAuto(game core.Game, record core.BackupRecord) bool {
	sourceHash := strings.TrimSpace(record.SourceManifestHash)
	if sourceHash == "" || strings.TrimSpace(game.SavePath) == "" {
		return false
	}
	manifest, err := core.BuildLocalManifest(game.SavePath, game.Sync.IncludePatterns, game.Sync.ExcludePatterns)
	if err != nil {
		return false
	}
	return strings.TrimSpace(manifest.Hash) != "" && manifest.Hash == sourceHash
}

func (a *App) prepareLatestAutoBackupForLaunch(game core.Game) (string, *core.DashboardSnapshot, error) {
	if err := requireManagedGame(game); err != nil {
		return "", nil, err
	}
	if !game.Sync.Enabled || strings.TrimSpace(game.SavePath) == "" {
		return "", nil, nil
	}
	// 与同步/其它存档目录写入方互斥（M7）；本函数返回后 PrepareGameLaunch 才会调 RunSync，不会自死锁
	unlock := a.lockGameSync(game.ID)
	defer unlock()
	latest, err := findManagedGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return "", nil, err
	}
	game = latest
	if !game.Sync.Enabled || strings.TrimSpace(game.SavePath) == "" {
		return "", nil, nil
	}
	record, ok := latestReadyAutoBackupRecord(game)
	if !ok {
		return "", nil, nil
	}
	if a.currentManifestMatchesLatestAuto(game, record) {
		return "当前本地存档已是最新自动存档，正在启动游戏。", nil, nil
	}
	// 门2：候选备份必须能证明比 anchor 更新——用清单世代而非墙钟 CreatedAt；
	// 缺失该字段的旧记录无法证明更新，不自动恢复
	if record.SourceManifestGeneratedAt.IsZero() ||
		!record.SourceManifestGeneratedAt.After(game.Anchor.LastManifest.GeneratedAt) {
		return "", nil, nil
	}
	// 门1：本地自 anchor 后无改动才允许自动快进恢复；否则跳过预恢复，
	// 交由后续 InspectLaunchSync 正常冲突流程让用户选择
	anchorHash := strings.TrimSpace(game.Anchor.LastManifest.Hash)
	if anchorHash == "" {
		return "", nil, nil
	}
	localManifest, manifestErr := core.BuildLocalManifest(game.SavePath, game.Sync.IncludePatterns, game.Sync.ExcludePatterns)
	if manifestErr != nil || strings.TrimSpace(localManifest.Hash) != anchorHash {
		return "", nil, nil
	}
	gateways, gatewayErr := a.getBackupGateways(a.ctx, game)
	if gatewayErr != nil {
		if localPath := core.ExistingBackupLocalPathForRecord(a.store.DataDir(), game.ID, record); strings.TrimSpace(localPath) != "" {
			if _, statErr := os.Stat(localPath); statErr != nil {
				routedAccountID := strings.TrimSpace(record.AccountID)
				if routedAccountID == "" || gateways[routedAccountID] == nil || gateways[routedAccountID].Objects == nil {
					return "", nil, gatewayErr
				}
			}
		}
	}
	bm := core.NewBackupManager(a.engine)
	// 门3：恢复前先对当前存档目录做安全备份（manual 类型，不参与 auto 清理），失败则中止恢复
	safetyName := "预恢复安全备份 " + time.Now().Format("2006-01-02 15:04:05")
	safetyBackup, safetyErr := bm.CreateBackup(a.ctx, game, "manual", safetyName, a.store.Snapshot().Device.ID, a.store.DataDir(), nil)
	if safetyErr != nil {
		return "", nil, fmt.Errorf("创建预恢复安全备份失败，已中止自动恢复: %w", safetyErr)
	}
	if safetyBackup != nil {
		// 记录进注册表以便用户可见/可回滚；失败不阻断（zip 已落盘）
		if _, persistErr := a.persistBackupRecord(game, *safetyBackup, "", core.BackupStatusReady, ""); persistErr != nil {
			wailsruntime.LogErrorf(a.ctx, "persist pre-restore safety backup record failed: %v", persistErr)
		}
	}
	if err := bm.RestoreBackup(a.ctx, game, core.BackupRecordID(record), a.store.DataDir(), gateways); err != nil {
		return "", nil, fmt.Errorf("restore latest auto backup before launch: %w", err)
	}
	snapshot, err := a.snapshot()
	if err != nil {
		return "", nil, err
	}
	return "已先恢复云端最新自动存档到本地，正在继续启动游戏。", &snapshot, nil
}

func coverSourceChanged(game core.Game, existing *core.Game) bool {
	if existing == nil {
		return false
	}
	if strings.TrimSpace(game.CoverPath) == "" || strings.TrimSpace(existing.CoverPath) == "" {
		return false
	}
	return strings.TrimSpace(game.CoverSourceType) != strings.TrimSpace(existing.CoverSourceType) ||
		strings.TrimSpace(game.CoverSource) != strings.TrimSpace(existing.CoverSource) ||
		strings.TrimSpace(game.CoverPath) != strings.TrimSpace(existing.CoverPath)
}

func (a *App) locateCoverCache(game core.Game) string {
	candidates := make([]string, 0, 3)
	if _, objectKey := coverCloudLocation(game); objectKey != "" {
		name := filepath.Base(filepath.FromSlash(objectKey))
		if name != "." && name != "" {
			if candidate, err := core.SafeLocalChildPath(filepath.Join(a.store.DataDir(), "covers"), game.ID, name); err == nil {
				candidates = append(candidates, candidate)
			}
		}
	}
	if localPath := strings.TrimSpace(game.CoverLocalPath); localPath != "" && a.isManagedCoverCachePath(localPath, strings.TrimSpace(game.ID)) {
		candidates = append(candidates, localPath)
	}
	for _, candidate := range candidates {
		if candidate == "" || strings.EqualFold(filepath.Ext(candidate), ".json") {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	cacheDir, err := core.SafeLocalChildPath(filepath.Join(a.store.DataDir(), "covers"), game.ID)
	if err != nil {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(cacheDir, "cover.*"))
	if err != nil {
		return ""
	}
	for _, match := range matches {
		if strings.EqualFold(filepath.Ext(match), ".json") {
			continue
		}
		if info, statErr := os.Stat(match); statErr == nil && !info.IsDir() {
			return match
		}
	}
	return ""
}

func (a *App) isManagedCoverCachePath(path string, gameID string) bool {
	path = normalizeLocalCoverPath(path)
	gameID = strings.TrimSpace(gameID)
	if path == "" || gameID == "" || a.store == nil {
		return false
	}
	baseDir, err := core.SafeLocalChildPath(filepath.Join(a.store.DataDir(), "covers"), gameID)
	if err != nil {
		return false
	}
	candidate := filepath.Clean(path)
	relative, err := filepath.Rel(baseDir, candidate)
	if err != nil {
		return false
	}
	return relative == "." || (relative != "" && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

func (a *App) persistResolvedCoverCache(gameID string, localPath string, mimeType string) {
	if a.store == nil {
		return
	}
	if !a.isManagedCoverCachePath(localPath, gameID) {
		return
	}
	if err := a.store.UpdateGameCoverCache(gameID, localPath, mimeType); err != nil && a.ctx != nil {
		wailsruntime.LogErrorf(a.ctx, "update local cover cache failed for %s: %v", gameID, err)
	}
}

func (a *App) copyLocalCoverToCache(gameID string, sourcePath string) (string, string, error) {
	sourcePath = normalizeLocalCoverPath(sourcePath)
	if _, err := os.Stat(sourcePath); err != nil {
		return "", "", fmt.Errorf(msgLocalCoverReadFailed, err)
	}
	data, err := os.ReadFile(sourcePath)
	if err != nil {
		return "", "", fmt.Errorf(msgLocalCoverReadFailed, err)
	}
	mimeType := detectMimeType(sourcePath, data)
	ext := chooseCoverExtension(sourcePath, mimeType)
	targetPath, err := a.writeCoverCache(gameID, ext, data)
	if err != nil {
		return "", "", err
	}
	return targetPath, mimeType, nil
}

func (a *App) downloadRemoteCoverToCache(gameID string, sourceURL string) (string, string, error) {
	sourceURL = strings.TrimSpace(sourceURL)
	if sourceURL == "" {
		return "", "", errors.New("cover url is empty")
	}
	req, err := http.NewRequestWithContext(a.syncContext(), http.MethodGet, sourceURL, nil)
	if err != nil {
		return "", "", fmt.Errorf(msgCreateCoverDownloadRequestFailed, err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf(msgDownloadCoverFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", "", fmt.Errorf(msgDownloadCoverStatusFailed, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", "", fmt.Errorf(msgReadCoverDataFailed, err)
	}
	mimeType := firstNonEmpty(strings.TrimSpace(resp.Header.Get("Content-Type")), http.DetectContentType(data))
	ext := chooseCoverExtension(sourceURL, mimeType)
	targetPath, err := a.writeCoverCache(gameID, ext, data)
	if err != nil {
		return "", "", err
	}
	return targetPath, mimeType, nil
}

func (a *App) downloadCloudCoverToCache(gameID string, accountID string, objectKey string) (string, string, error) {
	state := a.store.Snapshot()
	storageAccount, err := findAccount(state, accountID)
	if err != nil {
		return "", "", err
	}
	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		return "", "", err
	}
	gateway, err := newSplitStorageGateway(a.syncContext(), primaryAccount, storageAccount)
	if err != nil {
		return "", "", err
	}
	name := filepath.Base(filepath.FromSlash(strings.TrimSpace(objectKey)))
	if name == "." || name == "" {
		name = "cover" + chooseCoverExtension(objectKey, "")
	}
	targetPath, err := core.SafeLocalChildPath(filepath.Join(a.store.DataDir(), "covers"), gameID, name)
	if err != nil {
		return "", "", fmt.Errorf(msgCreateCoverCacheDirFailed, err)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return "", "", fmt.Errorf(msgCreateCoverCacheDirFailed, err)
	}
	if err := gateway.Objects.DownloadObjectToFile(a.syncContext(), objectKey, targetPath); err != nil {
		return "", "", fmt.Errorf(msgDownloadCloudCoverFailed, err)
	}
	mimeType, err := detectFileMimeType(targetPath)
	if err != nil {
		return targetPath, "", nil
	}
	return targetPath, mimeType, nil
}

func (a *App) writeCoverCache(gameID string, ext string, data []byte) (string, error) {
	targetPath := a.coverCachePath(gameID, ext)
	if targetPath == "" {
		return "", errors.New("invalid cover cache path")
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return "", fmt.Errorf(msgCreateCoverCacheDirFailed, err)
	}
	if err := os.WriteFile(targetPath, data, 0o644); err != nil {
		return "", fmt.Errorf(msgWriteCoverCacheFailed, err)
	}
	targetClean := filepath.Clean(targetPath)
	targetMetadataClean := filepath.Clean(targetPath + ".json")
	if matches, err := filepath.Glob(filepath.Join(filepath.Dir(targetPath), "cover.*")); err == nil {
		for _, match := range matches {
			cleaned := filepath.Clean(match)
			if cleaned == targetClean || cleaned == targetMetadataClean {
				continue
			}
			if strings.EqualFold(filepath.Ext(match), ".json") {
				_ = os.Remove(match)
				continue
			}
			_ = os.Remove(match)
			_ = os.Remove(match + ".json")
		}
	}
	return targetPath, nil
}

func (a *App) coverCachePath(gameID string, ext string) string {
	if a.store == nil {
		return ""
	}
	target, err := core.SafeLocalChildPath(
		filepath.Join(a.store.DataDir(), "covers"),
		gameID,
		"cover"+sanitizeCoverExtension(ext),
	)
	if err != nil {
		return ""
	}
	return target
}

func (a *App) tryUploadCoverToCloud(state core.AppState, game core.Game, localPath string) (string, string, string) {
	localPath = strings.TrimSpace(localPath)
	if localPath == "" {
		return "", "", msgCoverLocalOnlyMissingCache
	}

	storageAccount, ok := selectCoverStorageAccount(state, game)
	if !ok {
		return "", "", msgCoverLocalOnlyNoCloudAccount
	}
	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		return "", "", msgCoverLocalOnlyPrimaryUnavailable
	}
	gateway, err := a.storageGatewayFor(a.syncContext(), primaryAccount, storageAccount)
	if err != nil {
		return "", "", fmt.Sprintf(msgCoverLocalOnlyGatewayInitFailed, err)
	}
	objectKey, err := buildCoverObjectKey(game.ID, localPath)
	if err != nil {
		return "", "", fmt.Sprintf(msgCoverLocalOnlyUploadFailed, err)
	}
	if err := gateway.Objects.PutObjectFromFile(a.syncContext(), objectKey, localPath); err != nil {
		return "", "", fmt.Sprintf(msgCoverLocalOnlyUploadFailed, err)
	}
	return storageAccount.ID, objectKey, ""
}

func (a *App) prepareGameCover(game core.Game) (string, string, error) {
	coverPath := strings.TrimSpace(game.CoverPath)
	if coverPath == "" || isDirectCoverSource(coverPath) || isCoverReference(coverPath) {
		return coverPath, strings.TrimSpace(game.StorageAccountID), nil
	}

	coverPath = normalizeLocalCoverPath(coverPath)
	if _, err := os.Stat(coverPath); err != nil {
		return "", "", fmt.Errorf(msgLocalCoverReadFailed, err)
	}

	state := a.store.Snapshot()
	storageAccount, err := a.resolveStorageAccountForGame(state, game)
	if err != nil {
		return coverPath, "", nil
	}
	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		return coverPath, "", nil
	}

	remoteKey, err := buildCoverObjectKey(game.ID, coverPath)
	if err != nil {
		return "", "", err
	}
	gateway, err := newSplitStorageGateway(a.syncContext(), primaryAccount, storageAccount)
	if err != nil {
		return "", "", err
	}
	if err := gateway.Objects.PutObjectFromFile(a.syncContext(), remoteKey, coverPath); err != nil {
		return "", "", fmt.Errorf(msgUploadBackupFailed, err)
	}

	return makeCoverReference(storageAccount.ID, remoteKey), storageAccount.ID, nil
}

func (a *App) resolveStorageAccountForGame(state core.AppState, game core.Game) (core.StorageAccount, error) {
	if accountID := strings.TrimSpace(game.StorageAccountID); accountID != "" {
		return findUsableStorageAccount(state, accountID)
	}
	for _, account := range state.Accounts {
		if account.Enabled {
			return account, nil
		}
	}
	return core.StorageAccount{}, errors.New(msgNoUsableStorageAccount)
}

func (a *App) loadCoverReferenceBytes(reference string) ([]byte, error) {
	accountID, objectKey, err := parseCoverReference(reference)
	if err != nil {
		return nil, err
	}

	state := a.store.Snapshot()
	storageAccount, err := findAccount(state, accountID)
	if err != nil {
		return nil, err
	}
	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		return nil, err
	}

	gateway, err := newSplitStorageGateway(a.syncContext(), primaryAccount, storageAccount)
	if err != nil {
		return nil, err
	}
	return gateway.Objects.GetObjectBytes(a.syncContext(), objectKey)
}

func selectCoverStorageAccount(state core.AppState, game core.Game) (core.StorageAccount, bool) {
	if accountID := strings.TrimSpace(game.StorageAccountID); accountID != "" {
		for _, account := range state.Accounts {
			if account.ID == accountID && hasUsableObjectAccount(account) {
				return account, true
			}
		}
		return core.StorageAccount{}, false
	}
	for _, account := range state.Accounts {
		if hasUsableObjectAccount(account) {
			return account, true
		}
	}
	return core.StorageAccount{}, false
}

func coverCloudLocation(game core.Game) (string, string) {
	accountID := strings.TrimSpace(game.CoverCloudAccountID)
	objectKey := strings.TrimSpace(game.CoverCloudKey)
	if accountID != "" && objectKey != "" {
		return accountID, objectKey
	}
	for _, candidate := range []string{game.CoverSource, game.CoverPath} {
		if !isCoverReference(candidate) {
			continue
		}
		accountID, objectKey, err := parseCoverReference(candidate)
		if err == nil {
			return accountID, objectKey
		}
	}
	return "", ""
}

func isDirectCoverSource(path string) bool {
	path = strings.TrimSpace(path)
	return strings.HasPrefix(strings.ToLower(path), "http://") ||
		strings.HasPrefix(strings.ToLower(path), "https://") ||
		strings.HasPrefix(strings.ToLower(path), "data:")
}

func isCoverReference(path string) bool {
	scheme := strings.ToLower(strings.TrimSpace(path))
	return strings.HasPrefix(scheme, coverReferenceScheme+"://")
}

func normalizeLocalCoverPath(path string) string {
	path = strings.TrimSpace(path)
	if strings.HasPrefix(strings.ToLower(path), "file://") {
		parsed, err := url.Parse(path)
		if err == nil {
			path = parsed.Path
			if runtime.GOOS == "windows" {
				path = strings.TrimPrefix(path, "/")
			}
			path = filepath.FromSlash(path)
		}
	}
	return path
}

func buildCoverObjectKey(gameID string, localPath string) (string, error) {
	hash, err := sha256FileHex(localPath)
	if err != nil {
		return "", err
	}
	ext := sanitizeCoverExtension(filepath.Ext(localPath))
	return fmt.Sprintf("covers/%s/%s%s", strings.TrimSpace(gameID), strings.ToLower(hash), ext), nil
}

type coverCacheMetadata struct {
	AccountID      string    `json:"accountId"`
	ObjectKey      string    `json:"objectKey"`
	SHA256         string    `json:"sha256"`
	CoverUpdatedAt time.Time `json:"coverUpdatedAt"`
}

func (a *App) writeCoverCacheMetadata(game core.Game, cachedPath string) error {
	accountID, objectKey := coverCloudLocation(game)
	if accountID == "" || objectKey == "" || strings.TrimSpace(cachedPath) == "" {
		return nil
	}
	hash, err := sha256FileHex(cachedPath)
	if err != nil {
		return err
	}
	content, err := json.Marshal(coverCacheMetadata{AccountID: accountID, ObjectKey: objectKey, SHA256: hash, CoverUpdatedAt: game.CoverUpdatedAt})
	if err != nil {
		return err
	}
	return os.WriteFile(cachedPath+".json", content, 0o644)
}

func sha256FileHex(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func makeCoverReference(accountID string, objectKey string) string {
	return fmt.Sprintf("%s://%s/%s", coverReferenceScheme, strings.TrimSpace(accountID), strings.TrimLeft(objectKey, "/"))
}

func parseCoverReference(reference string) (string, string, error) {
	parsed, err := url.Parse(strings.TrimSpace(reference))
	if err != nil {
		return "", "", fmt.Errorf(msgParseCoverReferenceFailed, err)
	}
	if !strings.EqualFold(parsed.Scheme, coverReferenceScheme) {
		return "", "", fmt.Errorf(msgUnsupportedCoverReference, reference)
	}
	accountID := strings.TrimSpace(parsed.Host)
	objectKey := strings.Trim(strings.TrimSpace(parsed.Path), "/")
	if accountID == "" || objectKey == "" {
		return "", "", fmt.Errorf(msgInvalidCoverReference, reference)
	}
	return accountID, objectKey, nil
}

func chooseCoverExtension(source string, mimeType string) string {
	if ext := sanitizeCoverExtension(filepath.Ext(strings.TrimSpace(source))); ext != ".img" {
		return ext
	}
	mimeType = strings.TrimSpace(strings.Split(mimeType, ";")[0])
	if mimeType != "" {
		if exts, err := mime.ExtensionsByType(mimeType); err == nil {
			for _, ext := range exts {
				if sanitized := sanitizeCoverExtension(ext); sanitized != ".img" {
					return sanitized
				}
			}
		}
	}
	return ".img"
}

func sanitizeCoverExtension(ext string) string {
	ext = strings.TrimSpace(strings.ToLower(ext))
	if ext == "" {
		return ".img"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	if len(ext) > 10 || strings.ContainsAny(ext, `/\:*?"<>|`) {
		return ".img"
	}
	return ext
}

func detectMimeType(path string, data []byte) string {
	if mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); mimeType != "" {
		return mimeType
	}
	if len(data) > 0 {
		return http.DetectContentType(data)
	}
	return ""
}

func detectFileMimeType(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return detectMimeType(path, data), nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func dataURLForBytes(path string, data []byte) string {
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(path)))
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func (a *App) snapshot() (core.DashboardSnapshot, error) {
	if err := a.ensureReady(); err != nil {
		return core.DashboardSnapshot{}, err
	}

	return core.DashboardSnapshot{
		State:         a.snapshotState(),
		DataDir:       a.store.DataDir(),
		SchemaVersion: 1,
	}, nil
}

func (a *App) snapshotState() core.AppState {
	if a.store == nil {
		return core.AppState{}
	}
	return a.enrichStateWithBackupCounts(a.store.Snapshot())
}

func (a *App) enrichStateWithBackupCounts(state core.AppState) core.AppState {
	enriched := state
	if len(state.Games) == 0 {
		return enriched
	}
	enriched.Games = make([]core.Game, len(state.Games))
	for index, game := range state.Games {
		game.BackupCount = a.countKnownBackups(game)
		enriched.Games[index] = game
	}
	return enriched
}

func (a *App) countKnownBackups(game core.Game) int {
	count := 0
	for _, record := range game.BackupRegistry {
		record = normalizeBackupRecord(record)
		if strings.TrimSpace(record.Filename) == "" || record.DeletedAt != nil || record.Status == core.BackupStatusPendingDelete {
			continue
		}
		count++
	}
	return count
}

func activeBackupRegistry(game *core.Game) []core.BackupRecord {
	if game == nil {
		return nil
	}
	next := make([]core.BackupRecord, 0, len(game.BackupRegistry))
	for _, record := range game.BackupRegistry {
		status := strings.TrimSpace(record.Status)
		if record.DeletedAt != nil && !record.PendingDelete &&
			status != core.BackupStatusPendingDelete && status != core.BackupStatusDeleteFailed {
			continue
		}
		next = append(next, record)
	}
	return next
}

func findBackupRecord(game core.Game, backupID string) (core.BackupRecord, int, bool) {
	backupID = strings.TrimSpace(backupID)
	for index, record := range game.BackupRegistry {
		if core.BackupRecordID(record) == backupID {
			return record, index, true
		}
	}
	return core.BackupRecord{}, -1, false
}

func upsertBackupRecord(game *core.Game, record core.BackupRecord) {
	if game == nil {
		return
	}
	record = normalizeBackupRecord(record)
	if existing, index, ok := findBackupRecord(*game, core.BackupRecordID(record)); ok {
		if record.CreatedAt.IsZero() {
			record.CreatedAt = existing.CreatedAt
		}
		game.BackupRegistry[index] = record
	} else {
		game.BackupRegistry = append(game.BackupRegistry, record)
	}
	rebuildBackupCompatFields(game)
}

func removeBackupRecord(game *core.Game, backupID string) {
	if game == nil {
		return
	}
	backupID = strings.TrimSpace(backupID)
	next := make([]core.BackupRecord, 0, len(game.BackupRegistry))
	for _, record := range game.BackupRegistry {
		if core.BackupRecordID(record) == backupID {
			continue
		}
		next = append(next, record)
	}
	game.BackupRegistry = next
	rebuildBackupCompatFields(game)
}

func rebuildBackupCompatFields(game *core.Game) {
	if game == nil {
		return
	}
	locations := make(map[string]string)
	for _, record := range game.BackupRegistry {
		if record.DeletedAt != nil || strings.TrimSpace(record.Filename) == "" || strings.TrimSpace(record.AccountID) == "" {
			continue
		}
		locations[record.Filename] = record.AccountID
	}
	game.BackupLocations = locations
	if strings.TrimSpace(game.BackupStorageAccountID) == "" {
		if strings.TrimSpace(game.AutoBackupAccountID) != "" {
			game.BackupStorageAccountID = strings.TrimSpace(game.AutoBackupAccountID)
		} else if strings.TrimSpace(game.StorageAccountID) != "" {
			game.BackupStorageAccountID = strings.TrimSpace(game.StorageAccountID)
		}
	}
}

func normalizeBackupRecord(record core.BackupRecord) core.BackupRecord {
	record.Filename = strings.TrimSpace(record.Filename)
	record.ObjectKey = strings.TrimSpace(record.ObjectKey)
	record.AccountID = strings.TrimSpace(record.AccountID)
	record.Type = strings.TrimSpace(record.Type)
	record.Name = strings.TrimSpace(record.Name)
	record.SHA256 = strings.TrimSpace(record.SHA256)
	record.SourceDeviceID = strings.TrimSpace(record.SourceDeviceID)
	record.SourceManifestHash = strings.TrimSpace(record.SourceManifestHash)
	record.Status = strings.TrimSpace(record.Status)
	record.LastError = strings.TrimSpace(record.LastError)
	record.LastDeleteError = strings.TrimSpace(record.LastDeleteError)
	if record.NextRetryAt == nil && record.Status == core.BackupStatusDeleteFailed {
		record.NextRetryAt = record.DeleteRetryAt
	}
	if record.Type == "" {
		record.Type = "manual"
	}
	if record.Status == "" {
		if record.PendingDelete {
			record.Status = core.BackupStatusPendingDelete
		} else {
			record.Status = core.BackupStatusReady
		}
	}
	record.PendingDelete = record.Status == core.BackupStatusPendingDelete
	if record.Status != core.BackupStatusUploadFailed && record.Status != core.BackupStatusDeleteFailed {
		record.LastError = ""
	}
	if record.Status != core.BackupStatusDeleteFailed {
		record.LastDeleteError = ""
		record.DeleteRetryAt = nil
	}
	if record.Status != core.BackupStatusUploadFailed && record.Status != core.BackupStatusDeleteFailed {
		record.NextRetryAt = nil
		if record.Status == core.BackupStatusReady {
			record.RetryCount = 0
		}
	}
	return record
}

func (a *App) ensureReady() error {
	if a.store != nil {
		return nil
	}

	baseDir, err := a.resolveBaseDir()
	if err != nil {
		return err
	}
	store, err := core.NewStore(baseDir)
	if err != nil {
		return err
	}

	a.store = store
	return nil
}

func (a *App) resolveBaseDir() (string, error) {
	if a.baseDir != "" {
		return a.baseDir, nil
	}

	exePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf(msgResolveBaseDirFailed, err)
	}

	a.baseDir = filepath.Dir(exePath)
	return a.baseDir, nil
}

func (a *App) startupWindowState() windowState {
	if a.windowStateLoaded {
		return a.savedWindowState
	}

	state := defaultWindowState()
	baseDir, err := a.resolveBaseDir()
	if err == nil {
		if loaded, loadErr := loadWindowState(baseDir); loadErr == nil {
			state = loaded
		}
	}

	a.savedWindowState = state
	a.windowStateLoaded = true
	return state
}

func (a *App) restoreWindowState() error {
	if a.ctx == nil || runtime.GOOS == "linux" {
		return nil
	}

	state := a.startupWindowState()
	if state.HasPosition() {
		wailsruntime.WindowSetPosition(a.ctx, state.X, state.Y)
	}
	return nil
}

func (a *App) saveCurrentWindowState() error {
	if a.ctx == nil || runtime.GOOS == "linux" {
		return nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			wailsruntime.LogErrorf(a.ctx, "save window state panic recovered: %v", recovered)
		}
	}()

	baseDir, err := a.resolveBaseDir()
	if err != nil {
		return err
	}

	state := a.startupWindowState()
	if metrics, ok := a.readWindowMetrics(); ok {
		state = state.withMetrics(metrics)
	}

	a.savedWindowState = state
	a.windowStateLoaded = true
	return saveWindowState(baseDir, state)
}

type windowMetrics struct {
	Width        int
	Height       int
	X            int
	Y            int
	IsMinimised  bool
	IsMaximised  bool
	IsFullscreen bool
}

func (a *App) readWindowMetrics() (_ windowMetrics, ok bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			ok = false
		}
	}()

	metrics := windowMetrics{
		IsMinimised:  wailsruntime.WindowIsMinimised(a.ctx),
		IsMaximised:  wailsruntime.WindowIsMaximised(a.ctx),
		IsFullscreen: wailsruntime.WindowIsFullscreen(a.ctx),
	}

	if !metrics.IsMinimised {
		metrics.Width, metrics.Height = wailsruntime.WindowGetSize(a.ctx)
		metrics.X, metrics.Y = wailsruntime.WindowGetPosition(a.ctx)
	}

	return metrics, true
}

func (a *App) resolveIconPath() (string, error) {
	baseDir, err := a.resolveBaseDir()
	if err != nil {
		return "", err
	}

	candidates := []string{
		filepath.Join(baseDir, "resource", "im1.png"),
		filepath.Join(baseDir, "..", "resource", "im1.png"),
		filepath.Join(baseDir, "..", "..", "resource", "im1.png"),
		filepath.Join(".", "resource", "im1.png"),
	}

	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			absPath, absErr := filepath.Abs(candidate)
			if absErr == nil {
				return absPath, nil
			}
			return candidate, nil
		}
	}

	return "", fmt.Errorf(msgTrayIconNotFound)
}

func (a *App) ExportWindowState() (string, error) {
	state := a.startupWindowState()
	content, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return "", err
	}
	return string(content), nil
}

func remoteCatalogPreferences(preferences core.Preferences) *core.RemotePreferences {
	return &core.RemotePreferences{
		AutoSyncOnLaunch:              preferences.AutoSyncOnLaunch,
		StartupSyncMode:               preferences.StartupSyncMode,
		ConflictPolicy:                preferences.ConflictPolicy,
		BackgroundSyncIntervalSeconds: preferences.BackgroundSyncIntervalSeconds,
		SyncSettingsUpdatedAt:         preferences.SyncSettingsUpdatedAt,
		GameCardMode:                  preferences.GameCardMode,
		GameCardModeUpdatedAt:         preferences.GameCardModeUpdatedAt,
		RawgAPIKey:                    preferences.RawgAPIKey,
		SteamGridDBAPIKey:             preferences.SteamGridDBAPIKey,
		RawgAPIKeyUpdatedAt:           preferences.RawgAPIKeyUpdatedAt,
		SteamGridDBAPIKeyUpdatedAt:    preferences.SteamGridDBAPIKeyUpdatedAt,
		TagOrder:                      preferences.TagOrder,
		TagOrderUpdatedAt:             preferences.TagOrderUpdatedAt,
		PinnedTags:                    preferences.PinnedTags,
		PinnedTagsUpdatedAt:           preferences.PinnedTagsUpdatedAt,
		SidebarNavOrder:               preferences.SidebarNavOrder,
		SidebarNavOrderUpdatedAt:      preferences.SidebarNavOrderUpdatedAt,
		FavoriteGames:                 preferences.FavoriteGames,
		FavoriteGamesUpdatedAt:        preferences.FavoriteGamesUpdatedAt,
		GameOrderUpdatedAt:            preferences.GameOrderUpdatedAt,
	}
}

func (a *App) syncRemoteCatalog() error {
	// pull-merge-repush 收敛环（M5/M11）：远端 CAS 竞争可能使本轮提交未包含全部字段，
	// 因此 push 后必须回拉合并确认字段没有丢失，本地仍领先则重推，最多三轮
	const maxPushRounds = 3
	for round := 0; round < maxPushRounds; round++ {
		state := a.store.Snapshot()
		primary, err := findPrimaryAccount(state)
		if err != nil {
			return err
		}
		if !state.CatalogSync.InitialPullCompleted {
			return errors.New(msgWebdavInitialPullRequired)
		}
		catalogStore, err := a.catalogStoreFor(primary)
		if err != nil {
			_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
				status.LastRecoveryError = err.Error()
			})
			return err
		}

		baselineRevision := a.store.LastKnownCatalogRevision()
		outgoingCatalog := core.RemoteCatalog{
			Accounts:          state.Accounts,
			Games:             state.Games,
			Preferences:       remoteCatalogPreferences(state.Preferences),
			Tombstones:        activeCatalogTombstones(state),
			StorageGeneration: state.StorageGeneration,
			Handoff:           state.LastStorageHandoff,
		}
		encryptedCredentials, err := prepareCatalogCredentialsForSave(a.syncContext(), catalogStore, outgoingCatalog, a.recoveryPassword)
		if err != nil {
			return err
		}
		if strings.TrimSpace(a.recoveryPassword) == "" {
			_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
				status.PendingCredentialBackup = len(state.Accounts) > 0
			})
		}

		revision, err := catalogStore.SaveRemoteCatalogIfRevision(
			a.syncContext(), outgoingCatalog, encryptedCredentials, state.Device, baselineRevision,
		)
		if err != nil {
			if errors.Is(err, core.ErrRemoteCatalogChanged) {
				changed, pullErr := a.pullRemoteCatalog()
				if pullErr != nil {
					return pullErr
				}
				if changed {
					a.emitStateUpdated()
				}
				continue
			}
			_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
				status.LastRecoveryError = err.Error()
			})
			return err
		}

		allCredentialsBackedUp := len(state.Accounts) == 0
		if len(state.Accounts) > 0 {
			allCredentialsBackedUp = true
		}
		for _, account := range state.Accounts {
			blob, exists := encryptedCredentials[account.ID]
			backedUp := exists && credentialBlobMatchesAccount(account, blob)
			if !backedUp {
				allCredentialsBackedUp = false
			}
			if err := a.store.UpdateAccountVerification(
				account.ID,
				account.VerificationState,
				account.LastVerifiedAt,
				account.LastError,
				account.UsedBytes,
				backedUp,
			); err != nil {
				return err
			}
		}

		now := time.Now()
		if err := a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			status.RemoteCatalogAvailable = true
			status.LastCatalogSyncAt = &now
			status.LastRecoveryError = ""
			status.PendingCredentialBackup = !allCredentialsBackedUp
			if strings.TrimSpace(a.recoveryPassword) != "" {
				status.HasRecoveryPassword = true
			}
			if allCredentialsBackedUp && len(state.Accounts) > 0 {
				status.LastCredentialBackupAt = &now
			}
		}); err != nil {
			return err
		}

		// M11：读回的 revision 是两次独立请求，可能包含并发他机自增；
		// 只有恰为 pull 基线 +1 才可作为已拉取水位，否则保守记基线，
		// 保证下次 pull 不被 revision 相等短路而漏掉他机写入
		if revision == baselineRevision+1 {
			if err := a.store.MarkCatalogSynced(revision); err != nil {
				return err
			}
		} else {
			if err := a.store.MarkCatalogSynced(baselineRevision); err != nil {
				return err
			}
		}

		// push 后回拉合并（M5）：检测被行级守卫吞掉的字段
		catalog, encrypted, err := catalogStore.LoadRemoteCatalog(a.syncContext())
		if err != nil {
			return err
		}
		catalog, encrypted = normalizeRemoteCatalogForMerge(catalog, encrypted)
		catalog, failures := prepareCatalogForOrdinaryMerge(a.store.Snapshot(), catalog, encrypted, a.recoveryPassword)
		if err := catalogCredentialFailure(failures); err != nil {
			return err
		}
		before := catalogStateFingerprint(a.store.Snapshot())
		if err := a.mergeRemoteCatalog(catalog); err != nil {
			return err
		}
		if catalog.Revision > 0 {
			if err := a.store.MarkCatalogRevision(catalog.Revision); err != nil {
				return err
			}
		}
		merged := a.store.Snapshot()
		if catalogStateFingerprint(merged) != before {
			a.emitStateUpdated()
		}
		if !localCatalogAheadOfRemote(merged, catalog) {
			return nil
		}
		if a.ctx != nil {
			wailsruntime.LogWarningf(a.ctx, "catalog push round %d lost fields to row-level guard, repushing", round+1)
		}
	}

	// 多轮仍未收敛：保持 dirty，稍后整轮重试
	if err := a.store.MarkCatalogDirty(); err != nil {
		return err
	}
	a.scheduleCatalogRetry(30*time.Second, "catalog convergence")
	if a.ctx != nil {
		wailsruntime.LogWarningf(a.ctx, "catalog did not converge after %d push rounds, retry scheduled", maxPushRounds)
	}
	return nil
}

// catalogStateFingerprint 序列化目录相关状态用于变更检测（仅在内存中比较，不落盘）
func catalogStateFingerprint(state core.AppState) string {
	payload := struct {
		Games       []core.Game            `json:"games"`
		Accounts    []core.StorageAccount  `json:"accounts"`
		Preferences core.Preferences       `json:"preferences"`
		Tombstones  core.CatalogTombstones `json:"tombstones"`
	}{state.Games, state.Accounts, state.Preferences, state.Tombstones}
	content, _ := json.Marshal(payload)
	return string(content)
}

// localCatalogAheadOfRemote 判断合并后的本地目录是否仍持有远端缺失的更新（M5）：
// 任一游戏分组时间戳/账号时间戳/偏好列表时间戳晚于远端对应值，或本地条目远端不存在，
// 都说明本次 push 后仍有本地字段领先，需要再推一轮
func localCatalogAheadOfRemote(state core.AppState, catalog core.RemoteCatalog) bool {
	remoteGames := make(map[string]core.Game, len(catalog.Games))
	for _, game := range catalog.Games {
		remoteGames[game.ID] = game
	}
	for _, game := range state.Games {
		remote, ok := remoteGames[game.ID]
		if !ok {
			return true
		}
		fallback := remote.CatalogUpdatedAt
		if groupTimestampNewer(game.MetadataUpdatedAt, remote.MetadataUpdatedAt, fallback) ||
			groupTimestampNewer(game.CoverUpdatedAt, remote.CoverUpdatedAt, fallback) ||
			groupTimestampNewer(game.TagsUpdatedAt, remote.TagsUpdatedAt, fallback) ||
			groupTimestampNewer(game.SyncConfigUpdatedAt, remote.SyncConfigUpdatedAt, fallback) ||
			groupTimestampNewer(game.StorageUpdatedAt, remote.StorageUpdatedAt, fallback) ||
			groupTimestampNewer(game.SteamIntegrationUpdatedAt, remote.SteamIntegrationUpdatedAt, fallback) ||
			groupTimestampNewer(game.RuntimeUpdatedAt, remote.RuntimeUpdatedAt, fallback) {
			return true
		}
	}
	remoteAccounts := make(map[string]core.StorageAccount, len(catalog.Accounts))
	for _, account := range catalog.Accounts {
		remoteAccounts[account.ID] = account
	}
	for _, account := range state.Accounts {
		remote, ok := remoteAccounts[account.ID]
		if !ok {
			return true
		}
		if account.CatalogUpdatedAt.After(remote.CatalogUpdatedAt) {
			return true
		}
	}
	var remotePrefs core.RemotePreferences
	if catalog.Preferences != nil {
		remotePrefs = *catalog.Preferences
	}
	prefs := state.Preferences
	return prefs.SyncSettingsUpdatedAt.After(remotePrefs.SyncSettingsUpdatedAt) ||
		prefs.GameCardModeUpdatedAt.After(remotePrefs.GameCardModeUpdatedAt) ||
		prefs.RawgAPIKeyUpdatedAt.After(remotePrefs.RawgAPIKeyUpdatedAt) ||
		prefs.SteamGridDBAPIKeyUpdatedAt.After(remotePrefs.SteamGridDBAPIKeyUpdatedAt) ||
		prefs.FavoriteGamesUpdatedAt.After(remotePrefs.FavoriteGamesUpdatedAt) ||
		prefs.TagOrderUpdatedAt.After(remotePrefs.TagOrderUpdatedAt) ||
		prefs.PinnedTagsUpdatedAt.After(remotePrefs.PinnedTagsUpdatedAt) ||
		prefs.SidebarNavOrderUpdatedAt.After(remotePrefs.SidebarNavOrderUpdatedAt) ||
		prefs.GameOrderUpdatedAt.After(remotePrefs.GameOrderUpdatedAt)
}

// groupTimestampNewer 远端分组时间戳缺失（旧格式行）时回退整条 CatalogUpdatedAt 比较，
// 避免对历史数据误判"本地领先"造成无谓重推
func groupTimestampNewer(localAt time.Time, remoteAt time.Time, remoteFallback time.Time) bool {
	if remoteAt.IsZero() {
		remoteAt = remoteFallback
	}
	return localAt.After(remoteAt)
}

func activeCatalogTombstones(state core.AppState) core.CatalogTombstones {
	accountUpdatedAt := make(map[string]time.Time, len(state.Accounts))
	for _, account := range state.Accounts {
		accountUpdatedAt[account.ID] = account.CatalogUpdatedAt
	}
	return core.CatalogTombstones{
		// Game IDs are immutable and deletion is terminal. Never suppress a game
		// tombstone because an inconsistent row happens to carry a newer edit time.
		Games:    activeTombstoneMap(state.Tombstones.Games, nil),
		Accounts: activeTombstoneMap(state.Tombstones.Accounts, accountUpdatedAt),
	}
}

func activeTombstoneMap(tombstones map[string]time.Time, updatedAtByID map[string]time.Time) map[string]time.Time {
	active := make(map[string]time.Time, len(tombstones))
	for id, deletedAt := range tombstones {
		if updatedAt, ok := updatedAtByID[id]; ok && updatedAt.After(deletedAt) {
			continue
		}
		active[id] = deletedAt
	}
	return active
}

func (a *App) queueRemoteCatalogSync(reason string) {
	if a.store != nil {
		if err := a.store.MarkCatalogDirty(); err != nil {
			if a.ctx != nil {
				wailsruntime.LogErrorf(a.ctx, "mark catalog dirty failed: %v", err)
			}
		}
	}
	if a.ctx == nil {
		return
	}
	a.catalogSyncMu.Lock()
	defer a.catalogSyncMu.Unlock()
	if a.catalogSyncTimer != nil {
		a.catalogSyncTimer.Stop()
	}
	if a.catalogRetryTimer != nil {
		a.catalogRetryTimer.Stop()
		a.catalogRetryTimer = nil
	}
	a.catalogSyncQueued = true
	a.emitCatalogSyncStatus("queued", reason, msgCatalogSyncQueued, nil)
	a.catalogSyncTimer = time.AfterFunc(700*time.Millisecond, func() {
		a.runRemoteCatalogSync(reason)
	})
}

func (a *App) runRemoteCatalogSync(reason string) {
	a.catalogSyncMu.Lock()
	if a.catalogSyncActive {
		a.catalogSyncQueued = true
		a.catalogSyncMu.Unlock()
		a.emitCatalogSyncStatus("queued", reason, msgCatalogSyncQueuedNext, nil)
		return
	}
	a.catalogSyncActive = true
	a.catalogSyncQueued = false
	if a.catalogSyncTimer != nil {
		a.catalogSyncTimer.Stop()
		a.catalogSyncTimer = nil
	}
	a.catalogSyncMu.Unlock()
	a.emitCatalogSyncStatus("syncing", reason, msgCatalogSyncRunning, nil)

	finishRemote, err := a.beginRemoteOperation()
	if err == nil {
		err = a.syncLatestRemoteCatalog()
		finishRemote()
	}

	a.catalogSyncMu.Lock()
	queued := a.catalogSyncQueued
	a.catalogSyncActive = false
	a.catalogSyncMu.Unlock()

	if err != nil {
		wailsruntime.LogErrorf(a.ctx, "background catalog sync failed after %s: %v", reason, err)
		if a.store != nil {
			_ = a.store.MarkCatalogSyncFailed(err.Error())
		}
		a.emitCatalogSyncStatus("retrying", reason, msgCatalogSyncRetrying, map[string]any{
			"retryAfter": 30,
			"error":      err.Error(),
		})
		a.scheduleCatalogRetry(30*time.Second, reason)
		return
	}

	a.catalogSyncMu.Lock()
	if a.catalogRetryTimer != nil {
		a.catalogRetryTimer.Stop()
		a.catalogRetryTimer = nil
	}
	a.lastSyncError = ""
	a.lastSyncErrorAt = time.Time{}
	a.catalogSyncMu.Unlock()
	a.emitCatalogSyncStatus("succeeded", reason, msgCatalogSyncSucceeded, nil)
	if queued {
		a.queueRemoteCatalogSync(reason)
	}
}

func (a *App) scheduleCatalogRetry(delay time.Duration, reason string) {
	a.catalogSyncMu.Lock()
	defer a.catalogSyncMu.Unlock()
	if a.catalogRetryTimer != nil {
		a.catalogRetryTimer.Stop()
	}
	a.catalogRetryTimer = time.AfterFunc(delay, func() {
		a.catalogSyncMu.Lock()
		a.catalogRetryTimer = nil
		a.catalogSyncMu.Unlock()
		a.queueRemoteCatalogSync(reason)
	})
}

func (a *App) syncLatestRemoteCatalog() error {
	a.syncCoordinatorMu.Lock()
	defer a.syncCoordinatorMu.Unlock()
	if err := a.ensureReady(); err != nil {
		return err
	}
	_ = a.store.MarkCatalogSyncAttempt()
	changed, err := a.pullRemoteCatalog()
	if err != nil {
		return err
	}
	if changed {
		// 后台 pull 合并改变了状态必须通知前端，否则快照陈旧窗口一直持续（M1 放大器）
		a.emitStateUpdated()
	}
	coverResults := a.syncPendingGameCovers()
	a.logCoverSyncFailures(coverResults)
	for _, result := range coverResults {
		if result.Status == "uploaded" {
			a.emitStateUpdated()
			break
		}
	}
	return a.syncRemoteCatalog()
}

func (a *App) emitCatalogSyncFailure(err error) {
	if a.ctx == nil || err == nil {
		return
	}
	message := strings.TrimSpace(err.Error())
	if message == "" {
		message = "unknown error"
	}
	a.catalogSyncMu.Lock()
	defer a.catalogSyncMu.Unlock()
	now := time.Now()
	if message == a.lastSyncError && now.Sub(a.lastSyncErrorAt) < time.Minute {
		return
	}
	a.lastSyncError = message
	a.lastSyncErrorAt = now
	wailsruntime.EventsEmit(a.ctx, "catalog:sync_failed", map[string]string{
		"message": message,
	})
}

func (a *App) emitCatalogSyncEvent(status string, payload map[string]any) {
	if a.ctx == nil {
		return
	}
	eventPayload := map[string]any{
		"status": status,
	}
	for key, value := range payload {
		eventPayload[key] = value
	}
	wailsruntime.EventsEmit(a.ctx, "catalog:sync_state", eventPayload)
}

func (a *App) emitCatalogSyncStatus(status string, reason string, message string, extras map[string]any) {
	payload := map[string]any{
		"reason":  reason,
		"message": message,
	}
	for key, value := range extras {
		payload[key] = value
	}
	a.emitCatalogSyncEvent(status, payload)
}

// pullRemoteCatalog 拉取并合并云端目录。返回值表示合并是否实际改变了本地状态，
// 供调用方决定是否 emit state:updated（B1）。
func (a *App) pullRemoteCatalog() (bool, error) {
	state := a.store.Snapshot()
	if len(state.Accounts) == 0 {
		return false, nil
	}
	primary, err := findPrimaryAccount(state)
	if err != nil {
		return false, nil
	}
	catalogStore, err := a.catalogStoreFor(primary)
	if err != nil {
		_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			status.LastRecoveryError = err.Error()
		})
		return false, err
	}
	remoteRevision, revisionErr := catalogStore.LoadCatalogRevision(a.syncContext())
	if state.CatalogSync.InitialPullCompleted && revisionErr == nil && remoteRevision > 0 && remoteRevision == a.store.LastKnownCatalogRevision() && !a.store.HasPendingCatalogSync() {
		return false, nil
	}
	catalog, encrypted, err := catalogStore.LoadRemoteCatalog(a.syncContext())
	if err != nil {
		_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			status.LastRecoveryError = err.Error()
		})
		return false, err
	}
	catalog, encrypted = normalizeRemoteCatalogForMerge(catalog, encrypted)
	catalog, failures := prepareCatalogForOrdinaryMerge(state, catalog, encrypted, a.recoveryPassword)
	if err := catalogCredentialFailure(failures); err != nil {
		_ = a.store.SetRecoveryStatus(func(status *core.RecoveryStatus) {
			status.LastRecoveryError = err.Error()
		})
		return false, err
	}
	before := catalogStateFingerprint(state)
	if err := a.mergeRemoteCatalog(catalog); err != nil {
		return false, err
	}
	if err := a.store.MarkCatalogInitialPullCompleted(); err != nil {
		return false, err
	}
	changed := catalogStateFingerprint(a.store.Snapshot()) != before
	if catalog.Revision > 0 {
		return changed, a.store.MarkCatalogRevision(catalog.Revision)
	}
	return changed, nil
}

func (a *App) pullRemoteCatalogInBackground(reason string) {
	if err := a.ensureReady(); err != nil {
		return
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		wailsruntime.LogErrorf(a.ctx, "follow storage handoff during %s failed: %v", reason, err)
		return
	}
	defer finish()
	a.syncCoordinatorMu.Lock()
	defer a.syncCoordinatorMu.Unlock()
	changed, err := a.pullRemoteCatalog()
	if err != nil {
		wailsruntime.LogErrorf(a.ctx, "pull remote catalog in background during %s failed: %v", reason, err)
		return
	}
	if changed {
		if err := a.refreshAllSyncTracking(false); err != nil {
			wailsruntime.LogErrorf(a.ctx, "refresh save tracking after %s failed: %v", reason, err)
		}
		a.emitStateUpdated()
	}
}

func (a *App) verifyAccounts(pullCatalogAfter bool) {
	if err := a.ensureReady(); err != nil {
		return
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		wailsruntime.LogErrorf(a.ctx, "follow storage handoff before account verification failed: %v", err)
		return
	}
	defer finish()
	state := a.store.Snapshot()
	for _, account := range state.Accounts {
		verifiedAccount, _ := verifyStorageAccount(a.syncContext(), account)
		verificationState := "valid"
		if verifiedAccount.LastError != "" {
			verificationState = "invalid"
		}
		// 只回写验证结果字段（M2）：验证耗时数秒，期间 pull 合并进来的
		// 他机账号配置不能被启动时的整体快照冲掉
		if err := a.store.UpdateAccountVerification(
			account.ID,
			verificationState,
			verifiedAccount.LastVerifiedAt,
			verifiedAccount.LastError,
			verifiedAccount.UsedBytes,
			verifiedAccount.CredentialsBackedUp,
		); err != nil {
			wailsruntime.LogErrorf(a.ctx, "store verified account failed: %v", err)
		}
	}

	if pullCatalogAfter {
		if _, err := a.pullRemoteCatalog(); err != nil {
			wailsruntime.LogErrorf(a.ctx, "pull remote catalog after account verification failed: %v", err)
		}
	}

	a.emitStateUpdated()
}

func (a *App) syncContext() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

func (a *App) emitSyncProgress(gameID string, message string) {
	a.emitRuntimeEvent("sync:progress", map[string]string{
		"gameId":  gameID,
		"message": message,
	})
}

func (a *App) emitRuntimeEvent(name string, payload any) {
	if a.runtimeEventFn != nil {
		a.runtimeEventFn(name, payload)
		return
	}
	if a.ctx == nil {
		return
	}
	wailsruntime.EventsEmit(a.ctx, name, payload)
}

func (a *App) emitStateUpdated() {
	if a.store == nil {
		return
	}
	a.emitRuntimeEvent("state:updated", a.snapshotState())
}

func (a *App) emitGameEnded(gameID string, duration time.Duration) {
	a.emitRuntimeEvent("game:ended", map[string]interface{}{
		"id":       gameID,
		"duration": duration.Minutes(),
	})
}

func (a *App) handleGameSessionEnded(gameID string, duration time.Duration) bool {
	if err := a.ensureReady(); err != nil {
		return false
	}
	if _, err := findManagedGame(a.store.Snapshot(), gameID); err != nil {
		return false
	}
	if err := a.store.RecordGamePlayTime(gameID, duration, time.Now()); err != nil {
		a.emitRuntimeEvent("game:session_error", map[string]string{"id": gameID, "error": err.Error()})
		return false
	}
	a.emitStateUpdated()
	a.emitGameEnded(gameID, duration)
	a.queueRemoteCatalogSync("playtime update")

	// Persist the local archive before any remote checks. The upload worker
	// independently validates storage handoffs and retries failed transfers.
	a.remoteOpsMu.RLock()
	defer a.remoteOpsMu.RUnlock()
	bm := core.NewBackupManager(a.engine)
	// 打包存档目录期间与同步/恢复互斥（M7），锁只覆盖读目录的短临界区
	unlock := a.lockGameSync(gameID)
	latest, latestErr := findManagedGame(a.store.Snapshot(), gameID)
	if latestErr != nil {
		unlock()
		return false
	}
	a.emitRuntimeEvent("game:backup_starting", gameID)
	backup, err := bm.CreateBackup(context.Background(), latest, "auto", msgAutoBackupName, a.store.Snapshot().Device.ID, a.store.DataDir(), nil)
	if err == nil && backup != nil {
		backup, err = a.queueBackupUploadForGame(latest, *backup)
	}
	unlock()
	if err != nil {
		a.emitRuntimeEvent("game:backup_error", map[string]string{"id": gameID, "error": err.Error()})
		return false
	}
	if err := a.markSteamRetry(latest); err != nil {
		a.emitRuntimeEvent("game:backup_error", map[string]string{"id": gameID, "error": err.Error()})
	}
	if backup != nil && backup.Status == core.BackupStatusUploadFailed {
		errorMessage := strings.TrimSpace(backup.LastError)
		if errorMessage == "" {
			errorMessage = "自动备份已保留在本地，云端上传失败"
		}
		a.emitRuntimeEvent("game:backup_error", map[string]string{"id": gameID, "error": errorMessage})
	}
	return true
}

func findAccount(state core.AppState, accountID string) (core.StorageAccount, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return core.StorageAccount{}, errors.New(msgAccountIDNotFound)
	}

	for _, account := range state.Accounts {
		if account.ID == accountID {
			return account, nil
		}
	}

	return core.StorageAccount{}, errors.New(msgAccountNotFound)
}

func resolveStorageSwitchTarget(state core.AppState, request core.StorageSwitchRequest) (core.StorageAccount, error) {
	existingID := strings.TrimSpace(request.ExistingAccountID)
	hasExisting := existingID != ""
	hasNew := request.NewAccount != nil
	if hasExisting == hasNew {
		return core.StorageAccount{}, errors.New(msgStorageSwitchTargetRequired)
	}

	primary, err := findPrimaryAccount(state)
	if err != nil {
		return core.StorageAccount{}, err
	}

	var target core.StorageAccount
	if hasExisting {
		target, err = findAccount(state, existingID)
		if err != nil {
			return core.StorageAccount{}, err
		}
	} else {
		target = *request.NewAccount
	}
	target, err = core.NormalizeStorageAccount(target)
	if err != nil {
		return core.StorageAccount{}, err
	}
	if target.ID == primary.ID {
		return core.StorageAccount{}, errors.New(msgStorageSwitchSameNamespace)
	}
	if deletedAt, retired := activeCatalogTombstones(state).Accounts[target.ID]; retired && !deletedAt.IsZero() {
		return core.StorageAccount{}, errors.New(msgStorageSwitchTargetRetired)
	}
	return target, nil
}

func findGameAndAccount(state core.AppState, gameID string) (core.Game, core.StorageAccount, error) {
	for _, game := range state.Games {
		if game.ID != gameID {
			continue
		}

		if strings.TrimSpace(game.StorageAccountID) != "" {
			account, err := findUsableStorageAccount(state, game.StorageAccountID)
			if err != nil {
				return game, core.StorageAccount{}, fmt.Errorf("游戏 %s 引用的 WebDAV 连接 %s 不可用: %w", game.Name, strings.TrimSpace(game.StorageAccountID), err)
			}
			return game, account, nil
		}

		for _, account := range state.Accounts {
			if account.Enabled {
				return game, account, nil
			}
		}
		return core.Game{}, core.StorageAccount{}, errors.New(msgNoUsableStorageAccount)
	}

	return core.Game{}, core.StorageAccount{}, errors.New(msgGameNotFound)
}

// findUsableStorageAccount resolves an explicitly recorded object route. An
// explicit route is authoritative: a missing, disabled, or incomplete
// account must fail rather than silently switching to another account.
func findUsableStorageAccount(state core.AppState, accountID string) (core.StorageAccount, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return core.StorageAccount{}, errors.New(msgNoUsableStorageAccount)
	}
	for _, account := range state.Accounts {
		if strings.TrimSpace(account.ID) != accountID {
			continue
		}
		if !hasUsableObjectAccount(account) {
			return core.StorageAccount{}, fmt.Errorf("WebDAV 连接 %s 已停用或配置不完整", accountID)
		}
		return account, nil
	}
	return core.StorageAccount{}, fmt.Errorf("WebDAV 连接 %s 不存在", accountID)
}

func hasObjectCredentials(account core.StorageAccount) bool {
	return strings.TrimSpace(account.WebdavURL) != "" &&
		strings.TrimSpace(account.WebdavUsername) != "" &&
		strings.TrimSpace(account.WebdavPassword) != ""
}

func hasUsableObjectAccount(account core.StorageAccount) bool {
	return account.Enabled && hasObjectCredentials(account)
}

func appendUniqueAccount(accounts []core.StorageAccount, seen map[string]bool, account core.StorageAccount) []core.StorageAccount {
	if strings.TrimSpace(account.ID) == "" || seen[account.ID] || !hasUsableObjectAccount(account) {
		return accounts
	}
	seen[account.ID] = true
	return append(accounts, account)
}

func writableObjectAccounts(state core.AppState) []core.StorageAccount {
	ordered := make([]core.StorageAccount, 0, len(state.Accounts))
	seen := make(map[string]bool, len(state.Accounts))
	for _, account := range state.Accounts {
		if account.IsPrimary {
			ordered = appendUniqueAccount(ordered, seen, account)
		}
	}
	for _, account := range state.Accounts {
		ordered = appendUniqueAccount(ordered, seen, account)
	}
	return ordered
}

func canonicalBackupAccounts(state core.AppState) []core.StorageAccount {
	return writableObjectAccounts(state)
}

func referencedBackupAccounts(state core.AppState, game core.Game) []core.StorageAccount {
	ordered := writableObjectAccounts(state)
	seen := make(map[string]bool, len(state.Accounts))
	for _, account := range ordered {
		seen[account.ID] = true
	}
	lookup := make(map[string]core.StorageAccount, len(state.Accounts))
	for _, account := range state.Accounts {
		lookup[account.ID] = account
	}
	for _, record := range game.BackupRegistry {
		status := strings.TrimSpace(record.Status)
		if record.DeletedAt != nil && !record.PendingDelete &&
			status != core.BackupStatusPendingDelete && status != core.BackupStatusDeleteFailed {
			continue
		}
		accountID := strings.TrimSpace(record.AccountID)
		account, ok := lookup[accountID]
		if !ok || accountID == "" || seen[accountID] || !hasObjectCredentials(account) {
			continue
		}
		seen[accountID] = true
		ordered = append(ordered, account)
	}
	return ordered
}

func orderedBackupAccounts(state core.AppState, game core.Game, backupType string) []core.StorageAccount {
	lookup := make(map[string]core.StorageAccount, len(state.Accounts))
	for _, account := range state.Accounts {
		lookup[account.ID] = account
	}
	explicitAccount := func(accountID string) []core.StorageAccount {
		accountID = strings.TrimSpace(accountID)
		if accountID == "" {
			return nil
		}
		account, ok := lookup[accountID]
		if !ok || !hasUsableObjectAccount(account) {
			return []core.StorageAccount{}
		}
		return []core.StorageAccount{account}
	}
	if strings.EqualFold(strings.TrimSpace(backupType), "auto") {
		if strings.TrimSpace(game.AutoBackupAccountID) != "" {
			return explicitAccount(game.AutoBackupAccountID)
		}
		if strings.TrimSpace(game.StorageAccountID) != "" {
			return explicitAccount(game.StorageAccountID)
		}
	} else {
		if strings.TrimSpace(game.BackupStorageAccountID) != "" {
			return explicitAccount(game.BackupStorageAccountID)
		}
		if strings.TrimSpace(game.StorageAccountID) != "" {
			return explicitAccount(game.StorageAccountID)
		}
	}
	return writableObjectAccounts(state)
}

// newCatalogStore constructs the only production catalog backend.
func newCatalogStore(account core.StorageAccount) (core.CatalogStore, error) {
	client, err := core.NewWebdavClient(account)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// newObjectStore constructs the only production object backend.
func newObjectStore(_ context.Context, account core.StorageAccount) (core.ObjectStore, error) {
	client, err := core.NewWebdavClient(account)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// newSplitStorageGateway routes catalog operations through the primary
// connection and object operations through the account recorded by the game.
func newSplitStorageGateway(ctx context.Context, metadataAccount core.StorageAccount, storageAccount core.StorageAccount) (*core.StorageGateway, error) {
	catalog, err := newCatalogStore(metadataAccount)
	if err != nil {
		return nil, err
	}
	objects, err := newObjectStore(ctx, storageAccount)
	if err != nil {
		return nil, err
	}
	return &core.StorageGateway{Catalog: catalog, Objects: objects}, nil
}

func verifyStorageAccount(ctx context.Context, account core.StorageAccount) (core.StorageAccount, error) {
	return core.VerifyWebdavAccount(ctx, account)
}

func (a *App) getBackupGateways(ctx context.Context, game core.Game) (map[string]*core.StorageGateway, error) {
	state := a.store.Snapshot()
	gateways := make(map[string]*core.StorageGateway)
	var failures []string
	for _, account := range referencedBackupAccounts(state, game) {
		// Backup listing, restore, and deletion use only the object store. Build
		// that side directly so a disabled historical route can still be read or
		// cleaned up without treating it as the active catalog connection.
		objects, gatewayErr := a.objectStoreFor(ctx, account)
		if gatewayErr != nil {
			gateways[account.ID] = nil
			failures = append(failures, fmt.Sprintf("%s: %v", account.Name, gatewayErr))
			continue
		}
		gateways[account.ID] = &core.StorageGateway{Objects: objects}
	}
	if len(failures) > 0 {
		return gateways, fmt.Errorf(msgNoBackupGateways, strings.Join(failures, "; "))
	}
	return gateways, nil
}

func (a *App) selectBackupStorageAccount(ctx context.Context, game core.Game, backupType string, _ int64) (core.StorageAccount, error) {
	state := a.store.Snapshot()
	candidates := orderedBackupAccounts(state, game, backupType)
	if len(candidates) == 0 {
		return core.StorageAccount{}, errors.New(msgNoBackupAccounts)
	}
	var failures []string
	for _, account := range candidates {
		_, err := a.objectStoreFor(ctx, account)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", account.Name, err))
			continue
		}
		return account, nil
	}
	return core.StorageAccount{}, fmt.Errorf(msgNoBackupGateways, strings.Join(failures, "; "))
}

func canonicalBackupRecordName(backupType string, requestedName string) string {
	if strings.EqualFold(strings.TrimSpace(backupType), "auto") {
		return "自动游戏存档"
	}
	if strings.TrimSpace(requestedName) != "" {
		return strings.TrimSpace(requestedName)
	}
	return "手动存档"
}

func defaultBackupRecordName(backupType string, requestedName string) string {
	if strings.EqualFold(strings.TrimSpace(backupType), "auto") {
		return "自动游戏存档"
	}
	if strings.TrimSpace(requestedName) != "" {
		return strings.TrimSpace(requestedName)
	}
	return "手动存档"
}

// cleanupOlderAutoBackupArtifacts 在新的 auto 备份进入 ready 后，将本机更旧记录
// 转为隐藏墓碑并返回待删除 ID；远端对象成功删除前保留本地 ZIP（M9）。
func cleanupOlderAutoBackupArtifacts(game *core.Game, newRecord core.BackupRecord, dataDir string) []string {
	if game == nil {
		return nil
	}
	newBackupID := core.BackupRecordID(newRecord)
	queued := make([]string, 0)
	now := time.Now().UTC()
	for _, existing := range game.BackupRegistry {
		record := normalizeBackupRecord(existing)
		removable := strings.EqualFold(record.Type, "auto") &&
			core.BackupRecordID(record) != newBackupID &&
			record.SourceDeviceID == newRecord.SourceDeviceID &&
			record.DeletedAt == nil &&
			record.Status != core.BackupStatusPendingDelete &&
			record.Status != core.BackupStatusDeleteFailed &&
			!backupRecordIsNewer(record, newRecord)
		if removable {
			record.DeletedAt = &now
			record.Status = core.BackupStatusPendingDelete
			record.PendingDelete = true
			record.RetryCount = 0
			record.NextRetryAt = nil
			record.DeleteRetryAt = nil
			record.LastError = ""
			record.LastDeleteError = ""
			upsertBackupRecord(game, record)
			queued = append(queued, core.BackupRecordID(record))
		}
	}
	rebuildBackupCompatFields(game)
	return queued
}

func (a *App) persistBackupRoute(game core.Game, backup core.Backup, accountID string) error {
	if strings.TrimSpace(accountID) == "" {
		return nil
	}
	latest, err := findManagedGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return err
	}
	game = latest
	backup.Name = defaultBackupRecordName(backup.Type, backup.Name)
	if strings.TrimSpace(backup.SourceDeviceID) == "" {
		backup.SourceDeviceID = strings.TrimSpace(a.store.Snapshot().Device.ID)
	}
	record := core.BackupRecord{
		Filename:                  backup.Filename,
		ObjectKey:                 strings.TrimSpace(backup.ObjectKey),
		AccountID:                 accountID,
		Type:                      backup.Type,
		Name:                      backup.Name,
		SHA256:                    strings.TrimSpace(backup.SHA256),
		CreatedAt:                 backup.CreatedAt,
		SourceDeviceID:            strings.TrimSpace(backup.SourceDeviceID),
		SourceManifestHash:        strings.TrimSpace(backup.SourceManifestHash),
		SourceManifestGeneratedAt: backup.SourceManifestGeneratedAt,
	}
	if record.ObjectKey == "" {
		record.ObjectKey = core.BackupObjectKeyForRecord(game.ID, record)
	}
	queuedDeletes := []string(nil)
	if backup.Type == "auto" {
		game.AutoBackupAccountID = accountID
		// 旧 auto 记录不在此处清除（M9）：仅在新记录 ready 后清理更旧的
		queuedDeletes = cleanupOlderAutoBackupArtifacts(&game, record, a.store.DataDir())
	}
	upsertBackupRecord(&game, record)
	if backup.Type != "auto" {
		game.BackupStorageAccountID = accountID
	}
	if _, err := a.store.UpsertGame(game); err != nil {
		return err
	}
	a.queueRemoteCatalogSync("backup route update")
	a.emitStateUpdated()
	if len(queuedDeletes) > 0 {
		a.startBackupDeleteWorker()
	}
	for _, backupID := range queuedDeletes {
		a.enqueueBackupDelete(queuedBackupDelete{GameID: game.ID, BackupID: backupID})
	}
	return nil
}

func (a *App) uploadBackupToCloud(ctx context.Context, game core.Game, backup *core.Backup) error {
	if backup == nil {
		return nil
	}
	latest, err := findManagedGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return err
	}
	game = latest
	account, err := a.selectBackupStorageAccount(ctx, game, backup.Type, backup.Size)
	if err != nil {
		return fmt.Errorf(msgLocalBackupRetained, err, filepath.Join(a.store.DataDir(), "backups", game.ID, backup.Filename))
	}
	state := a.store.Snapshot()
	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		return err
	}
	gateway, err := newSplitStorageGateway(ctx, primaryAccount, account)
	if err != nil {
		return err
	}
	record := core.BackupRecord{Filename: backup.Filename, ObjectKey: backup.ObjectKey, SourceDeviceID: backup.SourceDeviceID}
	localPath := core.ExistingBackupLocalPathForRecord(a.store.DataDir(), game.ID, record)
	remoteKey := core.BackupObjectKeyForRecord(game.ID, record)
	if err := gateway.Objects.PutObjectFromFile(ctx, remoteKey, localPath); err != nil {
		return fmt.Errorf(msgUploadBackupFailed, err)
	}
	backup.StorageAccountID = account.ID
	backup.ObjectKey = remoteKey
	return a.persistBackupRoute(game, *backup, account.ID)
}

func (a *App) persistBackupRecord(game core.Game, backup core.Backup, accountID string, status string, lastError string) (*core.Backup, error) {
	latest, err := findManagedGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return nil, err
	}
	game = latest
	backup.Name = canonicalBackupRecordName(backup.Type, backup.Name)
	if strings.TrimSpace(backup.SourceDeviceID) == "" {
		backup.SourceDeviceID = strings.TrimSpace(a.store.Snapshot().Device.ID)
	}
	record := core.BackupRecord{
		Filename:                  backup.Filename,
		ObjectKey:                 strings.TrimSpace(backup.ObjectKey),
		AccountID:                 strings.TrimSpace(accountID),
		Type:                      backup.Type,
		Name:                      backup.Name,
		SHA256:                    strings.TrimSpace(backup.SHA256),
		CreatedAt:                 backup.CreatedAt,
		SourceDeviceID:            strings.TrimSpace(backup.SourceDeviceID),
		SourceManifestHash:        strings.TrimSpace(backup.SourceManifestHash),
		SourceManifestGeneratedAt: backup.SourceManifestGeneratedAt,
		Status:                    strings.TrimSpace(status),
		LastError:                 strings.TrimSpace(lastError),
	}
	if record.ObjectKey == "" {
		record.ObjectKey = core.BackupObjectKeyForRecord(game.ID, record)
	}
	if backup.Type == "auto" {
		game.AutoBackupAccountID = strings.TrimSpace(accountID)
		// 不清除既有 auto 记录（M9）：上传失败时旧的 ready 记录必须保留，
		// 更旧记录的清理在上传成功回调里执行
	}
	upsertBackupRecord(&game, record)
	if backup.Type != "auto" && strings.TrimSpace(accountID) != "" {
		game.BackupStorageAccountID = strings.TrimSpace(accountID)
	}
	if _, err := a.store.UpsertGame(game); err != nil {
		return nil, err
	}
	a.queueRemoteCatalogSync("backup record update")
	a.emitStateUpdated()
	backup.StorageAccountID = record.AccountID
	backup.ID = core.BackupRecordID(record)
	backup.ObjectKey = record.ObjectKey
	backup.SourceDeviceID = record.SourceDeviceID
	backup.Name = record.Name
	backup.Status = record.Status
	backup.LastError = record.LastError
	backup.PendingDelete = record.Status == core.BackupStatusPendingDelete
	backup.LocalExists = true
	backup.CloudExists = record.Status == core.BackupStatusReady
	return &backup, nil
}

func (a *App) queueBackupUploadForGame(game core.Game, backup core.Backup) (*core.Backup, error) {
	latest, err := findManagedGame(a.store.Snapshot(), game.ID)
	if err != nil {
		return nil, err
	}
	game = latest
	if strings.TrimSpace(backup.SourceDeviceID) == "" {
		backup.SourceDeviceID = strings.TrimSpace(a.store.Snapshot().Device.ID)
	}
	account, err := a.selectBackupStorageAccount(a.ctx, game, backup.Type, backup.Size)
	if err != nil {
		return a.persistBackupRecord(game, backup, "", core.BackupStatusUploadFailed, err.Error())
	}
	savedBackup, persistErr := a.persistBackupRecord(game, backup, account.ID, core.BackupStatusPendingUpload, "")
	if persistErr != nil {
		return nil, persistErr
	}
	a.startBackupUploadWorker()
	a.enqueueBackupUpload(queuedBackupUpload{
		GameID:    game.ID,
		BackupID:  savedBackup.ID,
		AccountID: account.ID,
	})
	return savedBackup, nil
}

func findPrimaryAccount(state core.AppState) (core.StorageAccount, error) {
	for _, account := range state.Accounts {
		if account.IsPrimary && hasUsableObjectAccount(account) && !accountRetiredByTombstone(state, account) {
			return account, nil
		}
	}
	for _, account := range state.Accounts {
		if hasUsableObjectAccount(account) && !accountRetiredByTombstone(state, account) {
			return account, nil
		}
	}
	return core.StorageAccount{}, errors.New(msgPrimaryAccountNotConfigured)
}

func accountRetiredByTombstone(state core.AppState, account core.StorageAccount) bool {
	deletedAt, deleted := state.Tombstones.Accounts[strings.TrimSpace(account.ID)]
	return deleted && !deletedAt.IsZero() && !account.CatalogUpdatedAt.After(deletedAt)
}

func findGame(state core.AppState, gameID string) (core.Game, error) {
	for _, game := range state.Games {
		if game.ID == gameID {
			return game, nil
		}
	}
	return core.Game{}, errors.New(msgGameNotFound)
}

func (a *App) getGatewayForGame(ctx context.Context, gameID string) (*core.StorageGateway, error) {
	state := a.store.Snapshot()
	game, storageAccount, err := findGameAndAccount(state, gameID)
	if err != nil {
		return nil, err
	}
	if err := requireManagedGame(game); err != nil {
		return nil, err
	}
	primaryAccount, err := findPrimaryAccount(state)
	if err != nil {
		return nil, err
	}
	return newSplitStorageGateway(ctx, primaryAccount, storageAccount)
}

func (a *App) LaunchAndMonitorGame(gameID string) error {
	if err := a.ensureReady(); err != nil {
		return err
	}
	unlock := a.lockGameSync(gameID)
	state := a.store.Snapshot()
	game, err := findManagedGame(state, gameID)
	if err != nil {
		unlock()
		return err
	}
	if a.isGameRunning(gameID) {
		unlock()
		return nil
	}

	pm := core.NewProcessMonitor()
	a.markGameRunning(gameID, true)
	unlock()

	onStart := func(pid int32) {
		a.emitRuntimeEvent("game:started", gameID)
	}

	onEnd := func(duration time.Duration) {
		a.finishDesktopSession(gameID, duration)
	}

	// 60 秒内未识别到游戏进程：不记时长、不做会话结束自动备份，只通知前端
	onMiss := func() {
		a.markGameRunning(gameID, false)
		wailsruntime.LogWarningf(a.ctx, "game %s process not identified within monitor window; skip session-end backup and playtime", gameID)
		a.emitRuntimeEvent("game:monitor_timeout", map[string]string{"gameId": gameID})
	}

	if err := pm.LaunchAndMonitor(a.syncContext(), game, onStart, onEnd, onMiss); err != nil {
		a.markGameRunning(gameID, false)
		return err
	}
	return nil
}

func (a *App) GetGameBackups(gameID string) (core.BackupListResult, error) {
	if err := a.ensureReady(); err != nil {
		return core.BackupListResult{}, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return core.BackupListResult{}, err
	}
	defer finish()
	game, err := findManagedGame(a.store.Snapshot(), gameID)
	if err != nil {
		return core.BackupListResult{}, err
	}
	gateways, gatewayErr := a.getBackupGateways(a.ctx, game)
	bm := core.NewBackupManager(a.engine)
	result, err := bm.GetBackups(a.ctx, game, a.store.DataDir(), gateways)
	if err != nil {
		return core.BackupListResult{}, err
	}
	if gatewayErr != nil {
		result.Partial = true
		if result.Message == "" {
			result.Message = "部分备份存储读取失败，列表可能不完整"
		}
		if len(result.FailedAccounts) == 0 {
			for _, account := range referencedBackupAccounts(a.store.Snapshot(), game) {
				result.FailedAccounts = append(result.FailedAccounts, account.ID)
			}
		}
		hasUsableGateway := false
		for _, gateway := range gateways {
			if gateway != nil && gateway.Objects != nil {
				hasUsableGateway = true
				break
			}
		}
		if len(result.Backups) == 0 && !hasUsableGateway {
			return result, gatewayErr
		}
	}
	if result.Partial && result.Message == "" {
		result.Message = "部分备份存储读取失败，列表可能不完整"
	}
	return result, nil
}

func (a *App) CreateGameBackup(gameID string, backupType string, name string) (*core.Backup, error) {
	if err := a.ensureReady(); err != nil {
		return nil, err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return nil, err
	}
	defer finish()
	state := a.store.Snapshot()
	game, err := findManagedGame(state, gameID)
	if err != nil {
		return nil, err
	}
	bm := core.NewBackupManager(a.engine)
	unlock := a.lockGameSync(gameID)
	defer unlock()
	latest, latestErr := findManagedGame(a.store.Snapshot(), gameID)
	if latestErr != nil {
		return nil, latestErr
	}
	game = latest
	backup, err := bm.CreateBackup(a.ctx, game, backupType, name, state.Device.ID, a.store.DataDir(), nil)
	if err != nil {
		return nil, err
	}
	return a.queueBackupUploadForGame(game, *backup)
}

func (a *App) RestoreGameBackup(gameID string, backupID string) error {
	if err := a.ensureReady(); err != nil {
		return err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return err
	}
	defer finish()
	state := a.store.Snapshot()
	game, err := findManagedGame(state, gameID)
	if err != nil {
		return err
	}
	record, _, ok := findBackupRecord(game, backupID)
	if !ok {
		return fmt.Errorf("backup %s not found", backupID)
	}
	record = normalizeBackupRecord(record)
	gateways, gatewayErr := a.getBackupGateways(a.ctx, game)
	if gatewayErr != nil {
		if localPath := core.ExistingBackupLocalPathForRecord(a.store.DataDir(), game.ID, record); strings.TrimSpace(localPath) != "" {
			if _, statErr := os.Stat(localPath); statErr != nil {
				routedAccountID := strings.TrimSpace(record.AccountID)
				if routedAccountID == "" || gateways[routedAccountID] == nil || gateways[routedAccountID].Objects == nil {
					return gatewayErr
				}
			}
		}
	}
	// 覆盖存档目录期间与同步互斥（M7）
	unlock := a.lockGameSync(gameID)
	defer unlock()
	game, err = findManagedGame(a.store.Snapshot(), gameID)
	if err != nil {
		return err
	}
	record, _, ok = findBackupRecord(game, backupID)
	if !ok {
		return fmt.Errorf("backup %s not found", backupID)
	}
	record = normalizeBackupRecord(record)
	bm := core.NewBackupManager(a.engine)
	if err := bm.RestoreBackup(a.ctx, game, backupID, a.store.DataDir(), gateways); err != nil {
		return err
	}
	game.LaunchRestoreOverride = &core.LaunchRestoreOverride{
		Filename:       record.Filename,
		BackupType:     record.Type,
		SourceDeviceID: state.Device.ID,
		RestoredAt:     time.Now(),
		Active:         true,
	}
	if _, err := a.store.UpsertGame(game); err != nil {
		return err
	}
	a.queueRemoteCatalogSync("backup restore override")
	a.emitStateUpdated()
	return nil
}

// CleanupUnavailableGameBackup removes only a stale backup registry entry.
// It deliberately performs a fresh availability check and never deletes a
// local file or a remote object.
func (a *App) CleanupUnavailableGameBackup(gameID string, backupID string) error {
	if err := a.ensureReady(); err != nil {
		return err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return err
	}
	defer finish()
	unlock := a.lockGameSync(gameID)
	defer unlock()

	game, err := findManagedGame(a.store.Snapshot(), gameID)
	if err != nil {
		return err
	}
	record, _, ok := findBackupRecord(game, backupID)
	if !ok || record.DeletedAt != nil {
		return fmt.Errorf("backup %s not found", backupID)
	}

	ctx := a.syncContext()
	gateways, gatewayErr := a.getBackupGateways(ctx, game)
	result, err := core.NewBackupManager(a.engine).GetBackups(ctx, game, a.store.DataDir(), gateways)
	if err != nil {
		return err
	}
	availability := core.BackupAvailabilityUnknown
	for _, backup := range result.Backups {
		if backup.ID == backupID {
			availability = backup.Availability
			break
		}
	}
	switch availability {
	case core.BackupAvailabilityAvailable:
		return errors.New("备份文件仍然存在，无法仅清理记录")
	}
	if gatewayErr != nil {
		routedAccountID := strings.TrimSpace(record.AccountID)
		if routedAccountID == "" {
			return fmt.Errorf("云端状态未知，无法安全清理备份记录: %w", gatewayErr)
		}
	}
	targetFailed := false
	for _, accountID := range result.FailedAccounts {
		if strings.TrimSpace(accountID) == strings.TrimSpace(record.AccountID) {
			targetFailed = true
			break
		}
	}
	if availability != core.BackupAvailabilityUnavailable || targetFailed || (strings.TrimSpace(record.AccountID) == "" && result.Partial) {
		return errors.New("云端状态未知，无法安全清理备份记录")
	}
	return a.finalizeBackupDeletion(game, normalizeBackupRecord(record))
}

func (a *App) DeleteGameBackup(gameID string, backupID string) error {
	if err := a.ensureReady(); err != nil {
		return err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return err
	}
	defer finish()
	unlock := a.lockGameSync(gameID)
	defer unlock()
	game, err := findManagedGame(a.store.Snapshot(), gameID)
	if err != nil {
		return err
	}
	record, _, ok := findBackupRecord(game, backupID)
	if !ok {
		return nil
	}
	record = normalizeBackupRecord(record)
	if record.Status == core.BackupStatusPendingDelete {
		return nil
	}
	if record.DeletedAt == nil {
		now := time.Now().UTC()
		record.DeletedAt = &now
	}
	record.Status = core.BackupStatusPendingDelete
	record.PendingDelete = true
	record.LastError = ""
	record.LastDeleteError = ""
	record.DeleteRetryAt = nil
	record.RetryCount = 0
	record.NextRetryAt = nil
	upsertBackupRecord(&game, record)
	if _, err := a.store.UpsertGame(game); err != nil {
		return err
	}
	a.queueRemoteCatalogSync("backup delete queued")
	a.emitStateUpdated()
	a.startBackupDeleteWorker()
	a.enqueueBackupDelete(queuedBackupDelete{GameID: gameID, BackupID: backupID})
	return nil
}

// ExportAppBackup exports the local app state as a JSON backup file.
func (a *App) ExportAppBackup() error {
	if err := a.ensureReady(); err != nil {
		return err
	}

	data, err := a.store.ExportState()
	if err != nil {
		return fmt.Errorf(msgExportAppBackupFailed, err)
	}

	savePath, err := wailsruntime.SaveFileDialog(a.ctx, wailsruntime.SaveDialogOptions{
		Title:           titleChooseBackupSavePath,
		DefaultFilename: "gamesync_backup.json",
		Filters: []wailsruntime.FileFilter{
			{DisplayName: labelJSONBackupFile, Pattern: "*.json"},
		},
	})
	if err != nil || savePath == "" {
		return nil
	}

	if err := os.WriteFile(savePath, data, 0o644); err != nil {
		return fmt.Errorf(msgWriteBackupFileFailed, err)
	}

	return nil
}

func (a *App) ImportAppBackup() error {
	if err := a.ensureReady(); err != nil {
		return err
	}
	finish, err := a.beginRemoteOperation()
	if err != nil {
		return err
	}
	defer finish()

	filePath, err := wailsruntime.OpenFileDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title: titleChooseBackupFile,
		Filters: []wailsruntime.FileFilter{
			{DisplayName: labelJSONBackupFile, Pattern: "*.json"},
		},
	})
	if err != nil || filePath == "" {
		return nil
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf(msgReadBackupFileFailed, err)
	}

	if err := a.store.ImportState(data); err != nil {
		return err
	}
	a.resetBackgroundSyncScheduler()
	a.queueRemoteCatalogSync("import backup")
	a.emitStateUpdated()

	return nil
}

// IsFirstLaunch reports whether the app has no games and no accounts yet.
func (a *App) IsFirstLaunch() bool {
	if a.store == nil {
		return true
	}
	return a.store.IsFirstLaunch()
}
