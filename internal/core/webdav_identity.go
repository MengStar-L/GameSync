package core

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	pathpkg "path"
	"strings"
	"time"
)

const webdavStableIDPrefix = "webdav-"

// NormalizeStorageAccount uses the canonical WebDAV namespace as the account identity.
func NormalizeStorageAccount(account StorageAccount) (StorageAccount, error) {
	canonicalURL, err := normalizeWebdavURL(account.WebdavURL)
	if err != nil {
		return StorageAccount{}, err
	}
	root := normalizeWebdavRoot(account.WebdavRoot)
	username := strings.TrimSpace(account.WebdavUsername)
	hash := sha256.Sum256([]byte(canonicalURL + "\n" + root + "\n" + username))
	account.WebdavURL = canonicalURL
	account.WebdavRoot = root
	account.WebdavUsername = username
	account.ID = webdavStableIDPrefix + hex.EncodeToString(hash[:])
	return account, nil
}

func normalizeWebdavURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return "", errors.New(msgWebdavURLInvalid)
	}
	hostname := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if (parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		parsed.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		parsed.Host = "[" + hostname + "]"
	} else {
		parsed.Host = hostname
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.RawPath = ""
	cleanedPath := pathpkg.Clean("/" + strings.Trim(strings.TrimSpace(parsed.Path), "/"))
	if cleanedPath == "/" || cleanedPath == "." {
		parsed.Path = ""
	} else {
		parsed.Path = strings.TrimRight(cleanedPath, "/")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func normalizeWebdavRoot(raw string) string {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	root := strings.Trim(pathpkg.Clean("/"+strings.Trim(raw, "/")), "/")
	if root == "" || root == "." {
		return webdavDefaultRoot
	}
	return root
}

func mergeSameStorageAccount(current, candidate StorageAccount) StorageAccount {
	merged := current
	if candidate.CatalogUpdatedAt.After(merged.CatalogUpdatedAt) {
		merged.Name = candidate.Name
		merged.CatalogUpdatedAt = candidate.CatalogUpdatedAt
	}
	credentials := preferredWebdavCredentials(current, candidate)
	merged.WebdavUsername = credentials.WebdavUsername
	merged.WebdavPassword = credentials.WebdavPassword
	merged.VerificationState = credentials.VerificationState
	merged.LastVerifiedAt = credentials.LastVerifiedAt
	merged.LastError = credentials.LastError
	merged.UsedBytes = credentials.UsedBytes
	merged.CredentialsBackedUp = credentials.CredentialsBackedUp
	merged.CredentialRevision = credentials.CredentialRevision
	merged.IsPrimary = merged.IsPrimary || candidate.IsPrimary
	merged.Enabled = merged.Enabled || candidate.Enabled
	if candidate.CatalogUpdatedAt.After(merged.CatalogUpdatedAt) {
		merged.CatalogUpdatedAt = candidate.CatalogUpdatedAt
	}
	return merged
}

func preferredWebdavCredentials(current, candidate StorageAccount) StorageAccount {
	currentHasPassword := strings.TrimSpace(current.WebdavPassword) != ""
	candidateHasPassword := strings.TrimSpace(candidate.WebdavPassword) != ""
	currentValid := currentHasPassword && current.VerificationState == "valid"
	candidateValid := candidateHasPassword && candidate.VerificationState == "valid"
	switch {
	case candidateValid && !currentValid:
		return candidate
	case candidateValid && currentValid && timePointerAfter(candidate.LastVerifiedAt, current.LastVerifiedAt):
		return candidate
	case currentValid:
		return current
	case candidateHasPassword && !currentHasPassword:
		return candidate
	case currentHasPassword:
		return current
	case strings.TrimSpace(current.WebdavUsername) == "" && strings.TrimSpace(candidate.WebdavUsername) != "":
		return candidate
	default:
		return current
	}
}

func timePointerAfter(candidate, current *time.Time) bool {
	if candidate == nil {
		return false
	}
	return current == nil || candidate.After(*current)
}

func (s *Store) normalizeStorageAccountsLocked(now time.Time) map[string]string {
	return s.normalizeStorageAccountsLockedWithMode(now, true)
}

func (s *Store) normalizeStorageAccountsLockedWithMode(now time.Time, localMigration bool) map[string]string {
	aliases := map[string]string{}
	if len(s.state.Accounts) == 0 {
		return aliases
	}
	s.ensureTombstonesLocked()
	next := make([]StorageAccount, 0, len(s.state.Accounts))
	byID := make(map[string]int, len(s.state.Accounts))
	aliasTargets := make(map[string]string, len(s.state.Accounts))
	aliasTimes := make(map[string]time.Time, len(s.state.Accounts))
	ambiguousAliases := make(map[string]bool)
	changed := false

	for _, raw := range s.state.Accounts {
		account := raw
		normalized, err := NormalizeStorageAccount(account)
		if err == nil {
			account = normalized
			if raw.ID != account.ID || raw.WebdavURL != account.WebdavURL || raw.WebdavRoot != account.WebdavRoot || raw.WebdavUsername != account.WebdavUsername {
				changed = true
			}
			legacyID := strings.TrimSpace(raw.ID)
			if legacyID != "" && legacyID != account.ID {
				if raw.CatalogUpdatedAt.After(aliasTimes[legacyID]) {
					aliasTimes[legacyID] = raw.CatalogUpdatedAt
				}
				if previous, ok := aliasTargets[legacyID]; ok && previous != account.ID {
					delete(aliases, legacyID)
					ambiguousAliases[legacyID] = true
				} else if !ambiguousAliases[legacyID] {
					aliasTargets[legacyID] = account.ID
					aliases[legacyID] = account.ID
				}
			}
		}
		if index, ok := byID[account.ID]; ok && strings.TrimSpace(account.ID) != "" {
			next[index] = mergeSameStorageAccount(next[index], account)
			changed = true
			continue
		}
		byID[account.ID] = len(next)
		next = append(next, account)
	}

	if len(next) != len(s.state.Accounts) {
		changed = true
	}
	s.state.Accounts = next
	if len(aliases) > 0 {
		s.repointAccountReferencesLocked(aliases)
		for oldID := range aliases {
			if oldID != "" {
				deletedAt := aliasTimes[oldID]
				if localMigration {
					deletedAt = now
				}
				s.state.Tombstones.Accounts[oldID] = deletedAt
			}
		}
	}
	if s.repairCoverReferencesLocked() {
		changed = true
	}
	if !localMigration {
		return aliases
	}
	for _, account := range s.state.Accounts {
		if deletedAt, deleted := s.state.Tombstones.Accounts[account.ID]; deleted && account.CatalogUpdatedAt.After(deletedAt) {
			delete(s.state.Tombstones.Accounts, account.ID)
		}
	}

	primaryID := ""
	for _, account := range s.state.Accounts {
		if account.IsPrimary {
			primaryID = account.ID
			break
		}
	}
	if primaryID == "" {
		for _, account := range s.state.Accounts {
			if account.Enabled {
				primaryID = account.ID
				break
			}
		}
	}
	for index := range s.state.Accounts {
		account := &s.state.Accounts[index]
		if account.ID == primaryID {
			if account.LastError == msgWebdavDifferentNamespace {
				account.LastError = ""
				changed = true
			}
			continue
		}
		if account.Enabled || account.IsPrimary {
			account.Enabled = false
			account.IsPrimary = false
			account.LastError = msgWebdavDifferentNamespace
			changed = true
		}
	}
	if changed {
		for index := range s.state.Accounts {
			if s.accountDeletedByTombstoneLocked(s.state.Accounts[index]) {
				continue
			}
			if s.state.Accounts[index].CatalogUpdatedAt.Before(now) {
				s.state.Accounts[index].CatalogUpdatedAt = now
			}
		}
		s.state.CatalogSync.Dirty = true
	}
	return aliases
}

func repointedAccountID(value string, aliases map[string]string) string {
	if replacement := aliases[strings.TrimSpace(value)]; replacement != "" {
		return replacement
	}
	return value
}

func repointedCoverReference(value string, aliases map[string]string) string {
	trimmed := strings.TrimSpace(value)
	parsed, err := url.Parse(trimmed)
	if err != nil || !isCoverReferenceScheme(parsed.Scheme) {
		return value
	}
	accountID := strings.TrimSpace(parsed.Host)
	if replacement := aliases[accountID]; replacement != "" {
		accountID = replacement
	}
	return remoteCoverReference(accountID, strings.Trim(strings.TrimSpace(parsed.Path), "/"))
}

func canonicalCoverReference(value string, accountID string, objectKey string) string {
	accountID = strings.TrimSpace(accountID)
	objectKey = strings.Trim(strings.TrimSpace(objectKey), "/")
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || !isCoverReferenceScheme(parsed.Scheme) || accountID == "" || objectKey == "" {
		return value
	}
	if strings.Trim(strings.TrimSpace(parsed.Path), "/") != objectKey {
		return value
	}
	return remoteCoverReference(accountID, objectKey)
}

func isCoverReferenceScheme(scheme string) bool {
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	return scheme == strings.TrimSuffix(coverReferenceScheme, "://")
}

func coverReferenceUsesAccount(value, accountID string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || !isCoverReferenceScheme(parsed.Scheme) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(parsed.Hostname()), strings.TrimSpace(accountID))
}

func repairGameCoverReferences(game *Game) bool {
	if game == nil {
		return false
	}
	coverPath := canonicalCoverReference(game.CoverPath, game.CoverCloudAccountID, game.CoverCloudKey)
	coverSource := canonicalCoverReference(game.CoverSource, game.CoverCloudAccountID, game.CoverCloudKey)
	changed := coverPath != game.CoverPath || coverSource != game.CoverSource
	game.CoverPath = coverPath
	game.CoverSource = coverSource
	return changed
}

func repointGameAccountReferences(game *Game, aliases map[string]string) {
	if game == nil {
		return
	}
	game.StorageAccountID = repointedAccountID(game.StorageAccountID, aliases)
	game.AutoBackupAccountID = repointedAccountID(game.AutoBackupAccountID, aliases)
	game.BackupStorageAccountID = repointedAccountID(game.BackupStorageAccountID, aliases)
	game.CoverCloudAccountID = repointedAccountID(game.CoverCloudAccountID, aliases)
	game.CoverPath = repointedCoverReference(game.CoverPath, aliases)
	game.CoverSource = repointedCoverReference(game.CoverSource, aliases)
	game.Anchor.StorageAccountID = repointedAccountID(game.Anchor.StorageAccountID, aliases)
	for filename, accountID := range game.BackupLocations {
		game.BackupLocations[filename] = repointedAccountID(accountID, aliases)
	}
	for index := range game.BackupRegistry {
		game.BackupRegistry[index].AccountID = repointedAccountID(game.BackupRegistry[index].AccountID, aliases)
	}
}

func (s *Store) repointAccountReferencesLocked(aliases map[string]string) {
	for index := range s.state.Games {
		repointGameAccountReferences(&s.state.Games[index], aliases)
	}
	for index := range s.state.Activities {
		s.state.Activities[index].AccountID = repointedAccountID(s.state.Activities[index].AccountID, aliases)
	}
	for index := range s.state.PendingGameCleanups {
		cleanup := &s.state.PendingGameCleanups[index]
		cleanup.CatalogAccountID = repointedAccountID(cleanup.CatalogAccountID, aliases)
		cleanup.StorageAccountID = repointedAccountID(cleanup.StorageAccountID, aliases)
		cleanup.CoverAccountID = repointedAccountID(cleanup.CoverAccountID, aliases)
		for backupIndex := range cleanup.BackupAccountIDs {
			cleanup.BackupAccountIDs[backupIndex] = repointedAccountID(cleanup.BackupAccountIDs[backupIndex], aliases)
		}
		if len(cleanup.BackupObjectsCleared) > 0 {
			repointed := make(map[string]bool, len(cleanup.BackupObjectsCleared))
			for accountID, cleared := range cleanup.BackupObjectsCleared {
				repointed[repointedAccountID(accountID, aliases)] = repointed[repointedAccountID(accountID, aliases)] || cleared
			}
			cleanup.BackupObjectsCleared = repointed
		}
	}
	if s.state.LastStorageHandoff != nil {
		s.state.LastStorageHandoff.SourceAccountID = repointedAccountID(s.state.LastStorageHandoff.SourceAccountID, aliases)
		s.state.LastStorageHandoff.TargetAccountID = repointedAccountID(s.state.LastStorageHandoff.TargetAccountID, aliases)
	}
	if migration := s.state.StorageMigration; migration != nil {
		migration.SourceAccountID = repointedAccountID(migration.SourceAccountID, aliases)
		migration.TargetAccountID = repointedAccountID(migration.TargetAccountID, aliases)
		for index := range migration.Items {
			migration.Items[index].SourceAccountID = repointedAccountID(migration.Items[index].SourceAccountID, aliases)
		}
		for index := range migration.TargetGames {
			repointGameAccountReferences(&migration.TargetGames[index], aliases)
		}
	}
}

func (s *Store) repairCoverReferencesLocked() bool {
	changed := false
	for index := range s.state.Games {
		changed = repairGameCoverReferences(&s.state.Games[index]) || changed
	}
	if migration := s.state.StorageMigration; migration != nil {
		for index := range migration.TargetGames {
			changed = repairGameCoverReferences(&migration.TargetGames[index]) || changed
		}
	}
	return changed
}

func (s *Store) rememberAccountAliasesLocked(aliases map[string]string) {
	if s.accountAliases == nil {
		s.accountAliases = map[string]string{}
	}
	for oldID, newID := range aliases {
		if oldID != "" && newID != "" && oldID != newID {
			s.accountAliases[oldID] = newID
		}
	}
}

func (s *Store) AccountAliases() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	aliases := make(map[string]string, len(s.accountAliases))
	for oldID, newID := range s.accountAliases {
		aliases[oldID] = newID
	}
	return aliases
}

func NormalizeRemoteCatalogWebdavIdentities(catalog RemoteCatalog, now time.Time) (RemoteCatalog, map[string]string) {
	temporary := &Store{
		state: AppState{
			Accounts:           append([]StorageAccount(nil), catalog.Accounts...),
			Games:              append([]Game(nil), catalog.Games...),
			Tombstones:         catalog.Tombstones,
			LastStorageHandoff: catalog.Handoff,
		},
		accountAliases: map[string]string{},
	}
	aliases := temporary.normalizeStorageAccountsLockedWithMode(now, false)
	catalog.Accounts = temporary.state.Accounts
	catalog.Games = temporary.state.Games
	catalog.Tombstones = temporary.state.Tombstones
	catalog.Handoff = temporary.state.LastStorageHandoff
	return catalog, aliases
}
