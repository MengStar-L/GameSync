package core

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func processSteamID(pid int32) string {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(int(pid)) + "/environ")
	if err != nil {
		return ""
	}
	for v := range bytes.SplitSeq(raw, []byte{0}) {
		key, value, ok := bytes.Cut(v, []byte("="))
		if ok && (string(key) == "SteamAppId" || string(key) == "SteamGameId") && string(value) != "0" {
			return string(value)
		}
	}
	return ""
}
func gameLaunchCommand(game Game) (*exec.Cmd, error) {
	if id := game.SteamAppID; id != "" {
		n, err := strconv.ParseUint(id, 10, 32)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != id {
			return nil, errors.New("Steam AppID 无效")
		}
		return exec.Command("xdg-open", "steam://rungameid/"+id), nil
	}
	if !filepath.IsAbs(game.InstallPath) {
		return nil, errors.New("请选择本机启动文件")
	}
	info, err := os.Stat(game.InstallPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("找不到本机启动文件")
	}
	cmd := exec.Command(game.InstallPath)
	if strings.EqualFold(filepath.Ext(game.InstallPath), ".exe") {
		wine, err := exec.LookPath("wine")
		if err != nil {
			return nil, errors.New("未找到 Wine，请通过 Steam 启动 Windows 游戏")
		}
		cmd = exec.Command(wine, game.InstallPath)
	}
	cmd.Dir = filepath.Dir(game.InstallPath)
	return cmd, nil
}
