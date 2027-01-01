package core

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gamesync/internal/steam"
	"github.com/shirou/gopsutil/v3/process"
)

// ProcessMonitor 帮助管理并追踪由于各种原因（如被平台调起）而断开直接父子级关系的进程
type ProcessMonitor struct {
	scan func() (gameProcessSnapshot, error)
}

func NewProcessMonitor() *ProcessMonitor {
	return &ProcessMonitor{scan: readGameProcessSnapshot}
}

// RunningGameIDs returns games whose install directory currently contains a
// running executable. Processes that cannot expose their executable path are
// ignored.
func RunningGameIDs(games []Game) map[string]bool {
	targets := make(map[string]string, len(games))
	steamIDs := make(map[string][]string)
	for _, game := range games {
		gameID := strings.TrimSpace(game.ID)
		directory := gameProcessDirectory(game)
		if gameID == "" || directory == "" {
			continue
		}
		targets[gameID] = processPath(directory)
		if game.SteamAppID != "" {
			steamIDs[game.SteamAppID] = append(steamIDs[game.SteamAppID], gameID)
		}
	}
	running := make(map[string]bool)
	if len(targets) == 0 {
		return running
	}
	pids, err := process.Pids()
	if err != nil {
		return running
	}
	for _, pid := range pids {
		if len(steamIDs) > 0 {
			for _, id := range steamIDs[processSteamID(pid)] {
				running[id] = true
			}
		}
		candidate, processErr := process.NewProcess(pid)
		if processErr != nil {
			continue
		}
		executable, executableErr := candidate.Exe()
		if executableErr != nil || strings.TrimSpace(executable) == "" {
			continue
		}
		executable = processPath(executable)
		for gameID, directory := range targets {
			if executableInDirectory(executable, directory) {
				running[gameID] = true
			}
		}
	}
	return running
}

func processPath(path string) string {
	if runtime.GOOS == "linux" {
		return filepath.Clean(path)
	}
	return strings.ToLower(filepath.Clean(path))
}

func executableInDirectory(executable string, directory string) bool {
	if executable == "" || directory == "" {
		return false
	}
	executable = strings.TrimRight(processPath(executable), string(filepath.Separator))
	directory = strings.TrimRight(processPath(directory), string(filepath.Separator))
	return executable == directory || strings.HasPrefix(executable, directory+string(filepath.Separator))
}

const (
	gameProcessPollInterval = 2 * time.Second
	gameProcessStartTimeout = 60 * time.Second
	gameProcessExitGrace    = 10 * time.Second
)

func gameProcessDirectory(game Game) string {
	installPath := strings.TrimSpace(game.InstallPath)
	if installPath == "" || !filepath.IsAbs(installPath) {
		return ""
	}
	directory := filepath.Dir(filepath.Clean(installPath))
	// Steam launchers and game binaries can live in sibling subdirectories.
	if game.IsSteam || game.SteamAppID != "" {
		for current := directory; filepath.Dir(current) != current; current = filepath.Dir(current) {
			parent := filepath.Dir(current)
			if strings.EqualFold(filepath.Base(parent), "common") &&
				strings.EqualFold(filepath.Base(filepath.Dir(parent)), "steamapps") {
				return current
			}
		}
	}
	return directory
}

type gameProcessSnapshot struct {
	steamEnded  bool
	executables map[int32]string
	unreadable  map[int32]bool
}

func readGameProcessSnapshot() (gameProcessSnapshot, error) {
	pids, err := process.Pids()
	if err != nil {
		return gameProcessSnapshot{}, err
	}
	snapshot := gameProcessSnapshot{executables: make(map[int32]string), unreadable: make(map[int32]bool)}
	for _, pid := range pids {
		candidate, err := process.NewProcess(pid)
		if err != nil {
			snapshot.unreadable[pid] = true
			continue
		}
		executable, err := candidate.Exe()
		if err != nil || strings.TrimSpace(executable) == "" {
			snapshot.unreadable[pid] = true
			continue
		}
		snapshot.executables[pid] = executable
	}
	return snapshot, nil
}

