//go:build !windows

package core

import "errors"

func moveDownloadedFileNoReplace(_, _ string) error {
	return errors.New("filesystem does not support atomic save installation")
}
