package steam

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const steamID64AccountBase = uint64(76561197960265728)

func TestResolveSteamSaveDirectoryHintPrefersAutoLoginRemote(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	autoAccount := uint64(42)
	newerAccount := uint64(84)
	autoRemote := filepath.Join(root, "userdata", strconv.FormatUint(autoAccount, 10), "123", "remote")
	newerRemote := filepath.Join(root, "userdata", strconv.FormatUint(newerAccount, 10), "123", "remote")
	mustMakeDirectory(t, autoRemote)
	mustMakeDirectory(t, newerRemote)
	writeSteamLoginUsersFixture(t, root, fmt.Sprintf(`
		"%d" { "AllowAutoLogin" "1" "Timestamp" "100" }
		"%d" { "Timestamp" "200" }
	`, steamID64AccountBase+autoAccount, steamID64AccountBase+newerAccount))

	service := savePathTestService(root)
	got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if got != autoRemote {
		t.Fatalf("hint = %q, want auto-login remote %q", got, autoRemote)
	}
}

func TestResolveSteamSaveDirectoryHintDoesNotTreatMostRecentAsAutoLogin(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	autoAccount := uint64(42)
	mostRecentAccount := uint64(84)
	autoRemote := filepath.Join(root, "userdata", strconv.FormatUint(autoAccount, 10), "123", "remote")
	mostRecentRemote := filepath.Join(root, "userdata", strconv.FormatUint(mostRecentAccount, 10), "123", "remote")
	mustMakeDirectory(t, autoRemote)
	mustMakeDirectory(t, mostRecentRemote)
	writeSteamLoginUsersFixture(t, root, fmt.Sprintf(`
		"%d" { "AllowAutoLogin" "1" "MostRecent" "0" "Timestamp" "100" }
		"%d" { "AllowAutoLogin" "0" "MostRecent" "1" "Timestamp" "200" }
	`, steamID64AccountBase+autoAccount, steamID64AccountBase+mostRecentAccount))

	service := savePathTestService(root)
	got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if got != autoRemote {
		t.Fatalf("hint = %q, want actual auto-login remote %q", got, autoRemote)
	}
}

func TestResolveSteamSaveDirectoryHintUsesLoginTimestampBeforeRemote(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	olderAccount := uint64(42)
	newerAccount := uint64(84)
	olderRemote := filepath.Join(root, "userdata", strconv.FormatUint(olderAccount, 10), "123", "remote")
	newerAppRoot := filepath.Join(root, "userdata", strconv.FormatUint(newerAccount, 10), "123")
	mustMakeDirectory(t, olderRemote)
	mustMakeDirectory(t, newerAppRoot)
	writeSteamLoginUsersFixture(t, root, fmt.Sprintf(`
		"%d" { "Timestamp" "100" }
		"%d" { "Timestamp" "200" }
	`, steamID64AccountBase+olderAccount, steamID64AccountBase+newerAccount))

	service := savePathTestService(root)
	got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if got != newerAppRoot {
		t.Fatalf("hint = %q, want newer account app root %q", got, newerAppRoot)
	}
}

func TestResolveSteamSaveDirectoryHintRanksUnlistedAccounts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	plainRoot := filepath.Join(root, "userdata", "100", "123")
	olderRemote := filepath.Join(root, "userdata", "200", "123", "remote")
	newerRemote := filepath.Join(root, "userdata", "300", "123", "remote")
	mustMakeDirectory(t, plainRoot)
	mustMakeDirectory(t, olderRemote)
	mustMakeDirectory(t, newerRemote)
	writeFileFixture(t, filepath.Join(root, "config", "loginusers.vdf"), `"users" { broken`)

	oldTime := time.Unix(100, 0)
	newTime := time.Unix(200, 0)
	newestPlainTime := time.Unix(300, 0)
	if err := os.Chtimes(olderRemote, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newerRemote, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(plainRoot, newestPlainTime, newestPlainTime); err != nil {
		t.Fatal(err)
	}

	service := savePathTestService(root)
	got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if got != newerRemote {
		t.Fatalf("hint = %q, want newest remote %q", got, newerRemote)
	}
}

func TestResolveSteamSaveDirectoryHintUsesStablePathTieBreak(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	first := filepath.Join(root, "userdata", "10", "123", "remote")
	second := filepath.Join(root, "userdata", "20", "123", "remote")
	mustMakeDirectory(t, first)
	mustMakeDirectory(t, second)
	tie := time.Unix(100, 0)
	for _, path := range []string{first, second} {
		if err := os.Chtimes(path, tie, tie); err != nil {
			t.Fatal(err)
		}
	}

	service := savePathTestService(root)
	got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if got != first {
		t.Fatalf("hint = %q, want stable first path %q", got, first)
	}
}

