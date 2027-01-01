package steam

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"
)

const maxExecutableCandidates = 12

func (s *DiscoveryService) ListExecutableCandidates(ctx context.Context, appID string) ([]ExecutableCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	appID, ok := normalizeAppID(appID)
	if !ok {
		return nil, ErrSteamAppNotFound
	}
	root, err := s.locateRoot()
	if err != nil {
		if errors.Is(err, ErrSteamNotFound) || errors.Is(err, ErrSteamUnsupported) {
			return nil, ErrSteamAppNotFound
		}
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	apps, _, err := s.scanInstalledApps(ctx, filepath.Clean(root))
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		if app.AppID == appID {
			return s.executableCandidates(ctx, app)
		}
	}
	return nil, ErrSteamAppNotFound
}

type scoredExecutable struct {
	ExecutableCandidate
	score int
	depth int
}

func (s *DiscoveryService) executableCandidates(ctx context.Context, app installedApp) ([]ExecutableCandidate, error) {
	installName := normalizeExecutableName(app.InstallDirName)
	gameName := normalizeExecutableName(app.Name)
	ranked := make([]scoredExecutable, 0)
	err := s.walkDir(app.InstallDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if path == app.InstallDir {
				return walkErr
			}
			if entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if path != app.InstallDir && excludedExecutableDirectory(entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if excludedExecutableName(entry.Name()) || !IsGameExecutable(path) {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() || !PathWithinAssociationDirectory(path, app.InstallDir) {
			return nil
		}
		relative, relativeErr := filepath.Rel(app.InstallDir, path)
		if relativeErr != nil || filepath.IsAbs(relative) || pathEscapes(relative) {
			return nil
		}
		depth := strings.Count(filepath.Clean(relative), string(filepath.Separator))
		base := normalizeExecutableName(strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())))
		score := -depth * 5
		if depth == 0 {
			score += 100
		}
		if base != "" && (base == installName || base == gameName) {
			score += 80
		} else if executableNameRelated(base, installName) || executableNameRelated(base, gameName) {
			score += 40
		}
		ranked = append(ranked, scoredExecutable{
			ExecutableCandidate: ExecutableCandidate{Path: filepath.Clean(path), RelativePath: filepath.Clean(relative)},
			score:               score,
			depth:               depth,
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		if ranked[i].depth != ranked[j].depth {
			return ranked[i].depth < ranked[j].depth
		}
		left := strings.ToLower(ranked[i].RelativePath)
		right := strings.ToLower(ranked[j].RelativePath)
		if left != right {
			return left < right
		}
		return ranked[i].RelativePath < ranked[j].RelativePath
	})
	limit := min(len(ranked), maxExecutableCandidates)
	result := make([]ExecutableCandidate, 0, limit)
	for _, candidate := range ranked[:limit] {
		result = append(result, candidate.ExecutableCandidate)
	}
	return result, nil
}

func normalizeExecutableName(value string) string {
	return strings.Map(func(character rune) rune {
		if unicode.IsLetter(character) || unicode.IsDigit(character) {
			return unicode.ToLower(character)
		}
		return -1
	}, value)
}

func executableNameRelated(left, right string) bool {
	return left != "" && right != "" && (strings.Contains(left, right) || strings.Contains(right, left))
}

func excludedExecutableDirectory(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "_commonredist", "commonredist", "redist", "redistributable", "redistributables", "vcredist", "directx":
		return true
	default:
		return false
	}
}

func excludedExecutableName(name string) bool {
	base := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
	prefixes := []string{
		"setup", "install", "uninstall", "unins", "crashreport", "crashhandler", "crashpad",
		"updater", "update", "patcher", "bootstrapper", "vc_redist", "vcredist", "dxsetup",
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}

// IsGameExecutable accepts Proton executables and native Linux binaries/scripts.
func IsGameExecutable(path string) bool {
	if strings.EqualFold(filepath.Ext(path), ".exe") {
		return true
	}
	if runtime.GOOS != "linux" || strings.Contains(strings.ToLower(filepath.Base(path)), ".so") {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var magic [4]byte
	n, _ := file.Read(magic[:])
	return n >= 2 && string(magic[:2]) == "#!" || n == 4 && string(magic[:]) == "\x7fELF"
}