type gameProcessSession struct {
	requestedAt time.Time
	startedAt   time.Time
	missingAt   time.Time
	tracked     map[int32]bool
}

// An unreadable matched PID is unknown, not a confirmed exit. Follow all matching
// processes and allow a handoff gap; the final exit grace is not billed.
func (s *gameProcessSession) observe(now time.Time, directory string, snapshot gameProcessSnapshot, scanErr error) (startedPID int32, ended bool, missed bool) {
	if scanErr != nil {
		s.missingAt = time.Time{}
		return 0, false, s.startedAt.IsZero() && now.Sub(s.requestedAt) >= gameProcessStartTimeout
	}
	matched := make(map[int32]bool)
	for pid, executable := range snapshot.executables {
		if executableInDirectory(executable, directory) {
			matched[pid] = true
			startedPID = pid
		}
	}
	for pid := range s.tracked {
		if snapshot.unreadable[pid] {
			matched[pid] = true
		}
	}
	s.tracked = matched
	if len(matched) > 0 {
		s.missingAt = time.Time{}
		if s.startedAt.IsZero() {
			s.startedAt = now
			return startedPID, false, false
		}
		return 0, false, false
	}
	if s.startedAt.IsZero() {
		return 0, false, now.Sub(s.requestedAt) >= gameProcessStartTimeout
	}
	if s.missingAt.IsZero() {
		s.missingAt = now
	}
	return 0, now.Sub(s.missingAt) >= gameProcessExitGrace && (snapshot.steamEnded || now.Sub(s.requestedAt) >= gameProcessStartTimeout), false
}

// Only GameSync launches create a monitor. Cancellation and launch timeouts do
// not end a game session or trigger an automatic backup.
func (pm *ProcessMonitor) LaunchAndMonitor(ctx context.Context, game Game, onStart func(int32), onEnd func(time.Duration), onMiss func()) error {
	directory := gameProcessDirectory(game)
	if directory == "" {
		return fmt.Errorf(msgInvalidLaunchPath)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd, err := gameLaunchCommand(game)
	if err != nil {
		return err
	}
	var log *steam.ProcessLog
	if game.SteamAppID != "" {
		log = steam.OpenProcessLog()
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf(msgLaunchFailed, err)
	}
	go func() { _ = cmd.Wait() }()
	monitor := *pm
	if game.SteamAppID != "" {
		ended := false
		monitor.scan = func() (gameProcessSnapshot, error) {
			snapshot, err := pm.scan()
			if err != nil {
				return snapshot, err
			}
			for _, e := range log.Poll() {
				if e.AppID == game.SteamAppID {
					ended = !e.Started
				}
			}
			snapshot.steamEnded = ended
			if pid := log.TrackedPID(game.SteamAppID); pid != 0 {
				snapshot.executables[pid] = game.InstallPath
			}
			if runtime.GOOS == "linux" {
				for pid := range snapshot.executables {
					if processSteamID(pid) == game.SteamAppID {
						snapshot.executables[pid] = game.InstallPath
					}
				}
			}
			return snapshot, err
		}
	}
	go monitor.monitor(ctx, directory, onStart, onEnd, onMiss)
	return nil
}

func (pm *ProcessMonitor) monitor(ctx context.Context, directory string, onStart func(int32), onEnd func(time.Duration), onMiss func()) {
	session := gameProcessSession{requestedAt: time.Now()}
	ticker := time.NewTicker(gameProcessPollInterval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		snapshot, err := pm.scan()
		pid, ended, missed := session.observe(time.Now(), directory, snapshot, err)
		if ctx.Err() != nil {
			return
		}
		if pid != 0 && onStart != nil {
			onStart(pid)
		}
		if ended {
			if onEnd != nil {
				onEnd(session.missingAt.Sub(session.startedAt))
			}
			return
		}
		if missed {
			if onMiss != nil {
				onMiss()
			}
			return
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}
