package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"

	"gamesync/internal/core"
	"gamesync/internal/desktop"
	"gamesync/internal/steam"
)

func wakeSteamManager(string) bool { return false }
func platformRunningApp() string   { return "" }

func (a *App) offerSteamSetup(ctx context.Context, item steam.DiscoveryItem) {
	desktop.WindowShow(ctx)
	a.emitRuntimeEvent("steam:unmanaged", map[string]string{"appId": item.AppID, "name": item.Name})
}

// Qt owns the tray, compositor state and window controls.
type trayController interface{ Close() }

func (a *App) startTray() error { return nil }

type qtRequest struct {
	ID     int64             `json:"id"`
	Method string            `json:"method"`
	Args   []json.RawMessage `json:"args"`
	Dialog int64             `json:"dialog"`
	Path   string            `json:"path"`
}
type qtBridge struct {
	output   *json.Encoder
	writeMu  sync.Mutex
	dialogMu sync.Mutex
	dialogs  map[int64]chan string
	next     int64
}

func (b *qtBridge) send(msg any) {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if err := b.output.Encode(msg); err != nil {
		fmt.Fprintln(os.Stderr, "桌面连接中断")
	}
}
func (b *qtBridge) Emit(topic string, args ...any) {
	b.send(map[string]any{"event": topic, "args": args})
}
func (b *qtBridge) Dialog(ctx context.Context, mode string, opt desktop.OpenDialogOptions) (string, error) {
	b.dialogMu.Lock()
	b.next++
	id := b.next
	result := make(chan string, 1)
	b.dialogs[id] = result
	b.dialogMu.Unlock()
	defer func() { b.dialogMu.Lock(); delete(b.dialogs, id); b.dialogMu.Unlock() }()
	b.send(map[string]any{"dialog": id, "mode": mode, "options": opt})
	select {
	case path := <-result:
		return path, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func callDesktop(fn any, args []json.RawMessage) (result any, err error) {
	defer func() {
		if recover() != nil {
			result = nil
			err = errors.New("桌面请求失败")
		}
	}()
	if fn == nil {
		return nil, errors.New("当前 Linux 版本不支持该操作")
	}
	method := reflect.ValueOf(fn)
	t := method.Type()
	if len(args) != t.NumIn() {
		return nil, errors.New("参数数量不符")
	}
	in := make([]reflect.Value, len(args))
	for i, arg := range args {
		v := reflect.New(t.In(i))
		if json.Unmarshal(arg, v.Interface()) != nil {
			return nil, errors.New("参数类型不符")
		}
		in[i] = v.Elem()
	}
	out := method.Call(in)
	for _, v := range out {
		if v.Type() == reflect.TypeFor[error]() {
			if !v.IsNil() {
				return nil, v.Interface().(error)
			}
		} else {
			result = v.Interface()
		}
	}
	return result, nil
}

func serveQt(dir string, input io.Reader, output io.Writer, automaticSync bool) error {
	b := &qtBridge{output: json.NewEncoder(output), dialogs: make(map[int64]chan string)}
	ctx, cancel := context.WithCancel(desktop.WithUI(context.Background(), b))
	defer cancel()
	a := NewApp()
	a.baseDir = dir
	if err := a.ensureReady(); err != nil {
		return err
	}
	a.startDesktop(ctx, automaticSync)
	methods := desktopMethods(a)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait(); a.shutdown(ctx) }()
	decoder := json.NewDecoder(input)
	for {
		var r qtRequest
		if err := decoder.Decode(&r); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if r.Method == "desktop:resume" && r.ID == 0 {
			if !automaticSync {
				automaticSync = true
				a.startBackgroundSyncScheduler()
				if os.Getenv("GAMESYNC_STEAM_INTEGRATION") == "1" {
					a.stopLaunchService = a.startLaunchService(ctx, true)
					a.startSteamWatch(ctx)
				}
			}
			continue
		}
		if r.Dialog != 0 {
			b.dialogMu.Lock()
			if ch := b.dialogs[r.Dialog]; ch != nil {
				select {
				case ch <- r.Path:
				default:
				}
			}
			b.dialogMu.Unlock()
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			result, err := callDesktop(methods[r.Method], r.Args)
			if err != nil {
				b.send(map[string]any{"id": r.ID, "error": err.Error()})
				return
			}
			b.send(map[string]any{"id": r.ID, "result": result})
		}()
	}
}

func main() {
	syscall.Umask(0077)
	root := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(root) {
		home, err := os.UserHomeDir()
		if err != nil {
			os.Exit(1)
		}
		root = filepath.Join(home, ".local", "share")
	}
	dir := filepath.Join(root, "gamesync-desktop")
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "--version":
		fmt.Println(core.Version)
		return
	case len(os.Args) == 2 && os.Args[1] == "--clear-steam-options":
		exe, e := os.Executable()
		if e != nil {
			os.Exit(1)
		}
		status, e := steam.ReconcileLaunchOptions(context.Background(), exe, nil)
		if errors.Is(e, steam.ErrSteamNotFound) || errors.Is(e, os.ErrNotExist) {
			return
		}
		if e != nil || status == "pending" {
			os.Exit(1)
		}
		return
	case len(os.Args) >= 2 && os.Args[1] == "--steam-preflight":
		os.Exit(runSteamCommand(dir, os.Args[2:]))
	case len(os.Args) == 2 && os.Args[1] == "--game-mode":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		err = runGameMode(ctx, dir)
	case len(os.Args) == 2 && os.Args[1] == "--import-pad":
		err = importPad(root, dir)
	case len(os.Args) == 2 && os.Args[1] == "--qt":
		err = serveQt(dir, os.Stdin, os.Stdout, true)
	case len(os.Args) == 2 && os.Args[1] == "--manual-session":
		err = serveQt(dir, os.Stdin, os.Stdout, false)
	default:
		fmt.Fprintln(os.Stderr, "请通过 GameSync.sh 启动桌面客户端")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "GameSync 启动失败，请检查配置或桌面会话。")
		os.Exit(1)
	}
}
