package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gamesync/internal/core"
)

func TestWritableObjectAccountsUsesOnlyEnabledWebdavConnectionsAndPrefersPrimary(t *testing.T) {
	state := core.AppState{Accounts: []core.StorageAccount{
		{
			ID: "secondary", Enabled: true,
			WebdavURL: "https://secondary.example.test", WebdavUsername: "user", WebdavPassword: "secret",
		},
		{
			ID: "primary", Enabled: true, IsPrimary: true,
			WebdavURL: "https://primary.example.test", WebdavUsername: "user", WebdavPassword: "secret",
		},
		{ID: "incomplete", Enabled: true, WebdavURL: "https://incomplete.example.test"},
	}}

	accounts := writableObjectAccounts(state)
	if len(accounts) != 2 || accounts[0].ID != "primary" || accounts[1].ID != "secondary" {
		t.Fatalf("writable accounts = %+v", accounts)
	}
}

func TestReferencedBackupAccountsIncludesDisabledHistoricalAccount(t *testing.T) {
	deletedAt := time.Now().UTC()
	disabled := core.StorageAccount{
		ID: "old-dav", Enabled: false,
		WebdavURL: "https://old.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	}
	state := core.AppState{Accounts: []core.StorageAccount{disabled}}
	game := core.Game{BackupRegistry: []core.BackupRecord{{
		Filename: "backup.zip", AccountID: disabled.ID, DeletedAt: &deletedAt,
		Status: core.BackupStatusPendingDelete, PendingDelete: true,
	}}}

	if accounts := writableObjectAccounts(state); len(accounts) != 0 {
		t.Fatalf("disabled account was writable: %+v", accounts)
	}
	accounts := referencedBackupAccounts(state, game)
	if len(accounts) != 1 || accounts[0].ID != disabled.ID {
		t.Fatalf("historical read accounts = %+v", accounts)
	}
}

func TestOrderedBackupAccountsFailsClosedForExplicitRoutes(t *testing.T) {
	available := core.StorageAccount{
		ID: "available", Enabled: true, IsPrimary: true,
		WebdavURL: "https://available.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	}
	disabled := core.StorageAccount{
		ID: "disabled", Enabled: false,
		WebdavURL: "https://disabled.example.test", WebdavUsername: "user", WebdavPassword: "secret",
	}
	state := core.AppState{Accounts: []core.StorageAccount{available, disabled}}
	tests := []struct {
		name       string
		game       core.Game
		backupType string
		want       string
	}{
		{name: "manual exact", game: core.Game{BackupStorageAccountID: available.ID}, backupType: "manual", want: available.ID},
		{name: "manual disabled", game: core.Game{BackupStorageAccountID: disabled.ID}, backupType: "manual"},
		{name: "manual missing", game: core.Game{BackupStorageAccountID: "missing"}, backupType: "manual"},
		{name: "auto exact", game: core.Game{AutoBackupAccountID: available.ID}, backupType: "auto", want: available.ID},
		{name: "auto disabled", game: core.Game{AutoBackupAccountID: disabled.ID, StorageAccountID: available.ID}, backupType: "auto"},
		{name: "auto missing", game: core.Game{AutoBackupAccountID: "missing", StorageAccountID: available.ID}, backupType: "auto"},
		{name: "legacy storage disabled", game: core.Game{StorageAccountID: disabled.ID}, backupType: "manual"},
		{name: "unrouted legacy", game: core.Game{}, backupType: "manual", want: available.ID},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			accounts := orderedBackupAccounts(state, test.game, test.backupType)
			if test.want == "" {
				if len(accounts) != 0 {
					t.Fatalf("explicit route fell back to %+v", accounts)
				}
				return
			}
			if len(accounts) != 1 || accounts[0].ID != test.want {
				t.Fatalf("selected accounts = %+v, want %s", accounts, test.want)
			}
		})
	}
}

func TestBackupRecordHelpersDistinguishSameFilenameAcrossDevices(t *testing.T) {
	game := core.Game{BackupRegistry: []core.BackupRecord{
		{Filename: "same.zip", SourceDeviceID: "device-a", Name: "A"},
		{Filename: "same.zip", SourceDeviceID: "device-b", Name: "B"},
	}}
	recordB := game.BackupRegistry[1]
	recordB.Name = "B updated"
	upsertBackupRecord(&game, recordB)

	if len(game.BackupRegistry) != 2 {
		t.Fatalf("registry length = %d", len(game.BackupRegistry))
	}
	recordA, _, ok := findBackupRecord(game, "device-a:same.zip")
	if !ok || recordA.Name != "A" {
		t.Fatalf("device-a record changed: %+v, %v", recordA, ok)
	}
	updatedB, _, ok := findBackupRecord(game, "device-b:same.zip")
	if !ok || updatedB.Name != "B updated" {
		t.Fatalf("device-b record was not updated: %+v, %v", updatedB, ok)
	}
}

func TestCleanupOlderAutoBackupsOnlyTouchesCurrentDevice(t *testing.T) {
	dataDir := t.TempDir()
	oldA := core.BackupRecord{Filename: "old-a.zip", SourceDeviceID: "device-a", Type: "auto", Status: core.BackupStatusReady, CreatedAt: time.Unix(1, 0)}
	newA := core.BackupRecord{Filename: "new-a.zip", SourceDeviceID: "device-a", Type: "auto", Status: core.BackupStatusReady, CreatedAt: time.Unix(2, 0)}
	oldB := core.BackupRecord{Filename: "old-b.zip", SourceDeviceID: "device-b", Type: "auto", Status: core.BackupStatusReady, CreatedAt: time.Unix(1, 0)}
	game := core.Game{ID: "game", BackupRegistry: []core.BackupRecord{oldA, oldB, newA}}
	for _, record := range game.BackupRegistry {
		path := core.BackupLocalPathForRecord(dataDir, game.ID, record)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(core.BackupRecordID(record)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	queued := cleanupOlderAutoBackupArtifacts(&game, newA, dataDir)
	if len(game.BackupRegistry) != 3 {
		t.Fatalf("registry after cleanup = %+v", game.BackupRegistry)
	}
	if len(queued) != 1 || queued[0] != core.BackupRecordID(oldA) {
		t.Fatalf("queued deletions = %v; want old device-a backup", queued)
	}
	deletedA, _, ok := findBackupRecord(game, core.BackupRecordID(oldA))
	if !ok || deletedA.DeletedAt == nil || deletedA.Status != core.BackupStatusPendingDelete || !deletedA.PendingDelete {
		t.Fatalf("old device-a backup was not tombstoned: %+v", deletedA)
	}
	if _, _, ok := findBackupRecord(game, core.BackupRecordID(oldB)); !ok {
		t.Fatal("another device's automatic backup was removed")
	}
	if _, err := os.Stat(core.BackupLocalPathForRecord(dataDir, game.ID, oldA)); err != nil {
		t.Fatalf("old device-a cache was removed before remote deletion: %v", err)
	}
	if _, err := os.Stat(core.BackupLocalPathForRecord(dataDir, game.ID, oldB)); err != nil {
		t.Fatalf("device-b cache was removed: %v", err)
	}
}
