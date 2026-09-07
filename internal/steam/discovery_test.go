package steam

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDiscoveryServiceDiscoversLibrariesAndAssociatesManagedGames(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	secondLibrary := filepath.Join(t.TempDir(), "SteamLibrary")
	writeLibraryFoldersFixture(t, root, secondLibrary)
	writeInstalledAppFixture(t, root, "10", "阿尔法", "Alpha", "1024")
	writeInstalledAppFixture(t, secondLibrary, "20", "Beta", "Beta", "2048")
	writeInstalledAppFixture(t, secondLibrary, "30", "旧游戏", "Legacy", "4096")
	writeFileFixture(t, filepath.Join(root, "steamapps", "appmanifest_bad.acf"), "not vdf")
	writeFileFixture(t, filepath.Join(root, "appcache", "appinfo.vdf"), string(buildAppInfoFixture(t, 40, map[uint32]string{
		10: "game",
		20: "Tool",
		30: "game",
	})))
	writeFileFixture(t, filepath.Join(root, "appcache", "librarycache", "10", "library_600x900.jpg"), "generic")
	preferredCover := filepath.Join(root, "appcache", "librarycache", "10", "library_600x900_schinese.png")
	writeFileFixture(t, preferredCover, "preferred")

	legacyExecutable := filepath.Join(secondLibrary, "steamapps", "common", "Legacy", "Legacy.exe")
	writeFileFixture(t, legacyExecutable, "exe")
	games := []ManagedGame{
		{ID: "managed", SteamAppID: "10", IsSteam: true},
		{ID: "historical", SteamAppID: "20", IsSteam: true, ManagementDisabled: true},
		{ID: "legacy", InstallPath: legacyExecutable, IsSteam: true},
	}
	originalGames := append([]ManagedGame(nil), games...)

	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) { return root, nil }
	result, err := service.Discover(context.Background(), games)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(games, originalGames) {
		t.Fatalf("Discover mutated managed games: %#v", games)
	}
	if !result.Found || result.SteamRoot != root || !result.ClassificationAvailable {
		t.Fatalf("unexpected result metadata: %#v", result)
	}
	if len(result.Items) != 3 || result.SkippedManifests != 1 {
		t.Fatalf("items = %d, skipped = %d, warnings = %#v", len(result.Items), result.SkippedManifests, result.Warnings)
	}

	items := indexDiscoveryItems(result.Items)
	assertDiscoveryAssociation(t, items["10"], "managed", ManagementStateManaged, AssociationSourceAppID)
	assertDiscoveryAssociation(t, items["20"], "historical", ManagementStateHistorical, AssociationSourceAppID)
	assertDiscoveryAssociation(t, items["30"], "legacy", ManagementStateManaged, AssociationSourceLegacyPath)
	if items["10"].CoverPath != preferredCover || items["10"].AppType != "game" {
		t.Fatalf("item 10 = %#v", items["10"])
	}
	if items["20"].AppType != "tool" || items["20"].SizeOnDisk != 2048 {
		t.Fatalf("item 20 = %#v", items["20"])
	}
}

func TestDiscoveryServiceDegradesWhenClassificationIsUnavailable(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	writeInstalledAppFixture(t, root, "42", "Game", "Game", "1")
	writeFileFixture(t, filepath.Join(root, "appcache", "appinfo.vdf"), "bad appinfo")

	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) { return root, nil }
	result, err := service.Discover(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Found || result.ClassificationAvailable || len(result.Items) != 1 {
		t.Fatalf("result = %#v", result)
	}
	if result.Items[0].AppType != AppTypeUnknown || len(result.Warnings) == 0 {
		t.Fatalf("degraded item/result = %#v", result)
	}
}

func TestDiscoveryServiceReturnsEmptyResultWhenSteamIsMissing(t *testing.T) {
	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) { return "", ErrSteamNotFound }
	result, err := service.Discover(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Found || result.Items == nil || result.Warnings == nil {
		t.Fatalf("result = %#v", result)
	}
}

