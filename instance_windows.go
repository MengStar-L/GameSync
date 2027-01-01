package main

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CreateEvent atomically chooses one owner, even before Wails creates its
// window. A request during startup stays signalled until the DOM is ready.
type desktopInstance struct {
	className string
	show      windows.Handle
	once      sync.Once
	stop      chan struct{}
	done      chan struct{}
}

func instancePathKey(exe string) string {
	path := filepath.Clean(exe)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(path))))
}

func claimDesktopInstance(exe string, silent bool) (*desktopInstance, error) {
	key := instancePathKey(exe)
	className := mainWindowClassName + "-" + key
	name, _ := windows.UTF16PtrFromString("Local\\GameSync.Show." + key)
	h, err := windows.CreateEvent(nil, 0, 0, name)
	if h == 0 {
		return nil, fmt.Errorf("create GameSync instance event: %w", err)
	}
	if err == windows.ERROR_ALREADY_EXISTS {
		defer windows.CloseHandle(h)
		if silent {
			return nil, nil
		}
		// Transfer foreground permission only to this installation's window.
		class, _ := windows.UTF16PtrFromString(className)
		hwnd, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(class)), 0)
		if hwnd != 0 {
			var pid uint32
			procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
			if pid != 0 {
				user32.NewProc("AllowSetForegroundWindow").Call(uintptr(pid))
			}
		}
		return nil, windows.SetEvent(h)
	}
	return &desktopInstance{className: className, show: h, stop: make(chan struct{}), done: make(chan struct{})}, nil
}

// A launcher can override the first ShowWindow with SW_HIDE.
// Only an explicit wake should override that startup preference.
func desktopWake(show func()) func() {
	var startup windows.StartupInfo
	hidden := windows.GetStartupInfo(&startup) == nil &&
		startup.Flags&windows.STARTF_USESHOWWINDOW != 0 && startup.ShowWindow == windows.SW_HIDE
	return func() {
		show()
		if hidden {
			hidden = false
			show()
		}
	}
}

func (d *desktopInstance) listen(show func()) {
	d.once.Do(func() {
		go func() {
			defer close(d.done)
			for {
				code, err := windows.WaitForSingleObject(d.show, windows.INFINITE)
				if err != nil || code != windows.WAIT_OBJECT_0 {
					return
				}
				select {
				case <-d.stop:
					return
				default:
					show()
				}
			}
		}()
	})
}

func (d *desktopInstance) close() {
	d.once.Do(func() { close(d.done) })
	close(d.stop)
	windows.SetEvent(d.show)
	<-d.done
	windows.CloseHandle(d.show)
}