func TestResolveSteamSaveDirectoryHintSkipsSymlinkDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	accountRoot := filepath.Join(root, "userdata", "42")
	appRoot := filepath.Join(accountRoot, "123")
	remote := filepath.Join(appRoot, "remote")
	mustMakeDirectory(t, remote)

	tests := []struct {
		name    string
		symlink string
		want    string
	}{
		{name: "remote", symlink: remote, want: appRoot},
		{name: "app root", symlink: appRoot, want: ""},
		{name: "account root", symlink: accountRoot, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service := savePathTestService(root)
			service.lstat = func(path string) (fs.FileInfo, error) {
				if filepath.Clean(path) == filepath.Clean(test.symlink) {
					return savePathFixtureInfo{name: filepath.Base(path), mode: fs.ModeSymlink}, nil
				}
				return os.Lstat(path)
			}
			got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("hint = %q, want %q", got, test.want)
			}
		})
	}
}

func TestResolveSteamSaveDirectoryHintRejectsSymlinkedUserdataBeforeEnumeration(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	userdata := filepath.Join(root, "userdata")
	mustMakeDirectory(t, userdata)

	service := savePathTestService(root)
	service.lstat = func(path string) (fs.FileInfo, error) {
		if filepath.Clean(path) == filepath.Clean(userdata) {
			return savePathFixtureInfo{name: "userdata", mode: fs.ModeSymlink}, nil
		}
		return os.Lstat(path)
	}
	service.readDir = func(path string) ([]os.DirEntry, error) {
		t.Fatalf("symlinked userdata was enumerated: %s", path)
		return nil, nil
	}

	got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("hint = %q, want empty", got)
	}
}

func TestResolveSteamSaveDirectoryHintRejectsNonCanonicalAccountDirectories(t *testing.T) {
	for _, accountDirectory := range []string{" 42", "+42", "0042"} {
		t.Run(strings.ReplaceAll(accountDirectory, " ", "space"), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "Steam")
			invalidRemote := filepath.Join(root, "userdata", accountDirectory, "123", "remote")
			mustMakeDirectory(t, invalidRemote)

			service := savePathTestService(root)
			got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
			if err != nil {
				t.Fatal(err)
			}
			if got != "" {
				t.Fatalf("hint = %q for non-canonical account directory %q, want empty", got, accountDirectory)
			}
		})
	}
}

func TestResolveSteamSaveDirectoryHintNormalizesAppID(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	want := filepath.Join(root, "userdata", "42", "123", "remote")
	mustMakeDirectory(t, want)

	service := savePathTestService(root)
	got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), " 000123 ")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
}

func TestResolveSteamSaveDirectoryHintRejectsInvalidAppIDs(t *testing.T) {
	for _, appID := range []string{"", "0", "-1", "not-a-number", `42/../43`, "4294967296"} {
		t.Run(strings.ReplaceAll(appID, "/", "_"), func(t *testing.T) {
			service := NewDiscoveryService()
			service.locateRoot = func() (string, error) {
				t.Fatal("invalid AppID reached Steam root lookup")
				return "", nil
			}
			_, err := service.ResolveSteamSaveDirectoryHint(context.Background(), appID)
			if !errors.Is(err, ErrSteamAppIDInvalid) {
				t.Fatalf("err = %v, want ErrSteamAppIDInvalid", err)
			}
		})
	}
}

func TestResolveSteamSaveDirectoryHintReturnsEmptyWithoutAppData(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	mustMakeDirectory(t, filepath.Join(root, "userdata", "42"))
	service := savePathTestService(root)

	got, err := service.ResolveSteamSaveDirectoryHint(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("hint = %q, want empty", got)
	}
}

func TestResolveSteamSaveDirectoryHintHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) {
		t.Fatal("cancelled resolution reached Steam root lookup")
		return "", nil
	}

	_, err := service.ResolveSteamSaveDirectoryHint(ctx, "123")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func savePathTestService(root string) *DiscoveryService {
	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) { return root, nil }
	return service
}

func writeSteamLoginUsersFixture(t *testing.T, root, entries string) {
	t.Helper()
	writeFileFixture(t, filepath.Join(root, "config", "loginusers.vdf"), `"users" {`+entries+`}`)
}

func mustMakeDirectory(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

type savePathFixtureInfo struct {
	name string
	mode fs.FileMode
}

func (i savePathFixtureInfo) Name() string       { return i.name }
func (i savePathFixtureInfo) Size() int64        { return 0 }
func (i savePathFixtureInfo) Mode() fs.FileMode  { return i.mode }
func (i savePathFixtureInfo) ModTime() time.Time { return time.Time{} }
func (i savePathFixtureInfo) IsDir() bool        { return i.mode.IsDir() }
func (i savePathFixtureInfo) Sys() any           { return nil }
