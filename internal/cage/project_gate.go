package cage

import (
	"errors"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/projectexit"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

// ProjectExitSample travels only over the authenticated host control socket.
// Neither a frontend nor a guest can submit a gate command.
type ProjectExitSample struct {
	Project  string    `json:"project"`
	Host     string    `json:"host"`
	Terminal string    `json:"terminal"`
	Browser  string    `json:"browser"`
	Started  time.Time `json:"started"`
}

func (s ProjectExitSample) Validate(profile string, cfg Config, since, now time.Time) error {
	if s.Project != filepath.Base(profile) || !sp.ProjectID(s.Project) || cfg.ExitPolicy.Mode != "static" || !projectexit.Public(cfg.ExitPolicy.IP) {
		return projectexit.ErrStatic
	}
	if s.Started.Before(since) || s.Started.After(now) || now.Sub(s.Started) >= GateLease {
		return errors.New("项目三路出口证据已过期，请重新检测")
	}
	if s.Host == "" || s.Terminal == "" || s.Browser == "" {
		return errors.New("缺少项目代理、终端或浏览器出口样本")
	}
	if s.Host != cfg.ExitPolicy.IP || s.Terminal != s.Host || s.Browser != s.Host {
		return errors.New("项目代理、终端和浏览器出口必须与已确认的固定 IP 一致")
	}
	return nil
}

type projectGate struct {
	profile      string
	snapshot     projectexit.Snapshot
	verifyConfig func(string) error
}

func (g *EgressGate) bindProject(configPath string) error {
	profile := filepath.Dir(configPath)
	if !sp.Managed(profile) {
		return nil
	}
	if _, err := sp.ManagedPolicy(profile); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state.Mode != GateClosed || filepath.Base(configPath) != "config.json" {
		return ErrGateClosed
	}
	g.project = &projectGate{profile: profile, verifyConfig: func(fingerprint string) error {
		current, err := Load(configPath)
		if err != nil || current.Fingerprint() != fingerprint {
			return projectexit.ErrChanged
		}
		return current.RequireManagedProxy(profile)
	}}
	return nil
}

func (g *EgressGate) beginProjectLocked() error {
	if g.project == nil {
		return nil
	}
	if g.config.ExitPolicy.Mode != "static" {
		return projectexit.ErrStatic
	}
	snap, err := projectexit.Inspect(g.project.profile, g.config.ExitPolicy.IP)
	if err != nil {
		return err
	}
	g.project.snapshot = snap
	return nil
}

func (g *EgressGate) grantProjectLocked(sample ProjectExitSample) error {
	p := g.project
	if p == nil {
		return nil
	}
	if err := sample.Validate(p.profile, g.config, g.state.CheckStartedAt, time.Now()); err != nil {
		return err
	}
	version, err := projectexit.Commit(p.profile, g.config.ExitPolicy.IP, p.snapshot, func() error {
		if !g.validLocked(g.epoch) || g.state.Fault {
			return ErrGateClosed
		}
		if err := p.verifyConfig(g.state.Configuration); err != nil {
			return err
		}
		return sample.Validate(p.profile, g.config, g.state.CheckStartedAt, time.Now())
	})
	if err != nil {
		return err
	}
	if !g.validLocked(g.epoch) {
		return ErrGateClosed
	}
	g.state.ExitGeneration = version
	g.state.ExitVerifiedAt = time.Now().UTC()
	g.probeRequests = 0
	return nil
}

func (g *EgressGate) renewProjectLocked(sample ProjectExitSample, version string) error {
	p := g.project
	if p == nil {
		return nil
	}
	if version != g.state.ExitGeneration {
		return projectexit.ErrChanged
	}
	if err := sample.Validate(p.profile, g.config, g.state.ExitVerifiedAt, time.Now()); err != nil {
		return err
	}
	if err := projectexit.Verify(p.profile, g.config.ExitPolicy.IP, version); err != nil {
		return err
	}
	if !g.validLocked(g.epoch) {
		return ErrGateClosed
	}
	g.state.ExitVerifiedAt = time.Now().UTC()
	g.probeRequests = 0
	return nil
}

// Called by the hostagent watchdog, independently of the selected UI or
// controller. A stale watchdog read must never close a newer check.
func (g *EgressGate) checkProjectLease(last, now time.Time) {
	g.mu.Lock()
	p := g.project
	if p == nil || g.state.Mode != GateOpen {
		g.mu.Unlock()
		return
	}
	run, cfg, epoch, version, ip := g.state.RunID, g.state.Configuration, g.epoch, g.state.ExitGeneration, g.config.ExitPolicy.IP
	g.mu.Unlock()
	// A large gap in the one-second watchdog can be a suspend shorter
	// than the lease. Use wall time, since the monotonic clock may pause.
	if now.Before(last) || now.Sub(last) > 10*time.Second {
		g.closeObserved(run, cfg, epoch, "检查或监测授权已到期")
		return
	}
	if err := projectexit.Verify(p.profile, ip, version); err != nil {
		g.closeObserved(run, cfg, epoch, err.Error())
	}
}

func (g *EgressGate) diagnosticsAllowedLocked() bool {
	return g.state.Mode == GateChecking || g.project != nil && g.state.Mode == GateOpen
}
