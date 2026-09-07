package core

import (
	"strings"
	"time"
)

const coverReferenceScheme = "gamesynccover://"

func remoteCatalogGame(game Game, updatedAt time.Time) Game {
	publicGame := game
	publicGame.CatalogUpdatedAt = updatedAt
	publicGame.InstallPath = ""
	publicGame.SavePath = ""
	publicGame.CoverLocalPath = ""
	if strings.EqualFold(strings.TrimSpace(publicGame.CoverSourceType), "local_file") {
		if reference := remoteCoverReference(publicGame.CoverCloudAccountID, publicGame.CoverCloudKey); reference != "" {
			publicGame.CoverPath = reference
			publicGame.CoverSource = reference
		} else {
			publicGame.CoverPath = ""
			publicGame.CoverSource = ""
		}
	} else {
		if !isPortableCoverValue(publicGame.CoverPath) {
			publicGame.CoverPath = ""
		}
		if !isPortableCoverValue(publicGame.CoverSource) {
			publicGame.CoverSource = ""
		}
	}
	publicGame.Anchor = SyncAnchor{}
	publicGame.LastSync = nil
	return publicGame
}

func remoteCatalogAccount(account StorageAccount, updatedAt time.Time) StorageAccount {
	publicAccount := account
	publicAccount.CatalogUpdatedAt = updatedAt
	publicAccount.WebdavPassword = ""
	return publicAccount
}

func remoteCatalogPreferences(preferences *RemotePreferences) *RemotePreferences {
	if preferences == nil {
		return &RemotePreferences{}
	}
	shared := *preferences
	shared.FavoriteGames = normalizeStringList(shared.FavoriteGames)
	shared.TagOrder = normalizeStringList(shared.TagOrder)
	shared.PinnedTags = normalizeStringList(shared.PinnedTags)
	shared.SidebarNavOrder = normalizeStringList(shared.SidebarNavOrder)
	return &shared
}

func remoteCoverReference(accountID string, objectKey string) string {
	accountID = strings.TrimSpace(accountID)
	objectKey = strings.Trim(strings.TrimSpace(objectKey), "/")
	if accountID == "" || objectKey == "" {
		return ""
	}
	return coverReferenceScheme + accountID + "/" + objectKey
}

func isPortableCoverValue(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return strings.HasPrefix(value, "http://") ||
		strings.HasPrefix(value, "https://") ||
		strings.HasPrefix(value, "data:") ||
		strings.HasPrefix(value, coverReferenceScheme)
}

func catalogTimestamp(value time.Time) time.Time {
	if value.IsZero() {
		return time.Now()
	}
	return value
}
