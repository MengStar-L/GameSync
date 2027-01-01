package core

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestExecutableInDirectoryUsesPathBoundary(t *testing.T) {
	directory := filepath.Join("C:\\Games", "Example")
	if !executableInDirectory(filepath.Join(directory, "bin", "game.exe"), directory) {
		t.Fatal("executable inside game directory was not detected")
	}
	if executableInDirectory(filepath.Join("C:\\Games", "Example Other", "game.exe"), directory) {
		t.Fatal("similar directory prefix was treated as the same game")
	}
}

func TestGameProcessDirectoryFollowsSteamSiblingExecutables(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Steam", "steamapps", "common", "Example")
	game := Game{InstallPath: filepath.Join(root, "launcher", "start.exe"), IsSteam: true}
	if directory := gameProcessDirectory(game); directory != root {
		t.Fatalf("monitor directory = %q, want %q", directory, root)
	}
	game.IsSteam = false
	if directory := gameProcessDirectory(game); directory != filepath.Join(root, "launcher") {
		t.Fatalf("non-Steam monitor directory = %q", directory)
	}
}

func TestGameProcessSessionSurvivesSteamHandoff(t *testing.T) {
	directory := t.TempDir()
	base := time.Now()
	session := gameProcessSession{requestedAt: base}
	observe := func(seconds int, executables map[int32]string) (int32, bool, bool) {
		return session.observe(base.Add(time.Duration(seconds)*time.Second), directory, gameProcessSnapshot{executables: executables}, nil)
	}
	launcher := filepath.Join(directory, "launcher.exe")
	game := filepath.Join(directory, "bin", "game.exe")
	if pid, ended, missed := observe(2, map[int32]string{10: launcher}); pid != 10 || ended || missed {
		t.Fatalf("launcher detection = %d, %v, %v", pid, ended, missed)
	}
	for _, seconds := range []int{4, 16, 26} {
		if _, ended, missed := observe(seconds, nil); ended || missed {
			t.Fatalf("Steam launch gap ended session at %d seconds", seconds)
		}
	}
	if pid, ended, _ := observe(30, map[int32]string{20: game}); pid != 0 || ended {
		t.Fatal("Steam replacement started a duplicate session or ended the existing session")
	}
	if _, ended, _ := observe(120, map[int32]string{30: game}); ended {
		t.Fatal("replacement PID ended the session")
	}
	if _, ended, _ := observe(180, nil); ended {
		t.Fatal("first absent poll ended the session without confirmation")
	}
	if _, ended, _ := observe(190, nil); !ended {
		t.Fatal("confirmed group exit did not end the session")
	}
	if duration := session.missingAt.Sub(session.startedAt); duration != 178*time.Second {
		t.Fatalf("duration = %v; startup wait and final grace must not be counted", duration)
	}
}

func TestSteamQuickExitRequiresConfirmedAbsence(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	s := gameProcessSession{requestedAt: now}
	file := filepath.Join(dir, "nekopara_vol1.exe")
	for _, sec := range []int{0, 3, 8, 14} {
		pid := int32(5668)
		if sec == 0 {
			pid = 5100
		}
		if _, end, _ := s.observe(now.Add(time.Duration(sec)*time.Second), dir, gameProcessSnapshot{executables: map[int32]string{pid: file}}, nil); end {
			t.Fatal("ended during launch")
		}
	}
	for _, sec := range []int{16, 24, 26} {
		_, end, _ := s.observe(now.Add(time.Duration(sec)*time.Second), dir, gameProcessSnapshot{steamEnded: true}, nil)
		if end != (sec == 26) {
			t.Fatalf("unexpected exit at %d", sec)
		}
	}
}

func TestGameProcessSessionTracksWholeGroupAndPathBoundaries(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "Game")
	base := time.Now()
	session := gameProcessSession{requestedAt: base}
	exe := filepath.Join(directory, "game.exe")
	session.observe(base, directory, gameProcessSnapshot{executables: map[int32]string{1: exe, 2: exe}}, nil)
	if _, ended, _ := session.observe(base.Add(time.Minute), directory, gameProcessSnapshot{executables: map[int32]string{2: exe}}, nil); ended {
		t.Fatal("one process exiting ended a still-running game")
	}
	unrelated := gameProcessSnapshot{executables: map[int32]string{2: filepath.Join(directory+" Other", "game.exe")}}
	session.observe(base.Add(2*time.Minute), directory, unrelated, nil)
	if _, ended, _ := session.observe(base.Add(2*time.Minute+gameProcessExitGrace), directory, unrelated, nil); !ended {
		t.Fatal("reused PID or similar path incorrectly kept the session alive")
	}
}

