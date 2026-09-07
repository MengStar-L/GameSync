package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"gamesync/internal/core"
)

func normalizeRemoteCatalogForMerge(catalog core.RemoteCatalog, encrypted map[string]core.EncryptedCredentialBlob) (core.RemoteCatalog, map[string]core.EncryptedCredentialBlob) {
	normalized, aliases := core.NormalizeRemoteCatalogWebdavIdentities(catalog, time.Now())
	if len(aliases) == 0 {
		return normalized, encrypted
	}
	credentials := make(map[string]core.EncryptedCredentialBlob, len(encrypted))
	for id, blob := range encrypted {
		if aliases[id] == "" {
			credentials[id] = blob
		}
	}
	for id, blob := range encrypted {
		if replacement := aliases[id]; replacement != "" {
			if _, exists := credentials[replacement]; !exists {
				if strings.TrimSpace(blob.BoundAccountID) == "" {
					blob.BoundAccountID = id
				}
				credentials[replacement] = blob
			}
		}
	}
	return normalized, credentials
}

func encryptCatalogCredentials(accounts []core.StorageAccount, password string) (map[string]core.EncryptedCredentialBlob, error) {
	encrypted := make(map[string]core.EncryptedCredentialBlob, len(accounts))
	password = strings.TrimSpace(password)
	if password == "" {
		return encrypted, nil
	}
	for _, account := range accounts {
		if strings.TrimSpace(account.ID) == "" || !catalogAccountHasWritableCredentials(account) {
			continue
		}
		blob, err := core.EncryptAccountCredentials(account, password)
		if err != nil {
			return nil, err
		}
		encrypted[account.ID] = blob
	}
	return encrypted, nil
}

func decryptCatalogCredentials(catalog core.RemoteCatalog, encrypted map[string]core.EncryptedCredentialBlob, password string) (core.RemoteCatalog, map[string]error) {
	failures := map[string]error{}
	password = strings.TrimSpace(password)
	for index := range catalog.Accounts {
		account := catalog.Accounts[index]
		blob, ok := encrypted[account.ID]
		if !ok {
			account.CredentialsBackedUp = false
			catalog.Accounts[index] = account
			continue
		}
		if !credentialBlobMatchesAccount(account, blob) {
			failures[account.ID] = errors.New("credential package belongs to an older account revision")
			account.CredentialsBackedUp = false
			account.VerificationState = "invalid"
			account.LastError = msgRecoveryPasswordDecryptFailed
			catalog.Accounts[index] = account
			continue
		}
		if password == "" {
			continue
		}
		decrypted, err := core.DecryptAccountCredentials(account, blob, password)
		if err == nil && !catalogAccountHasWritableCredentials(decrypted) {
			err = errors.New("decrypted credential package is missing WebDAV credentials")
		}
		if err != nil {
			failures[account.ID] = err
			account.CredentialsBackedUp = false
			account.VerificationState = "invalid"
			account.LastError = msgRecoveryPasswordDecryptFailed
		} else {
			account = decrypted
			account.CredentialsBackedUp = true
			account.VerificationState = "pending"
			account.LastError = ""
		}
		catalog.Accounts[index] = account
	}
	return catalog, failures
}

func catalogCredentialFailure(failures map[string]error) error {
	if len(failures) == 0 {
		return nil
	}
	return errors.New(msgRecoveryPasswordDecryptFailed)
}

func mergeCatalogCredentialBlobs(existing map[string]core.EncryptedCredentialBlob, updates map[string]core.EncryptedCredentialBlob, accounts []core.StorageAccount) map[string]core.EncryptedCredentialBlob {
	active := make(map[string]core.StorageAccount, len(accounts))
	for _, account := range accounts {
		if id := strings.TrimSpace(account.ID); id != "" {
			active[id] = account
		}
	}
	merged := make(map[string]core.EncryptedCredentialBlob, len(active))
	for id, blob := range existing {
		if account, ok := active[id]; ok && credentialBlobMatchesAccount(account, blob) {
			merged[id] = blob
		}
	}
	for id, blob := range updates {
		if account, ok := active[id]; ok && credentialBlobMatchesAccount(account, blob) {
			merged[id] = blob
		}
	}
	return merged
}

