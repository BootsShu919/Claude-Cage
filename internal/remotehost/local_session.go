package remotehost

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// LocalControllerDialer keeps the HTTP origin at localhost but targets the
// controller's IPv4-only listener. Never send a launch ticket over IPv6.
func LocalControllerDialer(port string) func(context.Context, string, string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	return localDialer(port, d.DialContext)
}

func localDialer(port string, dial func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	host := net.JoinHostPort("localhost", port)
	endpoint := net.JoinHostPort("127.0.0.1", port)
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != host {
			return nil, errors.New("本机服务地址已改变")
		}
		// Under rapid switching Winsock can select a source port still in
		// TIME_WAIT. Retry only that pre-HTTP failure, never an HTTP request.
		for attempt := 0; ; attempt++ {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			conn, err := dial(ctx, "tcp4", endpoint)
			if attempt == 2 || !errors.Is(err, addressInUse) {
				return conn, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
			}
		}
	}
}

// LocalSession attaches the gateway to a controller after its private launch
// ticket has been exchanged. It shares the SSH transport's cookie, origin,
// redirect and stream cancellation rules. Closing it only closes this view.
func LocalSession(ctx context.Context, origin string, manifest PublicManifest, jar http.CookieJar) (*Session, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Hostname() != "localhost" || u.Port() == "" || u.User != nil || origin != "http://"+u.Host || jar == nil || len(jar.Cookies(u)) == 0 {
		return nil, errors.New("本机控制服务会话无效")
	}
	dial := LocalControllerDialer(u.Port())
	life, cancel := context.WithCancel(ctx)
	base := &http.Transport{MaxIdleConnsPerHost: 16, IdleConnTimeout: time.Minute, ResponseHeaderTimeout: 30 * time.Second, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if errors.Is(err, connectionRefused) {
			cancel()
		}
		return conn, err
	}}
	bound := newSessionTransport(life, base, jar, origin)
	transport := localViewTransport{bound}
	s := &Session{Manifest: manifest, Origin: origin, Context: life, Transport: transport}
	var once sync.Once
	s.close = func() error {
		once.Do(func() { cancel(); bound.closeIdleConnections() })
		return nil
	}
	bound.invalidate = s.Close
	s.Client = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("本机服务重定向已拒绝") }}
	context.AfterFunc(life, func() { _ = s.Close() })
	return s, nil
}

type localViewTransport struct{ base *sessionTransport }

func (t localViewTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	// An older full controller can also route remote sessions. Pin the local
	// side of this hop even if some other caller changes that controller's mode.
	req := r.Clone(r.Context())
	req.Header.Set("X-Cage-Connection", "local")
	return t.base.RoundTrip(req)
}
