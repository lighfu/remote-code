package host

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

func providerDaemonExecutable(ctx context.Context, bin string) string {
	run := func(args ...string) M {
		check, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		cmd := HostCommand(check, bin, append([]string{"app-server", "daemon"}, args...)...)
		out, err := cmd.Output()
		if err != nil {
			return nil
		}
		value, _ := manageJSON(string(out)).(map[string]any)
		return value
	}
	value := run("version")
	if S(value, "status") != "running" {
		_ = run("start")
		value = run("version")
	}
	if S(value, "status") != "running" {
		return ""
	}
	path := S(value, "managedCodexPath")
	if !filepath.IsAbs(path) {
		return ""
	}
	if path, err := providerExecutable(path); err == nil {
		return path
	}
	return ""
}

type proxyConn struct {
	io.Reader
	io.Writer
	closePipes func()
}

func (c *proxyConn) Close() error {
	c.closePipes()
	return nil
}
func (c *proxyConn) LocalAddr() net.Addr              { return proxyAddr("remote-code") }
func (c *proxyConn) RemoteAddr() net.Addr             { return proxyAddr("codex-daemon") }
func (c *proxyConn) SetDeadline(time.Time) error      { return nil }
func (c *proxyConn) SetReadDeadline(time.Time) error  { return nil }
func (c *proxyConn) SetWriteDeadline(time.Time) error { return nil }

type proxyAddr string

func (a proxyAddr) Network() string { return "stdio" }
func (a proxyAddr) String() string  { return string(a) }
func startProviderProxy(ctx context.Context, path string, onMessage func(M)) (*providerWire, error) {
	w, out, stderr, err := startProviderProcess(context.Background(), path, []string{"app-server", "proxy"}, "", false, onMessage)
	if err != nil {
		return nil, err
	}
	connection := &proxyConn{Reader: out, Writer: w.in, closePipes: sync.OnceFunc(func() {
		_ = w.in.Close()
		_ = out.Close()
		_ = w.cmd.Process.Kill()
	})}
	go io.Copy(io.Discard, stderr)
	handshake, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	closeOnTimeout := context.AfterFunc(handshake, func() { _ = connection.Close() })
	dialer := websocket.Dialer{NetDialContext: func(context.Context, string, string) (net.Conn, error) { return connection, nil }, HandshakeTimeout: 15 * time.Second}
	ws, _, err := dialer.DialContext(handshake, "ws://localhost/", nil)
	closeOnTimeout()
	if err != nil {
		_ = connection.Close()
		_ = w.cmd.Wait()
		return nil, err
	}
	ws.SetReadLimit(32 << 20)
	w.shared = true
	w.sendFunc = func(msg M) error { return ws.WriteJSON(msg) }
	w.closeFunc = func() error { _ = ws.Close(); return connection.Close() }
	go w.finishProcess(func() error {
		for {
			_, raw, err := ws.ReadMessage()
			if err != nil {
				return err
			}
			if err := w.receiveJSON(raw); err != nil {
				return errors.New("Invalid JSON from shared daemon")
			}
		}
	}, connection.Close)
	return w, nil
}
