package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gamesync/internal/core"
	"gamesync/internal/steam"
)

// One-shot, read-only catalog import. The actual app and its schedulers never
// run here. Publish state.json only after a complete encrypted round trip.
func importPad(root, dir string) error {
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		return errors.New("桌面目录已存在")
	}
	var login core.StorageAccount
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 65536)).Decode(&login); err != nil {
		return err
	}
	login, err := core.NormalizeStorageAccount(login)
	if err != nil || !strings.HasPrefix(login.WebdavURL, "https://") || login.WebdavPassword == "" {
		return errors.New("请检查平板的主连接")
	}
	client, err := core.NewWebdavClient(login)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	catalog, _, err := client.LoadRemoteCatalog(ctx)
	if err != nil {
		return err
	}
	primary := ""
	for i := range catalog.Accounts {
		row := &catalog.Accounts[i]
		row.WebdavPassword = ""
		if !row.IsPrimary {
			continue
		}
		normalized, err := core.NormalizeStorageAccount(*row)
		if err != nil || primary != "" || normalized.ID != login.ID || !row.Enabled || catalog.Revision < 1 {
			return errors.New("主连接已变更")
		}
		primary = row.ID
		row.WebdavPassword = login.WebdavPassword
		row.VerificationState = "pending"
		row.LastError = ""
	}
	if primary == "" {
		return errors.New("缺少主连接")
	}
	if h := catalog.Handoff; h != nil && (h.State != core.StorageHandoffCommitted || (h.TargetAccountID != primary && h.TargetAccountID != login.ID)) {
		return errors.New("主连接迁移中")
	}
	var p struct {
		DeviceID string
		Games    map[string]core.PadBinding
	}
	data, err := os.ReadFile(filepath.Join(root, "gamesync-pad", login.ID, "bindings.json"))
	if err == nil {
		if err := json.Unmarshal(data, &p); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.MkdirTemp(root, ".gamesync-import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	store, err := core.NewStore(tmp)
	if err != nil {
		return err
	}
	if err := store.MergeRemoteCatalog(catalog); err != nil {
		return err
	}
	installed := map[string]string{}
	discovery := steam.NewDiscoveryService()
	// Only use executables discovered locally, never a catalog-supplied path.
	if found, err := discovery.Discover(ctx, nil); err == nil {
		for _, item := range found.Items {
			if candidates, e := discovery.ListExecutableCandidates(ctx, item.AppID); e == nil && len(candidates) > 0 {
				installed[item.AppID] = candidates[0].Path
			}
		}
	}
	count, err := store.ImportPadBindings(p.DeviceID, login.ID, p.Games, installed, catalog.Revision)
	if err != nil {
		return err
	}
	if count == 0 && len(p.Games) > 0 {
		return errors.New("未能迁移原存档目录")
	}
	verify, err := core.NewStore(tmp)
	if err != nil {
		return err
	}
	state := verify.Snapshot()
	account, err := findPrimaryAccount(state)
	if err != nil || account.ID != login.ID || account.WebdavPassword != login.WebdavPassword {
		return errors.New("主连接回读失败")
	}
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	fmt.Printf("games=%d paths=%d installed=%d\n", len(state.Games), count, len(installed))
	return nil
}
