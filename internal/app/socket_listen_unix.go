//go:build unix

package app

import (
	"net"
	"syscall"
)

// listenPrivate listens on a Unix socket created 0o600, with the umask narrowed around the bind the way Python's
// app server does, so the socket is never reachable by other users, not even before a chmod.
func listenPrivate(path string) (net.Listener, error) {
	previous := syscall.Umask(0o177)
	defer syscall.Umask(previous)
	return net.Listen("unix", path)
}
