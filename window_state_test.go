package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/wailsapp/wails/v2/pkg/options"
)

func TestWindowStateLegacyFullscreen(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "window-state.json"), []byte(`{"x":0,"y":0,"width":2048,"height":1152,"startState":"fullscreen"}`), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := loadWindowState(dir)
	if err != nil || got != defaultWindowState() || got.WindowStartState() != options.Normal {
		t.Fatal(got, err)
	}
}

func TestWindowStateRestoreBounds(t *testing.T) {
	dir := t.TempDir()
	normal := defaultWindowState().withMetrics(windowMetrics{Width: 1320, Height: 843, X: 210, Y: 95})
	for _, m := range []windowMetrics{
		{IsMaximised: true}, {IsMaximised: true, IsFullscreen: true}, {IsFullscreen: true}, {IsMinimised: true},
	} {
		m.Width, m.Height = 2048, 1152
		got := normal.withMetrics(m)
		if err := saveWindowState(dir, got); err != nil {
			t.Fatal(err)
		}
		s, err := loadWindowState(dir)
		if err != nil || (s.WindowStartState() == options.Maximised) != m.IsMaximised || s.Width != normal.Width || s.Height != normal.Height || s.X != normal.X || s.Y != normal.Y {
			t.Fatalf("%+v -> %+v %v", m, s, err)
		}
	}
}
