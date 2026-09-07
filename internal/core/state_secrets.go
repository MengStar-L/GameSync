package core

import (
	"strings"
)

const protectedSecretPrefix = "gamesync-secret:v1:"

func protectAppStateSecrets(state AppState) (AppState, error) {
	protected := cloneState(state)
	for index := range protected.Accounts {
		var err error
		if protected.Accounts[index].WebdavPassword, err = protectStateSecret(protected.Accounts[index].WebdavPassword); err != nil {
			return AppState{}, err
		}
	}
	var err error
	if protected.Preferences.RawgAPIKey, err = protectStateSecret(protected.Preferences.RawgAPIKey); err != nil {
		return AppState{}, err
	}
	if protected.Preferences.SteamGridDBAPIKey, err = protectStateSecret(protected.Preferences.SteamGridDBAPIKey); err != nil {
		return AppState{}, err
	}
	return protected, nil
}

func unprotectAppStateSecrets(state *AppState) error {
	if state == nil {
		return nil
	}
	for index := range state.Accounts {
		var err error
		if state.Accounts[index].WebdavPassword, err = unprotectStateSecret(state.Accounts[index].WebdavPassword); err != nil {
			return err
		}
	}
	var err error
	if state.Preferences.RawgAPIKey, err = unprotectStateSecret(state.Preferences.RawgAPIKey); err != nil {
		return err
	}
	if state.Preferences.SteamGridDBAPIKey, err = unprotectStateSecret(state.Preferences.SteamGridDBAPIKey); err != nil {
		return err
	}
	return nil
}

func protectStateSecret(value string) (string, error) {
	if strings.TrimSpace(value) == "" || strings.HasPrefix(value, protectedSecretPrefix) {
		return value, nil
	}
	protected, err := protectSecret(value)
	if err != nil {
		return "", err
	}
	return protectedSecretPrefix + protected, nil
}

func unprotectStateSecret(value string) (string, error) {
	if !strings.HasPrefix(value, protectedSecretPrefix) {
		return value, nil
	}
	return unprotectSecret(strings.TrimPrefix(value, protectedSecretPrefix))
}
