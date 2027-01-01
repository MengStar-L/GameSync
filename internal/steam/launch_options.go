package steam

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/andygrunwald/vdf"
	"github.com/shirou/gopsutil/v3/process"
)

const launchFlag = " --steam-preflight "

var fieldLine = regexp.MustCompile(`^"([^"]+)"(?:\s+("(?:[^"\\]|\\.)*"))?$`)
var errFormat = errors.New("Steam 个人配置格式不支持，未修改")

// Only edit the LaunchOptions line under the selected game's Apps block.
// Preserve every other byte of localconfig.vdf, including unknown fields.
func editLaunchOptions(raw []byte, exe string, enabled map[string]bool) ([]byte, error) {
	if !filepath.IsAbs(exe) || strings.ContainsAny(exe, "\"\r\n%$"+"\x60") {
		return nil, errFormat
	}
	eol := "\n"
	if bytes.Contains(raw, []byte("\r\n")) {
		eol = "\r\n"
	}
	lines := strings.Split(string(raw), eol)
	var stack []string
	key := ""
	const apps = "userlocalconfigstore/software/valve/steam/apps"
	seen := map[string]bool{}
	found := false
	present := false
	for i, line := range lines {
		str := strings.TrimSpace(line)
		if str == "" || strings.HasPrefix(str, "//") {
			continue
		}
		path := strings.Join(stack, "/")
		inside := len(stack) == 6 && strings.Join(stack[:5], "/") == apps
		if str == "{" {
			if key == "" {
				return nil, errFormat
			}
			if path == apps {
				if seen[key] {
					return nil, errFormat
				}
				seen[key] = true
				present = false
			}
			stack = append(stack, key)
			key = ""
			continue
		}
		if str == "}" {
			if len(stack) == 0 || key != "" {
				return nil, errFormat
			}
			if inside && !present && enabled[stack[5]] {
				prefix := "\"" + exe + "\"" + launchFlag + stack[5] + " %command%"
				indent := line[:strings.IndexByte(line, '}')]
				lines[i] = indent + "\t\"LaunchOptions\"\t\t" + strconv.Quote(prefix) + eol + line
			}
			if path == apps {
				var missing []string
				for id, on := range enabled {
					if on && !seen[id] && AppIDsEqual(id, id) {
						missing = append(missing, id)
					}
				}
				sort.Strings(missing)
				indent := line[:strings.IndexByte(line, '}')] + "\t"
				for _, id := range missing {
					prefix := "\"" + exe + "\"" + launchFlag + id + " %command%"
					lines[i] = indent + strconv.Quote(id) + eol + indent + "{" + eol + indent + "\t\"LaunchOptions\"\t\t" + strconv.Quote(prefix) + eol + indent + "}" + eol + lines[i]
				}
				found = true
			}
			stack = stack[:len(stack)-1]
			continue
		}
		m := fieldLine.FindStringSubmatch(str)
		if key != "" || m == nil {
			return nil, errFormat
		}
		k := strings.ToLower(m[1])
		if m[2] == "" {
			key = k
			continue
		}
		if !inside || k != "launchoptions" {
			continue
		}
		if present {
			return nil, errFormat
		}
		present = true
		id := stack[5]
		value, err := strconv.Unquote(m[2])
		if err != nil {
			continue
		}
		prefix := "\"" + exe + "\"" + launchFlag + id + " "
		old := value
		if strings.Contains(value, prefix) {
			if enabled[id] {
				continue
			}
			value = strings.Replace(value, prefix, "", 1)
			if value == "%command%" {
				value = ""
			} else if strings.HasPrefix(value, "%command% ") {
				value = strings.TrimPrefix(value, "%command% ")
			}
		} else if enabled[id] {
			if strings.Contains(value, launchFlag) || strings.Count(value, "%command%") > 1 {
				continue
			}
			if !strings.Contains(value, "%command%") {
				if value != "" {
					value = " " + value
				}
				value = "%command%" + value
			}
			value = strings.Replace(value, "%command%", prefix+"%command%", 1)
		}
		if value != old {
			at := strings.LastIndex(line, m[2])
			lines[i] = line[:at] + strconv.Quote(value) + line[at+len(m[2]):]
		}
	}
	if !found || len(stack) != 0 || key != "" {
		return nil, errFormat
	}
	updated := []byte(strings.Join(lines, eol))
	if !bytes.Equal(updated, raw) {
		if _, err := vdf.NewParser(bytes.NewReader(updated)).Parse(); err != nil {
			return nil, errFormat
		}
	}
	return updated, nil
}

func clientOpen() bool {
	procs, err := process.Processes()
	if err != nil {
		return true
	}
	for _, p := range procs {
		name, _ := p.Name()
		if strings.EqualFold(name, "steam.exe") || name == "steam" {
			return true
		}
	}
	return false
}

func localProfile(ctx context.Context) (string, error) {
	root, err := locateSteamRoot()
	if err != nil {
		return "", err
	}
	s := NewDiscoveryService()
	dirs, err := s.listSteamUserDirectories(ctx, filepath.Join(root, "userdata"))
	if err != nil || len(dirs) == 0 {
		return "", errFormat
	}
	chosen := dirs[0]
	if len(dirs) > 1 {
		users := s.readSteamLoginUsers(filepath.Join(root, "config", "loginusers.vdf"))
		var latest, previous uint64
		for _, d := range dirs {
			for _, u := range users {
				if d.accountID != u.accountID {
					continue
				}
				if u.timestamp > latest {
					previous = latest
					latest = u.timestamp
					chosen = d
				} else if u.timestamp > previous {
					previous = u.timestamp
				}
			}
		}
		if latest == previous {
			return "", errFormat
		}
	}
	path := filepath.Join(chosen.path, "config", "localconfig.vdf")
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !PathWithinAssociationDirectory(real, chosen.path) {
		return "", errFormat
	}
	return path, nil
}

// Steam caches this file in memory. Only replace a still-identical snapshot
// while Steam is fully stopped. Never signal or restart Steam here.
func ReconcileLaunchOptions(ctx context.Context, exe string, enabled map[string]bool) (string, error) {
	path, err := localProfile(ctx)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	update, err := editLaunchOptions(raw, exe, enabled)
	if err != nil {
		return "", err
	}
	if bytes.Equal(raw, update) {
		return "current", nil
	}
	if clientOpen() {
		return "pending", nil
	}
	backup := path + ".before-gamesync"
	b, err := os.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err == nil {
		_, err = b.Write(raw)
		if err == nil {
			err = b.Sync()
		}
		closeErr := b.Close()
		if err != nil || closeErr != nil {
			_ = os.Remove(backup)
			return "", errFormat
		}
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".gamesync-options-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(update)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return "", errFormat
	}
	if clientOpen() || ctx.Err() != nil {
		return "pending", nil
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, current) {
		return "pending", nil
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return "", err
	}
	return "updated", nil
}
