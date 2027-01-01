package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gamesync/internal/core"
	"gamesync/internal/desktop"
	"gamesync/internal/steam"
)

const modeTicketFile = "game-mode-launch.json"
const modeResultFile = "game-mode-result.txt"
const modeService = "gamesync-game-mode.service"

func showLaunchNotice(message string, canPlay bool) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	payload, _ := json.Marshal(map[string]any{"notice": message, "canPlay": canPlay})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-IB", filepath.Join(filepath.Dir(exe), "mode_prompt.py"))
	cmd.Stdin = bytes.NewReader(payload)
	raw, err := cmd.Output()
	var reply struct{ Action string }
	return canPlay && err == nil && json.Unmarshal(raw, &reply) == nil && reply.Action == "local"
}

type modeTicket struct {
	GameID  string
	AppID   string
	Boot    string
	Created time.Time
}

func validAppID(id string) bool {
	n, err := strconv.ParseUint(id, 10, 32)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id
}
func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}
func (t modeTicket) valid(now time.Time, boot string) bool {
	age := now.Sub(t.Created)
	return age >= -5*time.Second && age < 4*time.Minute && boot != "" && boot == t.Boot && validAppID(t.AppID) && core.ValidateGameID(t.GameID) == nil
}

// Avoid replaying a request after a service restart or a failed login.
func takeTicket(dir string, now time.Time, boot string) (modeTicket, error) {
	path := filepath.Join(dir, modeTicketFile)
	var t modeTicket
	raw, err := os.ReadFile(path)
	if err != nil {
		return t, err
	}
	if err = os.Remove(path); err != nil {
		return t, err
	}
	if json.Unmarshal(raw, &t) != nil || !t.valid(now, boot) {
		return t, errors.New("游戏模式请求已失效")
	}
	return t, nil
}

func (a *App) launchLinux(id string) error {
	if err := a.ensureReady(); err != nil {
		return err
	}
	g, err := findManagedGame(a.store.Snapshot(), id)
	if err != nil {
		return err
	}
	if g.SteamAppID == "" || os.Getenv("GAMESYNC_ARMADA_MODE") != "1" {
		return a.LaunchAndMonitorGame(id)
	}
	if !validAppID(g.SteamAppID) {
		return errors.New("无效的 Steam AppID")
	}
	if info, err := os.Stat(g.InstallPath); err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(g.InstallPath) {
		return errors.New("启动文件不存在，请重新选择游戏的本机路径")
	}
	if !a.syncCoordinatorMu.TryLock() {
		return errors.New("正在同步，请完成后再切换模式")
	}
	defer a.syncCoordinatorMu.Unlock()
	state := a.store.Snapshot()
	if len(a.runningGameIDs(state.Games)) > 0 {
		return errors.New("请先退出正在运行的游戏")
	}
	for _, item := range state.Games {
		if a.isGameBackupQueueBusy(item.ID) || a.isGamePendingDelete(item.ID) {
			return errors.New("正在处理备份或游戏库任务，请稍后再启动")
		}
	}
	ctx, cancel := context.WithTimeout(a.syncContext(), 6*time.Second)
	defer cancel()
	if exec.CommandContext(ctx, "/usr/bin/systemctl", "--user", "is-enabled", "--quiet", modeService).Run() != nil {
		return errors.New("GameSync 游戏模式服务尚未启用，请重新安装平板版")
	}
	dir := a.store.DataDir()
	ticket := modeTicket{GameID: g.ID, AppID: g.SteamAppID, Boot: bootID(), Created: time.Now()}
	if !ticket.valid(time.Now(), ticket.Boot) {
		return errors.New("无法创建游戏模式请求")
	}
	raw, _ := json.Marshal(ticket)
	if err := saveModeFile(dir, modeTicketFile, raw); err != nil {
		return err
	}
	a.markGameRunning(g.ID, true)
	// This is Armada's own Return to Game Mode action. A successful switch
	// tears down the graphical session, so the next process owns the launch.
	if err := exec.Command("/usr/bin/steamos-session-select", "gamescope").Run(); err != nil {
		a.markGameRunning(g.ID, false)
		_ = os.Remove(filepath.Join(dir, modeTicketFile))
		return errors.New("系统未能切换到游戏模式，请检查 Armada 的会话设置")
	}
	desktop.EventsEmit(a.ctx, "desktop:quit")
	return nil
}

