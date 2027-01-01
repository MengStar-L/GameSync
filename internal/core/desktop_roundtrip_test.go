package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Exchange only synthetic DAV objects between OS test binaries. With no
// environment variables all three phases run locally as a regression test.
type roundTripDAV struct {
	Files    map[string][]byte
	Baseline SyncAnchor
}

func TestDesktopDAVRoundTrip(t *testing.T) {
	exchange := os.Getenv("GAMESYNC_TEST_EXCHANGE")
	var cloud roundTripDAV
	run := func(phase string) {
		t.Helper()
		ctx := context.Background()
		fake, server := startFakeDav(t)
		client := newTestWebdavClient(t, server.URL)
		if err := client.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		for key, data := range cloud.Files {
			fake.setFile(key, data)
		}
		gateway := &StorageGateway{Catalog: client, Objects: client}
		root := t.TempDir()
		save := filepath.Join(root, "save")
		if err := os.Mkdir(save, 0700); err != nil {
			t.Fatal(err)
		}
		filename := filepath.Join(save, "进度 01.sav")
		g := Game{ID: "portable-game", SavePath: save, StorageAccountID: "test-dav", Sync: SyncConfig{Enabled: true}}
		device := DeviceInfo{ID: "test-" + phase}
		engine := NewEngine()
		write := func(value string, nanos int64) {
			t.Helper()
			if err := os.WriteFile(filename, []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
			stamp := time.Unix(1723000000, nanos).UTC()
			if err := os.Chtimes(filename, stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
		expect := func(value string) {
			t.Helper()
			data, err := os.ReadFile(filename)
			if err != nil || string(data) != value {
				t.Fatalf("%s: %q %v", phase, data, err)
			}
		}
		sync := func(up, down int) {
			t.Helper()
			summary, anchor, err := engine.SyncGameWithGateway(ctx, device, g, gateway, "", nil)
			if err != nil || summary.Status != "success" || summary.Uploaded != up || summary.Downloaded != down {
				t.Fatalf("%s: %+v %v", phase, summary, err)
			}
			g.Anchor = anchor
		}
		switch phase {
		case "send":
			write("Windows 第一章", 123456700)
			sync(1, 0)
			cloud.Baseline = g.Anchor
		case "tablet":
			sync(0, 1)
			expect("Windows 第一章")
			manager := NewBackupManager(engine)
			backup, err := manager.CreateBackup(ctx, g, "manual", "回读", device.ID, root, nil)
			if err != nil {
				t.Fatal(err)
			}
			g.BackupRegistry = []BackupRecord{{SourceDeviceID: device.ID, Filename: backup.Filename, SHA256: backup.SHA256}}
			write("temporary", 120)
			if err = manager.RestoreBackup(ctx, g, backup.ID, root, nil); err != nil {
				t.Fatal(err)
			}
			expect("Windows 第一章")
			write("Linux 第二章", 987654321)
			sync(1, 0)
			sync(0, 0)
		case "receive":
			g.Anchor = cloud.Baseline
			write("Windows 第一章", 123456700)
			sync(0, 1)
			expect("Linux 第二章")
			sync(0, 0)
			info, err := os.Stat(filename)
			if err != nil || info.ModTime().Nanosecond() != 987654300 {
				t.Fatalf("unexpected file timestamp %v %v", info, err)
			}
		default:
			t.Fatal("unknown exchange phase")
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		cloud.Files = map[string][]byte{}
		for k, f := range fake.files {
			cloud.Files[k] = f.data
		}
	}
	if exchange == "" {
		run("send")
		run("tablet")
		run("receive")
		return
	}
	phase := os.Getenv("GAMESYNC_TEST_PHASE")
	if phase != "send" {
		data, err := os.ReadFile(exchange)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(data, &cloud); err != nil {
			t.Fatal(err)
		}
	}
	run(phase)
	if phase != "receive" {
		data, err := json.Marshal(cloud)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(exchange, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