func TestAssociateInstalledAppRequiresUniqueLegacyPath(t *testing.T) {
	app := installedApp{steamManifest: steamManifest{AppID: "42"}, InstallDir: filepath.Join("C:\\", "Steam", "Game")}
	inside := filepath.Join(app.InstallDir, "bin", "game.exe")
	outside := filepath.Join("C:\\", "Other", "game.exe")

	item := discoveryItemForApp(app, []ManagedGame{{ID: "legacy", IsSteam: true, InstallPath: inside}})
	assertDiscoveryAssociation(t, item, "legacy", ManagementStateManaged, AssociationSourceLegacyPath)

	item = discoveryItemForApp(app, []ManagedGame{
		{ID: "one", IsSteam: true, InstallPath: inside},
		{ID: "two", IsSteam: true, InstallPath: filepath.Join(app.InstallDir, "other.exe")},
		{ID: "outside", IsSteam: true, InstallPath: outside},
	})
	assertDiscoveryAssociation(t, item, "", ManagementStateNone, AssociationSourceNone)
}

func TestDiscoveryAssociatesUniquePathlessSteamRecordByName(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	writeInstalledAppFixture(t, root, "333600", "NEKOPARA Vol. 1", "NEKOPARA Vol. 1", "1")

	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) { return root, nil }
	games := []ManagedGame{{
		ID:      "manual",
		Name:    "  nekopara   VOL. 1 ",
		IsSteam: true,
	}}
	originalGames := append([]ManagedGame(nil), games...)

	result, err := service.Discover(context.Background(), games)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(games, originalGames) {
		t.Fatalf("read-only discovery mutated catalog projection: %+v", games)
	}
	if len(result.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(result.Items))
	}
	assertDiscoveryAssociation(
		t,
		result.Items[0],
		"manual",
		ManagementStateManaged,
		AssociationSourceLegacyName,
	)
}

func TestLegacyNameAssociationRejectsIneligibleCatalogRecords(t *testing.T) {
	tests := []struct {
		name string
		game ManagedGame
	}{
		{name: "non Steam", game: ManagedGame{ID: "manual", Name: "Same Name"}},
		{name: "disabled", game: ManagedGame{ID: "manual", Name: "Same Name", IsSteam: true, ManagementDisabled: true}},
		{name: "App ID bound", game: ManagedGame{ID: "manual", Name: "Same Name", IsSteam: true, SteamAppID: "99"}},
		{name: "path bearing", game: ManagedGame{ID: "manual", Name: "Same Name", IsSteam: true, InstallPath: filepath.Join("C:\\", "Games", "game.exe")}},
		{name: "different name", game: ManagedGame{ID: "manual", Name: "Other Name", IsSteam: true}},
		{name: "empty name", game: ManagedGame{ID: "manual", Name: " \t\n ", IsSteam: true}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			items := []DiscoveryItem{{
				AppID:             "42",
				Name:              "Same Name",
				ManagementState:   ManagementStateNone,
				AssociationSource: AssociationSourceNone,
			}}
			applyLegacyNameAssociations(items, []ManagedGame{test.game})
			assertDiscoveryAssociation(t, items[0], "", ManagementStateNone, AssociationSourceNone)
		})
	}
}

func TestLegacyNameAssociationRequiresUniqueEligibleRecordsOnBothSides(t *testing.T) {
	items := []DiscoveryItem{
		{AppID: "1", Name: "Same Name", ManagementState: ManagementStateNone, AssociationSource: AssociationSourceNone},
		{AppID: "2", Name: " same   name ", ManagementState: ManagementStateNone, AssociationSource: AssociationSourceNone},
	}
	games := []ManagedGame{{ID: "manual", Name: "same name", IsSteam: true}}
	applyLegacyNameAssociations(items, games)
	for _, item := range items {
		assertDiscoveryAssociation(t, item, "", ManagementStateNone, AssociationSourceNone)
	}

	items = []DiscoveryItem{{
		AppID: "1", Name: "Only Name", ManagementState: ManagementStateNone, AssociationSource: AssociationSourceNone,
	}}
	games = []ManagedGame{
		{ID: "one", Name: "Only Name", IsSteam: true},
		{ID: "two", Name: " only   name ", IsSteam: true},
	}
	applyLegacyNameAssociations(items, games)
	assertDiscoveryAssociation(t, items[0], "", ManagementStateNone, AssociationSourceNone)
}

func TestLegacyNameAssociationDoesNotOverrideHigherPriorityAssociation(t *testing.T) {
	items := []DiscoveryItem{{
		AppID:             "42",
		Name:              "Same Name",
		ManagedGameID:     "app-id-match",
		ManagementState:   ManagementStateManaged,
		AssociationSource: AssociationSourceAppID,
	}}
	applyLegacyNameAssociations(items, []ManagedGame{{ID: "manual", Name: "same name", IsSteam: true}})
	assertDiscoveryAssociation(t, items[0], "app-id-match", ManagementStateManaged, AssociationSourceAppID)
}

