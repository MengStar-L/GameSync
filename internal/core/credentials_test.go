package core

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestDecryptAccountCredentialsRejectsMismatchedRevision(t *testing.T) {
	oldAccount := StorageAccount{
		ID: "account-1", WebdavPassword: "old-secret", CredentialRevision: "revision-1",
	}
	blob, err := EncryptAccountCredentials(oldAccount, "recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	currentAccount := StorageAccount{ID: oldAccount.ID, CredentialRevision: "revision-2"}

	restored, err := DecryptAccountCredentials(currentAccount, blob, "recovery-password")
	if err == nil {
		t.Fatal("credential blob from an old account revision was accepted")
	}
	if restored.WebdavPassword != "" {
		t.Fatalf("mismatched credential blob changed the current password: %+v", restored)
	}
}

func TestDecryptAccountCredentialsUsesBoundAccountIDAfterIdentityChange(t *testing.T) {
	oldAccount := StorageAccount{
		ID: "legacy-account", WebdavPassword: "secret", CredentialRevision: "revision-1",
	}
	blob, err := EncryptAccountCredentials(oldAccount, "recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	if blob.BoundAccountID != oldAccount.ID {
		t.Fatalf("bound account id = %q, want %q", blob.BoundAccountID, oldAccount.ID)
	}

	currentAccount := oldAccount
	currentAccount.ID = "canonical-account"
	currentAccount.WebdavPassword = ""
	restored, err := DecryptAccountCredentials(currentAccount, blob, "recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	if restored.WebdavPassword != oldAccount.WebdavPassword {
		t.Fatalf("restored password = %q, want original", restored.WebdavPassword)
	}
}

func TestDecryptAccountCredentialsRejectsMalformedFieldsWithoutPanicking(t *testing.T) {
	account := StorageAccount{
		ID: "account-1", WebdavPassword: "secret", CredentialRevision: "revision-1",
	}
	valid, err := EncryptAccountCredentials(account, "recovery-password")
	if err != nil {
		t.Fatal(err)
	}
	account.WebdavPassword = ""

	tests := []struct {
		name   string
		mutate func(*EncryptedCredentialBlob)
	}{
		{
			name: "short nonce",
			mutate: func(blob *EncryptedCredentialBlob) {
				blob.Nonce = base64.StdEncoding.EncodeToString(make([]byte, 11))
			},
		},
		{
			name: "short salt",
			mutate: func(blob *EncryptedCredentialBlob) {
				blob.Salt = base64.StdEncoding.EncodeToString(make([]byte, 15))
			},
		},
		{
			name: "short ciphertext",
			mutate: func(blob *EncryptedCredentialBlob) {
				blob.Ciphertext = base64.StdEncoding.EncodeToString(make([]byte, 15))
			},
		},
		{
			name: "oversized account binding",
			mutate: func(blob *EncryptedCredentialBlob) {
				blob.BoundAccountID = strings.Repeat("a", 1025)
			},
		},
		{
			name: "oversized salt field",
			mutate: func(blob *EncryptedCredentialBlob) {
				blob.Salt = strings.Repeat("A", 65)
			},
		},
		{
			name: "oversized ciphertext field",
			mutate: func(blob *EncryptedCredentialBlob) {
				blob.Ciphertext = strings.Repeat("A", 128*1024+1)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			blob := valid
			test.mutate(&blob)
			restored, err := DecryptAccountCredentials(account, blob, "recovery-password")
			if err == nil {
				t.Fatalf("malformed credential package was accepted: %+v", blob)
			}
			if restored.WebdavPassword != "" {
				t.Fatalf("malformed credential package changed the account: %+v", restored)
			}
		})
	}
}
