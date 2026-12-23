//go:build unix

package app

import (
	"os"
	"syscall"
)

// socketIdentity is the device and inode of the file at path, or false when there is none.
func socketIdentity(path string) ([2]uint64, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return [2]uint64{}, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return [2]uint64{uint64(info.Mode()), uint64(info.ModTime().UnixNano())}, true
	}
	return [2]uint64{uint64(stat.Dev), uint64(stat.Ino)}, true
}
