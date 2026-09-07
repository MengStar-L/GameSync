package core

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

func sameSaveDirectory(left, right string) bool {
	left, right = strings.TrimSpace(left), strings.TrimSpace(right)
	if left == "" || right == "" {
		return left == right
	}
	leftAbs, leftErr := filepath.Abs(left)
	rightAbs, rightErr := filepath.Abs(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(leftAbs, rightAbs)
	}
	return leftAbs == rightAbs
}

// ValidateGameID rejects identifiers that could be interpreted as filesystem
// paths. Game IDs are used as local cover/backup directory names, so they must
// always be one non-empty path segment even when they originate from sync data.
func ValidateGameID(gameID string) error {
	_, err := SafeLocalPathSegment(gameID, "game ID")
	return err
}

// SafeLocalPathSegment validates and normalizes one untrusted filesystem path
// segment. It intentionally rejects ':' as well as both separator styles so the
// same value remains safe on every supported platform.
func SafeLocalPathSegment(value string, label string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s is empty", label)
	}
	if value == "." || value == ".." || strings.ContainsAny(value, `/\:`) || strings.ContainsRune(value, '\x00') {
		return "", fmt.Errorf("unsafe %s: %q", label, value)
	}
	if filepath.IsAbs(value) || filepath.VolumeName(value) != "" || filepath.Base(value) != value {
		return "", fmt.Errorf("unsafe %s: %q", label, value)
	}
	return value, nil
}

// SafeLocalChildPath joins untrusted single-segment names below root and proves
// the resulting path is strictly inside that root. Callers performing deletion
// must use the returned path instead of rebuilding it with filepath.Join.
func SafeLocalChildPath(root string, segments ...string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("local path root is empty")
	}
	if len(segments) == 0 {
		return "", errors.New("local child path has no segments")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve local path root: %w", err)
	}
	target := rootAbs
	for index, segment := range segments {
		safe, err := SafeLocalPathSegment(segment, fmt.Sprintf("path segment %d", index+1))
		if err != nil {
			return "", err
		}
		target = filepath.Join(target, safe)
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return "", fmt.Errorf("resolve local child path: %w", err)
	}
	relative, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("local child path escapes root: %q", targetAbs)
	}
	return targetAbs, nil
}

func validateGameIDs(games []Game, context string) error {
	for _, game := range games {
		if err := ValidateGameID(game.ID); err != nil {
			return fmt.Errorf("%s contains invalid game ID: %w", context, err)
		}
	}
	return nil
}

func validateCatalogGameIDs(catalog RemoteCatalog) error {
	if err := validateGameIDs(catalog.Games, "remote catalog"); err != nil {
		return err
	}
	for gameID := range catalog.Tombstones.Games {
		if err := ValidateGameID(gameID); err != nil {
			return fmt.Errorf("remote catalog contains invalid game tombstone: %w", err)
		}
	}
	return nil
}

func validateStateLocalPathIDs(state AppState) error {
	if err := validateGameIDs(state.Games, "app state"); err != nil {
		return err
	}
	for gameID := range state.Tombstones.Games {
		if err := ValidateGameID(gameID); err != nil {
			return fmt.Errorf("app state contains invalid game tombstone: %w", err)
		}
	}
	for _, cleanup := range state.PendingGameCleanups {
		if err := ValidateGameID(cleanup.GameID); err != nil {
			return fmt.Errorf("app state contains invalid pending game cleanup ID: %w", err)
		}
	}
	if state.StorageMigration == nil {
		return nil
	}
	if transactionID := strings.TrimSpace(state.StorageMigration.TransactionID); transactionID != "" {
		if _, err := SafeLocalPathSegment(transactionID, "storage migration transaction ID"); err != nil {
			return fmt.Errorf("app state contains invalid storage migration transaction ID: %w", err)
		}
	}
	if err := validateGameIDs(state.StorageMigration.TargetGames, "storage migration"); err != nil {
		return err
	}
	for _, item := range state.StorageMigration.Items {
		if strings.TrimSpace(item.GameID) != "" {
			if err := ValidateGameID(item.GameID); err != nil {
				return fmt.Errorf("storage migration contains invalid game ID: %w", err)
			}
		}
	}
	for gameID := range state.StorageMigration.SourceManifestVersion {
		if err := ValidateGameID(gameID); err != nil {
			return fmt.Errorf("storage migration contains invalid source manifest game ID: %w", err)
		}
	}
	for gameID := range state.StorageMigration.LocalManifestHash {
		if err := ValidateGameID(gameID); err != nil {
			return fmt.Errorf("storage migration contains invalid local manifest game ID: %w", err)
		}
	}
	if conflictID := strings.TrimSpace(state.StorageMigration.ConflictGameID); conflictID != "" {
		if err := ValidateGameID(conflictID); err != nil {
			return fmt.Errorf("storage migration contains invalid conflict game ID: %w", err)
		}
	}
	return nil
}