func prepareCatalogCredentialsForSave(ctx context.Context, catalogStore core.CatalogStore, catalog core.RemoteCatalog, password string) (map[string]core.EncryptedCredentialBlob, error) {
	remote, existing, err := catalogStore.LoadRemoteCatalog(ctx)
	if err != nil {
		return nil, err
	}
	remote, existing = normalizeRemoteCatalogForMerge(remote, existing)
	updates, err := encryptCatalogCredentials(catalog.Accounts, password)
	if err != nil {
		return nil, err
	}
	remoteAccounts := make(map[string]core.StorageAccount, len(remote.Accounts))
	for _, account := range remote.Accounts {
		if id := strings.TrimSpace(account.ID); id != "" && catalogAccountIsActive(remote, account) {
			remoteAccounts[id] = account
		}
	}
	accountsRequiringExistingBlob := make([]core.StorageAccount, 0)
	for _, account := range catalog.Accounts {
		id := strings.TrimSpace(account.ID)
		if id == "" || !catalogAccountIsActive(catalog, account) {
			continue
		}
		if _, replacing := updates[id]; replacing {
			continue
		}
		blob, preserving := existing[id]
		if !preserving {
			continue
		}
		if credentialBlobMatchesAccount(account, blob) {
			accountsRequiringExistingBlob = append(accountsRequiringExistingBlob, account)
			continue
		}
		remoteAccount, active := remoteAccounts[id]
		localCredentialChangeIsNewer := !account.CredentialsBackedUp && account.CatalogUpdatedAt.After(remoteAccount.CatalogUpdatedAt)
		if active && credentialBlobMatchesAccount(remoteAccount, blob) && !localCredentialChangeIsNewer {
			return nil, errors.New("远端账号凭据版本与本地不一致，请先输入恢复密码后重新同步")
		}
	}
	_, failures := decryptCatalogCredentials(core.RemoteCatalog{Accounts: accountsRequiringExistingBlob}, existing, password)
	if err := catalogCredentialFailure(failures); err != nil {
		return nil, err
	}
	return mergeCatalogCredentialBlobs(existing, updates, catalog.Accounts), nil
}

func catalogAccountIsActive(catalog core.RemoteCatalog, account core.StorageAccount) bool {
	deletedAt, deleted := catalog.Tombstones.Accounts[account.ID]
	return !deleted || account.CatalogUpdatedAt.After(deletedAt)
}

func catalogAccountHasWritableCredentials(account core.StorageAccount) bool {
	return strings.TrimSpace(account.WebdavURL) != "" &&
		strings.TrimSpace(account.WebdavUsername) != "" &&
		strings.TrimSpace(account.WebdavPassword) != ""
}

func credentialBlobMatchesAccount(account core.StorageAccount, blob core.EncryptedCredentialBlob) bool {
	return strings.TrimSpace(account.CredentialRevision) == strings.TrimSpace(blob.AccountRevision)
}

func catalogCredentialsAreCurrent(accounts []core.StorageAccount, encrypted map[string]core.EncryptedCredentialBlob) bool {
	if len(accounts) == 0 {
		return true
	}
	for _, account := range accounts {
		blob, ok := encrypted[account.ID]
		if !ok || !credentialBlobMatchesAccount(account, blob) {
			return false
		}
	}
	return true
}

func prepareCatalogForOrdinaryMerge(local core.AppState, catalog core.RemoteCatalog, encrypted map[string]core.EncryptedCredentialBlob, password string) (core.RemoteCatalog, map[string]error) {
	localByID := make(map[string]core.StorageAccount, len(local.Accounts))
	primaryID := ""
	for _, account := range local.Accounts {
		localByID[account.ID] = account
		if account.IsPrimary {
			primaryID = account.ID
		}
	}

	for index := range catalog.Accounts {
		remote := &catalog.Accounts[index]
		if localAccount, ok := localByID[remote.ID]; ok {
			mergeAccountSecrets(remote, localAccount)
		}
	}
	catalog, failures := decryptCatalogCredentials(catalog, encrypted, password)
	for index := range catalog.Accounts {
		account := &catalog.Accounts[index]
		if account.ID == primaryID {
			account.IsPrimary = true
			account.Enabled = true
			continue
		}
		account.IsPrimary = false
		if !catalogAccountHasWritableCredentials(*account) {
			account.Enabled = false
			if account.VerificationState == "" {
				account.VerificationState = "invalid"
			}
		}
	}
	return catalog, failures
}

func mergeAccountSecrets(target *core.StorageAccount, source core.StorageAccount) {
	if target == nil {
		return
	}
	if target.WebdavPassword == "" && credentialBlobMatchesAccount(*target, core.EncryptedCredentialBlob{AccountRevision: source.CredentialRevision}) {
		target.WebdavPassword = source.WebdavPassword
	}
}
