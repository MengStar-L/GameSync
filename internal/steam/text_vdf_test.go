package steam

import (
	"strings"
	"testing"
)

func TestParseLibraryFoldersOrdersLibrariesAndDecodesPaths(t *testing.T) {
	input := `"libraryfolders"
{
	"2" { "path" "F:\\Steam Library" }
	"0" { "path" "E:\\steam" }
	"1" { "label" "missing path" }
}`

	got, err := parseLibraryFolders(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != `E:\steam` || got[1] != `F:\Steam Library` {
		t.Fatalf("libraries = %#v", got)
	}
}

func TestParseLibraryFoldersSupportsLegacyStringEntries(t *testing.T) {
	input := `"LibraryFolders"
{
	"1" "F:\\Steam Library"
	"0" "E:\\steam"
}`

	got, err := parseLibraryFolders(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != `E:\steam` || got[1] != `F:\Steam Library` {
		t.Fatalf("legacy libraries = %#v", got)
	}
}

func TestParseAppManifestReadsRequiredFields(t *testing.T) {
	input := `"AppState"
{
	"appid" "431960"
	"name" "Wallpaper Engine"
	"installdir" "wallpaper_engine"
	"SizeOnDisk" "826275581"
}`

	got, err := parseAppManifest(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if got.AppID != "431960" || got.Name != "Wallpaper Engine" ||
		got.InstallDirName != "wallpaper_engine" || got.SizeOnDisk != 826275581 {
		t.Fatalf("manifest = %+v", got)
	}
}

func TestParseAppManifestRejectsInvalidRequiredFields(t *testing.T) {
	for _, test := range []struct {
		name  string
		input string
	}{
		{name: "missing app id", input: `"AppState" { "name" "Game" "installdir" "Game" }`},
		{name: "non numeric app id", input: `"AppState" { "appid" "nope" "name" "Game" "installdir" "Game" }`},
		{name: "empty name", input: `"AppState" { "appid" "42" "name" "" "installdir" "Game" }`},
		{name: "absolute install dir", input: `"AppState" { "appid" "42" "name" "Game" "installdir" "C:\\outside" }`},
		{name: "escaping install dir", input: `"AppState" { "appid" "42" "name" "Game" "installdir" "..\\outside" }`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parseAppManifest(strings.NewReader(test.input)); err == nil {
				t.Fatal("invalid manifest was accepted")
			}
		})
	}
}
