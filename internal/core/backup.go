package core

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

type BackupManager struct {
	Engine   *Engine
	statFile func(string) (os.FileInfo, error)
}

func BackupObjectKey(gameID, deviceID, filename string) string {
	gameID = strings.TrimSpace(gameID)
	deviceID = strings.TrimSpace(deviceID)
	filename = strings.TrimSpace(filename)
	if deviceID == "" {
		return fmt.Sprintf("backups/%s/%s", gameID, filename)
	}
	return fmt.Sprintf("backups/%s/%s/%s", gameID, deviceID, filename)
}

func BackupObjectKeyForRecord(gameID string, record BackupRecord) string {
	if key := strings.TrimSpace(record.ObjectKey); key != "" {
		return key
	}
	return BackupObjectKey(gameID, record.SourceDeviceID, record.Filename)
}

func NewBackupManager(engine *Engine) *BackupManager {
	return &BackupManager{Engine: engine, statFile: os.Stat}
}

func (bm *BackupManager) EnsureLocalBackupDir(dataDir string, gameID string) string {
	dir, err := SafeLocalChildPath(filepath.Join(dataDir, "backups"), gameID)
	if err != nil {
		return ""
	}
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

func BackupLocalPathForRecord(dataDir string, gameID string, record BackupRecord) string {
	path, err := safeBackupLocalPathForRecord(dataDir, gameID, record)
	if err != nil {
		return ""
	}
	return path
}

func safeBackupLocalPathForRecord(dataDir string, gameID string, record BackupRecord) (string, error) {
	gameID, err := SafeLocalPathSegment(gameID, "game ID")
	if err != nil {
		return "", err
	}
	filename, err := safeBackupFilename(record.Filename)
	if err != nil {
		return "", err
	}
	segments := []string{gameID}
	if strings.TrimSpace(record.SourceDeviceID) != "" {
		deviceID, err := SafeLocalPathSegment(record.SourceDeviceID, "source device ID")
		if err != nil {
			return "", err
		}
		segments = append(segments, deviceID)
	}
	segments = append(segments, filename)
	return SafeLocalChildPath(filepath.Join(dataDir, "backups"), segments...)
}

func existingBackupLocalPath(dataDir string, gameID string, record BackupRecord, allowLegacyFallback bool) string {
	preferred, err := safeBackupLocalPathForRecord(dataDir, gameID, record)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(preferred); err == nil {
		return preferred
	}
	legacyRecord := record
	legacyRecord.SourceDeviceID = ""
	legacy, err := safeBackupLocalPathForRecord(dataDir, gameID, legacyRecord)
	if err != nil {
		return ""
	}
	if allowLegacyFallback && preferred != legacy {
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
	}
	return preferred
}

func inspectExistingBackupLocalFile(statFile func(string) (os.FileInfo, error), dataDir string, gameID string, record BackupRecord, allowLegacyFallback bool) (os.FileInfo, bool, error) {
	if statFile == nil {
		statFile = os.Stat
	}
	preferred, pathErr := safeBackupLocalPathForRecord(dataDir, gameID, record)
	if pathErr != nil {
		return nil, false, pathErr
	}
	info, err := statFile(preferred)
	if err == nil {
		if info.IsDir() {
			return nil, false, fmt.Errorf("backup path is a directory: %s", preferred)
		}
		return info, true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("stat local backup: %w", err)
	}

	legacyRecord := record
	legacyRecord.SourceDeviceID = ""
	legacy, pathErr := safeBackupLocalPathForRecord(dataDir, gameID, legacyRecord)
	if pathErr != nil {
		return nil, false, pathErr
	}
	if !allowLegacyFallback || preferred == legacy {
		return nil, false, nil
	}
	info, err = statFile(legacy)
	if err == nil {
		if info.IsDir() {
			return nil, false, fmt.Errorf("backup path is a directory: %s", legacy)
		}
		return info, true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, fmt.Errorf("stat legacy local backup: %w", err)
}

func ExistingBackupLocalPathForRecord(dataDir string, gameID string, record BackupRecord) string {
	return existingBackupLocalPath(dataDir, gameID, record, true)
}

type zipArchiveWriter interface {
	CreateHeader(*zip.FileHeader) (io.Writer, error)
	Close() error
}

type zipTargetFile interface {
	io.Writer
	Sync() error
	Close() error
}

type zipDirectoryOperations struct {
	createTarget func(string) (zipTargetFile, error)
	newArchive   func(io.Writer) zipArchiveWriter
	stat         func(string) (os.FileInfo, error)
	walk         func(string, filepath.WalkFunc) error
	rel          func(string, string) (string, error)
	openSource   func(string) (io.ReadCloser, error)
	remove       func(string) error
}

func defaultZipDirectoryOperations() zipDirectoryOperations {
	return zipDirectoryOperations{
		createTarget: func(path string) (zipTargetFile, error) { return os.Create(path) },
		newArchive:   func(writer io.Writer) zipArchiveWriter { return zip.NewWriter(writer) },
		stat:         os.Stat,
		walk:         filepath.Walk,
		rel:          filepath.Rel,
		openSource:   func(path string) (io.ReadCloser, error) { return os.Open(path) },
		remove:       os.Remove,
	}
}

func zipDirectory(source string, target string) error {
	return zipDirectoryWithOperations(source, target, defaultZipDirectoryOperations())
}

func zipDirectoryWithOperations(source string, target string, operations zipDirectoryOperations) (resultErr error) {
	info, err := operations.stat(source)
	if err != nil {
		return err
	}
	zipFile, err := operations.createTarget(target)
	if err != nil {
		return err
	}
	archive := operations.newArchive(zipFile)
	removeIncomplete := true
	defer func() {
		if removeIncomplete {
			if removeErr := operations.remove(target); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				resultErr = errors.Join(resultErr, fmt.Errorf("remove incomplete backup archive: %w", removeErr))
			}
		}
	}()

	var baseDir string
	if info.IsDir() {
		baseDir = filepath.Base(source)
	}

	walkErr := operations.walk(source, func(path string, fileInfo os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == source && fileInfo.IsDir() {
			return nil
		}

		header, err := zip.FileInfoHeader(fileInfo)
		if err != nil {
			return err
		}
		if baseDir != "" {
			rel, err := operations.rel(source, path)
			if err != nil {
				return fmt.Errorf("resolve backup archive path: %w", err)
			}
			header.Name = filepath.ToSlash(rel)
		}
		if isInternalSyncPath(header.Name) {
			if fileInfo.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if fileInfo.IsDir() {
			header.Name += "/"
		} else {
			header.Method = zip.Deflate
		}

		writer, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		if fileInfo.IsDir() {
			return nil
		}

		file, err := operations.openSource(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(writer, file)
		closeErr := file.Close()
		if closeErr != nil {
			closeErr = fmt.Errorf("close backup source file %s: %w", path, closeErr)
		}
		return errors.Join(copyErr, closeErr)
	})
	archiveCloseErr := archive.Close()
	if archiveCloseErr != nil {
		archiveCloseErr = fmt.Errorf("close backup archive: %w", archiveCloseErr)
	}
	fileSyncErr := zipFile.Sync()
	if fileSyncErr != nil {
		fileSyncErr = fmt.Errorf("sync backup archive file: %w", fileSyncErr)
	}
	fileCloseErr := zipFile.Close()
	if fileCloseErr != nil {
		fileCloseErr = fmt.Errorf("close backup archive file: %w", fileCloseErr)
	}
	if err := errors.Join(walkErr, archiveCloseErr, fileSyncErr, fileCloseErr); err != nil {
		return err
	}
	removeIncomplete = false
	return nil
}

func backupFilenameTimestamp(value time.Time) string {
	return strings.ReplaceAll(value.UTC().Format("20060102_150405.000000000"), ".", "_")
}

func (bm *BackupManager) CreateBackup(ctx context.Context, game Game, backupType string, name string, sourceDeviceID string, dataDir string, gateway *StorageGateway) (*Backup, error) {
	if strings.TrimSpace(game.SavePath) == "" {
		return nil, fmt.Errorf("save path is empty")
	}
	if _, err := RecoverInterruptedSaveChanges(game.SavePath); err != nil {
		return nil, err
	}

	timestamp := backupFilenameTimestamp(time.Now())
	nonce := NewID()
	filename := fmt.Sprintf("backup_manual_%s_%s.zip", timestamp, nonce)
	if strings.EqualFold(strings.TrimSpace(backupType), "auto") {
		filename = fmt.Sprintf("backup_auto_%s_%s.zip", timestamp, nonce)
		backupType = "auto"
	} else {
		backupType = "manual"
	}

	record := BackupRecord{Filename: filename, SourceDeviceID: strings.TrimSpace(sourceDeviceID)}
	targetLocalPath, err := safeBackupLocalPathForRecord(dataDir, game.ID, record)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(targetLocalPath), 0o755); err != nil {
		return nil, fmt.Errorf("create local backup directory: %w", err)
	}
	if err := zipDirectory(game.SavePath, targetLocalPath); err != nil {
		return nil, fmt.Errorf("create backup archive: %w", err)
	}

	info, err := os.Stat(targetLocalPath)
	if err != nil {
		return nil, err
	}

	// 旧的 backup_auto_*.zip 不在此处清理：上传成功前删除旧档会在上传失败时
	// 造成本地/云端都没有可用自动备份（M9），清理移到上传成功回调中执行。

	backup := &Backup{
		GameID:         game.ID,
		Type:           backupType,
		Name:           name,
		Filename:       filename,
		Size:           info.Size(),
		CreatedAt:      time.Now(),
		SourceDeviceID: strings.TrimSpace(sourceDeviceID),
		LocalExists:    true,
		Availability:   BackupAvailabilityAvailable,
		Status:         BackupStatusReady,
	}
	backupHash, err := sha256File(targetLocalPath)
	if err != nil {
		return nil, fmt.Errorf("hash backup archive: %w", err)
	}
	backup.SHA256 = backupHash
	backupRecord := BackupRecord{Filename: filename, SourceDeviceID: backup.SourceDeviceID}
	backup.ID = BackupRecordID(backupRecord)
	backup.ObjectKey = BackupObjectKeyForRecord(game.ID, backupRecord)
	manifest, manifestErr := BuildLocalManifest(game.SavePath, game.Sync.IncludePatterns, game.Sync.ExcludePatterns)
	if manifestErr == nil {
		backup.SourceManifestHash = manifest.Hash
		backup.SourceManifestGeneratedAt = manifest.GeneratedAt
	}

	if gateway != nil && gateway.Objects != nil {
		remoteKey := backup.ObjectKey
		if err := gateway.Objects.PutObjectFromFile(ctx, remoteKey, targetLocalPath); err != nil {
			return nil, fmt.Errorf("upload backup to cloud: %w", err)
		}
		backup.CloudExists = true
	}

	return backup, nil
}

func backupRecordForID(backupID string, registry []BackupRecord) (BackupRecord, bool) {
	backupID = strings.TrimSpace(backupID)
	if backupID == "" {
		return BackupRecord{}, false
	}
	for _, record := range registry {
		if record.DeletedAt == nil && BackupRecordID(record) == backupID {
			return record, true
		}
	}
	return BackupRecord{}, false
}

func applyBackupRecord(backup *Backup, record BackupRecord) {
	if backup == nil {
		return
	}
	if strings.TrimSpace(record.Type) != "" {
		backup.Type = record.Type
	}
	if strings.TrimSpace(record.Name) != "" {
		backup.Name = record.Name
	}
	if strings.TrimSpace(record.AccountID) != "" {
		backup.StorageAccountID = record.AccountID
	}
	backup.ObjectKey = strings.TrimSpace(record.ObjectKey)
	if !record.CreatedAt.IsZero() {
		backup.CreatedAt = record.CreatedAt
	}
	backup.SourceDeviceID = strings.TrimSpace(record.SourceDeviceID)
	backup.SHA256 = strings.TrimSpace(record.SHA256)
	backup.SourceManifestHash = strings.TrimSpace(record.SourceManifestHash)
	if !record.SourceManifestGeneratedAt.IsZero() {
		backup.SourceManifestGeneratedAt = record.SourceManifestGeneratedAt
	}
	backup.Status = strings.TrimSpace(record.Status)
	if backup.Status == "" {
		if record.PendingDelete {
			backup.Status = BackupStatusPendingDelete
		} else {
			backup.Status = BackupStatusReady
		}
	}
	backup.PendingDelete = record.PendingDelete
	backup.LastError = strings.TrimSpace(record.LastError)
	backup.LastDeleteError = strings.TrimSpace(record.LastDeleteError)
}

func normalizedBackupDisplayName(record BackupRecord) string {
	if strings.TrimSpace(record.Name) != "" {
		return strings.TrimSpace(record.Name)
	}
	backupType := strings.TrimSpace(record.Type)
	if backupType == "" {
		backupType = backupTypeFromFilename(record.Filename)
	}
	if strings.EqualFold(backupType, "auto") {
		return "自动游戏存档"
	}
	return "手动存档"
}

func normalizeBackupRecordStatus(record BackupRecord) BackupRecord {
	record.AccountID = strings.TrimSpace(record.AccountID)
	record.ObjectKey = strings.TrimSpace(record.ObjectKey)
	record.Type = strings.TrimSpace(record.Type)
	record.Name = strings.TrimSpace(record.Name)
	record.SHA256 = strings.TrimSpace(record.SHA256)
	record.SourceDeviceID = strings.TrimSpace(record.SourceDeviceID)
	record.SourceManifestHash = strings.TrimSpace(record.SourceManifestHash)
	record.Status = strings.TrimSpace(record.Status)
	record.LastError = strings.TrimSpace(record.LastError)
	record.LastDeleteError = strings.TrimSpace(record.LastDeleteError)
	if record.NextRetryAt == nil && record.Status == BackupStatusDeleteFailed {
		record.NextRetryAt = record.DeleteRetryAt
	}
	if record.Type == "" {
		record.Type = backupTypeFromFilename(record.Filename)
	}
	if record.Status == "" {
		if record.PendingDelete {
			record.Status = BackupStatusPendingDelete
		} else {
			record.Status = BackupStatusReady
		}
	}
	record.PendingDelete = record.Status == BackupStatusPendingDelete
	if record.Status != BackupStatusDeleteFailed {
		record.LastDeleteError = ""
		record.DeleteRetryAt = nil
	}
	if record.Status != BackupStatusUploadFailed && record.Status != BackupStatusDeleteFailed {
		record.LastError = ""
		record.NextRetryAt = nil
		if record.Status == BackupStatusReady {
			record.RetryCount = 0
		}
	}
	return record
}

func (bm *BackupManager) listRemoteBackupFiles(ctx context.Context, gameID string, accountID string, gateway *StorageGateway) (map[string]Backup, bool, error) {
	if gateway == nil || gateway.Objects == nil {
		return nil, false, nil
	}
	lister, ok := gateway.Objects.(ObjectLister)
	if !ok {
		return nil, false, nil
	}
	prefix := fmt.Sprintf("backups/%s/", gameID)
	objects, err := lister.ListObjects(ctx, prefix)
	if err != nil {
		return nil, false, err
	}
	backups := make(map[string]Backup)
	{
		for _, obj := range objects {
			filename := strings.TrimSpace(filepath.Base(obj.Key))
			backups[obj.Key] = Backup{
				ID:               NewID(),
				GameID:           gameID,
				Filename:         filename,
				Size:             obj.Size,
				StorageAccountID: accountID,
				ObjectKey:        obj.Key,
				CreatedAt:        obj.LastModified,
				CloudExists:      true,
				Availability:     BackupAvailabilityAvailable,
				Status:           BackupStatusReady,
			}
		}
	}
	return backups, true, nil
}

func (bm *BackupManager) GetBackups(ctx context.Context, game Game, dataDir string, gateways map[string]*StorageGateway) (BackupListResult, error) {
	if bm.EnsureLocalBackupDir(dataDir, game.ID) == "" {
		return BackupListResult{}, fmt.Errorf("unsafe game ID: %q", game.ID)
	}
	filenameCounts := make(map[string]int)
	for _, record := range game.BackupRegistry {
		if record.DeletedAt == nil {
			filenameCounts[strings.TrimSpace(record.Filename)]++
		}
	}

	failedAccounts := make([]string, 0)
	failedAccountSet := make(map[string]struct{})
	addFailedAccount := func(accountID string) {
		accountID = strings.TrimSpace(accountID)
		if accountID == "" {
			return
		}
		if _, exists := failedAccountSet[accountID]; exists {
			return
		}
		failedAccountSet[accountID] = struct{}{}
		failedAccounts = append(failedAccounts, accountID)
	}
	remoteBackups := make(map[string]map[string]Backup)
	for accountID, gateway := range gateways {
		accountBackups, complete, err := bm.listRemoteBackupFiles(ctx, game.ID, accountID, gateway)
		if err != nil || !complete {
			addFailedAccount(accountID)
			continue
		}
		remoteBackups[accountID] = accountBackups
	}

	backups := make([]Backup, 0, len(game.BackupRegistry))
	localInspectionIncomplete := false
	for _, rawRecord := range game.BackupRegistry {
		record := normalizeBackupRecordStatus(rawRecord)
		if strings.TrimSpace(record.Filename) == "" || record.DeletedAt != nil {
			continue
		}
		backup := Backup{
			ID:                        BackupRecordID(record),
			GameID:                    game.ID,
			Type:                      record.Type,
			Name:                      normalizedBackupDisplayName(record),
			Filename:                  record.Filename,
			ObjectKey:                 BackupObjectKeyForRecord(game.ID, record),
			StorageAccountID:          record.AccountID,
			CreatedAt:                 record.CreatedAt,
			SourceDeviceID:            record.SourceDeviceID,
			SourceManifestHash:        record.SourceManifestHash,
			SourceManifestGeneratedAt: record.SourceManifestGeneratedAt,
			SHA256:                    record.SHA256,
			Status:                    record.Status,
			PendingDelete:             record.PendingDelete,
			LastError:                 record.LastError,
			LastDeleteError:           record.LastDeleteError,
			Availability:              BackupAvailabilityUnknown,
		}
		localInfo, localExists, localErr := inspectExistingBackupLocalFile(bm.statFile, dataDir, game.ID, record, filenameCounts[record.Filename] == 1)
		localComplete := localErr == nil
		if localErr != nil {
			localInspectionIncomplete = true
		}
		if localExists {
			backup.LocalExists = true
			backup.Availability = BackupAvailabilityAvailable
			backup.Size = localInfo.Size()
			if backup.CreatedAt.IsZero() {
				backup.CreatedAt = localInfo.ModTime()
			}
		}
		if accountID := strings.TrimSpace(backup.StorageAccountID); accountID != "" {
			if accountBackups, ok := remoteBackups[accountID]; ok {
				if remoteBackup, ok := accountBackups[backup.ObjectKey]; ok {
					backup.CloudExists = true
					backup.Availability = BackupAvailabilityAvailable
					if backup.Size == 0 {
						backup.Size = remoteBackup.Size
					}
					if backup.CreatedAt.IsZero() {
						backup.CreatedAt = remoteBackup.CreatedAt
					}
				} else if !backup.LocalExists && localComplete {
					backup.Availability = BackupAvailabilityUnavailable
				}
			} else {
				addFailedAccount(accountID)
			}
		} else {
			remoteComplete := len(gateways) > 0 && len(remoteBackups) == len(gateways)
			for _, accountBackups := range remoteBackups {
				if remoteBackup, ok := accountBackups[backup.ObjectKey]; ok {
					backup.CloudExists = true
					backup.Availability = BackupAvailabilityAvailable
					if backup.Size == 0 {
						backup.Size = remoteBackup.Size
					}
					if backup.CreatedAt.IsZero() {
						backup.CreatedAt = remoteBackup.CreatedAt
					}
					break
				}
			}
			if !backup.LocalExists && !backup.CloudExists && localComplete && remoteComplete {
				backup.Availability = BackupAvailabilityUnavailable
			}
		}
		backups = append(backups, backup)
	}

	sort.Slice(backups, func(i, j int) bool {
		return backups[i].CreatedAt.After(backups[j].CreatedAt)
	})
	sort.Strings(failedAccounts)

	message := ""
	if localInspectionIncomplete && len(failedAccounts) > 0 {
		message = "部分本地或云端备份状态读取失败，列表可能不完整"
	} else if localInspectionIncomplete {
		message = "部分本地备份状态读取失败，列表可能不完整"
	}
	return BackupListResult{
		Backups:        backups,
		Partial:        localInspectionIncomplete || len(failedAccounts) > 0,
		Message:        message,
		FailedAccounts: failedAccounts,
	}, nil
}

func (bm *BackupManager) RestoreBackup(ctx context.Context, game Game, backupID string, dataDir string, gateways map[string]*StorageGateway) error {
	record, ok := backupRecordForID(backupID, game.BackupRegistry)
	if !ok {
		return fmt.Errorf("backup %s not found", backupID)
	}
	filename := record.Filename
	filename, err := safeBackupFilename(filename)
	if err != nil {
		return err
	}
	matchingFilenames := 0
	for _, candidate := range game.BackupRegistry {
		if candidate.DeletedAt == nil && strings.TrimSpace(candidate.Filename) == filename {
			matchingFilenames++
		}
	}
	localPath := existingBackupLocalPath(dataDir, game.ID, record, matchingFilenames == 1)
	expectedSHA256 := strings.TrimSpace(record.SHA256)

	needsDownload := false
	localExists := false
	if _, err := os.Stat(localPath); errors.Is(err, os.ErrNotExist) {
		needsDownload = true
	} else if err != nil {
		return fmt.Errorf("stat local backup: %w", err)
	} else if expectedSHA256 != "" {
		localExists = true
		actualSHA256, hashErr := sha256File(localPath)
		needsDownload = hashErr != nil || !strings.EqualFold(actualSHA256, expectedSHA256)
	} else {
		localExists = true
	}

	if needsDownload {
		remoteKey := BackupObjectKeyForRecord(game.ID, record)
		if len(gateways) == 0 {
			if localExists {
				return verifyBackupArchive(localPath, expectedSHA256)
			}
			return fmt.Errorf("backup not found locally and no cloud storage is available")
		}

		targetPath, err := safeBackupLocalPathForRecord(dataDir, game.ID, record)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return fmt.Errorf("create local backup directory: %w", err)
		}
		tempFile, err := os.CreateTemp(filepath.Dir(targetPath), ".backup-download-*.zip")
		if err != nil {
			return fmt.Errorf("create backup download file: %w", err)
		}
		tempPath := tempFile.Name()
		_ = tempFile.Close()
		defer os.Remove(tempPath)

		gateway, err := backupGatewayForRecord(record, gateways)
		if err != nil {
			return err
		}
		if err := gateway.Objects.DownloadObjectToFile(ctx, remoteKey, tempPath); err != nil {
			return fmt.Errorf("download backup from cloud: %w", err)
		}
		if err := verifyBackupArchive(tempPath, expectedSHA256); err != nil {
			return err
		}
		if err := replaceBackupCacheAtomic(tempPath, targetPath); err != nil {
			return fmt.Errorf("cache downloaded backup: %w", err)
		}
		localPath = targetPath
	}

	if err := verifyBackupArchive(localPath, expectedSHA256); err != nil {
		return err
	}
	return restoreBackupArchiveAtomic(localPath, game.SavePath)
}

func replaceBackupCacheAtomic(tempPath string, targetPath string) error {
	rollbackPath := targetPath + ".rollback"
	if err := os.Remove(rollbackPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale backup cache rollback: %w", err)
	}

	hadTarget := false
	if info, err := os.Stat(targetPath); err == nil {
		if info.IsDir() {
			return fmt.Errorf("backup cache path is a directory: %s", targetPath)
		}
		hadTarget = true
		if err := os.Rename(targetPath, rollbackPath); err != nil {
			return fmt.Errorf("stage existing backup cache: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat existing backup cache: %w", err)
	}

	if err := os.Rename(tempPath, targetPath); err != nil {
		if hadTarget {
			if rollbackErr := os.Rename(rollbackPath, targetPath); rollbackErr != nil {
				return fmt.Errorf("install backup cache: %w (rollback failed: %v)", err, rollbackErr)
			}
		}
		return fmt.Errorf("install backup cache: %w", err)
	}
	if hadTarget {
		if err := os.Remove(rollbackPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove backup cache rollback: %w", err)
		}
	}
	return nil
}

func safeBackupFilename(filename string) (string, error) {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return "", errors.New("backup filename is empty")
	}
	if filename != filepath.Base(filename) || strings.ContainsAny(filename, `/\:`) || !strings.HasSuffix(strings.ToLower(filename), ".zip") {
		return "", fmt.Errorf("unsafe backup filename: %s", filename)
	}
	return filename, nil
}

func safeBackupPathSegment(value string, label string, allowEmpty bool) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" && allowEmpty {
		return "", nil
	}
	if value == "" || value != filepath.Base(value) || strings.ContainsAny(value, `/\:`) || value == "." || value == ".." {
		return "", fmt.Errorf("unsafe %s: %s", label, value)
	}
	return value, nil
}

