package workbench

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/projectexit"
	sp "github.com/Lee-xeo/Claude-Cage/internal/storagepath"
)

type projectExitView struct {
	Configuration string    `json:"configuration"`
	Approved      string    `json:"approved,omitempty"`
	Conflict      bool      `json:"conflict,omitempty"`
	Reserved      bool      `json:"reserved"`
	Measured      string    `json:"measured,omitempty"`
	CheckedAt     time.Time `json:"checked_at,omitzero"`
	Issue         string    `json:"issue,omitempty"`
}

func (s *Server) projectExitView(cfg cage.Config) *projectExitView {
	if !sp.Managed(s.profile) {
		return nil
	}
	v := &projectExitView{Configuration: cfg.Fingerprint()}
	if cfg.ExitPolicy.Mode == "static" && projectexit.Public(cfg.ExitPolicy.IP) {
		v.Approved = cfg.ExitPolicy.IP
		snap, err := projectexit.Inspect(s.profile, v.Approved)
		if err != nil {
			v.Conflict = true
			v.Issue = err.Error()
		} else {
			v.Reserved = snap.Matches
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.safety.Gate != nil && s.safety.Gate.Configuration == v.Configuration {
		v.CheckedAt = s.safety.Gate.ExitVerifiedAt
		if !v.CheckedAt.IsZero() {
			v.Measured = v.Approved
		}
		if v.Issue == "" && s.safety.Gate.Mode == cage.GateClosed {
			v.Issue = s.safety.Gate.Reason
		}
	}
	if s.location != nil && s.location.CheckedAt.After(v.CheckedAt) {
		v.Measured, v.CheckedAt = s.location.IP, s.location.CheckedAt
	}
	if s.safety.exitConfiguration == v.Configuration && s.safety.ExitIP != "" && s.safety.exitMeasuredAt.After(v.CheckedAt) {
		v.Measured, v.CheckedAt = s.safety.ExitIP, s.safety.exitMeasuredAt
	}
	return v
}

// Confirmation is explicit and tied to the exact route the user sampled.
// This saves a desired address. Only the gate can replace a reservation.
func (s *Server) projectExit(w http.ResponseWriter, r *http.Request) {
	if !sp.Managed(s.profile) || !s.hasTrustedView(r) {
		http.NotFound(w, r)
		return
	}
	var in struct {
		Configuration string `json:"configuration"`
		Confirm       string `json:"confirm,omitempty"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !s.op.TryLock() {
		http.Error(w, errJobBusy.Error(), 409)
		return
	}
	defer s.op.Unlock()
	cfg, err := loadConfig(s.configPath)
	if err != nil || cfg.Fingerprint() != in.Configuration || s.jobs.snapshot().Running {
		http.Error(w, projectexit.ErrChanged.Error(), 409)
		return
	}
	if in.Confirm != "" {
		if !projectexit.Public(in.Confirm) {
			http.Error(w, projectexit.ErrStatic.Error(), 400)
			return
		}
		if err = s.closeProxyGate("正在核对项目固定出口"); err != nil {
			requestError(w, err)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	if err = cage.CheckProjectProxy(ctx, s.profile, cfg); err != nil {
		_ = s.closeProxyGate(err.Error())
		http.Error(w, err.Error(), 409)
		return
	}
	observed, err := s.locationProbeGate(ctx)
	if err != nil {
		requestError(w, err)
		return
	}
	s.mu.Lock()
	options := locationOptions(s.preferences)
	s.mu.Unlock()
	loc, probeErr := probeLocation(ctx, cfg, options)
	if err = s.finishLocationProbe(ctx, observed, cfg, loc, probeErr); err != nil {
		requestError(w, err)
		return
	}
	if probeErr != nil || !projectexit.Public(loc.IP) {
		http.Error(w, "未能核实项目代理的公网 IPv4 和所在地区", 409)
		return
	}
	if _, err = projectexit.Inspect(s.profile, loc.IP); err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	if in.Confirm != "" {
		latest, e := loadConfig(s.configPath)
		if e != nil || in.Confirm != loc.IP || latest.Fingerprint() != in.Configuration || ctx.Err() != nil {
			http.Error(w, projectexit.ErrChanged.Error(), 409)
			return
		}
		cfg.ExitPolicy = cage.ExitPolicy{Mode: "static", Scope: "country", IP: loc.IP}
		if err = s.saveExitPolicyConfig(cfg); err != nil {
			requestError(w, err)
			return
		}
		if s.vmRunning() {
			client, e := s.gateClient()
			if e != nil {
				requestError(w, e)
				return
			}
			state, e := client.SyncProxyRevision(ctx)
			if e != nil {
				requestError(w, e)
				return
			}
			s.publishGate(state)
		}
	}
	jsonReply(w, map[string]any{"ip": loc.IP, "checked_at": loc.CheckedAt, "configuration": cfg.Fingerprint()})
}

// The monitor reuses only the fixed guest diagnostic destinations. The
// authenticated status counters must advance in this same run and epoch.
func (s *Server) projectMonitorSample(ctx context.Context, client *cage.GateClient, before cage.GateStatus, cfg cage.Config, host string, started time.Time) (cage.ProjectExitSample, error) {
	var sample cage.ProjectExitSample
	if err := projectexit.Verify(s.profile, cfg.ExitPolicy.IP, before.ExitGeneration); err != nil {
		return sample, err
	}
	if err := cage.CheckProjectProxy(ctx, s.profile, cfg); err != nil {
		return sample, err
	}
	guest, guestErr := s.guestObservation(ctx, map[string]any{"stage": "terminal-egress"})
	browser, browserErr := s.browserObservation(ctx, cfg, true)
	if missing := incompleteExitSamples(host, nil, guest.Egress, guestErr, browser.Network, browserErr); missing != "" {
		return sample, errors.New(missing)
	}
	if mismatch := browserSettingsMismatch(browser, cfg); mismatch != "" {
		return sample, errors.New(mismatch)
	}
	after, err := client.Status(ctx)
	if err != nil {
		return sample, err
	}
	if after.RunID != before.RunID || after.Epoch != before.Epoch || after.ExitGeneration != before.ExitGeneration || after.Mode != cage.GateOpen || after.Counters.ProbeTCP < before.Counters.ProbeTCP+2 {
		return sample, cage.ErrObservationSuperseded
	}
	sample = cage.ProjectExitSample{Project: filepath.Base(s.profile), Host: host, Terminal: guest.Egress.IP, Browser: browser.Network.IP, Started: started}
	return sample, sample.Validate(s.profile, cfg, before.ExitVerifiedAt, time.Now())
}
