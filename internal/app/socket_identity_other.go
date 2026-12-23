//go:build !unix

package app

import "os"

// socketIdentity identifies the file at path by its mode and modification time, or false when there is none.
func socketIdentity(path string) ([2]uint64, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return [2]uint64{}, false
	}
	return [2]uint64{uint64(info.Mode()), uint64(info.ModTime().UnixNano())}, true
}
