package steam

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

var ErrSteamNotFound = errors.New("Steam installation was not found")
var ErrSteamUnsupported = errors.New("Steam discovery is not supported on this platform")

func locateSteamRoot() (string, error) {
	candidates, err := platformSteamRootCandidates()
	if err != nil {
		return "", err
	}
	return selectSteamRoot(candidates)
}

func normalizeSteamRootCandidates(candidates []string) []string {
	result := make([]string, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		candidate = strings.Trim(strings.TrimSpace(candidate), `"`)
		if candidate == "" {
			continue
		}
		absolute, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		absolute = filepath.Clean(absolute)
		key := strings.ToLower(absolute)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, absolute)
	}
	return result
}

func selectSteamRoot(candidates []string) (string, error) {
	for _, candidate := range normalizeSteamRootCandidates(candidates) {
		info, err := os.Stat(filepath.Join(candidate, "steamapps"))
		if err == nil && info.IsDir() {
			return candidate, nil
		}
	}
	return "", ErrSteamNotFound
}