func TestAppIDsEqualUsesNormalizedNumericIDs(t *testing.T) {
	tests := []struct {
		name  string
		left  string
		right string
		want  bool
	}{
		{name: "same", left: "42", right: "42", want: true},
		{name: "leading zeros and whitespace", left: " 00042 ", right: "42", want: true},
		{name: "different", left: "42", right: "43", want: false},
		{name: "empty", left: "", right: "", want: false},
		{name: "invalid", left: "game", right: "game", want: false},
		{name: "zero", left: "0", right: "000", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := AppIDsEqual(test.left, test.right); got != test.want {
				t.Fatalf("AppIDsEqual(%q, %q) = %t, want %t", test.left, test.right, got, test.want)
			}
		})
	}
}

func TestPathWithinAssociationDirectoryIsPureLexicalContainment(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "Game")
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "directory itself", path: directory, want: true},
		{name: "nested nonexistent file", path: filepath.Join(directory, "bin", "game.exe"), want: true},
		{name: "cleaned nested file", path: filepath.Join(directory, "bin", "..", "game.exe"), want: true},
		{name: "sibling", path: filepath.Join(filepath.Dir(directory), "Other", "game.exe"), want: false},
		{name: "shared prefix", path: directory + "-backup" + string(filepath.Separator) + "game.exe", want: false},
		{name: "empty path", path: "", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := PathWithinAssociationDirectory(test.path, directory); got != test.want {
				t.Fatalf("PathWithinAssociationDirectory(%q, %q) = %t, want %t", test.path, directory, got, test.want)
			}
		})
	}
}

func TestFindLocalCoverUsesLanguageAndLayoutPriority(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	modernDir := filepath.Join(root, "appcache", "librarycache", "42")
	writeFileFixture(t, filepath.Join(modernDir, "library_600x900_french.jpg"), "other")
	writeFileFixture(t, filepath.Join(modernDir, "library_600x900.jpg"), "generic")
	writeFileFixture(t, filepath.Join(modernDir, "library_600x900_tchinese.webp"), "traditional")
	preferred := filepath.Join(modernDir, "library_600x900_schinese.png")
	writeFileFixture(t, preferred, "simplified")
	writeFileFixture(t, filepath.Join(root, "appcache", "librarycache", "42_library_600x900_schinese.jpg"), "legacy")

	service := NewDiscoveryService()
	if got := service.findLocalCover("42", root); got != preferred {
		t.Fatalf("cover = %q, want %q", got, preferred)
	}
}

func TestFindLocalCoverPrefersGenericBeforeOtherLanguages(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	modernDir := filepath.Join(root, "appcache", "librarycache", "42")
	writeFileFixture(t, filepath.Join(modernDir, "library_600x900_tchinese.jpg"), "traditional")
	generic := filepath.Join(modernDir, "library_600x900.jpg")
	writeFileFixture(t, generic, "generic")

	service := NewDiscoveryService()
	if got := service.findLocalCover("42", root); got != generic {
		t.Fatalf("cover = %q, want generic %q", got, generic)
	}
}

func TestFindLocalCoverSupportsNestedLibraryCapsule(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	appDir := filepath.Join(root, "appcache", "librarycache", "4041240")
	hashDir := filepath.Join(appDir, "dbce82c0ba73720861150258936521948fae8055")
	preferred := filepath.Join(hashDir, "library_capsule_schinese.jpg")

	writeFileFixture(t, filepath.Join(appDir, "d0ce3848066288e76e58852d4a02c55321f13d14.jpg"), "icon")
	writeFileFixture(t, filepath.Join(hashDir, "library_header_schinese.jpg"), "header")
	writeFileFixture(t, filepath.Join(hashDir, "library_hero_schinese.jpg"), "hero")
	writeFileFixture(t, preferred, "portrait")

	service := NewDiscoveryService()
	if got := service.findLocalCover("4041240", root); got != preferred {
		t.Fatalf("cover = %q, want nested capsule %q", got, preferred)
	}
}