// The user systemd manager can retain KDE's DISPLAY after a session switch.
// Only target a native Steam process already running inside Gamescope.
func modeSteamEnv(proc, home string) ([]string, bool) {
	raw, err := os.ReadFile(filepath.Join(home, ".steam", "steam.pid"))
	if err != nil {
		return nil, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		return nil, false
	}
	dir := filepath.Join(proc, strconv.Itoa(pid))
	args, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
	group, _ := os.ReadFile(filepath.Join(dir, "cgroup"))
	inGamescope := bytes.Contains(group, []byte("gamescope-session-plus@steam.service"))
	gameUI := bytes.Contains(args, []byte("\x00-gamepadui\x00")) && bytes.Contains(args, []byte("\x00-steamos3\x00"))
	if !inGamescope && !gameUI {
		return nil, false
	}
	exe, _ := os.Readlink(filepath.Join(dir, "exe"))
	if filepath.Base(exe) != "steam" {
		return nil, false
	}
	pipe := filepath.Join(home, ".steam", "steam.pipe")
	fds, _ := os.ReadDir(filepath.Join(dir, "fd"))
	connected := false
	for _, fd := range fds {
		target, _ := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
		if target == pipe {
			connected = true
			break
		}
	}
	if !connected {
		return nil, false
	}
	raw, err = os.ReadFile(filepath.Join(dir, "environ"))
	if err != nil {
		return nil, false
	}
	// Copy only the display parameters, never an entire Steam environment.
	env := []string{"WAYLAND_DISPLAY=", "XDG_CURRENT_DESKTOP=gamescope", "XDG_SESSION_TYPE=x11"}
	display := false
	for field := range bytes.SplitSeq(raw, []byte{0}) {
		k, v, ok := bytes.Cut(field, []byte("="))
		if ok && len(v) > 0 {
			switch string(k) {
			case "DISPLAY":
				display = true
				env = append(env, string(field))
			case "XAUTHORITY", "GAMESCOPE_WAYLAND_DISPLAY", "WAYLAND_DISPLAY":
				env = append(env, string(field))
			}
		}
	}
	return env, display
}

