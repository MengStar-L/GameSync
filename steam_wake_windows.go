package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

// Ask Explorer to open a shortcut to our own executable. Starting the
// persistent manager directly would keep it in Steam's game process tree.
func wakeSteamManager(dir string) bool {
	exe, err := os.Executable()
	if err != nil || filepath.Dir(exe) != dir {
		return false
	}
	if _, err = os.Stat(filepath.Join(dir, "steam-auto-launch.enabled")); err != nil {
		return false
	}
	system, err := windows.GetWindowsDirectory()
	if err != nil {
		return false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// Wails can have initialized this apartment already. go-ole reports
	// S_FALSE (1) as an error even though COM initialization succeeded.
	if err = ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
		if status, ok := err.(*ole.OleError); !ok || status.Code() != 1 {
			return false
		}
	}
	defer ole.CoUninitialize()
	shell, err := oleutil.CreateObject("WScript.Shell")
	if err != nil {
		return false
	}
	defer shell.Release()
	d, err := shell.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return false
	}
	defer d.Release()
	link := filepath.Join(dir, "GameSync-Steam.lnk")
	// Always regenerate the shortcut instead of trusting a preexisting target.
	tmp, err := os.MkdirTemp(dir, ".steam-link-")
	if err != nil {
		return false
	}
	defer os.Remove(tmp)
	path := filepath.Join(tmp, "GameSync.lnk")
	defer os.Remove(path)
	v, err := oleutil.CallMethod(d, "CreateShortcut", path)
	if err != nil {
		return false
	}
	defer v.Clear()
	sc := v.ToIDispatch()
	for k, s := range map[string]string{"TargetPath": exe, "Arguments": "--steam-background", "WorkingDirectory": dir} {
		if _, err = oleutil.PutProperty(sc, k, s); err != nil {
			return false
		}
	}
	if _, err = oleutil.CallMethod(sc, "Save"); err != nil {
		return false
	}
	if err = os.Rename(path, link); err != nil {
		return false
	}
	cmd := exec.Command(filepath.Join(system, "explorer.exe"), link)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if cmd.Start() != nil {
		return false
	}
	go cmd.Wait()
	return true
}
