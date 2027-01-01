//go:build !linux

package main

import (
	"context"
	"embed"
	"log"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	windowsoptions "github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed resource/im1.png
var trayIconPNG []byte

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "--steam-preflight" {
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		os.Exit(runSteamCommand(filepath.Dir(exe), os.Args[2:]))
	}
	silent := len(os.Args) == 2 && os.Args[1] == "--steam-background"
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	instance, err := claimDesktopInstance(exe, silent)
	if err != nil {
		log.Fatal(err)
	}
	if instance == nil {
		return
	}
	defer instance.close()
	app := NewApp()
	app.silentStart = silent
	windowState := app.startupWindowState()

	err = wails.Run(&options.App{
		Title:             "GameSync",
		Width:             windowState.Width,
		Height:            windowState.Height,
		MinWidth:          1200,
		MinHeight:         780,
		StartHidden:       true,
		HideWindowOnClose: true,
		Frameless:         true,
		BackgroundColour:  &options.RGBA{R: 247, G: 244, B: 238, A: 255},
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup: app.startup,
		OnDomReady: func(ctx context.Context) {
			app.domReady(ctx)
			instance.listen(desktopWake(func() { runtime.WindowShow(ctx) }))
		},
		OnShutdown:       app.shutdown,
		OnBeforeClose:    app.beforeClose,
		WindowStartState: windowState.WindowStartState(),
		Windows: &windowsoptions.Options{
			ResizeDebounceMS: 0,
			WindowClassName:  instance.className,
		},
		Bind: []interface{}{
			app,
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