func waitModeSteam(ctx context.Context, home string) ([]string, error) {
	deadline := time.Now().Add(150 * time.Second)
	for time.Now().Before(deadline) {
		if !modeActive(ctx) {
			return nil, errors.New("游戏模式已退出")
		}
		if _, ok := modeSteamEnv("/proc", home); ok {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(3 * time.Second):
			}
			if env, ok := modeSteamEnv("/proc", home); ok {
				return env, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, errors.New("游戏模式的 Steam 尚未就绪")
}

func sendModeLaunch(ctx context.Context, env []string, id string) error {
	if !validAppID(id) {
		return errors.New("Steam AppID 无效")
	}
	// /usr/bin/steam and xdg-open both force --desktop on this system.
	cmd := exec.CommandContext(ctx, "/usr/libexec/armada/launch-steam", "steam://rungameid/"+id)
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// Gamescope owns the display. The user service stays alive across Steam
// library launches and drains the last session before releasing the KDE lock.
func modeActive(ctx context.Context) bool {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return exec.CommandContext(c, "/usr/bin/systemctl", "--user", "is-active", "--quiet", "gamescope-session-plus@steam.service").Run() == nil
}

type modeExit struct {
	game     core.Game
	duration time.Duration
}

// Permit two unrelated games to finish in parallel. Never overlap two
// sessions of one game or writes to the same save folder.
type modeUploadResult struct{ id, message string }
type modeUploads struct {
	waiting []modeExit
	running map[string]string
	done    chan modeUploadResult
	finish  func(context.Context, core.Game, time.Duration) string
}

func (q *modeUploads) startNext(ctx context.Context) {
	if q.done == nil {
		q.done = make(chan modeUploadResult, 2)
		q.running = map[string]string{}
	}
	for i := 0; i < len(q.waiting) && len(q.running) < 2; {
		job := q.waiting[i]
		_, busy := q.running[job.game.ID]
		for _, path := range q.running {
			if path != "" && path == job.game.SavePath {
				busy = true
			}
		}
		if busy {
			i++
			continue
		}
		q.waiting = append(q.waiting[:i], q.waiting[i+1:]...)
		q.running[job.game.ID] = job.game.SavePath
		go func() {
			status := q.finish(ctx, job.game, job.duration)
			q.done <- modeUploadResult{job.game.ID, fmt.Sprintf("《%s》游玩 %s。%s", job.game.Name, job.duration.Round(time.Second), status)}
		}()
	}
}

func runGameMode(parent context.Context, dir string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	t, ticketErr := takeTicket(dir, time.Now(), bootID())
	requested := ticketErr == nil
	var reports []string
	report := func(msg string) {
		fmt.Fprintln(os.Stderr, msg)
		reports = append(reports, msg)
		if len(reports) > 4 {
			reports = reports[1:]
		}
		_ = saveModeFile(dir, modeResultFile, []byte(strings.Join(reports, "\n")))
	}
	if requested {
		_ = saveModeFile(dir, modeResultFile, []byte("游戏模式启动未完成，请检查 Steam 后重试。"))
	} else if !errors.Is(ticketErr, os.ErrNotExist) {
		report("游戏模式请求已过期，请从游戏库启动。")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(dir, "state.json")); err != nil {
		return err
	}
	a := NewApp()
	a.baseDir = dir
	if err = a.ensureReady(); err != nil {
		return err
	}
	a.ctx = ctx
	a.steamNotify = modeNotifications(ctx, home)
	a.runtimeEventFn = func(string, any) {}
	a.startBackupUploadWorker()
	a.startBackupDeleteWorker()
	go a.requeuePendingBackupOperations()
	defer a.shutdown(ctx)
	defer a.startLaunchService(ctx, false)()
	log := steam.OpenProcessLog()
	env, err := waitModeSteam(ctx, home)
	if err != nil {
		if requested {
			report("游戏模式下 Steam 启动超时，未发送游戏请求。")
		}
		return err
	}
	var launch *core.Game
	if requested {
		g, findErr := findManagedGame(a.store.Snapshot(), t.GameID)
		if findErr != nil || g.SteamAppID != t.AppID || !filepath.IsAbs(g.InstallPath) || !t.valid(time.Now(), bootID()) {
			report("启动请求已失效，请从游戏库启动。")
		} else if !core.RunningGameIDs([]core.Game{g})[g.ID] && sendModeLaunch(ctx, env, g.SteamAppID) != nil {
			report("Steam 启动请求失败，请从游戏库启动。")
		} else {
			launch = &g
			_ = saveModeFile(dir, modeResultFile, []byte("未检测到游戏正常启动和退出，请检查同步动态。"))
		}
	}
	events := a.steamSessionEvents(ctx, log, launch)
	uploads := modeUploads{finish: a.finishModeGame}
	defer func() {
		cancel()
		for len(uploads.running) > 0 {
			delete(uploads.running, (<-uploads.done).id)
		}
	}()
	active := map[string]core.Game{}
	pending := map[string]string{}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		uploads.startNext(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-uploads.done:
			delete(uploads.running, result.id)
			report(result.message)
		case <-ticker.C:
			if _, ok := modeSteamEnv("/proc", home); !ok && !modeActive(ctx) && len(active) == 0 && len(uploads.running) == 0 && len(uploads.waiting) == 0 && len(events) == 0 {
				return nil
			}
		case ev, ok := <-events:
			if !ok || ctx.Err() != nil {
				return ctx.Err()
			}
			if ev.Started {
				var g core.Game
				var item *steam.DiscoveryItem
				if launch != nil && launch.SteamAppID == ev.AppID {
					g = *launch
					launch = nil
				} else {
					g, item = a.steamSessionTarget(ev.AppID)
				}
				if item != nil {
					// Keep the KDE fallback until a deliberate ignore or a successful save.
					pending[item.AppID] = item.Name
					writePendingSetup(dir, pending)
					_ = saveModeFile(dir, modeResultFile, []byte("有游戏尚未配置，请在 Steam 页面检查。"))
					var handled bool
					g, handled = a.modeSetup(ctx, home, *item)
					if handled {
						delete(pending, item.AppID)
						writePendingSetup(dir, pending)
						if len(reports) == 0 && len(active) == 0 && len(pending) == 0 && g.ID == "" && len(uploads.running) == 0 && len(uploads.waiting) == 0 {
							_ = os.Remove(filepath.Join(dir, modeResultFile))
						} else if len(reports) > 0 {
							_ = saveModeFile(dir, modeResultFile, []byte(strings.Join(reports, "\n")))
						}
					} else {
						report(fmt.Sprintf("《%s》未完成配置，未自动同步。", item.Name))
					}
				}
				if a.claimSteamGame(g) {
					active[ev.AppID] = g
					_ = saveModeFile(dir, modeResultFile, []byte(strings.Join(append(reports, "游戏会话未完成，请查看同步动态。"), "\n")))
				}
				continue
			}
			g, managed := active[ev.AppID]
			delete(active, ev.AppID)
			if !managed {
				continue
			}
			a.markGameRunning(g.ID, false)
			if a.launchCancelled(ev.AppID) {
				report(fmt.Sprintf("《%s》启动已取消，没有生成退出备份。", g.Name))
				continue
			}
			uploads.waiting = append(uploads.waiting, modeExit{g, ev.Duration})
			_ = saveModeFile(dir, modeResultFile, []byte(strings.Join(append(reports, "游戏已退出，正在处理备份和同步。"), "\n")))
		}
	}
}

func writePendingSetup(dir string, pending map[string]string) {
	path := filepath.Join(dir, "game-mode-setup.json")
	if len(pending) == 0 {
		_ = os.Remove(path)
		return
	}
	raw, _ := json.Marshal(pending)
	_ = saveModeFile(dir, "game-mode-setup.json", raw)
}

func (a *App) modeSetup(ctx context.Context, home string, item steam.DiscoveryItem) (core.Game, bool) {
	env, ok := modeSteamEnv("/proc", home)
	if !ok {
		return core.Game{}, false
	}
	candidates, _ := a.ListSteamExecutableCandidates(item.AppID)
	account, err := findPrimaryAccount(a.store.Snapshot())
	label := ""
	if err == nil {
		label = account.Name
	}
	prefix := filepath.Join(filepath.Dir(filepath.Dir(item.InstallDir)), "compatdata", item.AppID, "pfx", "drive_c", "users", "steamuser")
	hint, _ := a.steamBackend().ResolveSteamSaveDirectoryHint(ctx, item.AppID)
	input, _ := json.Marshal(map[string]any{"name": item.Name, "executables": candidates, "prefix": prefix, "hint": hint, "install": item.InstallDir, "account": label, "new": item.ManagementState == steam.ManagementStateNone})
	binary, err := os.Executable()
	if err != nil {
		return core.Game{}, false
	}
	timeout, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(timeout, "/usr/bin/python3", "-IB", filepath.Join(filepath.Dir(binary), "mode_prompt.py"))
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = os.Stderr
	raw, err := cmd.Output()
	var choice struct{ Action, Exe, Save string }
	if err != nil || json.Unmarshal(raw, &choice) != nil {
		return core.Game{}, false
	}
	if choice.Action == "ignore" {
		return core.Game{}, true
	}
	if choice.Action != "manage" || label == "" || item.ManagementState != steam.ManagementStateNone {
		return core.Game{}, false
	}
	// Only the final configuration write needs to wait for a catalog merge.
	a.syncCoordinatorMu.Lock()
	defer a.syncCoordinatorMu.Unlock()
	if _, err := a.ManageSteamGame(ManageSteamGameRequest{
		AppID: item.AppID, ExecutablePath: choice.Exe, SavePath: choice.Save, SyncEnabled: true,
		StorageAccountID: account.ID, ConflictStrategy: "manual", ExpectedManagementState: item.ManagementState,
		ExpectedAssociationSource: item.AssociationSource, ExpectedManagedGameID: item.ManagedGameID,
	}); err != nil {
		return core.Game{}, false
	}
	return a.localSteamGame(item.AppID)
}
func (a *App) finishModeGame(ctx context.Context, g core.Game, duration time.Duration) string {
	if ctx.Err() != nil || core.RunningGameIDs([]core.Game{g})[g.ID] {
		return "会话已中断或游戏已重新启动，未改动存档。"
	}
	a.steamRetryBusy.Store(g.ID, true)
	defer a.steamRetryBusy.Delete(g.ID)
	started := time.Now()
	a.steamStatus(g, "游戏已退出，正在备份并同步")
	if !a.handleGameSessionEnded(g.ID, duration) {
		a.steamStatus(g, "本地备份未完成，请回桌面检查")
		return "退出备份未完成，请回桌面检查备份状态后再同步。"
	}
	backupError := false
	status := "游戏已退出，已记录时长。"
	// Force a fresh scan even if the game wrote files before tracking started.
	if g.Sync.Enabled && g.SavePath != "" {
		status = "已退出游戏，存档待同步，请检查网络和同步动态。"
		for attempt := 0; attempt < 3; attempt++ {
			if attempt != 0 {
				select {
				case <-ctx.Done():
					return status
				case <-time.After(time.Duration(attempt) * 10 * time.Second):
				}
			}
			if ctx.Err() != nil || core.RunningGameIDs([]core.Game{g})[g.ID] {
				break
			}
			save, err := a.transferSteamExit(ctx, g)
			if err != nil {
				continue
			}
			if save.Status == "conflict" {
				status = "检测到存档冲突，请在桌面 GameSync 中选择要保留的进度。"
				a.steamStatus(g, "存档冲突，请回桌面处理")
				break
			}
			if save.Status == "success" {
				status = fmt.Sprintf("存档同步成功，上传 %d 项，下载 %d 项。", save.Uploaded, save.Downloaded)
				a.steamStatus(g, "存档同步成功")
				break
			}
		}
		if a.hasSteamRetry(g) {
			a.steamStatus(g, "本地已备份，等待重试同步")
		}
	}
	end := time.Now().Add(60 * time.Second)
	for a.isGameBackupQueueBusy(g.ID) && time.Now().Before(end) && ctx.Err() == nil {
		time.Sleep(300 * time.Millisecond)
	}
	if a.store.HasPendingCatalogSync() && ctx.Err() == nil {
		if finish, err := a.beginRemoteOperation(); err == nil {
			_ = a.syncLatestRemoteCatalog()
			finish()
		}
	}
	state := a.store.Snapshot()
	uploaded := false
	if updated, err := findManagedGame(state, g.ID); err == nil {
		for _, b := range updated.BackupRegistry {
			if b.Type != "auto" || b.SourceDeviceID != state.Device.ID || b.DeletedAt != nil || b.CreatedAt.Before(started) {
				continue
			}
			if b.Status == core.BackupStatusReady {
				uploaded = true
			} else if b.Status == core.BackupStatusPendingUpload || b.Status == core.BackupStatusUploadFailed {
				backupError = true
			}
		}
	}
	if backupError || a.isGameBackupQueueBusy(g.ID) || a.store.HasPendingCatalogSync() {
		status += "自动备份或游戏库同步尚未完成，请回桌面检查。"
	} else if uploaded {
		status += "自动备份已上传。"
		a.steamStatus(g, "自动备份已上传")
	}
	return status
}
