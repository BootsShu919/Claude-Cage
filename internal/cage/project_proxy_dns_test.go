package cage

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/miekg/dns"
	"go.yaml.in/yaml/v3"
)

const sharedName = "shared.example.test."

// Run alongside the live IPv4 probe. A numeric DoH endpoint keeps the
// relay independent of the Windows resolver. Never forward arbitrary hosts.
func TestPublicDNSProxyOutage(t *testing.T) {
	if os.Getenv("CAGE_EXIT_PROBE_LIVE") != "1" {
		t.Skip("requires public DoH through an isolated local proxy")
	}
	upstream, hits := testProxy(t, "1.1.1.1:443")
	var down atomic.Bool
	var refused atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			refused.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		upstream.Config.Handler.ServeHTTP(w, r)
	}))
	defer relay.Close()
	cfg := DefaultConfig()
	cfg.ProxyURL, cfg.DNSURL = relay.URL, "https://1.1.1.1/dns-query"
	cfg.DNS = DNSOptions{}
	g, err := NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close("test complete")
	fixtureGrant(t, g)
	query := func(name string, available bool) {
		t.Helper()
		g.raw.dnsClient().CloseIdleConnections()
		before := hits.Load()
		r, err := g.ExchangeDNS(t.Context(), new(dns.Msg).SetQuestion(name, dns.TypeA))
		if !available {
			if r != nil || err == nil || !g.Status().DNSUnavailable || hits.Load() != before || refused.Load() == 0 {
				t.Fatal("blocked DoH did not fail through the selected proxy")
			}
			return
		}
		if err != nil || r == nil || r.Rcode != dns.RcodeSuccess || len(r.Answer) == 0 || hits.Load() <= before || g.Status().DNSUnavailable {
			t.Fatalf("missing proxied DoH response: %v", err)
		}
	}
	query("example.com.", true)
	down.Store(true)
	query("example.org.", false)
	down.Store(false)
	query("example.org.", true)
}

type dnsProject struct {
	profile, answer             string
	store                       managedproxy.Store
	gate                        *EgressGate
	connects                    *atomic.Int32
	down, backupDown            atomic.Bool
	primary, backup, core, node atomic.Int32
	stop                        func()
}

// Use identical questions with different answers. Only this project's upstream
// is allowed to reach its local DNS listeners.
func newDNSProject(t *testing.T, answer string) *dnsProject {
	t.Helper()
	p := &dnsProject{profile: t.TempDir(), answer: answer}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	reply := func(q *dns.Msg) *dns.Msg {
		r := new(dns.Msg).SetReply(q)
		if len(q.Question) != 1 || q.Question[0].Name != sharedName || q.Question[0].Qtype != dns.TypeA {
			t.Error("unexpected business DNS question")
			return r
		}
		r.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: sharedName, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP(answer)}}
		return r
	}
	doh := func(down *atomic.Bool, hits *atomic.Int32) *httptest.Server {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if down.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			data, err := io.ReadAll(r.Body)
			var q dns.Msg
			if err != nil || q.Unpack(data) != nil {
				t.Error("invalid DoH request")
				w.WriteHeader(400)
				return
			}
			raw, err := reply(&q).Pack()
			if err != nil {
				t.Error(err)
				return
			}
			w.Header().Set("Content-Type", "application/dns-message")
			_, _ = w.Write(raw)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	primary, backup := doh(&p.down, &p.primary), doh(&p.backupDown, &p.backup)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	check(err)
	nodeDNS, err := net.ListenPacket("udp4", "127.0.0.1:0")
	check(err)
	serve := func(server *dns.Server) {
		ready := make(chan struct{})
		server.NotifyStartedFunc = func() { close(ready) }
		go func() {
			if err := server.ActivateAndServe(); err != nil {
				t.Error(err)
			}
		}()
		<-ready
		t.Cleanup(func() { _ = server.Shutdown() })
	}
	serve(&dns.Server{Listener: ln, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		p.core.Add(1)
		_ = w.WriteMsg(reply(q))
	})})
	serve(&dns.Server{PacketConn: nodeDNS, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		if len(q.Question) != 1 || q.Question[0].Name != "node.example.test." {
			t.Error("business query reached node resolver")
			_ = w.WriteMsg(new(dns.Msg).SetRcode(q, dns.RcodeRefused))
			return
		}
		p.node.Add(1)
		r := new(dns.Msg).SetReply(q)
		if q.Question[0].Qtype == dns.TypeA {
			r.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.IPv4(127, 0, 0, 1)}}
		}
		_ = w.WriteMsg(r)
	})})
	proxy, hits := testProxy(t, ln.Addr().String(), primary.Listener.Addr().String(), backup.Listener.Addr().String())
	p.connects = hits
	p.startCore(t, proxy.Listener.Addr().(*net.TCPAddr).Port, nodeDNS.LocalAddr().String(), ln.Addr().String())

	c := DefaultConfig()
	c.ProxyURL, c.DNSURL = p.store.Endpoint(), primary.URL
	c.DNS = NewDNSOptions([]string{backup.URL}, nil, false)
	p.gate, err = NewEgressGate(c)
	check(err)
	t.Cleanup(func() { p.gate.Close("done") })
	roots := primary.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs.Clone()
	roots.AddCert(backup.Certificate())
	p.gate.raw.client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
	fixtureGrant(t, p.gate)
	return p
}

