//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd

package cli

import (
	"errors"
	"os"
)

func isInteractiveFile(_ *os.File) bool {
	return false
}

func terminalWidth(_ int) int {
	return 80
}

func enterRawMode(_ int) (func(), error) {
	return nil, errors.New("interactive TTY selection is not supported on this platform")
}

func pollReadable(_ int, _ int) bool {
	return false
}
