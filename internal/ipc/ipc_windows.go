//go:build windows

package ipc

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
)

func addrFilePath(dataDir string) string {
	return filepath.Join(dataDir, "ipc.addr")
}

func listenIPC(dataDir string) (net.Listener, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(addrFilePath(dataDir), []byte(ln.Addr().String()), 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

func dialIPC(ctx context.Context, dataDir string) (net.Conn, error) {
	b, err := os.ReadFile(addrFilePath(dataDir))
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", strings.TrimSpace(string(b)))
}

func cleanupIPC(dataDir string) {
	_ = os.Remove(addrFilePath(dataDir))
}