func TestFindLocalCoverPrefersNestedLibrary600x900BeforeCapsule(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	appDir := filepath.Join(root, "appcache", "librarycache", "42")
	preferred := filepath.Join(appDir, "hash-a", "library_600x900.jpg")
	writeFileFixture(t, preferred, "600x900")
	writeFileFixture(t, filepath.Join(appDir, "hash-b", "library_capsule_schinese.jpg"), "capsule")

	service := NewDiscoveryService()
	if got := service.findLocalCover("42", root); got != preferred {
		t.Fatalf("cover = %q, want 600x900 %q", got, preferred)
	}
}

func TestFindLocalCoverLimitsNestedSearchDepth(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	tooDeep := filepath.Join(root, "appcache", "librarycache", "42", "one", "two", "three", "library_capsule.jpg")
	writeFileFixture(t, tooDeep, "too deep")

	service := NewDiscoveryService()
	if got := service.findLocalCover("42", root); got != "" {
		t.Fatalf("cover = %q, want no cover beyond depth limit", got)
	}
}

func TestListExecutableCandidatesRanksFiltersAndLimits(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam")
	writeInstalledAppFixture(t, root, "42", "Great Game", "GreatGame", "1")
	installDir := filepath.Join(root, "steamapps", "common", "GreatGame")
	writeFileFixture(t, filepath.Join(installDir, "GreatGame.exe"), "")
	writeFileFixture(t, filepath.Join(installDir, "launcher.exe"), "")
	writeFileFixture(t, filepath.Join(installDir, "bin", "GreatGameClient.exe"), "")
	writeFileFixture(t, filepath.Join(installDir, "setup.exe"), "")
	writeFileFixture(t, filepath.Join(installDir, "crashreporter.exe"), "")
	writeFileFixture(t, filepath.Join(installDir, "_CommonRedist", "vc_redist.x64.exe"), "")
	for index := range 20 {
		writeFileFixture(t, filepath.Join(installDir, "bin", fmt.Sprintf("option%02d.exe", index)), "")
	}

	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) { return root, nil }
	candidates, err := service.ListExecutableCandidates(context.Background(), "42")
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 12 {
		t.Fatalf("candidate count = %d", len(candidates))
	}
	if candidates[0].RelativePath != "GreatGame.exe" || candidates[0].Path != filepath.Join(installDir, "GreatGame.exe") {
		t.Fatalf("first candidate = %#v", candidates[0])
	}
	for _, candidate := range candidates {
		lower := strings.ToLower(candidate.RelativePath)
		if strings.Contains(lower, "setup") || strings.Contains(lower, "crash") || strings.Contains(lower, "commonredist") {
			t.Fatalf("excluded executable returned: %#v", candidate)
		}
	}
}

func TestListExecutableCandidatesHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	service := NewDiscoveryService()
	service.locateRoot = func() (string, error) { return "unused", nil }
	_, err := service.ListExecutableCandidates(ctx, "42")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func writeInstalledAppFixture(t *testing.T, library, appID, name, installDir, size string) {
	t.Helper()
	writeFileFixture(t, filepath.Join(library, "steamapps", fmt.Sprintf("appmanifest_%s.acf", appID)), fmt.Sprintf(`"AppState"
{
    "appid" "%s"
    "name" "%s"
    "installdir" "%s"
    "SizeOnDisk" "%s"
}`, appID, name, installDir, size))
	if err := os.MkdirAll(filepath.Join(library, "steamapps", "common", installDir), 0o755); err != nil {
		t.Fatal(err)
	}
}

func writeLibraryFoldersFixture(t *testing.T, root string, libraries ...string) {
	t.Helper()
	var entries strings.Builder
	for index, library := range append([]string{root}, libraries...) {
		fmt.Fprintf(&entries, `    "%d" { "path" "%s" }`+"\n", index, strings.ReplaceAll(library, `\`, `\\`))
	}
	writeFileFixture(t, filepath.Join(root, "steamapps", "libraryfolders.vdf"), `"libraryfolders"
{
`+entries.String()+`}`)
}

func writeFileFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func indexDiscoveryItems(items []DiscoveryItem) map[string]DiscoveryItem {
	result := make(map[string]DiscoveryItem, len(items))
	for _, item := range items {
		result[item.AppID] = item
	}
	return result
}

func assertDiscoveryAssociation(t *testing.T, item DiscoveryItem, gameID, state, source string) {
	t.Helper()
	if item.ManagedGameID != gameID || item.ManagementState != state || item.AssociationSource != source {
		t.Fatalf("association = (%q, %q, %q), want (%q, %q, %q)", item.ManagedGameID, item.ManagementState, item.AssociationSource, gameID, state, source)
	}
}
