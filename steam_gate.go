package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"gamesync/internal/core"
	"gamesync/internal/steam"
)

type gateEndpoint struct {
	Port  int
	Token string
}
type gateRequest struct{ Token, AppID string }

const gateFile = "steam-launch-service.json"

func saveModeFile(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".session-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

func (a *App) startLaunchService(parent context.Context, desktop bool) func() {
	ctx, cancel := context.WithCancel(parent)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		cancel()
		return func() {}
	}
	end := gateEndpoint{listener.Addr().(*net.TCPAddr).Port, core.NewID()}
	data, _ := json.Marshal(end)
	dir := a.store.DataDir()
	if err = saveModeFile(dir, gateFile, data); err != nil {
		listener.Close()
		cancel()
		return func() {}
	}
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go a.acceptSteamLaunch(ctx, c, end.Token)
		}
	}()
	go a.retrySteamTransfers(ctx)
	if desktop {
		if _, err := os.Stat(filepath.Join(dir, "steam-auto-launch.enabled")); err == nil {
			go a.watchLaunchOptions(ctx)
		}
	}
	return func() {
		cancel()
		listener.Close()
		path := filepath.Join(dir, gateFile)
		if current, _ := os.ReadFile(path); string(current) == string(data) {
			os.Remove(path)
		}
	}
}

func (a *App) watchLaunchOptions(ctx context.Context) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	last := ""
	for {
		enabled := map[string]bool{}
		for _, g := range a.store.Snapshot().Games {
			if readyOnDevice(g) && g.Sync.Enabled && steam.AppIDsEqual(g.SteamAppID, g.SteamAppID) {
				if info, e := os.Stat(g.InstallPath); e != nil || !info.Mode().IsRegular() {
					continue
				}
				enabled[g.SteamAppID] = true
			}
		}
		status, err := steam.ReconcileLaunchOptions(ctx, exe, enabled)
		if err != nil {
			status = "error"
		}
		if status != last && ctx.Err() == nil && (status == "updated" || status == "pending") {
			a.emitRuntimeEvent("steam:launch-options", status)
		}
		last = status
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// The helper passes only a numeric AppID, never a command or a save path.
// The store owner serializes cloud work with scheduled and exit sync.
func (a *App) acceptSteamLaunch(ctx context.Context, c net.Conn, token string) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	var req gateRequest
	decoder := json.NewDecoder(io.LimitReader(c, 1024))
	if decoder.Decode(&req) != nil || req.Token != token || !steam.AppIDsEqual(req.AppID, req.AppID) {
		return
	}
	c.SetDeadline(time.Now().Add(3 * time.Minute))
	if _, ok := a.steamLaunchBusy.LoadOrStore(req.AppID, true); ok {
		json.NewEncoder(c).Encode("busy")
		return
	}
	defer a.steamLaunchBusy.Delete(req.AppID)
	a.steamStarted.Delete(req.AppID)
	a.steamLaunchBlocked.Store(req.AppID, time.Now())
	if g, ok := a.localSteamGame(req.AppID); ok {
		a.steamStatus(g, "正在检查云端存档")
	}
	code := a.prepareSteamSave(ctx, req.AppID)
	if code == "offline" {
		if game, ok := a.localSteamGame(req.AppID); ok && game.LastSync != nil && game.LastSync.Status == "conflict" {
			code = "conflict"
		}
	}
	if ctx.Err() != nil || json.NewEncoder(c).Encode(code) != nil {
		return
	}
	if code != "ready" && code != "offline" && code != "restore" && code != "unconfigured" {
		return
	}
	var event string
	if decoder.Decode(&event) == nil && event == "started" {
		a.steamStarted.Store(req.AppID, time.Now())
		a.steamLaunchBlocked.Delete(req.AppID)
	}
}

// Steam also tracks a wrapper that was cancelled before it ran the game.
func (a *App) launchCancelled(id string) bool {
	v, ok := a.steamLaunchBlocked.LoadAndDelete(id)
	return ok && time.Since(v.(time.Time)) < 5*time.Minute
}

func connectSteamGate(dir string) (net.Conn, string, error) {
	data, err := os.ReadFile(filepath.Join(dir, gateFile))
	var end gateEndpoint
	if err != nil || json.Unmarshal(data, &end) != nil || end.Token == "" {
		return nil, "", errors.New("no service")
	}
	c, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(end.Port)), time.Second)
	return c, end.Token, err
}

func gatedCommand(dir, id string, args []string, ask func(string, bool) bool, launch func([]string, func()) int) int {
	if len(args) == 0 || !steam.AppIDsEqual(id, id) || args[0] == "%command%" {
		return 2
	}
	if env := os.Getenv("SteamAppId"); env != "" && env != "0" && !steam.AppIDsEqual(env, id) {
		ask("启动选项中的游戏编号不匹配，请检查 Steam 配置。", false)
		return 2
	}
	c, token, err := connectSteamGate(dir)
	tries := 12
	if err != nil && wakeSteamManager(dir) {
		tries = 60
	}
	for n := 0; err != nil && n < tries; n++ {
		time.Sleep(250 * time.Millisecond)
		c, token, err = connectSteamGate(dir)
	}
	if err != nil {
		ask("未连接到 GameSync。请先打开管理器，再从 Steam 启动。", false)
		return 1
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Minute))
	encoder := json.NewEncoder(c)
	var code string
	if encoder.Encode(gateRequest{token, id}) != nil || json.NewDecoder(io.LimitReader(c, 256)).Decode(&code) != nil {
		ask("未收到同步结果，已暂停启动。请查看 GameSync 同步动态。", false)
		return 1
	}
	switch code {
	case "ready", "restore":
	case "offline":
		if !ask("暂时无法连接云端，无法确认最新进度。要使用本地存档继续游戏吗？", true) {
			return 1
		}
	case "unconfigured":
		if !ask("本机尚未配置同步或同步已关闭。要直接使用本地存档吗？", true) {
			return 1
		}
	case "conflict":
		ask("本地和云端存档有冲突，已停止启动。请在 GameSync 中选择保留的进度。", false)
		return 1
	default:
		ask("存档同步未完成，已停止启动。请在 GameSync 中查看同步动态。", false)
		return 1
	}
	return launch(args, func() { _ = encoder.Encode("started"); c.Close() })
}

func runSteamCommand(dir string, args []string) int {
	if len(args) < 2 {
		return 2
	}
	return gatedCommand(dir, args[0], args[1:], showLaunchNotice, runOriginalGame)
}

func runOriginalGame(args []string, started func()) int {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		showLaunchNotice("Steam 原始命令无法启动，请检查该游戏的启动选项。", false)
		return 1
	}
	started()
	if err := cmd.Wait(); err != nil {
		return cmd.ProcessState.ExitCode()
	}
	return 0
}
