package steam

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/andygrunwald/vdf"
)

func parseLibraryFolders(reader io.Reader) ([]string, error) {
	parsed, err := vdf.NewParser(reader).Parse()
	if err != nil {
		return nil, fmt.Errorf("parse Steam library folders: %w", err)
	}
	root, ok := mapValueFold(parsed, "libraryfolders")
	if !ok {
		return nil, errors.New("Steam library folders root is missing")
	}
	folders, ok := root.(map[string]interface{})
	if !ok {
		return nil, errors.New("Steam library folders root is invalid")
	}

	type indexedPath struct {
		index int
		path  string
	}
	paths := make([]indexedPath, 0, len(folders))
	for key, raw := range folders {
		index, parseErr := strconv.Atoi(strings.TrimSpace(key))
		if parseErr != nil {
			continue
		}
		path, ok := raw.(string)
		if !ok {
			entry, entryOK := raw.(map[string]interface{})
			if !entryOK {
				continue
			}
			path, ok = stringValueFold(entry, "path")
		}
		if !ok || strings.TrimSpace(path) == "" {
			continue
		}
		paths = append(paths, indexedPath{index: index, path: filepath.Clean(strings.TrimSpace(path))})
	}
	sort.Slice(paths, func(left, right int) bool { return paths[left].index < paths[right].index })
	result := make([]string, 0, len(paths))
	for _, item := range paths {
		result = append(result, item.path)
	}
	return result, nil
}

func parseAppManifest(reader io.Reader) (steamManifest, error) {
	parsed, err := vdf.NewParser(reader).Parse()
	if err != nil {
		return steamManifest{}, fmt.Errorf("parse Steam app manifest: %w", err)
	}
	root, ok := mapValueFold(parsed, "AppState")
	if !ok {
		return steamManifest{}, errors.New("Steam app manifest root is missing")
	}
	state, ok := root.(map[string]interface{})
	if !ok {
		return steamManifest{}, errors.New("Steam app manifest root is invalid")
	}

	appID, _ := stringValueFold(state, "appid")
	parsedID, err := strconv.ParseUint(strings.TrimSpace(appID), 10, 32)
	if err != nil || parsedID == 0 {
		return steamManifest{}, errors.New("Steam app manifest has an invalid app id")
	}
	name, _ := stringValueFold(state, "name")
	name = strings.TrimSpace(name)
	if name == "" {
		return steamManifest{}, errors.New("Steam app manifest has an empty name")
	}
	installDir, _ := stringValueFold(state, "installdir")
	installDir = strings.TrimSpace(installDir)
	// Steam libraries may move between Windows and Linux. On Linux filepath
	// does not treat backslashes or drive letters as path syntax.
	portableDir := strings.ReplaceAll(installDir, "\\", "/")
	cleanInstallDir := filepath.Clean(filepath.FromSlash(portableDir))
	if cleanInstallDir == "." || strings.HasPrefix(portableDir, "/") ||
		strings.ContainsAny(portableDir, ":\x00") || filepath.IsAbs(cleanInstallDir) || pathEscapes(cleanInstallDir) {
		return steamManifest{}, errors.New("Steam app manifest has an invalid install directory")
	}

	var sizeOnDisk int64
	if rawSize, ok := stringValueFold(state, "SizeOnDisk"); ok && strings.TrimSpace(rawSize) != "" {
		sizeOnDisk, err = strconv.ParseInt(strings.TrimSpace(rawSize), 10, 64)
		if err != nil || sizeOnDisk < 0 {
			return steamManifest{}, errors.New("Steam app manifest has an invalid size")
		}
	}

	return steamManifest{
		AppID:          strconv.FormatUint(parsedID, 10),
		Name:           name,
		InstallDirName: cleanInstallDir,
		SizeOnDisk:     sizeOnDisk,
	}, nil
}

func mapValueFold(values map[string]interface{}, key string) (interface{}, bool) {
	for candidate, value := range values {
		if strings.EqualFold(strings.TrimSpace(candidate), key) {
			return value, true
		}
	}
	return nil, false
}

func stringValueFold(values map[string]interface{}, key string) (string, bool) {
	value, ok := mapValueFold(values, key)
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

func pathEscapes(path string) bool {
	return path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator))
}
