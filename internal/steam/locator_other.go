//go:build !windows

package steam

func platformSteamRootCandidates() ([]string, error) {
	return nil, ErrSteamUnsupported
}