func safeBackupDeletionPaths(dataDir string, gameID string, record BackupRecord, allowLegacyFallback bool) (string, string, error) {
	gameID, err := safeBackupPathSegment(gameID, "game id", false)
	if err != nil {
		return "", "", err
	}
	filename, err := safeBackupFilename(record.Filename)
	if err != nil {
		return "", "", err
	}
	deviceID, err := safeBackupPathSegment(record.SourceDeviceID, "source device id", true)
	if err != nil {
		return "", "", err
	}
	record.Filename = filename
	record.SourceDeviceID = deviceID

	remoteKey := strings.TrimSpace(record.ObjectKey)
	canonicalKey := BackupObjectKey(gameID, deviceID, filename)
	legacyKey := BackupObjectKey(gameID, "", filename)
	if remoteKey == "" {
		remoteKey = canonicalKey
	}
	if remoteKey != canonicalKey && remoteKey != legacyKey {
		return "", "", fmt.Errorf("unsafe backup object key: %s", remoteKey)
	}

	localPath := existingBackupLocalPath(dataDir, gameID, record, allowLegacyFallback)
	if localPath == "" {
		return "", "", errors.New("resolve safe backup path")
	}
	return localPath, remoteKey, nil
}

func verifyBackupArchive(archivePath string, expectedSHA256 string) error {
	if strings.TrimSpace(expectedSHA256) != "" {
		actualSHA256, err := sha256File(archivePath)
		if err != nil {
			return fmt.Errorf("hash backup archive: %w", err)
		}
		if !strings.EqualFold(actualSHA256, strings.TrimSpace(expectedSHA256)) {
			return fmt.Errorf("backup archive sha256 mismatch")
		}
	}

	zipFile, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open backup zip: %w", err)
	}
	defer zipFile.Close()

	for _, file := range zipFile.File {
		if _, err := safeSaveFilePath(os.TempDir(), file.Name); err != nil {
			return fmt.Errorf("unsafe backup entry %q: %w", file.Name, err)
		}
	}
	return nil
}

