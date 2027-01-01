package steam

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSteamSessionHandoffAndLibrarySwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gameprocess_log.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString("[old] AppID 123 adding PID 19980 as a tracked process\r\n")
	feed := followLog(path)
	feed.alive = func(pid int32) (bool, error) { return true, nil }
	sessions := Sessions{}
	base := time.Now()
	step := func(sec int, log string, want ...SessionEvent) {
		t.Helper()
		if _, err := f.WriteString(log); err != nil {
			t.Fatal(err)
		}
		got := sessions.Observe(base.Add(time.Duration(sec)*time.Second), feed.Poll())
		if len(got) != len(want) {
			t.Fatalf("at %d got %+v want %+v", sec, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("at %d got %+v want %+v", sec, got, want)
			}
		}
	}
	step(0, "[2026-12-26 15:04:10] AppID 333600 adding PID 56")
	step(1, "68 as a tracked process\r\n", SessionEvent{"333600", true, 0})
	step(3, "[time] AppID 333600 no longer tracking PID 5668, exit code 0\r\n")
	step(7, "[time] AppID 333600 adding PID 322 as a tracked process\r\n[time] AppID 333600 adding PID 323 as a tracked process\r\n")
	step(12, "[time] AppID 333600 no longer tracking PID 322, exit code -1\r\n")
	step(17, "[time] Remove 333600 from running list\r\n")
	step(18, "[time] AppID 420110 adding PID 400 as a tracked process\r\n", SessionEvent{"420110", true, 0})
	step(26, "")
	step(27, "", SessionEvent{"333600", false, 16 * time.Second})
	step(30, "[time] Remove 333600 from running list\r\n")
	feed.alive = func(int32) (bool, error) { return false, nil }
	step(35, "")
	step(45, "", SessionEvent{"420110", false, 17 * time.Second})
	step(52, "")
}

func TestGatedClockAndConfirmedExit(t *testing.T) {
	s := Sessions{}
	log := followLog("")
	now := time.Now()
	id := "333600"
	s.Observe(now, []ProcessChange{{id, true}})
	s.ObserveLaunch(now.Add(17*time.Second), nil, log, func(string) time.Time { return now.Add(17 * time.Second) })
	s.ObserveLaunch(now.Add(58*time.Second), []ProcessChange{{id, false}}, log, nil)
	if n := s.ObserveLaunch(now.Add(60*time.Second), nil, log, nil); len(n) != 0 {
		t.Fatal("premature exit on PID handoff")
	}
	log.record("[time] Remove 333600 from running list")
	got := s.ObserveLaunch(now.Add(60*time.Second), nil, log, nil)
	if len(got) != 1 || got[0].Duration != 41*time.Second {
		t.Fatalf("bad play time: %v", got)
	}
}

func TestSteamLogTruncation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, make([]byte, 200), 0600); err != nil {
		t.Fatal(err)
	}
	feed := followLog(path)
	feed.alive = func(int32) (bool, error) { return true, nil }
	if err := os.WriteFile(path, []byte("[time] AppID 333600 adding PID 200 as a tracked process\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if changes := feed.Poll(); len(changes) != 1 || feed.TrackedPID("333600") != 200 {
		t.Fatal(changes)
	}
}
