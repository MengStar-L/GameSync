package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestStorageAccountJSONIsWebdavOnly(t *testing.T) {
	payload, err := json.Marshal(StorageAccount{
		WebdavURL:      "https://dav.example.test",
		WebdavUsername: "alice",
		WebdavPassword: "secret",
		WebdavRoot:     "GameSync",
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(payload)
	for _, required := range []string{"webdavUrl", "webdavUsername", "webdavPassword", "webdavRoot"} {
		if !strings.Contains(text, `"`+required+`"`) {
			t.Fatalf("missing WebDAV field %q in %s", required, text)
		}
	}
	for _, forbidden := range []string{"provider", "accountId", "apiToken", "d1DatabaseId", "r2Bucket", "r2AccessKeyId", "r2SecretAccessKey"} {
		if strings.Contains(text, `"`+forbidden+`"`) {
			t.Fatalf("legacy field %q persisted in %s", forbidden, text)
		}
	}
}

func TestUpsertAccountPreservesVerificationMetadataFromEditablePayload(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	verifiedAt := time.Now().Add(-time.Minute)
	account, err := store.UpsertAccount(StorageAccount{
		WebdavURL:           "https://dav.example.test",
		WebdavUsername:      "alice",
		WebdavPassword:      "secret",
		WebdavRoot:          "GameSync",
		Enabled:             true,
		LastVerifiedAt:      &verifiedAt,
		LastError:           "previous observation",
		VerificationState:   "valid",
		UsedBytes:           42,
		CredentialsBackedUp: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	updated, err := store.UpsertAccount(StorageAccount{
		ID:             account.ID,
		WebdavURL:      account.WebdavURL,
		WebdavUsername: account.WebdavUsername,
		WebdavRoot:     account.WebdavRoot,
		Enabled:        account.Enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.IsPrimary || updated.WebdavPassword != "secret" || updated.VerificationState != "valid" || updated.LastVerifiedAt == nil ||
		!updated.LastVerifiedAt.Equal(verifiedAt) || updated.LastError != "previous observation" ||
		updated.UsedBytes != 42 || !updated.CredentialsBackedUp {
		t.Fatalf("editable payload cleared managed metadata: %+v", updated)
	}
}

func TestRemovedR2CoverReferenceIsNotRecognized(t *testing.T) {
	game := Game{
		CoverPath:           "r2cover://webdav-account/covers/game/hash.jpg",
		CoverSource:         "r2cover://webdav-account/covers/game/hash.jpg",
		CoverCloudAccountID: "webdav-account",
		CoverCloudKey:       "covers/game/hash.jpg",
	}
	if repairGameCoverReferences(&game) {
		t.Fatalf("removed R2 cover reference was rewritten: %+v", game)
	}
	if isPortableCoverValue(game.CoverPath) || coverReferenceUsesAccount(game.CoverSource, game.CoverCloudAccountID) {
		t.Fatalf("removed R2 cover reference was still recognized: %+v", game)
	}
}