func restoreBackupArchiveAtomic(archivePath string, savePath string) error {
	return restoreBackupArchiveAtomicWithRename(archivePath, savePath, os.Rename)
}

type backupRestoreTransaction struct {
	Phase        string `json:"phase"`
	StagingName  string `json:"stagingName"`
	RollbackName string `json:"rollbackName,omitempty"`
	HadTarget    bool   `json:"hadTarget"`
}

const (
	backupRestorePhasePrepared     = "prepared"
	backupRestorePhaseOldMoved     = "old_moved"
	backupRestorePhaseNewInstalled = "new_installed"
)

var backupRestorePathLocks sync.Map

func lockBackupRestorePath(savePath string) (string, func(), error) {
	savePath = strings.TrimSpace(savePath)
	if savePath == "" {
		return "", nil, errors.New("save path is empty")
	}
	saveAbs, err := filepath.Abs(savePath)
	if err != nil {
		return "", nil, err
	}
	saveAbs = filepath.Clean(saveAbs)
	lockKey := saveAbs
	if resolvedParent, resolveErr := filepath.EvalSymlinks(filepath.Dir(saveAbs)); resolveErr == nil {
		lockKey = filepath.Join(resolvedParent, filepath.Base(saveAbs))
	}
	if runtime.GOOS == "windows" {
		lockKey = strings.ToLower(lockKey)
	}
	value, _ := backupRestorePathLocks.LoadOrStore(lockKey, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return saveAbs, lock.Unlock, nil
}

func backupRestoreMarkerPath(savePath string) string {
	return filepath.Join(filepath.Dir(savePath), "."+filepath.Base(savePath)+".restore-transaction.json")
}

func writeBackupRestoreTransaction(markerPath string, transaction backupRestoreTransaction) error {
	payload, err := json.Marshal(transaction)
	if err != nil {
		return fmt.Errorf("encode backup restore transaction: %w", err)
	}
	tempFile, err := os.CreateTemp(filepath.Dir(markerPath), ".restore-transaction-*.tmp")
	if err != nil {
		return fmt.Errorf("create backup restore transaction: %w", err)
	}
	tempPath := tempFile.Name()
	removeTemp := true
	defer func() {
		_ = tempFile.Close()
		if removeTemp {
			_ = os.Remove(tempPath)
		}
	}()
	if _, err := tempFile.Write(payload); err != nil {
		return fmt.Errorf("write backup restore transaction: %w", err)
	}
	if err := tempFile.Sync(); err != nil {
		return fmt.Errorf("sync backup restore transaction: %w", err)
	}
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("close backup restore transaction: %w", err)
	}
	if err := os.Rename(tempPath, markerPath); err != nil {
		return fmt.Errorf("install backup restore transaction: %w", err)
	}
	removeTemp = false
	return nil
}

