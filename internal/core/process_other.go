//go:build !linux

package core

import "os/exec"

func processSteamID(int32) string { return "" }
func gameLaunchCommand(game Game) (*exec.Cmd, error) {
	return exec.Command("cmd", "/C", "start", "", game.InstallPath), nil
}
