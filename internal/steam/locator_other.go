//go:build !windows && !linux

package steam

func platformSteamRootCandidates() ([]string, error) {
	return nil, ErrSteamUnsupported
}
