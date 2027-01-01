package steam

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gamesync/internal/thirdparty/bvdf"
)

func parseAppTypes(data []byte) (map[string]string, error) {
	parsed, err := bvdf.ParseAppTypes(data)
	if err != nil {
		return nil, err
	}
	types := make(map[string]string, len(parsed))
	for appID, appType := range parsed {
		types[strconv.FormatUint(uint64(appID), 10)] = strings.ToLower(strings.TrimSpace(appType))
	}
	return types, nil
}

type appInfoCache struct {
	mu       sync.Mutex
	path     string
	size     int64
	modTime  time.Time
	types    map[string]string
	stat     func(string) (fs.FileInfo, error)
	readFile func(string) ([]byte, error)
}

func newAppInfoCache() *appInfoCache {
	return &appInfoCache{
		stat:     os.Stat,
		readFile: os.ReadFile,
	}
}

func (c *appInfoCache) load(path string) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	info, err := c.stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c.loadShards(filepath.Join(filepath.Dir(path), "appinfo"))
	}
	if err != nil {
		return nil, err
	}
	cachePath := strings.ToLower(filepath.Clean(path))
	if c.types != nil && c.path == cachePath && c.size == info.Size() && c.modTime.Equal(info.ModTime()) {
		return cloneAppTypes(c.types), nil
	}

	data, err := c.readFile(path)
	if err != nil {
		return nil, err
	}
	types, err := parseAppTypes(data)
	if err != nil {
		return nil, err
	}
	c.path = cachePath
	c.size = info.Size()
	c.modTime = info.ModTime()
	c.types = cloneAppTypes(types)
	return cloneAppTypes(types), nil
}

func cloneAppTypes(types map[string]string) map[string]string {
	cloned := make(map[string]string, len(types))
	for appID, appType := range types {
		cloned[appID] = appType
	}
	return cloned
}

// Some Steam installations only ship appinfo/appinfo_XX.vdf. Load a
// consistent snapshot of complete entries even while Steam updates a shard.
func (c *appInfoCache) loadShards(dir string) (map[string]string, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	types := map[string]string{}
	for _, file := range files {
		ok, _ := filepath.Match("appinfo_[0-9a-fA-F][0-9a-fA-F].vdf", file.Name())
		if !ok || !file.Type().IsRegular() {
			continue
		}
		data, err := c.readFile(filepath.Join(dir, file.Name()))
		if err != nil {
			continue
		}
		entries, err := parseAppTypes(data)
		if err != nil {
			continue
		}
		for id, kind := range entries {
			types[id] = kind
		}
	}
	if len(types) == 0 {
		return nil, fs.ErrNotExist
	}
	return types, nil
}
