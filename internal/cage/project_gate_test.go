package cage

import (
	"testing"
	"time"
)

func TestProjectWatchdogWake(t *testing.T) {
	for _, gap := range []time.Duration{11 * time.Second, -time.Second} {
		g := fixtureGate(t)
		fixtureGrant(t, g)
		g.mu.Lock()
		g.project = &projectGate{}
		g.mu.Unlock()
		now := time.Now().UTC()
		g.checkProjectLease(now.Add(-gap), now)
		s := g.Status()
		if s.Mode != GateClosed || s.Reason != "检查或监测授权已到期" {
			t.Fatal("wake did not trigger recovery", s.Reason)
		}
	}
}
