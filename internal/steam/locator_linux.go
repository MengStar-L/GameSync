package steam

import (
	"os"
	"path/filepath"
)

func platformSteamRootCandidates() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var roots []string
	if data := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(data) {
		roots = append(roots, filepath.Join(data, "Steam"))
	}
	return append(roots,
		filepath.Join(home, ".local/share/Steam"),
		filepath.Join(home, ".steam/root"),
		filepath.Join(home, ".steam/steam"),
		filepath.Join(home, ".var/app/com.valvesoftware.Steam/.local/share/Steam"),
	), nil
}