func TestGameProcessSessionReadErrorsAreNotExits(t *testing.T) {
	directory := t.TempDir()
	base := time.Now()
	session := gameProcessSession{requestedAt: base}
	session.observe(base, directory, gameProcessSnapshot{executables: map[int32]string{1: filepath.Join(directory, "game.exe")}}, nil)
	for _, seconds := range []int{60, 80} {
		if _, ended, _ := session.observe(base.Add(time.Duration(seconds)*time.Second), directory, gameProcessSnapshot{unreadable: map[int32]bool{1: true}}, nil); ended {
			t.Fatal("unreadable tracked process ended the session")
		}
	}
	session.observe(base.Add(90*time.Second), directory, gameProcessSnapshot{}, nil)
	if _, ended, _ := session.observe(base.Add(100*time.Second), directory, gameProcessSnapshot{}, errors.New("scan failed")); ended {
		t.Fatal("enumeration failure ended the session")
	}
	if _, ended, _ := session.observe(base.Add(102*time.Second), directory, gameProcessSnapshot{}, nil); ended {
		t.Fatal("enumeration failure counted toward exit confirmation")
	}
	if _, ended, _ := session.observe(base.Add(112*time.Second), directory, gameProcessSnapshot{}, nil); !ended {
		t.Fatal("confirmed exit after recovery was not detected")
	}
}

func TestGameProcessSessionNeverStartedOnlyTimesOut(t *testing.T) {
	base := time.Now()
	session := gameProcessSession{requestedAt: base}
	if _, ended, missed := session.observe(base.Add(time.Minute), t.TempDir(), gameProcessSnapshot{}, nil); ended || !missed {
		t.Fatalf("unidentified process outcome = ended %v, missed %v", ended, missed)
	}
}

func TestGameProcessMonitorCancellationDoesNotFinishSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	directory := t.TempDir()
	pm := &ProcessMonitor{scan: func() (gameProcessSnapshot, error) {
		return gameProcessSnapshot{executables: map[int32]string{1: filepath.Join(directory, "game.exe")}}, nil
	}}
	starts, ends, misses := 0, 0, 0
	pm.monitor(ctx, directory, func(int32) { starts++; cancel() }, func(time.Duration) { ends++ }, func() { misses++ })
	if starts != 1 || ends != 0 || misses != 0 {
		t.Fatalf("cancel callbacks = %d starts, %d ends, %d misses", starts, ends, misses)
	}
}

func TestGameProcessSnapshotDetectsRealProcessReplacement(t *testing.T) {
	if os.Getenv("GAMESYNC_PROCESS_HELPER") == "1" {
		time.Sleep(time.Minute)
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	start := func(name string) *exec.Cmd {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, content, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(path, "-test.run=^TestGameProcessSnapshotDetectsRealProcessReplacement$")
		cmd.Env = append(os.Environ(), "GAMESYNC_PROCESS_HELPER=1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd
	}
	base := time.Now()
	session := gameProcessSession{requestedAt: base}
	first := start("launcher.exe")
	snapshot, err := readGameProcessSnapshot()
	if err != nil || !executableInDirectory(snapshot.executables[int32(first.Process.Pid)], directory) {
		t.Fatalf("real launcher process missing from snapshot: %v", err)
	}
	if pid, ended, _ := session.observe(base, directory, snapshot, nil); pid != int32(first.Process.Pid) || ended {
		t.Fatalf("real launcher was not detected: %d, %v", pid, ended)
	}
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	snapshot, err = readGameProcessSnapshot()
	if _, ended, _ := session.observe(base.Add(5*time.Second), directory, snapshot, err); ended {
		t.Fatal("launcher exit prematurely ended the session")
	}
	second := start("game.exe")
	snapshot, err = readGameProcessSnapshot()
	if err != nil || !executableInDirectory(snapshot.executables[int32(second.Process.Pid)], directory) {
		t.Fatalf("replacement process missing from snapshot: %v", err)
	}
	if pid, ended, _ := session.observe(base.Add(30*time.Second), directory, snapshot, nil); pid != 0 || ended {
		t.Fatal("replacement process did not continue the original session")
	}
	if err := second.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = second.Wait()
	snapshot, err = readGameProcessSnapshot()
	session.observe(base.Add(2*time.Minute), directory, snapshot, err)
	if _, ended, _ := session.observe(base.Add(2*time.Minute+gameProcessExitGrace), directory, snapshot, err); !ended {
		t.Fatal("real process group exit did not finish the session")
	}
}
