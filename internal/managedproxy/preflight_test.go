package managedproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"go.yaml.in/yaml/v3"
)

func reserveTestMixedPort(t *testing.T) (int, func()) {
	t.Helper()
	port, release, err := reserveMixedPort()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return port, release
}

// Windows can exclude whole ranges for just one transport. Model a TCP :0
// allocator that picks a UDP-unavailable port and rejects a TCP-only range
// around the first explicit candidate. The winning pair uses real sockets.
func TestReserveMixedPortOutsideSingleProtocolRanges(t *testing.T) {
	var firstAddr string
	var tcpRangeCenter int
	listenTCP := func(network, address string) (net.Listener, error) {
		if address == "127.0.0.1:0" {
			tcp, err := net.Listen(network, address)
			if err != nil {
				return nil, err
			}
			firstAddr = tcp.Addr().String()
			if udp, err := net.ListenPacket("udp4", firstAddr); err == nil {
				t.Cleanup(func() { _ = udp.Close() })
			}
			return tcp, nil
		}
		port := int(netip.MustParseAddrPort(address).Port())
		if tcpRangeCenter == 0 {
			tcpRangeCenter = port
		}
		if port >= tcpRangeCenter-128 && port <= tcpRangeCenter+128 {
			return nil, syscall.EADDRINUSE
		}
		return net.Listen(network, address)
	}
	port, release, err := reserveMixedPortWithTCP(listenTCP)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if firstAddr == "" {
		t.Fatal("did not try the OS-assigned port first")
	}
	if port < 49152 || port > 65535 {
		t.Fatalf("fallback selected port %d outside the dynamic range", port)
	}
	// A failed UDP bind must give its TCP socket back. The winning pair
	// stays occupied until the caller hands it off to Mihomo.
	first, err := net.Listen("tcp4", firstAddr)
	if err != nil {
		t.Fatalf("partial reservation still owns %s: %v", firstAddr, err)
	}
	defer first.Close()
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	if tcp, err := net.Listen("tcp4", addr); err == nil {
		_ = tcp.Close()
		t.Fatal("TCP port was not reserved")
	}
	if udp, err := net.ListenPacket("udp4", addr); err == nil {
		_ = udp.Close()
		t.Fatal("UDP port was not reserved")
	}
	release()
	tcp, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	udp, err := net.ListenPacket("udp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
}

// StartPreflight invokes the core with its own flags and a clean environment.
// Handle those two invocations before Go parses test flags, without a shell.
func TestMain(m *testing.M) {
	args := os.Args[1:]
	validate := len(args) == 5 && args[0] == "-t"
	if validate {
		args = args[1:]
	}
	if len(args) == 4 && args[0] == "-d" && args[2] == "-f" &&
		strings.HasPrefix(filepath.Base(args[1]), preflightDirPrefix) && args[3] == filepath.Join(args[1], "config.yaml") {
		runPreflightHelper(args[3], validate)
	}
	os.Exit(m.Run())
}

func runPreflightHelper(configPath string, validate bool) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		os.Exit(3)
	}
	var cfg struct {
		MixedPort    int            `yaml:"mixed-port"`
		Interface    string         `yaml:"interface-name"`
		UnifiedDelay bool           `yaml:"unified-delay"`
		Socket       string         `yaml:"external-controller-unix"`
		Auth         []string       `yaml:"authentication"`
		DNS          map[string]any `yaml:"dns"`
		ProxyGroups  []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		os.Exit(4)
	}
	parent := filepath.Dir(filepath.Dir(configPath))
	if err := os.WriteFile(filepath.Join(parent, "captured.yaml"), raw, 0600); err != nil {
		os.Exit(2)
	}
	modeBytes, _ := os.ReadFile(filepath.Join(parent, "mode.txt"))
	mode := string(modeBytes)
	if validate {
		if mode == "fail-validate" {
			os.Exit(5)
		}
		if mode == "early-exit" {
			fmt.Fprintln(os.Stderr, "starting configuration test")
			os.Exit(1)
		}
		if mode == "unreadable-file" {
			fmt.Fprintf(os.Stderr, "time=now level=error msg=\"read %s: is a directory\"\n", configPath)
		}
		if mode == "invalid-config" {
			fmt.Fprintln(os.Stderr, `time=now level=error msg="proxy 0: unsupport proxy type: invalid"`)
		}
		if mode == "invalid-config" || mode == "unreadable-file" || mode == "summary-only" {
			fmt.Fprintf(os.Stderr, "configuration file %s test failed\n", configPath)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if mode == "fail-start" {
		os.Exit(6)
	}
	ln, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		os.Exit(7)
	}
	defer ln.Close()
	if mode != "control-only" {
		mixed, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", cfg.MixedPort))
		if err != nil {
			os.Exit(8)
		}
		defer mixed.Close()
	}
	selected := ""
	for _, g := range cfg.ProxyGroups {
		if g.Name == Group && len(g.Proxies) > 0 {
			selected = g.Proxies[0]
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/configs", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"mixed-port":     cfg.MixedPort,
			"interface-name": cfg.Interface,
			"unified-delay":  cfg.UnifiedDelay,
		})
	})
	mux.HandleFunc("/proxies/"+Group, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"now": selected})
	})
	_ = http.Serve(ln, mux)
	os.Exit(0)
}

