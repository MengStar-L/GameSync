package main

import (
	"context"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"gamesync/internal/desktop"
	"gamesync/internal/steam"
	"github.com/shirou/gopsutil/v3/process"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func steamDWORD(subkey, name string) uint64 {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Valve\Steam`+subkey, registry.QUERY_VALUE)
	if err != nil {
		return 0
	}
	defer k.Close()
	value, _, _ := k.GetIntegerValue(name)
	return value
}

func platformRunningApp() string {
	n := steamDWORD("", "RunningAppID")
	if n == 0 || n > 0xffffffff {
		return ""
	}
	id := strconv.FormatUint(n, 10)
	if steamDWORD(`\Apps\`+id, "Running") != 1 {
		return ""
	}
	pid := steamDWORD(`\ActiveProcess`, "pid")
	if pid == 0 {
		return ""
	}
	if ok, err := process.PidExists(int32(pid)); err != nil || !ok {
		return ""
	}
	return id
}

var (
	promptTimer          = user32.NewProc("SetTimer")
	promptKillTimer      = user32.NewProc("KillTimer")
	promptEnumWindows    = user32.NewProc("EnumThreadWindows")
	promptWindowStyle    = user32.NewProc("GetWindowLongW")
	promptSetPosition    = user32.NewProc("SetWindowPos")
	promptWindowCallback = syscall.NewCallback(ensurePromptTopmost)
	promptTimerCallback  = syscall.NewCallback(checkPromptWindows)
)

// A MessageBox runs a modal message loop. The timer is local to its locked
// thread, so this never promotes the library or another application's dialog.
func checkPromptWindows(_, _, _, _ uintptr) uintptr {
	promptEnumWindows.Call(uintptr(windows.GetCurrentThreadId()), promptWindowCallback, 0)
	return 0
}

func ensurePromptTopmost(hwnd, _ uintptr) uintptr {
	var class [32]uint16
	h := windows.HWND(hwnd)
	if !windows.IsWindowVisible(h) {
		return 1
	}
	if _, err := windows.GetClassName(h, &class[0], int32(len(class))); err != nil || windows.UTF16ToString(class[:]) != "#32770" {
		return 1
	}
	const (
		exStyle              = ^uintptr(19) // GWL_EXSTYLE (-20)
		topmostStyle         = 0x00000008
		topmost              = ^uintptr(0)              // HWND_TOPMOST
		notTopmost           = ^uintptr(1)              // HWND_NOTOPMOST
		keepGeometryAndFocus = 0x0001 | 0x0002 | 0x0010 // NOSIZE | NOMOVE | NOACTIVATE
	)
	style, _, _ := promptWindowStyle.Call(hwnd, exStyle)
	if style&topmostStyle == 0 {
		// An initial MB_TOPMOST request may leave the dialog in the normal
		// band even when another HWND_TOPMOST call reports success. Force
		// an explicit transition without moving or activating the window.
		promptSetPosition.Call(hwnd, notTopmost, 0, 0, 0, 0, keepGeometryAndFocus)
		promptSetPosition.Call(hwnd, topmost, 0, 0, 0, 0, keepGeometryAndFocus)
	}
	return 0
}

func showSteamQuestion(text, title *uint16) (int32, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	id, _, _ := promptTimer.Call(0, 0, 100, promptTimerCallback)
	if id != 0 {
		defer promptKillTimer.Call(0, id)
	}
	return windows.MessageBox(0, text, title, windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_DEFBUTTON2|windows.MB_TOPMOST|windows.MB_SETFOREGROUND)
}

func showLaunchNotice(message string, canPlay bool) bool {
	text, _ := windows.UTF16PtrFromString(message)
	title, _ := windows.UTF16PtrFromString("GameSync · 启动前同步")
	if canPlay {
		result, err := showSteamQuestion(text, title)
		return err == nil && result == 6
	}
	windows.MessageBox(0, text, title, windows.MB_OK|windows.MB_ICONWARNING|windows.MB_TOPMOST|windows.MB_SETFOREGROUND)
	return false
}

// Keep the choice independent of WebView visibility, focus and tray state.
// The native prompt never makes the main window permanently topmost.
func (a *App) offerSteamSetup(ctx context.Context, item steam.DiscoveryItem) {
	if ctx.Err() != nil {
		return
	}
	name := strings.ReplaceAll(item.Name, "\x00", "")
	text, _ := windows.UTF16PtrFromString("《" + name + "》尚未在本机配置存档。\r\n\r\n现在打开 GameSync 配置吗？\r\n选“否”将忽略本次启动。")
	title, _ := windows.UTF16PtrFromString("GameSync · 检测到 Steam 游戏")
	choice, err := showSteamQuestion(text, title)
	if ctx.Err() != nil || (err == nil && choice != 6) {
		return
	} // IDYES
	desktop.WindowShow(ctx)
	topic := "steam:configure"
	if err != nil {
		topic = "steam:unmanaged"
	}
	a.emitRuntimeEvent(topic, map[string]string{"appId": item.AppID, "name": item.Name})
}
