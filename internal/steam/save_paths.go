package steam

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/andygrunwald/vdf"
)

var ErrSteamAppIDInvalid = errors.New("Steam AppID is invalid")

const steamID64IndividualAccountBase = uint64(76561197960265728)

type steamLoginUser struct {
	accountID uint32
	autoLogin bool
	timestamp uint64
}

type steamUserDirectory struct {
	accountID uint32
	path      string
}

type steamSaveDirectoryCandidate struct {
	path    string
	remote  bool
	modTime time.Time
}

// ResolveSteamSaveDirectoryHint returns the strongest existing Steam userdata
// directory for an app. The result is only a picker hint; callers still choose
// the exact directory to manage.
func (s *DiscoveryService) ResolveSteamSaveDirectoryHint(ctx context.Context, appID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	appID, valid := normalizeAppID(appID)
	if !valid {
		return "", ErrSteamAppIDInvalid
	}

	root, err := s.locateRoot()
	if err != nil {
		switch {
		case errors.Is(err, ErrSteamNotFound), errors.Is(err, ErrSteamUnsupported):
			return "", nil
		default:
			return "", fmt.Errorf("locate Steam: %w", err)
		}
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("normalize Steam root: %w", err)
	}
	root = filepath.Clean(root)

	userDirectories, err := s.listSteamUserDirectories(ctx, filepath.Join(root, "userdata"))
	if err != nil {
		return "", err
	}
	if len(userDirectories) == 0 {
		return "", nil
	}

	loginUsers := s.readSteamLoginUsers(filepath.Join(root, "config", "loginusers.vdf"))
	seenAccounts := make(map[uint32]struct{}, len(loginUsers))
	for _, user := range loginUsers {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		seenAccounts[user.accountID] = struct{}{}
		for _, directory := range userDirectories {
			if directory.accountID != user.accountID {
				continue
			}
			if candidate, ok := s.steamSaveDirectoryCandidate(directory.path, appID); ok {
				return candidate.path, nil
			}
		}
	}

	fallbacks := make([]steamSaveDirectoryCandidate, 0, len(userDirectories))
	for _, directory := range userDirectories {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if _, known := seenAccounts[directory.accountID]; known {
			continue
		}
		if candidate, ok := s.steamSaveDirectoryCandidate(directory.path, appID); ok {
			fallbacks = append(fallbacks, candidate)
		}
	}
	sort.Slice(fallbacks, func(i, j int) bool {
		if fallbacks[i].remote != fallbacks[j].remote {
			return fallbacks[i].remote
		}
		if !fallbacks[i].modTime.Equal(fallbacks[j].modTime) {
			return fallbacks[i].modTime.After(fallbacks[j].modTime)
		}
		return strings.Compare(fallbacks[i].path, fallbacks[j].path) < 0
	})
	if len(fallbacks) == 0 {
		return "", nil
	}
	return fallbacks[0].path, nil
}

func (s *DiscoveryService) listSteamUserDirectories(ctx context.Context, userdataPath string) ([]steamUserDirectory, error) {
	userdataInfo, err := s.lstat(userdataPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("inspect Steam userdata: %w", err)
	}
	if userdataInfo.Mode()&fs.ModeSymlink != 0 || !userdataInfo.IsDir() {
		return nil, nil
	}

	entries, err := s.readDir(userdataPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read Steam userdata: %w", err)
	}
	directories := make([]steamUserDirectory, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		accountNumber, parseErr := strconv.ParseUint(name, 10, 32)
		if parseErr != nil || accountNumber == 0 || strconv.FormatUint(accountNumber, 10) != name || entry.Type()&fs.ModeSymlink != 0 {
			continue
		}
		path := filepath.Join(userdataPath, name)
		if !PathWithinAssociationDirectory(path, userdataPath) {
			continue
		}
		if _, ok := s.realDirectory(path); !ok {
			continue
		}
		directories = append(directories, steamUserDirectory{
			accountID: uint32(accountNumber),
			path:      filepath.Clean(path),
		})
	}
	sort.Slice(directories, func(i, j int) bool {
		if directories[i].accountID != directories[j].accountID {
			return directories[i].accountID < directories[j].accountID
		}
		return strings.Compare(directories[i].path, directories[j].path) < 0
	})
	return directories, nil
}

