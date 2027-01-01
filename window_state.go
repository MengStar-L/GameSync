package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v2/pkg/options"
)

const (
	windowStateNormal     = "normal"
	windowStateMaximised  = "maximised"
	windowStateFullscreen = "fullscreen"
)

type windowState struct {
	X             int    `json:"x"`
	Y             int    `json:"y"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	StartState    string `json:"startState"`
	RestoreBounds bool   `json:"restoreBounds,omitempty"`
}

func defaultWindowState() windowState {
	return windowState{
		Width:      1500,
		Height:     960,
		StartState: windowStateNormal,
	}
}

func (s windowState) normalize() windowState {
	// Older versions saved the monitor rectangle as the restore bounds.
	// This app has no fullscreen mode in its title bar.
	if s.StartState == windowStateFullscreen {
		return defaultWindowState()
	}
	if s.StartState == windowStateMaximised && !s.RestoreBounds {
		s = defaultWindowState()
		s.StartState = windowStateMaximised
	}
	if s.Width < 1200 {
		s.Width = 1200
	}
	if s.Height < 780 {
		s.Height = 780
	}

	switch s.StartState {
	case windowStateNormal, windowStateMaximised:
	default:
		s.StartState = windowStateNormal
	}

	return s
}

func (s windowState) WindowStartState() options.WindowStartState {
	switch s.StartState {
	case windowStateMaximised:
		return options.Maximised
	default:
		return options.Normal
	}
}

func (s windowState) withMetrics(m windowMetrics) windowState {
	s = s.normalize()
	switch {
	case m.IsMinimised:
		return s
	case m.IsMaximised:
		// Wails also reports fullscreen when a maximised window spans the monitor.
		s.StartState = windowStateMaximised
		s.RestoreBounds = true
	case m.IsFullscreen:
		s.StartState = windowStateNormal
	case m.Width > 0 && m.Height > 0:
		s = windowState{X: m.X, Y: m.Y, Width: m.Width, Height: m.Height, StartState: windowStateNormal}
	}
	return s.normalize()
}

func (s windowState) HasPosition() bool {
	return s.X != 0 || s.Y != 0
}

func loadWindowState(baseDir string) (windowState, error) {
	path := filepath.Join(baseDir, "window-state.json")
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return defaultWindowState(), nil
		}
		return defaultWindowState(), err
	}

	state := defaultWindowState()
	if err := json.Unmarshal(content, &state); err != nil {
		return defaultWindowState(), err
	}
	return state.normalize(), nil
}

func saveWindowState(baseDir string, state windowState) error {
	content, err := json.MarshalIndent(state.normalize(), "", "  ")
	if err != nil {
		return err
	}

	path := filepath.Join(baseDir, "window-state.json")
	return os.WriteFile(path, content, 0o644)
}
