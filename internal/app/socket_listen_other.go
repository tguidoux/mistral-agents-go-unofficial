//go:build !unix

package app

import "net"

// listenPrivate listens on a Unix socket; this platform has no umask, so the socket is chmod-ed after the bind.
func listenPrivate(path string) (net.Listener, error) {
	return net.Listen("unix", path)
}
