package projectenv

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/miekg/dns"
	"go.yaml.in/yaml/v3"
)

// Keep the real gate, project store, inbound authentication and routing rules.
// The only upstream is a loopback CONNECT peer. It never dials the destination.
func outageProject(t *testing.T, pool Pool, id, ip string, refused *atomic.Int32) (*testExit, func() func()) {
	t.Helper()
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refused != nil && r.Method == "CONNECT" && r.Host == "8.8.8.8:444" {
			refused.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.Method != "CONNECT" || r.Host != "8.8.8.8:443" {
			t.Error("unexpected connection at test node")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		c, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(30 * time.Second))
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		for {
			if _, err := buf.ReadByte(); err != nil {
				return
			}
			if _, err := io.WriteString(c, id); err != nil {
				return
			}
		}
	}))
	t.Cleanup(node.Close)
	port, release, err := managedproxy.ReserveMixedPort(0)
	must(t, err)
	defer release()
	x := exitGate(t, pool, id, ip, port)
	if runtime.GOOS == "windows" {
		_, err = managedproxy.WindowsSocket(x.profile)
		must(t, err)
	} else {
		dir := filepath.Dir(managedproxy.Socket(x.profile))
		must(t, os.Mkdir(dir, 0700))
		t.Cleanup(func() { must(t, os.Remove(dir)) })
	}
	store, err := managedproxy.Load(x.profile)
	must(t, err)
	raw, err := store.Runtime(x.profile)
	must(t, err)
	var cfg map[string]any
	must(t, yaml.Unmarshal(raw, &cfg))
	cfg["dns"] = map[string]any{"enable": false}
	cfg["proxies"] = []map[string]any{{"name": store.Selected, "type": "http", "server": "127.0.0.1", "port": node.Listener.Addr().(*net.TCPAddr).Port}}
	raw, err = yaml.Marshal(cfg)
	must(t, err)
	dir := managedproxy.Dir(x.profile)
	path := filepath.Join(dir, "outage.yaml")
	must(t, managedproxy.Write(path, raw))
	core, err := managedproxy.CorePath()
	must(t, err)
	return x, func() func() {
		t.Helper()
		cmd := exec.Command(core, "-d", dir, "-f", path)
		host.HideCommandWindow(cmd)
		cmd.Env = []string{"HOME=" + dir, "USERPROFILE=" + dir, "SystemRoot=" + os.Getenv("SystemRoot"), "TMP=" + dir, "TEMP=" + dir}
		must(t, cmd.Start())
		stop := sync.OnceFunc(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if err := os.Remove(managedproxy.Socket(x.profile)); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
		})
		t.Cleanup(stop)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		for {
			var status struct {
				Port int `json:"mixed-port"`
			}
			var group struct{ Now string }
			if managedproxy.API(ctx, x.profile, "GET", "/configs", nil, &status) == nil && status.Port == port &&
				managedproxy.API(ctx, x.profile, "GET", "/proxies/"+managedproxy.Group, nil, &group) == nil && group.Now == store.Selected {
				return stop
			}
			if ctx.Err() != nil {
				t.Fatal("test core not ready")
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
}

func TestProjectProxyOutageRecovery(t *testing.T) {
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		t.Skip("requires a test binary beside the bundled Mihomo")
	}
	p, da, db := fixture(t)
	a, b := create(t, p, request(da, 1)), create(t, p, request(db, 2))
	var refused atomic.Int32
	x, startA := outageProject(t, p, a.ID, "8.8.8.8", &refused)
	stopA := startA()
	y, startB := outageProject(t, p, b.ID, "1.1.1.1", nil)
	startB()
	ctx := t.Context()
	old, other := x.open(t), y.open(t)
	dial := func(x *testExit) net.Conn {
		t.Helper()
		c, err := x.gate.DialContext(ctx, "tcp", "8.8.8.8:443")
		must(t, err)
		t.Cleanup(func() { c.Close() })
		return c
	}
	ca, cb := dial(x), dial(y)
	// A destination failure must not be mistaken for local proxy loss.
	// Some cores acknowledge SOCKS before the upstream CONNECT completes.
	since := time.Now()
	if c, err := x.gate.DialContext(ctx, "tcp", "8.8.8.8:444"); err == nil {
		defer c.Close()
		must(t, c.SetDeadline(time.Now().Add(12*time.Second)))
		_, _ = c.Write([]byte{1})
		if n, err := c.Read(make([]byte, 1)); n != 0 || err == nil || os.IsTimeout(err) {
			t.Fatalf("refused destination did not close: n=%d err=%v", n, err)
		}
	}
	if refused.Load() == 0 || x.gate.Status().Epoch != old.Epoch {
		t.Fatal("target failure bypassed project proxy or changed gate authorization")
	}
	t.Logf("target refused %d attempts in %s", refused.Load(), time.Since(since))
	pingProject(t, ca, a.ID)
	pingProject(t, cb, b.ID)
	stopA()
	started := time.Now()
	// Let a new DoH dial discover the loss before the periodic health check.
	dnsQuery := new(dns.Msg).SetQuestion("outage.example.test.", dns.TypeA)
	_, err := x.gate.ExchangeDNS(ctx, dnsQuery)
	denied(t, err)
	closed := x.gate.Status()
	if closed.Mode != cage.GateClosed || closed.Reason != cage.ProxyNotReadyReason || closed.Connections != 0 || closed.Epoch <= old.Epoch {
		t.Fatal("loss of the local proxy did not revoke the gate")
	}
	t.Log("failed DNS dial to observed revocation:", time.Since(started))
	x.check(t, false)
	_, err = ca.Write([]byte{1})
	if !errors.Is(err, cage.ErrGateClosed) {
		t.Fatal("old tunnel not revoked")
	}
	pingProject(t, cb, b.ID)
	startA()
	blocked := func() {
		t.Helper()
		_, err := x.gate.DialContext(ctx, "tcp", "8.8.8.8:443")
		if !errors.Is(err, cage.ErrGateClosed) {
			t.Fatal("TCP reopened early")
		}
		_, err = x.gate.ExchangeDNS(ctx, dnsQuery)
		if !errors.Is(err, cage.ErrGateClosed) {
			t.Fatal("DNS reopened early")
		}
	}
	blocked()
	_, err = x.client.RenewProject(ctx, old, x.sample())
	denied(t, err)
	blocked()
	current := x.begin(t)
	blocked()
	_, err = x.client.GrantProject(ctx, *old.Report, x.sample())
	denied(t, err)
	blocked()
	bad := x.sample()
	bad.Browser = y.ip
	_, err = x.client.GrantProject(ctx, current, bad)
	denied(t, err)
	blocked()
	fresh := x.open(t)
	if fresh.Epoch <= closed.Epoch || fresh.ExitGeneration != old.ExitGeneration {
		t.Fatal("unexpected recovery generation")
	}
	_, err = x.client.CloseObserved(ctx, old, "late failure")
	if !errors.Is(err, cage.ErrObservationSuperseded) {
		t.Fatal("stale closure was not rejected as superseded", err)
	}
	x.check(t, true)
	_, err = ca.Write([]byte{1})
	denied(t, err)
	pingProject(t, dial(x), a.ID)
	pingProject(t, cb, b.ID)
	if y.gate.Status().Epoch != other.Epoch {
		t.Fatal("unrelated project authorization changed")
	}
}
