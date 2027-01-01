//go:build !linux

package desktop

import (
	"context"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

var EventsEmit = runtime.EventsEmit

type FileFilter = runtime.FileFilter

var LogErrorf = runtime.LogErrorf
var LogWarningf = runtime.LogWarningf

type OpenDialogOptions = runtime.OpenDialogOptions

var OpenDirectoryDialog = runtime.OpenDirectoryDialog
var OpenFileDialog = runtime.OpenFileDialog
var Quit = runtime.Quit

type SaveDialogOptions = runtime.SaveDialogOptions

var SaveFileDialog = runtime.SaveFileDialog
var WindowGetPosition = runtime.WindowGetPosition
var WindowGetSize = runtime.WindowGetSize
var WindowIsFullscreen = runtime.WindowIsFullscreen
var WindowIsMaximised = runtime.WindowIsMaximised
var WindowIsMinimised = runtime.WindowIsMinimised
var WindowSetPosition = runtime.WindowSetPosition

func WindowShow(ctx context.Context) {
	runtime.WindowShow(ctx)
	if runtime.WindowIsMinimised(ctx) {
		runtime.WindowUnminimise(ctx)
	}
}
