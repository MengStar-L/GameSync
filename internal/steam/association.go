package steam

import (
	"path/filepath"
	"sort"
	"strings"
)

func discoveryItemForApp(app installedApp, games []ManagedGame) DiscoveryItem {
	item := DiscoveryItem{
		AppID:             app.AppID,
		Name:              app.Name,
		AppType:           AppTypeUnknown,
		InstallDir:        app.InstallDir,
		SizeOnDisk:        app.SizeOnDisk,
		ManagementState:   ManagementStateNone,
		AssociationSource: AssociationSourceNone,
	}

	active, historical := appIDMatches(app.AppID, games)
	if len(active) > 0 {
		item.ManagedGameID = active[0].ID
		item.ManagementState = ManagementStateManaged
		item.AssociationSource = AssociationSourceAppID
		return item
	}
	if len(historical) > 0 {
		item.ManagedGameID = historical[0].ID
		item.ManagementState = ManagementStateHistorical
		item.AssociationSource = AssociationSourceAppID
		return item
	}

	legacy := make([]ManagedGame, 0, 1)
	for _, game := range games {
		if strings.TrimSpace(game.SteamAppID) != "" || !game.IsSteam || game.ManagementDisabled || strings.TrimSpace(game.InstallPath) == "" {
			continue
		}
		if PathWithinAssociationDirectory(game.InstallPath, app.InstallDir) {
			legacy = append(legacy, game)
		}
	}
	if len(legacy) == 1 {
		item.ManagedGameID = legacy[0].ID
		item.ManagementState = ManagementStateManaged
		item.AssociationSource = AssociationSourceLegacyPath
	}
	return item
}

func NormalizeAssociationName(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func applyLegacyNameAssociations(items []DiscoveryItem, games []ManagedGame) {
	installedNameCounts := make(map[string]int, len(items))
	for _, item := range items {
		name := NormalizeAssociationName(item.Name)
		if name != "" {
			installedNameCounts[name]++
		}
	}

	catalogCandidates := make(map[string][]ManagedGame)
	for _, game := range games {
		if !legacyNameCandidate(game) {
			continue
		}
		name := NormalizeAssociationName(game.Name)
		catalogCandidates[name] = append(catalogCandidates[name], game)
	}

	for index := range items {
		item := &items[index]
		if item.ManagementState != ManagementStateNone || item.AssociationSource != AssociationSourceNone {
			continue
		}
		name := NormalizeAssociationName(item.Name)
		candidates := catalogCandidates[name]
		if name == "" || installedNameCounts[name] != 1 || len(candidates) != 1 {
			continue
		}
		item.ManagedGameID = candidates[0].ID
		item.ManagementState = ManagementStateManaged
		item.AssociationSource = AssociationSourceLegacyName
	}
}

func legacyNameCandidate(game ManagedGame) bool {
	return game.IsSteam &&
		!game.ManagementDisabled &&
		strings.TrimSpace(game.SteamAppID) == "" &&
		strings.TrimSpace(game.InstallPath) == "" &&
		NormalizeAssociationName(game.Name) != ""
}

func appIDMatches(appID string, games []ManagedGame) (active []ManagedGame, historical []ManagedGame) {
	for _, game := range games {
		if !AppIDsEqual(game.SteamAppID, appID) {
			continue
		}
		if game.ManagementDisabled {
			historical = append(historical, game)
		} else {
			active = append(active, game)
		}
	}
	byID := func(i, j int) bool { return active[i].ID < active[j].ID }
	sort.SliceStable(active, byID)
	sort.SliceStable(historical, func(i, j int) bool { return historical[i].ID < historical[j].ID })
	return active, historical
}

// AppIDsEqual compares two valid, non-zero Steam App IDs numerically.
func AppIDsEqual(left, right string) bool {
	leftID, leftOK := normalizeAppID(left)
	rightID, rightOK := normalizeAppID(right)
	return leftOK && rightOK && leftID == rightID
}

// PathWithinAssociationDirectory performs lexical containment without checking existence.
func PathWithinAssociationDirectory(path, directory string) bool {
	pathAbsolute, err := filepath.Abs(strings.TrimSpace(path))
	if err != nil {
		return false
	}
	directoryAbsolute, err := filepath.Abs(strings.TrimSpace(directory))
	if err != nil {
		return false
	}
	pathAbsolute = filepath.Clean(pathAbsolute)
	directoryAbsolute = filepath.Clean(directoryAbsolute)

	relative, err := filepath.Rel(directoryAbsolute, pathAbsolute)
	if err != nil || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return false
	}
	canonical := filepath.Clean(filepath.Join(directoryAbsolute, relative))
	return strings.EqualFold(canonical, pathAbsolute)
}
