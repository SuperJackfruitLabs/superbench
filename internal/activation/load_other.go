//go:build !linux

package activation

import (
	"errors"
	"io/fs"
	"os"
)

// Load keeps the defaults when no activation file exists. The installed
// ownership checks are Linux-only, so a present file refuses elsewhere.
func Load() (Switches, error) { return loadAt(FixedPath) }

func loadAt(path string) (Switches, error) {
	_, err := ReadFixed(path, MaxSize)
	if errors.Is(err, fs.ErrNotExist) {
		return Switches{}, nil
	}
	return Switches{}, err
}

// ReadFixed gives fs.ErrNotExist for a missing file and refuses a present one:
// off Linux nothing checks the installed ownership.
func ReadFixed(path string, _ int) ([]byte, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, fs.ErrNotExist
	}
	return nil, refuse("the installed file requires the Linux installation")
}
