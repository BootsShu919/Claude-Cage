package remotehost

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestLocalControllerDialer(t *testing.T) {
	collision := &net.OpError{Op: "dial", Net: "tcp", Err: addressInUse}
	tests := []struct {
		name     string
		first    error
		cancel   bool
		attempts int
		want     error
	}{
		{"source port collision", collision, false, 2, nil},
		{"persistent collision", collision, false, 3, addressInUse},
		{"canceled", collision, true, 1, context.Canceled},
		{"controller gone", connectionRefused, false, 1, connectionRefused},
		{"deadline", context.DeadlineExceeded, false, 1, context.DeadlineExceeded},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			calls := 0
			dial := localDialer("12345", func(_ context.Context, network, address string) (net.Conn, error) {
				calls++
				if network != "tcp4" || address != "127.0.0.1:12345" {
					t.Fatal("wrong controller endpoint")
				}
				if tc.cancel {
					cancel()
				}
				if calls > 1 && tc.want == nil {
					return a, nil
				}
				return nil, tc.first
			})
			if _, err := dial(ctx, "tcp", "localhost:12346"); err == nil || calls != 0 {
				t.Fatal("unexpected port accepted")
			}
			if _, err := dial(ctx, "tcp6", "localhost:12345"); err == nil || calls != 0 {
				t.Fatal("unexpected network accepted")
			}
			conn, err := dial(ctx, "tcp", "localhost:12345")
			if calls != tc.attempts || !errors.Is(err, tc.want) || (tc.want == nil && conn != a) {
				t.Fatalf("attempts=%d error=%v", calls, err)
			}
		})
	}
}

func TestLocalSessionMarksRefusedControllerLostButAllowsRequestCancellation(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://localhost:" + strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	u, _ := url.Parse(origin)
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: "private", Value: "test", Path: "/"}})
	s, err := LocalSession(context.Background(), origin, PublicManifest{}, jar)
	if err != nil {
		l.Close()
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", origin+"/api/account", nil)
	if _, err = s.Client.Do(req); err == nil || s.Context.Err() != nil {
		l.Close()
		t.Fatal("cancelled request invalidated view", err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Client.Get(origin + "/api/account"); err == nil {
		t.Fatal("closed controller accepted request")
	}
	select {
	case <-s.Context.Done():
	case <-time.After(time.Second):
		t.Fatal("closed controller retained a ready view")
	}
}

// The native file picker can still be waiting after the usual header
// deadline. Only plugin page calls should get the longer wait.
func TestLocalSessionWaitsForPluginDialog(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(100 * time.Millisecond):
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	origin := "http://localhost:" + strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
	u, _ := url.Parse(origin)
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: "private", Value: "test", Path: "/"}})
	s, err := LocalSession(context.Background(), origin, PublicManifest{}, jar)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Compress the ordinary request timeout so the test needn't wait 30s.
	s.Transport.(localViewTransport).base.base.ResponseHeaderTimeout = 20 * time.Millisecond
	if res, err := s.Client.Post(origin+"/api/status", "application/json", nil); err == nil {
		res.Body.Close()
		t.Fatal("ordinary request lost its timeout")
	}
	res, err := s.Client.Post(origin+"/api/host-tools/call", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatal(res.Status)
	}
}
