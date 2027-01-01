// Package desktop translates the shared App's UI calls into private Qt messages.
package desktop

import (
	"context"
	"errors"
	"log"
)

type FileFilter struct{ DisplayName, Pattern string }
type OpenDialogOptions struct {
	Title, DefaultDirectory, DefaultFilename string
	Filters                                  []FileFilter
}
type SaveDialogOptions = OpenDialogOptions
type UI interface {
	Emit(string, ...any)
	Dialog(context.Context, string, OpenDialogOptions) (string, error)
}
type uiKey struct{}

func WithUI(ctx context.Context, ui UI) context.Context { return context.WithValue(ctx, uiKey{}, ui) }
func EventsEmit(ctx context.Context, topic string, args ...any) {
	if ui, ok := ctx.Value(uiKey{}).(UI); ok {
		ui.Emit(topic, args...)
	}
}
func dialog(ctx context.Context, mode string, o OpenDialogOptions) (string, error) {
	ui, ok := ctx.Value(uiKey{}).(UI)
	if !ok {
		return "", errors.New("桌面窗口尚未就绪")
	}
	return ui.Dialog(ctx, mode, o)
}
func OpenFileDialog(ctx context.Context, o OpenDialogOptions) (string, error) {
	return dialog(ctx, "open", o)
}
func OpenDirectoryDialog(ctx context.Context, o OpenDialogOptions) (string, error) {
	return dialog(ctx, "folder", o)
}
func SaveFileDialog(ctx context.Context, o SaveDialogOptions) (string, error) {
	return dialog(ctx, "save", o)
}
func LogErrorf(_ context.Context, f string, args ...any)   { log.Printf(f, args...) }
func LogWarningf(_ context.Context, f string, args ...any) { log.Printf(f, args...) }
func Quit(ctx context.Context)                             { EventsEmit(ctx, "desktop:quit") }
func WindowShow(ctx context.Context)                       { EventsEmit(ctx, "desktop:show") }

// Geometry on Linux belongs to Qt and the compositor (especially on Wayland).
func WindowGetPosition(context.Context) (int, int) { return 0, 0 }
func WindowGetSize(context.Context) (int, int)     { return 0, 0 }
func WindowIsFullscreen(context.Context) bool      { return false }
func WindowIsMaximised(context.Context) bool       { return false }
func WindowIsMinimised(context.Context) bool       { return false }
func WindowSetPosition(context.Context, int, int)  {}
