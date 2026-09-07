package steam

import (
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
