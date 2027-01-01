package core

import (
	"errors"
	"path/filepath"
	"strings"
	"time"
)

type PadBinding struct {
	Path   string
	Rules  string
	Anchor SyncAnchor
}

// Seed only machine-local fields. Never edit a cloud game or advance a catalog
// timestamp merely because a user switched clients on this device.
func (s *Store) ImportPadBindings(deviceID, accountID string, bindings map[string]PadBinding, installed map[string]string, revision int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.CatalogSync.InitialPullCompleted || revision < 1 {
		return 0, errors.New("无法覆盖已有的桌面配置")
	}
	if deviceID != "" {
		if _, err := SafeLocalPathSegment(deviceID, "device ID"); err != nil {
			return 0, err
		}
		s.state.Device.ID = deviceID
	}
	matched := false
	for _, a := range s.state.Accounts {
		if a.ID == accountID && a.IsPrimary && a.Enabled && a.WebdavPassword != "" {
			matched = true
		}
	}
	if !matched {
		return 0, errors.New("未能匹配原主连接")
	}
	count := 0
	for i := range s.state.Games {
		g := &s.state.Games[i]
		if g.ManagementDisabled {
			continue
		}
		g.InstallPath = installed[g.SteamAppID]
		b, ok := bindings[g.ID]
		if !ok || b.Path == "" || g.StorageAccountID != "" && g.StorageAccountID != accountID {
			continue
		}
		path, err := PortableSaveDirectory(b.Path, s.baseDir)
		if err != nil || path != filepath.Clean(b.Path) || PathsOverlap(path, filepath.Dir(s.baseDir)+"/gamesync-pad") {
			continue
		}
		if b.Rules != SyncConfigFingerprint(g.Sync.IncludePatterns, g.Sync.ExcludePatterns) {
			continue
		}
		if b.Anchor.StorageAccountID != accountID && (b.Anchor.LastRemoteVersion != 0 || len(b.Anchor.LastManifest.Files) > 0) {
			continue
		}
		if err := CheckPortablePaths(b.Anchor.LastManifest, SyncManifest{}); err != nil {
			continue
		}
		if strings.TrimSpace(g.StorageAccountID) == "" {
			g.StorageAccountID = accountID
		}
		g.SavePath = path
		g.Anchor = b.Anchor
		count++
	}
	now := time.Now()
	s.state.CatalogSync = CatalogSyncStatus{InitialPullCompleted: true, LastKnownRevision: revision, LastSuccessAt: &now}
	return count, s.saveLocked()
}