func TestStartPreflightUsesCandidateDNSAndIsolatesFromActiveProxy(t *testing.T) {
	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Import("src", "", []byte(`proxies: [{name: node-a, type: socks5, server: node.example.com, port: 1080}]`), "src", 0, ""); err != nil {
		t.Fatal(err)
	}
	s.Selected = s.Sources[0].Nodes[0].ID
	s.BootstrapDNS = []string{"https://1.1.1.1/dns-query"}
	s.GuestDNS = []string{"https://1.1.1.1/dns-query"}
	if err := s.Save(profile); err != nil {
		t.Fatal(err)
	}
	activeConfigPath := filepath.Join(Dir(profile), "config.yaml")
	const activeSentinel = "sentinel: active-config\n"
	if err := Write(activeConfigPath, []byte(activeSentinel)); err != nil {
		t.Fatal(err)
	}

	recordFile := filepath.Join(Dir(profile), "captured.yaml")
	modeFile := filepath.Join(Dir(profile), "mode.txt")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prepareCoreSocket(t, profile)
	active, err := net.Listen("unix", Socket(profile))
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()

	oldIface, oldCore := preflightPhysicalInterface, preflightCorePath
	t.Cleanup(func() {
		preflightPhysicalInterface, preflightCorePath = oldIface, oldCore
	})
	mockHostNetwork(t, nil, func(netip.Addr) (netip.Addr, bool) { return netip.Addr{}, false })
	preflightPhysicalInterface = func(context.Context) (string, error) { return "en0", nil }
	preflightCorePath = func() (string, error) { return exe, nil }

	candidate := s
	candidate.BootstrapDNS = []string{"https://223.6.6.6/dns-query", "https://1.12.12.12/dns-query"}
	candidate.GuestDNS = []string{"https://dns.quad9.net/dns-query"}

	// The active preference must not override an explicit candidate NIC.
	stubHostNICs(t, []net.Interface{{Name: "Wi-Fi 2", Flags: net.FlagUp | net.FlagRunning}}, map[string][]net.Addr{"Wi-Fi 2": {ipv4(192, 168, 1, 10)}})
	preflight, err := StartPreflight(t.Context(), profile, candidate, "Wi-Fi 2")
	if err != nil {
		t.Fatalf("StartPreflight failed: %v", err)
	}
	defer preflight.Close()
	if preflight.Endpoint == s.Endpoint() {
		t.Fatalf("preflight reused active endpoint %q", preflight.Endpoint)
	}
	u, err := url.Parse(preflight.Endpoint)
	if err != nil || u.Scheme != "socks5" || u.Hostname() != "127.0.0.1" {
		t.Fatal("expected a loopback SOCKS5 preflight endpoint")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port == s.Port || port < 1 {
		t.Fatalf("preflight port not ephemeral: %d (active %d)", port, s.Port)
	}
	pass, _ := u.User.Password()
	if u.User.Username() != "cage" || pass == "" || pass == s.Auth {
		t.Fatalf("preflight did not use one-time credentials")
	}

	// Inspect the generated candidate config passed to the core.
	capturedRaw, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatal(err)
	}
	var captured struct {
		MixedPort int    `yaml:"mixed-port"`
		Interface string `yaml:"interface-name"`
		Socket    string `yaml:"external-controller-unix"`
		DNS       struct {
			Default     []string `yaml:"default-nameserver"`
			ProxyServer []string `yaml:"proxy-server-nameserver"`
			Nameserver  []string `yaml:"nameserver"`
		} `yaml:"dns"`
	}
	if err := yaml.Unmarshal(capturedRaw, &captured); err != nil {
		t.Fatal(err)
	}
	if captured.MixedPort != port {
		t.Fatalf("mixed-port=%d want=%d", captured.MixedPort, port)
	}
	if captured.Interface != "Wi-Fi 2" {
		t.Fatalf("interface-name=%q want=Wi-Fi 2", captured.Interface)
	}
	if captured.Socket == "" || captured.Socket == Socket(profile) {
		t.Fatalf("preflight socket collided with active socket: %q", captured.Socket)
	}
	if !slices.Equal(captured.DNS.Default, candidate.BootstrapDNS) || !slices.Equal(captured.DNS.ProxyServer, candidate.BootstrapDNS) {
		t.Fatalf("candidate bootstrap DNS not applied: %+v", captured.DNS)
	}
	if !slices.Equal(captured.DNS.Nameserver, []string{"https://dns.quad9.net/dns-query#" + Group}) {
		t.Fatalf("candidate guest DNS not applied: %+v", captured.DNS.Nameserver)
	}

	// Active profile's config.yaml and sources.json remain untouched.
	gotActive, err := os.ReadFile(activeConfigPath)
	if err != nil || string(gotActive) != activeSentinel {
		t.Fatalf("active config.yaml mutated: %q %v", string(gotActive), err)
	}
	reloaded, err := Load(profile)
	if err != nil || !slices.Equal(reloaded.BootstrapDNS, []string{"https://1.1.1.1/dns-query"}) {
		t.Fatalf("saved sources.json mutated: %+v %v", reloaded.BootstrapDNS, err)
	}

	// The work directory is private, owned by this live process, and survives
	// a sweep until Close removes it.
	workDirs, _ := filepath.Glob(filepath.Join(Dir(profile), preflightDirPrefix+"*"))
	if len(workDirs) != 1 {
		t.Fatalf("preflight work dirs=%v", workDirs)
	}
	if _, ok := readPreflightRecord(workDirs[0]); !ok {
		t.Fatal("preflight core record missing")
	}
	if err := sweepPreflight(Dir(profile), func(preflightCoreRecord) error { t.Fatal("live preflight swept"); return nil }); err != nil || !exists(workDirs[0]) {
		t.Fatalf("live preflight swept: %v", err)
	}

	// Windows shares the private socket directory with the active proxy.
	sockDir := filepath.Dir(captured.Socket)
	preflight.Close()
	preflight.Close() // idempotent
	if exists(workDirs[0]) {
		t.Fatal("preflight work dir left behind after Close")
	}
	if _, err := os.Stat(captured.Socket); !os.IsNotExist(err) {
		t.Fatalf("preflight socket left behind after Close: %v", err)
	}
	if _, err := os.Stat(sockDir); runtime.GOOS != "windows" && !os.IsNotExist(err) {
		t.Fatalf("preflight socket dir left behind after Close: %v", err)
	}

	probe, err := net.DialTimeout("unix", Socket(profile), time.Second)
	if err != nil {
		t.Fatalf("active socket lost after preflight: %v", err)
	}
	_ = probe.Close()

	// The controller may report its mixed port after the actual listener closed.
	if err := os.WriteFile(modeFile, []byte("control-only"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	unready, err := StartPreflight(ctx, profile, candidate, "")
	if unready != nil {
		unready.Close()
		t.Fatal("returned a candidate endpoint without a listening proxy")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("control-only proxy: %v", err)
	}

	// An exit code, even 1 with a startup log, isn't a verdict on the
	// candidate. Only a rejection of this file should suggest editing it.
	for _, tc := range []struct {
		mode    string
		code    int
		message string
	}{
		{"fail-validate", 5, "未能完成配置校验"},
		{"early-exit", 1, "未能完成配置校验"},
		{"summary-only", 1, "未能完成配置校验"},
		{"unreadable-file", 1, "未能完成配置校验"},
		{"invalid-config", 1, "核对节点协议和参数"},
	} {
		if err := os.WriteFile(modeFile, []byte(tc.mode), 0600); err != nil {
			t.Fatal(err)
		}
		_, err = StartPreflight(t.Context(), profile, candidate, "")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != tc.code || !strings.Contains(err.Error(), tc.message) || strings.Contains(err.Error(), profile) {
			t.Errorf("%s: want status %d and %q without private paths, got %v", tc.mode, tc.code, tc.message, err)
		}
		if tc.mode != "invalid-config" && err != nil && strings.Contains(err.Error(), "原配置已保留") {
			t.Errorf("%s: the validator cannot know which settings have been saved: %v", tc.mode, err)
		}
	}
	events, readErr := diagnostics.New(profile).EventsSince(time.Time{}, "proxy-validation")
	if readErr != nil || !slices.ContainsFunc(events, func(e diagnostics.Event) bool {
		return strings.Contains(e.Message, "exit_code=5")
	}) {
		t.Errorf("silent validator left no exit code in diagnostics: %v %v", events, readErr)
	}

	// #1408: failing to launch the executable says nothing about the candidate.
	missing := filepath.Join(profile, "private-core-path.exe")
	preflightCorePath = func() (string, error) { return missing, nil }
	_, err = StartPreflight(t.Context(), profile, candidate, "")
	preflightCorePath = func() (string, error) { return exe, nil }
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "无法启动") || strings.Contains(err.Error(), missing) {
		t.Errorf("launch failure misreported: %v", err)
	}

	// Early process exit fails promptly (does not wait 15s) and cleans up.
	if err := os.WriteFile(modeFile, []byte("fail-start"), 0600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := StartPreflight(t.Context(), profile, candidate, ""); err == nil {
		t.Fatal("expected early exit error")
	} else if time.Since(started) > 5*time.Second {
		t.Fatalf("early exit waited too long: %v", time.Since(started))
	}
}

func TestStartPreflightWithRealBundledMihomo(t *testing.T) {
	corePath := os.Getenv("CAGE_TEST_REAL_MIHOMO")
	if corePath == "" {
		if _, err := CorePath(); err != nil {
			t.Skip("set CAGE_TEST_REAL_MIHOMO or run beside bundled mihomo to exercise real core startup")
		}
	}
	profile := t.TempDir()
	s, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Import("src", "", []byte(`proxies: [{name: node-a, type: socks5, server: 203.0.113.10, port: 1080}]`), "src", 0, ""); err != nil {
		t.Fatal(err)
	}
	s.Selected = s.Sources[0].Nodes[0].ID
	s.BootstrapDNS = []string{"https://223.6.6.6/dns-query"}
	s.GuestDNS = []string{"https://dns.quad9.net/dns-query"}

	if corePath != "" {
		oldCore := preflightCorePath
		t.Cleanup(func() { preflightCorePath = oldCore })
		preflightCorePath = func() (string, error) { return corePath, nil }
	}
	oldIface := preflightPhysicalInterface
	t.Cleanup(func() { preflightPhysicalInterface = oldIface })
	iface, err := PhysicalInterface(t.Context())
	if err != nil {
		// Fall back to loopback in headless environments without a physical NIC.
		iface = "lo0"
		if runtime.GOOS == "linux" {
			iface = "lo"
		}
	}
	preflightPhysicalInterface = func(context.Context) (string, error) { return iface, nil }

	preflight, err := StartPreflight(t.Context(), profile, s, "")
	if err != nil {
		t.Fatalf("real mihomo preflight failed: %v", err)
	}
	defer preflight.Close()

	u, err := url.Parse(preflight.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	// Stop at SOCKS5 authentication. No CONNECT or upstream traffic.
	password, _ := u.User.Password()
	if u.Scheme != "socks5" || u.Hostname() != "127.0.0.1" || u.User.Username() != "cage" || password == "" || password == s.Auth {
		t.Fatal("preflight needs its own credentials")
	}
	for _, tc := range []struct {
		name, password string
		accept         bool
	}{{"candidate", password, true}, {"active", s.Auth, false}} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := net.DialTimeout("tcp4", u.Host, 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			exchange := func(request []byte) (reply [2]byte) {
				t.Helper()
				if _, err := conn.Write(request); err != nil {
					t.Fatal(err)
				}
				if _, err := io.ReadFull(conn, reply[:]); err != nil {
					t.Fatal(err)
				}
				return reply
			}
			// Offer both anonymous and password authentication.
			if exchange([]byte{5, 2, 0, 2}) != [2]byte{5, 2} {
				t.Fatal("proxy did not require username/password")
			}
			request := append([]byte("\x01\x04cage"), byte(len(tc.password)))
			request = append(request, tc.password...)
			if reply := exchange(request); reply[0] != 1 || (reply[1] == 0) != tc.accept {
				t.Fatalf("unexpected SOCKS5 authentication reply %v", reply)
			}
		})
	}

	preflight.Close()
	if conn, err := net.DialTimeout("tcp4", u.Host, 300*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatalf("preflight mihomo still listening after Close on %s", u.Host)
	}
}
