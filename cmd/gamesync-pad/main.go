// GameSync Pad is a one-request helper. The Qt front end sends credentials only
// through stdin. No listening socket, shell command or persisted password.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"gamesync/internal/core"
)

type request struct {
	Action  string              `json:"action"`
	Account core.StorageAccount `json:"account"`
	ID      string              `json:"id"`
	Path    string              `json:"path"`
	Choice  string              `json:"choice"`
	Token   string              `json:"token"`
}

type gameRow struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	AppID    string `json:"appId"`
	Reason   string `json:"reason"`
	Path     string `json:"path"`
	LastSync string `json:"lastSync"`
}

type reply struct {
	Error    string              `json:"error,omitempty"`
	Games    []gameRow           `json:"games,omitempty"`
	Hints    []string            `json:"hints,omitempty"`
	Path     string              `json:"path,omitempty"`
	Changes  []core.ManifestDiff `json:"changes,omitempty"`
	Token    string              `json:"token,omitempty"`
	Message  string              `json:"message,omitempty"`
	Backup   string              `json:"backup,omitempty"`
	LastSync string              `json:"lastSync,omitempty"`
}

type binding struct {
	Path     string          `json:"path"`
	Rules    string          `json:"rules"`
	Anchor   core.SyncAnchor `json:"anchor"`
	LastSync string          `json:"lastSync"`
}

type profile struct {
	DeviceID string             `json:"deviceId"`
	Games    map[string]binding `json:"games"`
}

func main() {
	var req request
	var result reply
	err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&req)
	if err == nil {
		var data string
		data, err = dataPath()
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()
			result, err = run(ctx, data, req)
		}
	}
	if err != nil {
		result = reply{Error: err.Error()}
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		os.Exit(1)
	}
}

func dataPath() (string, error) {
	dir := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dir, "gamesync-pad"), nil
}

