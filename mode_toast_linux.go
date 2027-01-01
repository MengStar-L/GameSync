package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// One short-lived notification at a time. Never wait for Qt on the launch
// or upload path and discard stale notices if the queue falls behind.
func modeNotifications(ctx context.Context, home string) func(string, string) {
	type notice struct {
		title, body string
		sent        time.Time
	}
	queue := make(chan notice, 6)
	go func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		for {
			select {
			case <-ctx.Done():
				return
			case n := <-queue:
				if time.Since(n.sent) > 4*time.Second {
					continue
				}
				env, ok := modeSteamEnv("/proc", home)
				if !ok {
					continue
				}
				raw, _ := json.Marshal(map[string]string{"toast": n.body, "name": n.title})
				child, cancel := context.WithTimeout(ctx, 5*time.Second)
				cmd := exec.CommandContext(child, "/usr/bin/python3", "-IB", filepath.Join(filepath.Dir(exe), "mode_prompt.py"))
				cmd.Env = append(os.Environ(), env...)
				cmd.Stdin = bytes.NewReader(raw)
				cmd.Stderr = os.Stderr
				_ = cmd.Run()
				cancel()
			}
		}
	}()
	return func(name, msg string) {
		select {
		case queue <- notice{name, msg, time.Now()}:
		default:
		}
	}
}
