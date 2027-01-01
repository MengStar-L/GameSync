package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"

	"gamesync/internal/core"
	"gamesync/internal/steam"
)

// Bind the confirmation to both snapshots, the local selection and the merge
// policy. GeneratedAt changes with every local scan and is not part of it.
func previewToken(g core.Game, local core.SyncManifest, remote core.RemoteManifestRecord, choice string) string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{g.ID, g.Name, g.StorageAccountID, g.SavePath, g.Sync, g.Anchor, local.Hash, remote, remote.Token, choice})
	return hex.EncodeToString(h.Sum(nil))
}

func overlap(a, b string) bool                         { return core.PathsOverlap(a, b) }
func saveDirectory(path, data string) (string, error)  { return core.PortableSaveDirectory(path, data) }
func checkPaths(local, remote core.SyncManifest) error { return core.CheckPortablePaths(local, remote) }

// These are starting points for the picker, never automatically bound paths.
func steamHints(ctx context.Context, id string) []string {
	n, err := strconv.ParseUint(id, 10, 32)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != id {
		return nil
	}
	service := steam.NewDiscoveryService()
	var paths []string
	if hint, _ := service.ResolveSteamSaveDirectoryHint(ctx, id); hint != "" {
		paths = append(paths, hint)
	}
	result, err := service.Discover(ctx, nil)
	if err != nil || !result.Found {
		return paths
	}
	libraries := []string{filepath.Join(result.SteamRoot, "steamapps")}
	for _, app := range result.Items {
		if app.AppID == id {
			root := filepath.Dir(filepath.Dir(app.InstallDir))
			if root != libraries[0] {
				libraries = append(libraries, root)
			}
			break
		}
	}
	for _, root := range libraries {
		user := filepath.Join(root, "compatdata", id, "pfx", "drive_c", "users", "steamuser")
		if fi, err := os.Stat(user); err == nil && fi.IsDir() {
			paths = append(paths, user)
		}
	}
	return paths
}