func (p *dnsProject) startCore(t *testing.T, nodePort int, nodeDNS, businessDNS string) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	core, err := managedproxy.CorePath()
	check(err)
	if runtime.GOOS == "windows" {
		_, err = managedproxy.WindowsSocket(p.profile)
		check(err)
	} else {
		check(os.Mkdir(filepath.Dir(managedproxy.Socket(p.profile)), 0700))
	}
	// Windows may put the private socket outside the temporary profile.
	socket := managedproxy.Socket(p.profile)
	t.Cleanup(func() {
		if err := os.Remove(socket); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
		if err := os.Remove(filepath.Dir(socket)); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	})
	s, err := managedproxy.Load(p.profile)
	check(err)
	port, release, err := managedproxy.ReserveMixedPort(0)
	check(err)
	defer release()
	s.Port = port
	input := fmt.Sprintf("proxies: [{name: node, type: http, server: node.example.test, port: %d}]", nodePort)
	check(s.Import("test", "", []byte(input), "test", 0, ""))
	s.Selected = s.Sources[0].Nodes[0].ID
	s.Revision = managedproxy.Token()
	check(s.Save(p.profile))
	p.store, err = managedproxy.Load(p.profile)
	check(err)
	raw, err := p.store.Runtime(p.profile)
	check(err)
	// Substitute only the local fixture addresses after normal route validation.
	// The core uses TCP DNS through CAGE. The gate uses certificate-verified DoH.
	var cfg map[string]any
	check(yaml.Unmarshal(raw, &cfg))
	d := cfg["dns"].(map[string]any)
	d["default-nameserver"] = []string{"udp://" + nodeDNS}
	d["proxy-server-nameserver"] = d["default-nameserver"]
	names := d["nameserver"].([]any)
	if len(names) != 1 {
		t.Fatal("unexpected DNS endpoints in test profile")
	}
	_, route, ok := strings.Cut(names[0].(string), "#")
	if !ok || route != managedproxy.Group {
		t.Fatal("business DNS missing project route")
	}
	names[0] = "tcp://" + businessDNS + "#" + route
	raw, err = yaml.Marshal(cfg)
	check(err)
	dir := managedproxy.Dir(p.profile)
	path := filepath.Join(dir, "test.yaml")
	check(managedproxy.Write(path, raw))
	cmd := exec.Command(core, "-d", dir, "-f", path)
	host.HideCommandWindow(cmd)
	cmd.Env = []string{"HOME=" + dir, "USERPROFILE=" + dir, "SystemRoot=" + os.Getenv("SystemRoot"), "TMP=" + dir, "TEMP=" + dir}
	release()
	check(cmd.Start())
	p.stop = sync.OnceFunc(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	t.Cleanup(p.stop)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		var status struct {
			Port int `json:"mixed-port"`
		}
		if managedproxy.API(ctx, p.profile, "GET", "/configs", nil, &status) == nil &&
			status.Port == s.Port && managedproxy.API(ctx, p.profile, "GET", "/proxies/"+managedproxy.Group, nil, nil) == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("core did not become ready on its own socket")
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func (p *dnsProject) query(t *testing.T, fail bool) {
	t.Helper()
	msg, err := p.gate.ExchangeDNS(t.Context(), new(dns.Msg).SetQuestion(sharedName, dns.TypeA))
	if fail {
		if err == nil || !p.gate.Status().DNSUnavailable {
			t.Fatal("expected isolated DNS failure")
		}
		return
	}
	if err != nil || msg == nil || len(msg.Answer) != 1 || p.gate.Status().DNSUnavailable {
		t.Fatalf("unexpected DoH response: %v %v", msg, err)
	}
	if record, ok := msg.Answer[0].(*dns.A); !ok || record.A.String() != p.answer {
		t.Fatalf("wrong project DoH result for %s: %v %v", p.answer, msg, err)
	}
}

func (p *dnsProject) queryCore(t *testing.T) {
	t.Helper()
	var r struct{ Answer []struct{ Data string } }
	err := managedproxy.API(t.Context(), p.profile, "GET", "/dns/query?name="+sharedName+"&type=A", nil, &r)
	if err != nil || len(r.Answer) != 1 || r.Answer[0].Data != p.answer {
		t.Fatalf("wrong core DNS result for %s: %v %v", p.answer, r, err)
	}
}

func TestProjectProxyDNSIsolation(t *testing.T) {
	if os.Getenv("CAGE_PROXY_INTEGRATION") != "1" {
		t.Skip("requires a test binary beside the bundled Mihomo")
	}
	a, b := newDNSProject(t, "192.0.2.11"), newDNSProject(t, "192.0.2.22")
	if a.store.Port == b.store.Port || a.store.Auth == b.store.Auth || managedproxy.Socket(a.profile) == managedproxy.Socket(b.profile) {
		t.Fatal("shared proxy identity")
	}
	for _, pair := range [][2]*dnsProject{{a, b}, {b, a}} {
		p, other := pair[0], pair[1]
		if _, err := managedproxy.Applied(p.profile, p.store.Endpoint(), p.store.Revision); err != nil {
			t.Fatal(err)
		}
		if _, err := managedproxy.Applied(p.profile, p.store.Endpoint(), other.store.Revision); err == nil {
			t.Fatal("foreign revision accepted")
		}
		if _, err := managedproxy.Applied(p.profile, other.store.Endpoint(), p.store.Revision); err == nil {
			t.Fatal("foreign endpoint accepted")
		}
		foreign := p.store
		foreign.Auth = other.store.Auth
		cfg := DefaultConfig()
		cfg.ProxyURL = foreign.Endpoint()
		e, err := NewEgress(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := e.DialContext(t.Context(), "tcp", strings.TrimPrefix(p.gate.config.DNSURL, "https://")); err != errSOCKSAuth {
			if c != nil {
				c.Close()
			}
			t.Fatalf("expected SOCKS authentication rejection, got %v", err)
		}
		if p.connects.Load() != 0 {
			t.Fatal("unauthorized request reached upstream")
		}
	}
	t.Run("simultaneous", func(t *testing.T) {
		for _, p := range []*dnsProject{a, b} {
			t.Run(p.answer, func(t *testing.T) {
				t.Parallel()
				p.queryCore(t)
				p.queryCore(t) // Same name and TTL, served by this core's cache.
				if p.core.Load() != 1 || p.node.Load() == 0 || p.connects.Load() == 0 {
					t.Fatal("unexpected core cache, node DNS or proxy activity")
				}
				before := p.connects.Load()
				p.query(t, false)
				if p.primary.Load() != 1 || p.backup.Load() != 0 || p.connects.Load() <= before {
					t.Fatal("DoH did not use the project proxy")
				}
			})
		}
	})
	before := a.connects.Load()
	a.down.Store(true)
	a.query(t, false)
	if a.backup.Load() != 1 || b.backup.Load() != 0 || a.connects.Load() <= before {
		t.Fatal("backup selection crossed projects")
	}
	a.backupDown.Store(true)
	a.query(t, true)
	b.query(t, false)
	if b.backup.Load() != 0 {
		t.Fatal("healthy project switched DNS")
	}
	a.down.Store(false)
	a.query(t, false)
	a.stop()
	if _, err := a.gate.ExchangeDNS(t.Context(), new(dns.Msg).SetQuestion(sharedName, dns.TypeA)); err == nil {
		t.Fatal("DoH succeeded after project proxy stopped")
	}
	a.gate.Close("stop A")
	if managedproxy.API(t.Context(), a.profile, "GET", "/configs", nil, nil) == nil {
		t.Fatal("stopped control channel still available")
	}
	b.queryCore(t)
	b.query(t, false)
}