func readProfile(dir string) (profile, error) {
	p := profile{}
	b, err := os.ReadFile(filepath.Join(dir, "bindings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return profile{DeviceID: core.NewID(), Games: map[string]binding{}}, nil
	}
	if err != nil {
		return p, err
	}
	if json.Unmarshal(b, &p) != nil || p.DeviceID == "" || p.Games == nil {
		return p, errors.New("本机同步记录损坏，已停止同步，请先备份 bindings.json")
	}
	return p, nil
}

func (p profile) save(dir string) error {
	f, err := os.CreateTemp(dir, ".bindings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(p)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "bindings.json"))
}

func run(ctx context.Context, data string, req request) (reply, error) {
	if req.Action == "hints" {
		return reply{Hints: steamHints(ctx, req.ID)}, nil
	}
	u, err := url.Parse(strings.TrimSpace(req.Account.WebdavURL))
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return reply{}, errors.New("请填写 WebDAV 服务地址，账号和密码请分开输入")
	}
	a, err := core.NormalizeStorageAccount(req.Account)
	if err != nil {
		return reply{}, err
	}
	dav, err := core.NewWebdavClient(a)
	if err != nil {
		return reply{}, err
	}
	catalog, _, err := dav.LoadRemoteCatalog(ctx)
	if err != nil {
		return reply{}, err
	}
	primary, err := primaryID(catalog, a.ID)
	if err != nil {
		return reply{}, err
	}
	dir := filepath.Join(data, a.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return reply{}, err
	}
	p, err := readProfile(dir)
	if err != nil {
		return reply{}, err
	}
	var rows []gameRow
	var selected core.Game
	seen := make(map[string]bool)
	for _, game := range catalog.Games {
		if game.ManagementDisabled {
			continue
		}
		if deleted := catalog.Tombstones.Games[game.ID]; !deleted.IsZero() && !core.GameEditTimestamp(game).After(deleted) {
			continue
		}
		if core.ValidateGameID(game.ID) != nil || strings.TrimSpace(game.ID) != game.ID || seen[game.ID] {
			return reply{}, errors.New("云端游戏 ID 无效或重复，请先在 Windows 端检查游戏库")
		}
		seen[game.ID] = true
		b := p.Games[game.ID]
		row := gameRow{ID: game.ID, Name: game.Name, AppID: game.SteamAppID, Path: b.Path, LastSync: b.LastSync}
		if !game.Sync.Enabled {
			row.Reason = "请先在 Windows 端为此游戏启用同步"
		} else if game.StorageAccountID != "" && game.StorageAccountID != primary && game.StorageAccountID != a.ID {
			row.Reason = "该游戏使用其他存储连接，轻量版目前只同步主连接上的存档"
		}
		rows = append(rows, row)
		if game.ID == req.ID && req.Action != "list" {
			if row.Reason != "" {
				return reply{}, errors.New(row.Reason)
			}
			selected = game
		}
	}
	if req.Action == "list" {
		sort.SliceStable(rows, func(i, j int) bool {
			if (rows[i].Path == "") != (rows[j].Path == "") {
				return rows[i].Path != ""
			}
			return rows[i].Name < rows[j].Name
		})
		return reply{Games: rows}, nil
	}
	if selected.ID == "" {
		return reply{}, errors.New("云端游戏已变化，请刷新游戏库")
	}
	if req.Action != "preview" && req.Action != "apply" {
		return reply{}, errors.New("未知操作")
	}
	if req.Choice != "" && req.Choice != "local" && req.Choice != "remote" {
		return reply{}, errors.New("无效的冲突选项")
	}
	selected.StorageAccountID = a.ID
	return syncSave(ctx, data, dir, dav, p, selected, req)
}

func primaryID(c core.RemoteCatalog, id string) (string, error) {
	if c.Revision < 1 {
		return "", errors.New("找不到 GameSync 游戏库，请核对主连接和根目录，并先在 Windows 同步一次")
	}
	var primary string
	for _, candidate := range c.Accounts {
		if !candidate.IsPrimary {
			continue
		}
		a, err := core.NormalizeStorageAccount(candidate)
		deleted := c.Tombstones.Accounts[candidate.ID]
		if err != nil || a.ID != id || primary != "" || !candidate.Enabled || (!deleted.IsZero() && !candidate.CatalogUpdatedAt.After(deleted)) {
			return "", errors.New("此处不是当前主连接，请核对 Windows 的 WebDAV 地址、用户名和根目录")
		}
		primary = candidate.ID
	}
	if primary == "" {
		return "", errors.New("云端没有可用的主连接，请先在 Windows 确认主连接")
	}
	if h := c.Handoff; h != nil && (h.State != core.StorageHandoffCommitted || (h.TargetAccountID != primary && h.TargetAccountID != id)) {
		return "", errors.New("此连接正在迁移或已迁出，请在 Windows 完成迁移后连接新的主存储")
	}
	return primary, nil
}

func syncSave(ctx context.Context, data, dir string, dav *core.WebdavClient, p profile, game core.Game, req request) (reply, error) {
	path, err := saveDirectory(req.Path, data)
	if err != nil {
		return reply{}, err
	}
	for id, other := range p.Games {
		if id != game.ID && other.Path != "" && overlap(path, other.Path) {
			return reply{}, errors.New("该目录与其他游戏的存档重叠，请为每款游戏选择独立目录")
		}
	}
	game.SavePath, game.Anchor = path, core.SyncAnchor{}
	// Align rules saved by the Windows UI with slash-separated manifest paths.
	for _, patterns := range [][]string{game.Sync.IncludePatterns, game.Sync.ExcludePatterns} {
		for i, pat := range patterns {
			patterns[i] = strings.ReplaceAll(pat, "\\", "/")
		}
	}
	rules := core.SyncConfigFingerprint(game.Sync.IncludePatterns, game.Sync.ExcludePatterns)
	prev := p.Games[game.ID]
	if prev.Path == path && prev.Rules == rules && prev.Anchor.StorageAccountID == game.StorageAccountID {
		game.Anchor = prev.Anchor
	}
	remote, err := dav.LoadRemoteManifest(ctx, game.ID)
	if err != nil {
		return reply{}, err
	}
	if remote.Version < game.Anchor.LastRemoteVersion || (remote.Version != 0 && remote.GameID != game.ID) ||
		(remote.Version == 0 && (remote.Token != "" || remote.GameID != "" || len(remote.Manifest.Files) > 0)) {
		return reply{}, errors.New("云端存档索引已回退或无效，已停止同步，请在电脑端检查")
	}
	local, err := core.BuildLocalManifest(path, game.Sync.IncludePatterns, game.Sync.ExcludePatterns)
	if err != nil {
		return reply{}, err
	}
	if err := checkPaths(local, remote.Manifest); err != nil {
		return reply{}, err
	}
	token := previewToken(game, local, remote, req.Choice)
	changes := core.PreviewGameSync(game, local, remote, req.Choice)
	if req.Action == "preview" {
		return reply{Path: path, Changes: changes, Token: token}, nil
	}
	if req.Token != token {
		return reply{}, errors.New("预览后存档或配置发生变化，请重新预览")
	}
	needBackup, uploads := false, false
	for _, d := range changes {
		switch d.Action {
		case "conflict":
			return reply{}, errors.New("请先处理冲突，再确认同步")
		case "delete_local", "download":
			needBackup = needBackup || d.Local != nil
		case "delete_remote", "upload":
			uploads = true
		}
	}
	if uploads {
		if err := dav.ValidateAccess(ctx); err != nil {
			return reply{}, err
		}
	}
	engine := core.NewEngine()
	result := reply{Path: path}
	if needBackup {
		backup, err := core.NewBackupManager(engine).CreateBackup(ctx, game, "auto", "同步前", p.DeviceID, dir, nil)
		if err != nil {
			return reply{}, fmt.Errorf("平板存档备份失败，已取消同步：%w", err)
		}
		if backup.SourceManifestHash != local.Hash {
			return reply{}, errors.New("备份时存档发生变化，请关闭游戏后重新预览")
		}
		result.Backup = core.BackupLocalPathForRecord(dir, game.ID, core.BackupRecord{Filename: backup.Filename, SourceDeviceID: p.DeviceID})
	}
	device := core.DeviceInfo{ID: p.DeviceID, Name: "GameSync Pad", Platform: runtime.GOOS + "/" + runtime.GOARCH}
	gateway := &core.StorageGateway{Catalog: dav, Objects: dav}
	summary, anchor, err := engine.SyncGameWithPreparedManifest(ctx, device, game, gateway, req.Choice, local, remote, nil)
	if err != nil {
		return reply{}, fmt.Errorf("同步未完成，请重新预览：%w", err)
	}
	if summary.Status != "success" {
		return reply{}, errors.New(summary.Message)
	}
	result.Message = summary.Message
	result.LastSync = summary.SyncedAt.Format("2006-01-02 15:04")
	p.Games[game.ID] = binding{Path: path, Rules: rules, Anchor: anchor, LastSync: result.LastSync}
	if err := p.save(dir); err != nil {
		return reply{}, fmt.Errorf("存档已同步，但本机同步记录保存失败：%w", err)
	}
	return result, nil
}
