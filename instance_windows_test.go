package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDesktopInstancePathAndWake(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "GameSync.exe")
	if err := os.WriteFile(exe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	first, err := claimDesktopInstance(exe, true)
	if err != nil || first == nil {
		t.Fatal(err)
	}
	defer first.close()
	alt, err := claimDesktopInstance(filepath.Join(t.TempDir(), "GameSync.exe"), false)
	if err != nil || alt == nil {
		t.Fatal("second directory must be independent", err)
	}
	defer alt.close()
	if again, err := claimDesktopInstance(strings.ToUpper(exe), false); err != nil || again != nil {
		t.Fatal("case variant opened twice", err)
	}
	shown := make(chan struct{}, 3)
	first.listen(func() { shown <- struct{}{} })
	wait := func() {
		t.Helper()
		select {
		case <-shown:
		case <-time.After(2 * time.Second):
			t.Fatal("missed wake")
		}
	}
	wait()
	if other, err := claimDesktopInstance(exe, true); err != nil || other != nil {
		t.Fatal("silent start duplicated", err)
	}
	select {
	case <-shown:
		t.Fatal("background request raised window")
	case <-time.After(80 * time.Millisecond):
	}
	if again, err := claimDesktopInstance(exe, false); err != nil || again != nil {
		t.Fatal(err)
	}
	wait()
}

func TestDesktopInstanceConcurrentStart(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "GameSync.exe")
	var wg sync.WaitGroup
	owners := make(chan *desktopInstance, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, e := claimDesktopInstance(exe, false)
			if e != nil {
				t.Error(e)
			}
			if d != nil {
				owners <- d
			}
		}()
	}
	wg.Wait()
	close(owners)
	if len(owners) != 1 {
		t.Errorf("got %d owners", len(owners))
	}
	for d := range owners {
		d.close()
	}
	again, e := claimDesktopInstance(exe, false)
	if e != nil || again == nil {
		t.Fatal("could not start after exit", e)
	}
	again.close()
}
