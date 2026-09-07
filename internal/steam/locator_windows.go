//go:build windows

package steam

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

func platformSteamRootCandidates() ([]string, error) {
	candidates := make([]string, 0, 7)
	for _, source := range []struct {
		root  registry.Key
		path  string
		value string
		view  uint32
	}{
		{registry.CURRENT_USER, `Software\Valve\Steam`, "SteamPath", 0},
		{registry.LOCAL_MACHINE, `SOFTWARE\Valve\Steam`, "InstallPath", registry.WOW64_32KEY},
		{registry.LOCAL_MACHINE, `SOFTWARE\Valve\Steam`, "InstallPath", registry.WOW64_64KEY},
	} {
		if value, err := readSteamRegistryString(source.root, source.path, source.value, source.view); err == nil {
			candidates = append(candidates, value)
		}
	}
	if root := os.Getenv("ProgramFiles(x86)"); root != "" {
		candidates = append(candidates, filepath.Join(root, "Steam"))
	}
	if root := os.Getenv("ProgramFiles"); root != "" {
		candidates = append(candidates, filepath.Join(root, "Steam"))
	}
	candidates = append(candidates, `C:\Program Files (x86)\Steam`, `C:\Program Files\Steam`)
	return candidates, nil
}

func readSteamRegistryString(root registry.Key, path string, value string, view uint32) (string, error) {
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE|view)
	if err != nil {
		return "", err
	}
	defer key.Close()
	result, _, err := key.GetStringValue(value)
	return result, err
}