func (s *DiscoveryService) readSteamLoginUsers(path string) []steamLoginUser {
	data, err := s.readFile(path)
	if err != nil {
		return nil
	}
	users, err := parseSteamLoginUsers(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	return users
}

func parseSteamLoginUsers(reader io.Reader) ([]steamLoginUser, error) {
	parsed, err := vdf.NewParser(reader).Parse()
	if err != nil {
		return nil, fmt.Errorf("parse Steam login users: %w", err)
	}
	root, ok := mapValueFold(parsed, "users")
	if !ok {
		return nil, errors.New("Steam login users root is missing")
	}
	entries, ok := root.(map[string]interface{})
	if !ok {
		return nil, errors.New("Steam login users root is invalid")
	}

	usersByAccount := make(map[uint32]steamLoginUser, len(entries))
	for rawSteamID, rawEntry := range entries {
		steamID, parseErr := strconv.ParseUint(strings.TrimSpace(rawSteamID), 10, 64)
		if parseErr != nil || steamID < steamID64IndividualAccountBase {
			continue
		}
		accountNumber := steamID - steamID64IndividualAccountBase
		if accountNumber == 0 || accountNumber > uint64(^uint32(0)) {
			continue
		}
		fields, ok := rawEntry.(map[string]interface{})
		if !ok {
			continue
		}
		user := steamLoginUser{accountID: uint32(accountNumber)}
		user.autoLogin = steamLoginUserFlag(fields, "AllowAutoLogin")
		if rawTimestamp, ok := stringValueFold(fields, "Timestamp"); ok {
			user.timestamp, _ = strconv.ParseUint(strings.TrimSpace(rawTimestamp), 10, 64)
		}
		if existing, duplicate := usersByAccount[user.accountID]; !duplicate || steamLoginUserLess(user, existing) {
			usersByAccount[user.accountID] = user
		}
	}

	users := make([]steamLoginUser, 0, len(usersByAccount))
	for _, user := range usersByAccount {
		users = append(users, user)
	}
	sort.Slice(users, func(i, j int) bool { return steamLoginUserLess(users[i], users[j]) })
	return users, nil
}

func steamLoginUserFlag(fields map[string]interface{}, key string) bool {
	value, ok := stringValueFold(fields, key)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func steamLoginUserLess(left, right steamLoginUser) bool {
	if left.autoLogin != right.autoLogin {
		return left.autoLogin
	}
	if left.timestamp != right.timestamp {
		return left.timestamp > right.timestamp
	}
	return left.accountID < right.accountID
}

func (s *DiscoveryService) steamSaveDirectoryCandidate(userDirectory, appID string) (steamSaveDirectoryCandidate, bool) {
	appPath := filepath.Join(userDirectory, appID)
	appInfo, ok := s.realDirectory(appPath)
	if !ok {
		return steamSaveDirectoryCandidate{}, false
	}
	remotePath := filepath.Join(appPath, "remote")
	if remoteInfo, remoteOK := s.realDirectory(remotePath); remoteOK {
		return steamSaveDirectoryCandidate{
			path:    filepath.Clean(remotePath),
			remote:  true,
			modTime: remoteInfo.ModTime(),
		}, true
	}
	return steamSaveDirectoryCandidate{
		path:    filepath.Clean(appPath),
		modTime: appInfo.ModTime(),
	}, true
}

func (s *DiscoveryService) realDirectory(path string) (fs.FileInfo, bool) {
	info, err := s.lstat(path)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return nil, false
	}
	return info, true
}
