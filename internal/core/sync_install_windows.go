package core

import "golang.org/x/sys/windows"

// Same-volume MoveFileEx is atomic even on filesystems without hard links.
// Omitting MOVEFILE_REPLACE_EXISTING protects a concurrently created save.
func moveDownloadedFileNoReplace(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
}
