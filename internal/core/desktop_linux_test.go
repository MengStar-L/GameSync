package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSteamLaunchURI(t *testing.T) {
	cmd, err := gameLaunchCommand(Game{SteamAppID: "333600", InstallPath: "/tmp/game.exe"})
	if err != nil || len(cmd.Args) != 2 || cmd.Args[1] != "steam://rungameid/333600" {
		t.Fatalf("invalid launch URI %v", err)
	}
	for _, id := range []string{"-1", "1 2", "42/other", "0"} {
		if _, err := gameLaunchCommand(Game{SteamAppID: id}); err == nil {
			t.Fatal(id)
		}
	}
	if executableInDirectory("/usr/Games/game", "/usr/games") {
		t.Fatal("case-sensitive path match")
	}
}

func TestDesktopSecretRoundTrip(t *testing.T) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Skip("no user session")
	}
	path := t.TempDir()
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	const value = "测试凭据-sample-458"
	store.state.Preferences.RawgAPIKey = value
	if err = store.saveLocked(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(path, "state.json"))
	if err != nil || strings.Contains(string(data), value) || !strings.Contains(string(data), credentialPrefix) {
		t.Fatal("unsealed")
	}
	reopened, err := NewStore(path)
	if err != nil || reopened.Snapshot().Preferences.RawgAPIKey != value {
		t.Fatal("cannot reopen")
	}
}

func TestImportPadBindingPreservesAnchor(t *testing.T) {
	root := t.TempDir()
	save := filepath.Join(root, "saves")
	if err := os.Mkdir(save, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(filepath.Join(root, "desktop"))
	if err != nil {
		t.Fatal(err)
	}
	account, _ := NormalizeStorageAccount(StorageAccount{WebdavURL: "https://example.invalid", WebdavUsername: "example", WebdavPassword: "sample", IsPrimary: true, Enabled: true})
	store.state.Accounts = []StorageAccount{account}
	store.state.Games = []Game{{ID: "one", StorageAccountID: account.ID}, {ID: "two", StorageAccountID: account.ID}}
	binding := PadBinding{Path: save, Rules: SyncConfigFingerprint(nil, nil), Anchor: SyncAnchor{LastRemoteVersion: 3, StorageAccountID: account.ID}}
	changed := binding
	changed.Rules = "different"
	count, err := store.ImportPadBindings("device", account.ID, map[string]PadBinding{"one": binding, "two": changed}, nil, 14)
	if err != nil || count != 1 {
		t.Fatalf("import count=%d err=%v", count, err)
	}
	state := store.Snapshot()
	if state.CatalogSync.Dirty || state.Games[0].Anchor.LastRemoteVersion != 3 || state.Games[1].SavePath != "" {
		t.Fatal("incorrect binding")
	}
	if _, err := store.ImportPadBindings("device", account.ID, nil, nil, 14); err == nil {
		t.Fatal("overwrote existing state")
	}
}

func TestDeviceIndexPreservesLinuxTimeAfterPublishing(t *testing.T) {
	exact := time.Unix(1700000000, 123456789).UTC()
	local := SyncManifest{Files: []ManifestFile{
		{Path: "same", SHA256: "same", ModifiedAt: exact},
		{Path: "changed", SHA256: "old", ModifiedAt: exact},
	}}
	remote := portableFileTimes(local)
	remote.Files[1].SHA256 = "new"
	index := LocalIndexManifest(remote, local, SyncConfig{})
	if index.Files[0].ModifiedAt != exact || index.Files[1].ModifiedAt != remote.Files[1].ModifiedAt ||
		remote.Files[0].ModifiedAt == exact || index.Hash != hashManifestFiles(index.Files) {
		t.Fatal("local precision or downloaded metadata lost")
	}
}
