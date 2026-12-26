package desktopclient

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestControllerDialsOnlyItsListener(t *testing.T) {
	l, err := ListenLoopback(0)
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "localhost:"+strconv.Itoa(port) || r.Header.Get("Origin") != "http://"+r.Host {
			t.Error("workbench origin changed")
		}
		w.WriteHeader(http.StatusOK)
	})}
	go srv.Serve(l)
	defer srv.Close()
	profile := t.TempDir()
	record := ControlFile{Port: port, Token: strings.Repeat("x", 64), PID: os.Getpid()}
	if err := WritePrivate(filepath.Join(profile, "control.json"), record); err != nil {
		t.Fatal(err)
	}
	c, err := OpenController(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var mu sync.Mutex
	var attempts []string
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		ConnectStart: func(_, addr string) {
			mu.Lock()
			defer mu.Unlock()
			attempts = append(attempts, addr)
		},
	})
	code, _, err := c.CallReason(ctx, "POST", "/api/desktop-local/status", struct{}{}, nil)
	if err != nil || code != http.StatusOK {
		t.Fatalf("status %d: %v", code, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) < 1 || len(attempts) > 3 {
		t.Fatalf("unexpected connection attempts: %v", attempts)
	}
	for _, addr := range attempts {
		if addr != l.Addr().String() {
			t.Fatalf("dial outside controller listener: %v", attempts)
		}
	}
}

func TestControllerPoolReusesOnlyTransportForSameOwner(t *testing.T) {
	l, err := ListenLoopback(0)
	if err != nil {
		t.Fatal(err)
	}
	var connections atomic.Int32
	srv := &http.Server{
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				connections.Add(1)
			}
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Cookie") != "" || r.Header.Get(ConnectionHeader) != "" {
				t.Error("cookie or view state crossed controller opens")
			}
			http.SetCookie(w, &http.Cookie{Name: "fixture", Value: "isolated", Path: "/"})
			_, _ = w.Write([]byte(`{"known":true}`))
		}),
	}
	go srv.Serve(l)
	defer srv.Close()
	profile := t.TempDir()
	path := filepath.Join(profile, "control.json")
	record := ControlFile{Port: l.Addr().(*net.TCPAddr).Port, Token: strings.Repeat("a", 64), PID: os.Getpid()}
	var pool ControllerPool
	probe := func() {
		t.Helper()
		c, err := pool.Open(profile)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var out struct{ Known bool }
		status, _, err := c.CallReason(t.Context(), "POST", "/api/desktop-local/status", struct{}{}, &out)
		if err != nil || status != 200 || !out.Known {
			t.Fatalf("status %d: %v", status, err)
		}
		c.ConnectionID = "expired"
	}
	if err := WritePrivate(path, record); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		probe()
	}
	if n := connections.Load(); n != 1 {
		t.Fatalf("100 status probes opened %d sockets", n)
	}
	record.Token = strings.Repeat("b", 64)
	if err := WritePrivate(path, record); err != nil {
		t.Fatal(err)
	}
	probe()
	if connections.Load() != 2 {
		t.Fatal("reused previous owner's connection")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Open(profile); err == nil {
		t.Fatal("used pooled connection without a controller record")
	}
}

// Reserved or occupied preferred ports must not stop the controller (#179).
func TestListenControllerFallsBackWhenPreferredPortsAreTaken(t *testing.T) {
	var held []net.Listener
	defer func() {
		for _, l := range held {
			l.Close()
		}
	}()
	for port := ControllerFirstPort; port < ControllerFirstPort+ControllerPortCount; port++ {
		l, err := ListenLoopback(port)
		if err != nil {
			continue // Already unavailable, which is the condition under test.
		}
		held = append(held, l)
	}
	profile := t.TempDir()
	first, port, err := ListenController(profile)
	if err != nil {
		t.Fatal(err)
	}
	if port >= ControllerFirstPort && port < ControllerFirstPort+ControllerPortCount {
		t.Fatalf("listener used preferred port %d although all were held", port)
	}
	var record controllerPortRecord
	b, err := os.ReadFile(filepath.Join(profile, "control-port.json"))
	if err != nil || json.Unmarshal(b, &record) != nil || record.Port != port {
		t.Fatalf("fallback port was not remembered: %s %v", b, err)
	}
	first.Close()
	second, again, err := ListenController(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if again != port {
		t.Fatalf("restart moved the origin from port %d to %d", port, again)
	}
}

func TestListenControllerKeepsProfileOriginsWhenStartingInReverseOrder(t *testing.T) {
	firstProfile, secondProfile := t.TempDir(), t.TempDir()
	first, firstPort, err := ListenController(firstProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, secondPort, err := ListenController(secondProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if firstPort == secondPort {
		t.Fatal("controllers shared an origin")
	}
	_ = first.Close()
	_ = second.Close()
	restarted, port, err := ListenController(secondProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if port != secondPort {
		t.Fatalf("starting the second profile first changed its port from %d to %d", secondPort, port)
	}
	restartedFirst, port, err := ListenController(firstProfile)
	if err != nil {
		t.Fatal(err)
	}
	defer restartedFirst.Close()
	if port != firstPort {
		t.Fatalf("starting the first profile second changed its port from %d to %d", firstPort, port)
	}
}
