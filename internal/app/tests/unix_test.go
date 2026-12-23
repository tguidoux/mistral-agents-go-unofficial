package tests

import "net"

// listenUnix binds a Unix socket at path, which the caller closes to leave a stale socket file.
func listenUnix(path string) (net.Listener, error) {
	return net.Listen("unix", path)
}
