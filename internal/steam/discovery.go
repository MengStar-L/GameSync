package steam

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

var ErrSteamAppNotFound = errors.New("Steam app is not installed")

type DiscoveryService struct {
	locateRoot func() (string, error)
	readFile   func(string) ([]byte, error)
	readDir    func(string) ([]os.DirEntry, error)
	stat       func(string) (fs.FileInfo, error)
	lstat      func(string) (fs.FileInfo, error)
	walkDir    func(string, fs.WalkDirFunc) error
	appInfo    *appInfoCache
}

func NewDiscoveryService() *DiscoveryService {
	return &DiscoveryService{
		locateRoot: locateSteamRoot,
		readFile:   os.ReadFile,
		readDir:    os.ReadDir,
		stat:       os.Stat,
		lstat:      os.Lstat,
		walkDir:    filepath.WalkDir,
		appInfo:    newAppInfoCache(),
	}
}

// Discover scans local Steam metadata and associates it with a read-only
// snapshot of managed games. It never changes either Steam or catalog state.
func (s *DiscoveryService) Discover(ctx context.Context, games []ManagedGame) (DiscoveryResult, error) {
	result := emptyDiscoveryResult()
	if err := ctx.Err(); err != nil {
		return result, err
	}

	root, err := s.locateRoot()
	if err != nil {
		switch {
		case errors.Is(err, ErrSteamNotFound):
			return result, nil
		case errors.Is(err, ErrSteamUnsupported):
			result.Warnings = append(result.Warnings, "当前平台不支持 Steam 本地发现。")
			return result, nil
		default:
			return result, fmt.Errorf("locate Steam: %w", err)
		}
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return result, fmt.Errorf("normalize Steam root: %w", err)
	}
	root = filepath.Clean(root)
	result.Found = true
	result.SteamRoot = root

	apps, report, err := s.scanInstalledApps(ctx, root)
	if err != nil {
		return result, err
	}
	result.SkippedManifests = report.skippedManifests
	result.Warnings = append(result.Warnings, report.warnings...)

	types, classificationErr := s.appInfo.load(filepath.Join(root, "appcache", "appinfo.vdf"))
	result.ClassificationAvailable = classificationErr == nil
	if classificationErr != nil {
		result.Warnings = append(result.Warnings, "Steam 本地类型索引不可用，项目类型暂时显示为未知。")
	}

	unknownTypes := 0
	result.Items = make([]DiscoveryItem, 0, len(apps))
	for _, app := range apps {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		item := discoveryItemForApp(app, games)
		item.AppType = AppTypeUnknown
		if result.ClassificationAvailable {
			if appType := strings.TrimSpace(types[app.AppID]); appType != "" {
				item.AppType = strings.ToLower(appType)
			} else {
				unknownTypes++
			}
		}
		item.CoverPath = s.findLocalCover(app.AppID, root)
		result.Items = append(result.Items, item)
	}
	applyLegacyNameAssociations(result.Items, games)
	if result.ClassificationAvailable && unknownTypes > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("有 %d 个 Steam 项目无法分类，已标记为未知。", unknownTypes))
	}

	collator := collate.New(language.Chinese, collate.Numeric, collate.IgnoreCase)
	sort.SliceStable(result.Items, func(i, j int) bool {
		comparison := collator.CompareString(result.Items[i].Name, result.Items[j].Name)
		if comparison == 0 {
			return compareAppIDs(result.Items[i].AppID, result.Items[j].AppID) < 0
		}
		return comparison < 0
	})
	return result, nil
}

type scanReport struct {
	skippedManifests int
	warnings         []string
}

func (s *DiscoveryService) scanInstalledApps(ctx context.Context, root string) ([]installedApp, scanReport, error) {
	report := scanReport{warnings: make([]string, 0)}
	libraries := []string{root}
	libraryData, err := s.readFile(filepath.Join(root, "steamapps", "libraryfolders.vdf"))
	if err == nil {
		parsed, parseErr := parseLibraryFolders(bytes.NewReader(libraryData))
		if parseErr != nil {
			report.warnings = append(report.warnings, "Steam 库列表无法解析，仅扫描主库。")
		} else {
			libraries = append(libraries, parsed...)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		report.warnings = append(report.warnings, "Steam 库列表无法读取，仅扫描主库。")
	}
	libraries = normalizeLibraryPaths(libraries)

	apps := make([]installedApp, 0)
	seenAppIDs := make(map[string]struct{})
	unreadableLibraries := 0
	for _, library := range libraries {
		if err := ctx.Err(); err != nil {
			return nil, report, err
		}
		steamAppsDir := filepath.Join(library, "steamapps")
		entries, readErr := s.readDir(steamAppsDir)
		if readErr != nil {
			unreadableLibraries++
			continue
		}
		sort.Slice(entries, func(i, j int) bool {
			return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
		})
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, report, err
			}
			if entry.IsDir() || !isAppManifestName(entry.Name()) {
				continue
			}
			manifestData, readErr := s.readFile(filepath.Join(steamAppsDir, entry.Name()))
			if readErr != nil {
				report.skippedManifests++
				continue
			}
			manifest, parseErr := parseAppManifest(bytes.NewReader(manifestData))
			if parseErr != nil {
				report.skippedManifests++
				continue
			}
			if _, duplicate := seenAppIDs[manifest.AppID]; duplicate {
				continue
			}
			commonDir := filepath.Join(steamAppsDir, "common")
			installDir := filepath.Clean(filepath.Join(commonDir, manifest.InstallDirName))
			if !PathWithinAssociationDirectory(installDir, commonDir) {
				report.skippedManifests++
				continue
			}
			info, statErr := s.stat(installDir)
			if statErr != nil || !info.IsDir() {
				report.skippedManifests++
				continue
			}
			seenAppIDs[manifest.AppID] = struct{}{}
			apps = append(apps, installedApp{steamManifest: manifest, InstallDir: installDir})
		}
	}
	if unreadableLibraries > 0 {
		report.warnings = append(report.warnings, fmt.Sprintf("有 %d 个 Steam 库无法读取，已跳过。", unreadableLibraries))
	}
	if report.skippedManifests > 0 {
		report.warnings = append(report.warnings, fmt.Sprintf("有 %d 个 Steam 游戏清单无效或安装目录不存在，已跳过。", report.skippedManifests))
	}
	return apps, report, nil
}

func emptyDiscoveryResult() DiscoveryResult {
	return DiscoveryResult{
		Items:    make([]DiscoveryItem, 0),
		Warnings: make([]string, 0),
	}
}

func normalizeLibraryPaths(paths []string) []string {
	result := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		absolute = filepath.Clean(absolute)
		key := strings.ToLower(absolute)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, absolute)
	}
	return result
}

func isAppManifestName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "appmanifest_") && strings.HasSuffix(lower, ".acf")
}

func normalizeAppID(value string) (string, bool) {
	parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 32)
	if err != nil || parsed == 0 {
		return "", false
	}
	return strconv.FormatUint(parsed, 10), true
}

func compareAppIDs(left, right string) int {
	leftID, leftOK := normalizeAppID(left)
	rightID, rightOK := normalizeAppID(right)
	if leftOK && rightOK {
		leftNumber, _ := strconv.ParseUint(leftID, 10, 32)
		rightNumber, _ := strconv.ParseUint(rightID, 10, 32)
		switch {
		case leftNumber < rightNumber:
			return -1
		case leftNumber > rightNumber:
			return 1
		default:
			return 0
		}
	}
	return strings.Compare(left, right)
}
