package main

import (
	"testing"
	"time"

	"gamesync/internal/core"
)

func storageSwitchTestAccount(t *testing.T, name, serverURL, username, password string) core.StorageAccount {
	t.Helper()
	account, err := core.NormalizeStorageAccount(core.StorageAccount{
		Name: name, WebdavURL: serverURL, WebdavRoot: "GameSync", WebdavUsername: username, WebdavPassword: password,
	})
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func TestResolveStorageSwitchTargetReusesStoredAccount(t *testing.T) {
	primary := storageSwitchTestAccount(t, "WebDAV A", "https://dav-a.example.test", "alice", "source-secret")
	primary.IsPrimary = true
	primary.Enabled = true
	targetAccount := storageSwitchTestAccount(t, "WebDAV B", "https://dav-b.example.test", "bob", "stored-secret")
	state := core.AppState{Accounts: []core.StorageAccount{primary, targetAccount}}

	target, err := resolveStorageSwitchTarget(state, core.StorageSwitchRequest{ExistingAccountID: targetAccount.ID})
	if err != nil {
		t.Fatal(err)
	}
	if target.ID != targetAccount.ID || target.WebdavPassword != "stored-secret" {
		t.Fatalf("stored account was not reused: %+v", target)
	}
}

func TestResolveStorageSwitchTargetRejectsCurrentNamespace(t *testing.T) {
	primary := storageSwitchTestAccount(t, "WebDAV A", "https://dav.example.test/root/", "alice", "source-secret")
	primary.IsPrimary = true
	primary.Enabled = true
	sameNamespace := core.StorageAccount{
		ID: "spoofed-id", Name: "Same WebDAV", WebdavURL: "HTTPS://DAV.EXAMPLE.TEST:443/root",
		WebdavRoot: "/GameSync/", WebdavUsername: "alice", WebdavPassword: "different-secret",
	}

	state := core.AppState{Accounts: []core.StorageAccount{primary}}
	for _, request := range []core.StorageSwitchRequest{
		{ExistingAccountID: primary.ID},
		{NewAccount: &sameNamespace},
	} {
		_, err := resolveStorageSwitchTarget(state, request)
		if err == nil || err.Error() != msgStorageSwitchSameNamespace {
			t.Fatalf("expected same-namespace rejection for %+v, got %v", request, err)
		}
	}
}

func TestResolveStorageSwitchTargetRejectsRetiredNamespace(t *testing.T) {
	primary := storageSwitchTestAccount(t, "WebDAV A", "https://dav-a.example.test", "alice", "source-secret")
	primary.IsPrimary = true
	primary.Enabled = true
	retired := storageSwitchTestAccount(t, "WebDAV B", "https://dav-b.example.test", "bob", "retired-secret")
	deletedAt := time.Now().UTC()
	retired.CatalogUpdatedAt = deletedAt.Add(-time.Minute)
	state := core.AppState{
		Accounts: []core.StorageAccount{primary, retired},
		Tombstones: core.CatalogTombstones{Accounts: map[string]time.Time{
			retired.ID: deletedAt,
		}},
	}

	spoofedNewAccount := retired
	spoofedNewAccount.ID = "request-supplied-id"
	spoofedNewAccount.CatalogUpdatedAt = deletedAt.Add(time.Hour)
	for _, request := range []core.StorageSwitchRequest{
		{ExistingAccountID: retired.ID},
		{NewAccount: &spoofedNewAccount},
	} {
		_, err := resolveStorageSwitchTarget(state, request)
		if err == nil || err.Error() != msgStorageSwitchTargetRetired {
			t.Fatalf("expected retired-target rejection for %+v, got %v", request, err)
		}
	}

	delete(state.Tombstones.Accounts, retired.ID)
	if _, err := resolveStorageSwitchTarget(state, core.StorageSwitchRequest{ExistingAccountID: retired.ID}); err != nil {
		t.Fatalf("target remained blocked after its tombstone was explicitly cleared: %v", err)
	}
}

func TestResolveStorageSwitchTargetAcceptsDifferentWebdavNamespaces(t *testing.T) {
	primary := storageSwitchTestAccount(t, "WebDAV A", "https://dav.example.test/root", "alice", "source-secret")
	primary.IsPrimary = true
	primary.Enabled = true
	state := core.AppState{Accounts: []core.StorageAccount{primary}}

	for name, candidate := range map[string]core.StorageAccount{
		"server": {WebdavURL: "https://dav-b.example.test/root", WebdavRoot: "GameSync", WebdavUsername: "alice", WebdavPassword: "secret"},
		"root":   {WebdavURL: primary.WebdavURL, WebdavRoot: "GameSync-Next", WebdavUsername: "alice", WebdavPassword: "secret"},
		"user":   {WebdavURL: primary.WebdavURL, WebdavRoot: primary.WebdavRoot, WebdavUsername: "bob", WebdavPassword: "secret"},
	} {
		t.Run(name, func(t *testing.T) {
			target, err := resolveStorageSwitchTarget(state, core.StorageSwitchRequest{NewAccount: &candidate})
			if err != nil {
				t.Fatal(err)
			}
			if target.ID == primary.ID {
				t.Fatalf("distinct WebDAV namespace reused primary identity: %+v", target)
			}
		})
	}
}

func TestResolveStorageSwitchTargetRequiresExactlyOneTarget(t *testing.T) {
	primary := storageSwitchTestAccount(t, "WebDAV A", "https://dav-a.example.test", "alice", "source-secret")
	primary.IsPrimary = true
	primary.Enabled = true
	storedTarget := storageSwitchTestAccount(t, "WebDAV B", "https://dav-b.example.test", "bob", "stored-secret")
	newTarget := core.StorageAccount{WebdavURL: "https://dav-c.example.test", WebdavUsername: "carol", WebdavPassword: "new-secret"}
	state := core.AppState{Accounts: []core.StorageAccount{primary, storedTarget}}

	for _, request := range []core.StorageSwitchRequest{
		{},
		{ExistingAccountID: storedTarget.ID, NewAccount: &newTarget},
	} {
		if _, err := resolveStorageSwitchTarget(state, request); err == nil {
			t.Fatalf("expected invalid target request to fail: %+v", request)
		}
	}
}

func TestResolveStorageSwitchTargetNormalizesNewAccountIdentity(t *testing.T) {
	primary := storageSwitchTestAccount(t, "WebDAV A", "https://dav-a.example.test", "alice", "source-secret")
	primary.IsPrimary = true
	primary.Enabled = true
	newAccount := core.StorageAccount{
		ID: "spoofed-existing-id", Name: "WebDAV B", WebdavURL: "HTTPS://DAV-B.EXAMPLE.TEST:443/root/",
		WebdavRoot: "/GameSync/", WebdavUsername: "bob", WebdavPassword: "new-secret",
	}
	expected, err := core.NormalizeStorageAccount(newAccount)
	if err != nil {
		t.Fatal(err)
	}

	target, err := resolveStorageSwitchTarget(core.AppState{Accounts: []core.StorageAccount{primary}}, core.StorageSwitchRequest{NewAccount: &newAccount})
	if err != nil {
		t.Fatal(err)
	}
	if target.ID != expected.ID || target.ID == newAccount.ID {
		t.Fatalf("new account identity was not canonicalized: got=%+v expected=%+v", target, expected)
	}
}
