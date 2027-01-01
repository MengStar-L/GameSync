package steam

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v3/process"
)

// ProcessLog follows only new Steam records. One AppID can have many
// simultaneous processes (especially under Proton), and can change PIDs.
type ProcessLog struct {
	path    string
	info    os.FileInfo
	offset  int64
	active  map[string]map[int32]bool
	alive   func(int32) (bool, error)
	removed map[string]bool
}

type ProcessChange struct {
	AppID   string
	Started bool
}

func OpenProcessLog() *ProcessLog {
	root, err := locateSteamRoot()
	if err != nil {
		return nil
	}
	return followLog(filepath.Join(root, "logs", "gameprocess_log.txt"))
}

func (l *ProcessLog) TrackedPID(id string) int32 {
	if l != nil {
		for pid := range l.active[id] {
			return pid
		}
	}
	return 0
}

func followLog(path string) *ProcessLog {
	l := &ProcessLog{path: path, active: map[string]map[int32]bool{}, alive: process.PidExists}
	if fi, err := os.Stat(path); err == nil {
		l.info = fi
		l.offset = fi.Size()
	}
	return l
}

func (l *ProcessLog) Poll() []ProcessChange {
	if l == nil {
		return nil
	}
	var changes []ProcessChange
	if f, err := os.Open(l.path); err == nil {
		defer f.Close()
		if fi, e := f.Stat(); e == nil {
			if l.info == nil || !os.SameFile(l.info, fi) || fi.Size() < l.offset {
				l.offset = 0
			}
			l.info = fi
			if fi.Size() > l.offset {
				data := make([]byte, min(fi.Size()-l.offset, 1<<20))
				n, _ := f.ReadAt(data, l.offset)
				end := bytes.LastIndexByte(data[:n], '\n') + 1
				for line := range bytes.SplitSeq(data[:end], []byte{'\n'}) {
					if id, ok := l.record(string(line)); ok {
						changes = append(changes, ProcessChange{id, len(l.active[id]) > 0})
					}
				}
				l.offset += int64(end)
			}
		}
	}
	for id, pids := range l.active {
		for pid := range pids {
			if ok, err := l.alive(pid); err == nil && !ok {
				delete(pids, pid)
			}
		}
		if len(pids) == 0 {
			delete(l.active, id)
			changes = append(changes, ProcessChange{id, false})
		}
	}
	return changes
}

func (l *ProcessLog) record(line string) (string, bool) {
	_, msg, ok := strings.Cut(line, "] ")
	if !ok {
		return "", false
	}
	w := strings.Fields(msg)
	if len(w) < 5 || (w[0] != "Remove" && w[0] != "AppID") {
		return "", false
	}
	id, ok := normalizeAppID(w[1])
	if !ok || id != w[1] || id == "0" {
		return "", false
	}
	pids := l.active[id]
	was := len(pids) > 0
	switch {
	case w[0] == "Remove" && strings.Join(w[2:], " ") == "from running list":
		if l.removed == nil {
			l.removed = map[string]bool{}
		}
		l.removed[id] = true
		clear(pids)
	case w[0] == "AppID" && w[2] == "adding" && w[3] == "PID":
		n, err := strconv.ParseInt(w[4], 10, 32)
		if err != nil || n <= 1 {
			return "", false
		}
		if pids == nil {
			pids = map[int32]bool{}
			l.active[id] = pids
		}
		delete(l.removed, id)
		pids[int32(n)] = true
	case w[0] == "AppID" && len(w) >= 7 && strings.Join(w[2:6], " ") == "no longer tracking PID":
		n, err := strconv.ParseInt(strings.TrimSuffix(w[6], ","), 10, 32)
		if err == nil {
			delete(pids, int32(n))
		}
	}
	if len(pids) == 0 {
		delete(l.active, id)
	}
	return id, was != (len(pids) > 0)
}

type SessionEvent struct {
	AppID    string
	Started  bool
	Duration time.Duration
}

type session struct {
	start, missing time.Time
	gated          bool
}
type Sessions map[string]session

// A brief gap is a process handoff. A second title gets its own clock.
func (s Sessions) Observe(now time.Time, changes []ProcessChange) []SessionEvent {
	return s.ObserveLaunch(now, changes, nil, nil)
}

// Only shorten the grace period when Steam has removed the entire app
// AND our helper confirmed that it actually started the game.
func (s Sessions) ObserveLaunch(now time.Time, changes []ProcessChange, log *ProcessLog, started func(string) time.Time) []SessionEvent {
	var events []SessionEvent
	for _, change := range changes {
		id := change.AppID
		entry, ok := s[id]
		if change.Started {
			if !ok {
				entry.start = now
				events = append(events, SessionEvent{AppID: id, Started: true})
			}
			entry.missing = time.Time{}
		} else if !ok || !entry.missing.IsZero() {
			continue
		} else {
			entry.missing = now
		}
		s[id] = entry
	}
	for id, entry := range s {
		if started != nil {
			if t := started(id); !t.IsZero() {
				if !entry.gated {
					entry.start = t
				}
				entry.gated = true
				s[id] = entry
			}
		}
		grace := 10 * time.Second
		if entry.gated && log != nil && log.removed[id] && log.TrackedPID(id) == 0 {
			grace = 2 * time.Second
		}
		if !entry.missing.IsZero() && now.Sub(entry.missing) >= grace {
			events = append(events, SessionEvent{AppID: id, Duration: max(0, entry.missing.Sub(entry.start))})
			delete(s, id)
		}
	}
	return events
}
