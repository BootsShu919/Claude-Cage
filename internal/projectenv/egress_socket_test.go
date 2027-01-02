package projectenv

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

// This SOCKS peer never forwards traffic. It accepts one authenticated IPv4
// CONNECT and echoes a project-specific marker on that same connection.
func loopbackProxy(t *testing.T, p Pool, id, ip string) (*testExit, net.Listener, net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { l.Close() })
	x := exitGate(t, p, id, ip, l.Addr().(*net.TCPAddr).Port)
	store, err := managedproxy.Load(x.profile)
	must(t, err)
	x.open(t)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		match := func(expected []byte) bool {
			b := make([]byte, len(expected))
			_, err := io.ReadFull(c, b)
			return err == nil && bytes.Equal(b, expected)
		}
		if !match([]byte{5, 2, 0, 2}) {
			return
		}
		_, _ = c.Write([]byte{5, 2})
		auth := append([]byte{1, 4, 'c', 'a', 'g', 'e', byte(len(store.Auth))}, store.Auth...)
		if !match(auth) {
			return
		}
		_, _ = c.Write([]byte{1, 0})
		if !match([]byte{5, 1, 0, 1, 8, 8, 8, 8, 1, 187}) {
			return
		}
		_, _ = c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 1})
		for match([]byte{1}) {
			if _, err := io.WriteString(c, id); err != nil {
				return
			}
		}
	}()
	tunnel, err := x.gate.DialContext(t.Context(), "tcp", "8.8.8.8:443")
	must(t, err)
	t.Cleanup(func() { tunnel.Close() })
	return x, l, tunnel
}

func pingProject(t *testing.T, c net.Conn, id string) {
	t.Helper()
	must(t, c.SetDeadline(time.Now().Add(3*time.Second)))
	_, err := c.Write([]byte{1})
	must(t, err)
	buf := make([]byte, len(id))
	_, err = io.ReadFull(c, buf)
	must(t, err)
	if string(buf) != id {
		t.Fatal("wrong project peer")
	}
}

func TestProjectExitProxyLoss(t *testing.T) {
	p, da, db := fixture(t)
	a, b := create(t, p, request(da, 1)), create(t, p, request(db, 2))
	x, l, ca := loopbackProxy(t, p, a.ID, "8.8.8.8")
	y, _, cb := loopbackProxy(t, p, b.ID, "1.1.1.1")
	pingProject(t, ca, a.ID)
	pingProject(t, cb, b.ID)
	// Kill only the listener. The first failed dial must also tear down the
	// existing tunnel even though the peer on that connection still answers.
	must(t, l.Close())
	started := time.Now()
	_, err := x.gate.DialContext(t.Context(), "tcp", "8.8.8.8:443")
	denied(t, err)
	x.check(t, false)
	if x.gate.Status().Reason != cage.ProxyNotReadyReason {
		t.Fatal("missing recovery reason")
	}
	_, err = ca.Write([]byte{1})
	denied(t, err)
	t.Log("proxy refused to existing connection revoked:", time.Since(started))
	y.check(t, true)
	pingProject(t, cb, b.ID)
}

func TestProjectProxyRequiresAuthentication(t *testing.T) {
	p, dir, _ := fixture(t)
	a := create(t, p, request(dir, 1))
	x, l, old := loopbackProxy(t, p, a.ID, "8.8.8.8")
	// The next handshake on this port no longer requires project credentials.
	// A failed CONNECT alone is too late: the destination must stay private.
	sent := make(chan int, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			sent <- -1
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		var header [2]byte
		if _, err := io.ReadFull(c, header[:]); err != nil {
			sent <- -1
			return
		}
		_, _ = io.CopyN(io.Discard, c, int64(header[1]))
		_, _ = c.Write([]byte{5})
		_, _ = c.Write([]byte{0})
		n, _ := c.Read(header[:])
		sent <- n
	}()
	_, err := x.gate.DialContext(t.Context(), "tcp", "8.8.8.8:443")
	denied(t, err)
	if n := <-sent; n != 0 {
		t.Fatalf("unexpected bytes after unauthenticated negotiation: %d", n)
	}
	x.check(t, false)
	if s := x.gate.Status(); s.Reason != cage.ProxyNotReadyReason || s.Connections != 0 {
		t.Fatal("authentication failure did not revoke the project")
	}
	_, err = old.Write([]byte{1})
	denied(t, err)
}