func backupRestoreSiblingPath(saveAbs string, name string, prefix string, allowEmpty bool) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" && allowEmpty {
		return "", nil
	}
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\:`) ||
		!strings.HasPrefix(name, "."+filepath.Base(saveAbs)+prefix) {
		return "", fmt.Errorf("backup restore transaction contains an unsafe path: %s", name)
	}
	return filepath.Join(filepath.Dir(saveAbs), name), nil
}

func pathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func cleanupBackupRestoreTransaction(markerPath string, stagingPath string, rollbackPath string) error {
	var failures []error
	for _, path := range []string{stagingPath, rollbackPath} {
		if path == "" {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			failures = append(failures, err)
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RecoverInterruptedBackupRestore resolves the durable transaction left by a
// process or power loss between moving the old save aside and installing the
// restored directory. It is safe to call on every startup.
func RecoverInterruptedBackupRestore(savePath string) error {
	saveAbs, unlock, err := lockBackupRestorePath(savePath)
	if err != nil {
		return err
	}
	defer unlock()
	return recoverInterruptedBackupRestoreLocked(saveAbs)
}

func recoverInterruptedBackupRestoreLocked(saveAbs string) error {
	markerPath := backupRestoreMarkerPath(saveAbs)
	payload, err := os.ReadFile(markerPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read backup restore transaction: %w", err)
	}
	var transaction backupRestoreTransaction
	if err := json.Unmarshal(payload, &transaction); err != nil {
		return fmt.Errorf("decode backup restore transaction: %w", err)
	}
	stagingPath, err := backupRestoreSiblingPath(saveAbs, transaction.StagingName, ".restore-", false)
	if err != nil {
		return err
	}
	rollbackPath, err := backupRestoreSiblingPath(saveAbs, transaction.RollbackName, ".rollback-", true)
	if err != nil {
		return err
	}
	if transaction.HadTarget && rollbackPath == "" {
		return errors.New("backup restore transaction is missing its rollback path")
	}
	if transaction.Phase == "" {
		// Compatibility with transaction markers written by the first durable
		// restore implementation before phases were introduced.
		transaction.Phase = backupRestorePhaseOldMoved
	}
	if transaction.Phase != backupRestorePhasePrepared && transaction.Phase != backupRestorePhaseOldMoved &&
		transaction.Phase != backupRestorePhaseNewInstalled {
		return errors.New("backup restore transaction has an invalid phase")
	}

	saveExists, err := pathExists(saveAbs)
	if err != nil {
		return fmt.Errorf("stat interrupted restore target: %w", err)
	}
	rollbackExists := false
	if rollbackPath != "" {
		rollbackExists, err = pathExists(rollbackPath)
		if err != nil {
			return fmt.Errorf("stat interrupted restore rollback: %w", err)
		}
	}
	stagingExists, err := pathExists(stagingPath)
	if err != nil {
		return fmt.Errorf("stat interrupted restore staging: %w", err)
	}

	if saveExists {
		oldSaveWasMoved := transaction.HadTarget && rollbackExists && stagingExists &&
			(transaction.Phase == backupRestorePhasePrepared || transaction.Phase == backupRestorePhaseOldMoved)
		if oldSaveWasMoved {
			concurrentPath, err := os.MkdirTemp(filepath.Dir(saveAbs), "."+filepath.Base(saveAbs)+".concurrent-*")
			if err != nil {
				return fmt.Errorf("reserve concurrent save path: %w", err)
			}
			if err := os.RemoveAll(concurrentPath); err != nil {
				return fmt.Errorf("prepare concurrent save path: %w", err)
			}
			if err := os.Rename(saveAbs, concurrentPath); err != nil {
				return fmt.Errorf("preserve concurrently recreated save: %w", err)
			}
			if err := os.Rename(rollbackPath, saveAbs); err != nil {
				return errors.Join(
					fmt.Errorf("recover previous save directory: %w", err),
					os.Rename(concurrentPath, saveAbs),
				)
			}
			if err := cleanupBackupRestoreTransaction(markerPath, stagingPath, rollbackPath); err != nil {
				return fmt.Errorf("finish concurrent save recovery: %w", err)
			}
			return nil
		}
		if err := cleanupBackupRestoreTransaction(markerPath, stagingPath, rollbackPath); err != nil {
			return fmt.Errorf("finish interrupted backup restore: %w", err)
		}
		return nil
	}
	if rollbackExists {
		if err := os.Rename(rollbackPath, saveAbs); err != nil {
			return fmt.Errorf("recover previous save directory: %w", err)
		}
		if err := cleanupBackupRestoreTransaction(markerPath, stagingPath, rollbackPath); err != nil {
			return fmt.Errorf("finish previous save recovery: %w", err)
		}
		return nil
	}
	if transaction.HadTarget {
		return errors.New("interrupted backup restore lost its previous save rollback")
	}
	if !stagingExists {
		return errors.New("interrupted backup restore lost its staging directory")
	}
	if err := os.Rename(stagingPath, saveAbs); err != nil {
		return fmt.Errorf("complete interrupted backup restore: %w", err)
	}
	if err := cleanupBackupRestoreTransaction(markerPath, stagingPath, rollbackPath); err != nil {
		return fmt.Errorf("finish interrupted backup restore: %w", err)
	}
	return nil
}

func restoreBackupArchiveAtomicWithRename(archivePath string, savePath string, rename func(string, string) error) error {
	saveAbs, unlock, err := lockBackupRestorePath(savePath)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := recoverInterruptedDownloadLocked(saveAbs); err != nil {
		return err
	}
	if err := recoverInterruptedBackupRestoreLocked(saveAbs); err != nil {
		return err
	}
	parent := filepath.Dir(saveAbs)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create save parent dir: %w", err)
	}
	staging, err := os.MkdirTemp(parent, "."+filepath.Base(saveAbs)+".restore-*")
	if err != nil {
		return fmt.Errorf("create restore staging dir: %w", err)
	}
	stagingActive := true
	transactionActive := false
	defer func() {
		if stagingActive && !transactionActive {
			_ = os.RemoveAll(staging)
		}
	}()
	if err := extractBackupArchive(archivePath, staging); err != nil {
		return err
	}

	var rollback string
	currentExists := false
	if _, err := os.Stat(saveAbs); err == nil {
		currentExists = true
		rollback, err = os.MkdirTemp(parent, "."+filepath.Base(saveAbs)+".rollback-*")
		if err != nil {
			return fmt.Errorf("create restore rollback dir: %w", err)
		}
		_ = os.RemoveAll(rollback)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat save path: %w", err)
	}

	rollbackName := ""
	if rollback != "" {
		rollbackName = filepath.Base(rollback)
	}
	transaction := backupRestoreTransaction{
		Phase: backupRestorePhasePrepared, StagingName: filepath.Base(staging), RollbackName: rollbackName, HadTarget: currentExists,
	}
	markerPath := backupRestoreMarkerPath(saveAbs)
	if err := writeBackupRestoreTransaction(markerPath, transaction); err != nil {
		return err
	}
	transactionActive = true

	if currentExists {
		if err := rename(saveAbs, rollback); err != nil {
			cleanupErr := recoverInterruptedBackupRestoreLocked(saveAbs)
			transactionActive = cleanupErr != nil
			stagingActive = cleanupErr != nil
			return errors.Join(fmt.Errorf("prepare restore rollback: %w", err), cleanupErr)
		}
		transaction.Phase = backupRestorePhaseOldMoved
		if err := writeBackupRestoreTransaction(markerPath, transaction); err != nil {
			if rollbackErr := rename(rollback, saveAbs); rollbackErr != nil {
				return errors.Join(err, fmt.Errorf("restore previous save after marker failure: %w", rollbackErr))
			}
			cleanupErr := recoverInterruptedBackupRestoreLocked(saveAbs)
			transactionActive = cleanupErr != nil
			stagingActive = cleanupErr != nil
			return errors.Join(err, cleanupErr)
		}
	}

	if err := rename(staging, saveAbs); err != nil {
		replaceErr := fmt.Errorf("replace save directory: %w", err)
		if !currentExists {
			return replaceErr
		}
		if rollbackErr := rename(rollback, saveAbs); rollbackErr != nil {
			return errors.Join(replaceErr, fmt.Errorf("restore previous save directory: %w", rollbackErr))
		}
		cleanupErr := recoverInterruptedBackupRestoreLocked(saveAbs)
		transactionActive = cleanupErr != nil
		stagingActive = cleanupErr != nil
		return errors.Join(replaceErr, cleanupErr)
	}
	stagingActive = false
	transaction.Phase = backupRestorePhaseNewInstalled
	if err := writeBackupRestoreTransaction(markerPath, transaction); err != nil {
		return err
	}
	if err := recoverInterruptedBackupRestoreLocked(saveAbs); err != nil {
		return err
	}
	transactionActive = false
	return nil
}

func extractBackupArchive(archivePath string, destinationRoot string) error {
	zipFile, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open backup zip: %w", err)
	}
	defer zipFile.Close()

	for _, file := range zipFile.File {
		targetPath, err := safeSaveFilePath(destinationRoot, file.Name)
		if err != nil {
			return fmt.Errorf("unsafe backup entry %q: %w", file.Name, err)
		}
		if file.FileInfo().IsDir() {
			_ = os.MkdirAll(targetPath, 0o755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		src, err := file.Open()
		if err != nil {
			return err
		}
		dst, err := os.Create(targetPath)
		if err != nil {
			_ = src.Close()
			return err
		}
		_, copyErr := io.Copy(dst, src)
		closeErr := dst.Close()
		_ = src.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		// 还原 zip 内记录的修改时间：清单哈希包含 ModifiedAt，
		// 不还原会导致恢复后哈希守卫跨设备恒不匹配、每次启动重复恢复
		if !file.Modified.IsZero() {
			_ = os.Chtimes(targetPath, file.Modified, file.Modified)
		}
	}

	return nil
}

func (bm *BackupManager) DeleteBackup(ctx context.Context, game Game, backupID string, dataDir string, gateways map[string]*StorageGateway) error {
	record, ok := backupRecordForDeleteID(backupID, game.BackupRegistry)
	if !ok {
		return nil
	}
	filename := record.Filename
	matchingFilenames := 0
	for _, candidate := range game.BackupRegistry {
		if backupRecordNeedsDelete(candidate) && strings.TrimSpace(candidate.Filename) == filename {
			matchingFilenames++
		}
	}
	localPath, remoteKey, err := safeBackupDeletionPaths(dataDir, game.ID, record, matchingFilenames == 1)
	if err != nil {
		return err
	}
	localExists := false
	if info, statErr := os.Stat(localPath); statErr == nil {
		if info.IsDir() {
			return fmt.Errorf("backup path is a directory: %s", localPath)
		}
		localExists = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("stat local backup before delete: %w", statErr)
	}

	gateway, err := backupGatewayForRecord(record, gateways)
	if err != nil {
		return err
	}
	if err := gateway.Objects.DeleteObject(ctx, remoteKey); err != nil {
		return err
	}

	if localExists {
		if err := os.Remove(localPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("delete local backup: %w", err)
		}
	}
	return nil
}

func backupGatewayForRecord(record BackupRecord, gateways map[string]*StorageGateway) (*StorageGateway, error) {
	filename := strings.TrimSpace(record.Filename)
	if routedAccountID := strings.TrimSpace(record.AccountID); routedAccountID != "" {
		gateway := gateways[routedAccountID]
		if gateway == nil || gateway.Objects == nil {
			return nil, fmt.Errorf("backup %s is routed to account %s, but that storage is not available", filename, routedAccountID)
		}
		return gateway, nil
	}

	if len(gateways) != 1 {
		if len(gateways) == 0 {
			return nil, fmt.Errorf("legacy backup %s has no routed storage account and no storage candidate is available", filename)
		}
		return nil, fmt.Errorf("legacy backup %s has no routed storage account and multiple storage accounts are available", filename)
	}
	for accountID, gateway := range gateways {
		if strings.TrimSpace(accountID) == "" || gateway == nil || gateway.Objects == nil {
			return nil, fmt.Errorf("legacy backup %s has no usable routed storage account", filename)
		}
		return gateway, nil
	}
	return nil, fmt.Errorf("legacy backup %s has no routed storage account", filename)
}

func backupRecordNeedsDelete(record BackupRecord) bool {
	status := strings.TrimSpace(record.Status)
	return record.DeletedAt == nil || record.PendingDelete ||
		status == BackupStatusPendingDelete || status == BackupStatusDeleteFailed
}

func backupRecordForDeleteID(backupID string, registry []BackupRecord) (BackupRecord, bool) {
	backupID = strings.TrimSpace(backupID)
	if backupID == "" {
		return BackupRecord{}, false
	}
	for _, record := range registry {
		if backupRecordNeedsDelete(record) && BackupRecordID(record) == backupID {
			return record, true
		}
	}
	return BackupRecord{}, false
}
