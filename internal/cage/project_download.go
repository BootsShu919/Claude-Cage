package cage

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/hostproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/projectexit"
	"github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

func CheckProjectProxy(ctx context.Context, profile string, cfg Config) error {
	p, err := managedproxy.Applied(profile, cfg.ProxyURL, cfg.ProxyRevision)
	if err != nil {
		return err
	}
	if !managedproxy.Running(ctx, profile, p) {
		return errors.New("无法验证项目专属代理进程，请重新应用节点")
	}
	return nil
}

// Installation precedes the first guest check. Limit host downloads to the
// explicitly approved proxy without creating a reservation or opening the VM.
func CheckProjectDownload(ctx context.Context, profile string, cfg Config) error {
	if !storagepath.Managed(profile) {
		return nil
	}
	if cfg.ExitPolicy.Mode != "static" || !projectexit.Public(cfg.ExitPolicy.IP) {
		return projectexit.ErrStatic
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	if err := CheckProjectProxy(ctx, profile, cfg); err != nil {
		return err
	}
	ip, err := ProbeExitIP(ctx, cfg)
	if err != nil {
		return err
	}
	if ip != cfg.ExitPolicy.IP {
		return projectexit.ErrChanged
	}
	_, err = projectexit.Inspect(profile, ip)
	return err
}

func ImageTransport(ctx context.Context, profile string, cfg Config) (*http.Transport, error) {
	if !storagepath.Managed(profile) {
		return hostproxy.NewTransport(), nil
	}
	if err := CheckProjectDownload(ctx, profile, cfg); err != nil {
		return nil, err
	}
	e, err := NewEgress(cfg)
	if err != nil {
		return nil, err
	}
	return &http.Transport{DialContext: e.DialContext, TLSHandshakeTimeout: 15 * time.Second, IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true}, nil
}
