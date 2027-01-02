package mediaplayer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

type delayedProvider struct {
	Providers
	delayed bool
}

func (*delayedProvider) MediaPlayerProviders(context.Context) []string {
	return []string{"slow", "ready"}
}

func (p *delayedProvider) ListMediaPlayers(_ context.Context, name string) ([]Device, error) {
	label := "before"
	if p.delayed {
		label = "after"
		if name == "slow" {
			// A slow provider may ignore cancellation while waiting for its driver.
			time.Sleep(7 * time.Second)
		}
	}
	return []Device{{ID: name, Type: "speaker", Name: label, State: State{Available: true}}}, nil
}

func TestMediaPlayerSlowProviderDoesNotHoldHealthySnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &delayedProvider{}
		s := &Service{providers: p}
		if !s.samplePlugins(t.Context()) {
			t.Fatal("initial sample")
		}
		p.delayed = true
		s.Invalidate()
		start := time.Now()
		if !s.samplePlugins(t.Context()) || time.Since(start) > 5*time.Second {
			t.Fatalf("waited %s for an unresponsive driver", time.Since(start))
		}
		check := func() {
			t.Helper()
			ready := s.plugins["ready"][ID("plugin:ready", "ready")].device
			slow := s.plugins["slow"][ID("plugin:slow", "slow")].device
			if !ready.Available || ready.Name != "after" || slow.Available || slow.Name != "before" {
				t.Fatalf("incorrect provider isolation: ready=%+v slow=%+v", ready, slow)
			}
		}
		check()
		time.Sleep(3 * time.Second)
		check()
	})
}
