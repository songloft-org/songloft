package mediaplayer_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"songloft/internal/database/testutil"
	"songloft/internal/mediaplayer"
)

type pluginFixture struct {
	mu     sync.Mutex
	used   string
	action mediaplayer.Action
}

func (p *pluginFixture) MediaPlayerProviders(context.Context) []string {
	return []string{"miot", "broken"}
}

func (p *pluginFixture) ListMediaPlayers(_ context.Context, entry string) ([]mediaplayer.Device, error) {
	if entry == "broken" {
		return nil, errors.New("provider unavailable")
	}
	return []mediaplayer.Device{
		{ID: "speaker:01", Name: "Kitchen", Type: "speaker", State: mediaplayer.State{
			Available: true, PlaybackState: "paused", Capabilities: []string{"play"},
		}},
	}, nil
}

func (p *pluginFixture) ControlMediaPlayer(_ context.Context, entry, id string, a mediaplayer.Action) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used, p.action = entry+"/"+id, a
	return nil
}

func TestSharedMediaPlayerSnapshotAndControl(t *testing.T) {
	repo := testutil.OpenMemoryDB(t).MediaPlayerClientRepository()
	plugins := &pluginFixture{}
	s := mediaplayer.New(plugins, repo)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	keys := mediaplayer.NewClientKeys()
	registration := mediaplayer.Registration{Key: keys.Key, Owner: keys.Owner, Name: "Web", Platform: "web", Revision: 1}
	first, err := s.Register(ctx, registration)
	if err != nil {
		t.Fatal(err)
	}
	volume := 0.0
	update := mediaplayer.Exchange{ClientIdentity: mediaplayer.ClientIdentity{Key: keys.Key, Lease: first.Lease}, Sequence: 1,
		State: mediaplayer.State{Available: true, PlaybackState: "playing", Capabilities: []string{"pause", "set_volume"}, Volume: &volume}}
	if _, err := s.Exchange(ctx, update); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.List(ctx)
	if err != nil || len(snapshot.Devices) != 2 {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
	speakerID := mediaplayer.ID("plugin:miot", "speaker:01")
	if err := s.Control(ctx, speakerID, mediaplayer.Action{Action: "play"}); err != nil {
		t.Fatal(err)
	}
	if plugins.used != "miot/speaker:01" || plugins.action.Action != "play" {
		t.Fatalf("command routed to %q: %+v", plugins.used, plugins.action)
	}
	client, err := s.Get(ctx, first.ID)
	if err != nil || client.Volume == nil || *client.Volume != 0 {
		t.Fatalf("volume zero lost: %+v, %v", client, err)
	}

	result := make(chan error, 1)
	go func() { result <- s.Control(ctx, first.ID, mediaplayer.Action{Action: "pause"}) }()
	update.Sequence++
	exchanged, err := s.Exchange(ctx, update)
	if err != nil || exchanged.Command == nil || exchanged.Command.Action.Action != "pause" {
		t.Fatalf("command = %+v, %v", exchanged, err)
	}
	claim := mediaplayer.CommandClaim{ClientIdentity: update.ClientIdentity, ID: exchanged.Command.ID}
	if permit, err := s.ClaimCommand(claim); err != nil || permit.RemainingMS <= 0 {
		t.Fatalf("valid command authorization: %+v, %v", permit, err)
	}
	ackCtx, cancelAck := context.WithCancel(ctx)
	defer cancelAck()
	update.Sequence++
	update.Ack = &mediaplayer.CommandResult{ID: exchanged.Command.ID, Result: "accepted"}
	update.State.PlaybackState = "paused"
	go func(payload mediaplayer.Exchange) { _, _ = s.Exchange(ackCtx, payload) }(update)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	cancelAck()

	registration.Owner = mediaplayer.NewClientKeys().Owner
	if _, err := s.Register(ctx, registration); !errors.Is(err, mediaplayer.ErrConflict) {
		t.Fatalf("standby peer acquired active lease: %v", err)
	}
	registration.Takeover = true
	second, err := s.Register(ctx, registration)
	if err != nil || second.ID != first.ID || second.Lease == first.Lease {
		t.Fatalf("takeover did not preserve device identity: %+v, %v", second, err)
	}
	update.Sequence++
	if _, err := s.Exchange(ctx, update); !errors.Is(err, mediaplayer.ErrConflict) {
		t.Fatalf("stale lease was accepted: %v", err)
	}

	afterRestart := mediaplayer.New(plugins, repo)
	client, err = afterRestart.Get(ctx, first.ID)
	if err != nil || client.Available {
		t.Fatalf("restarted device should still exist offline: %+v, %v", client, err)
	}
	if err := s.Unregister(ctx, mediaplayer.Unregistration{ClientIdentity: mediaplayer.ClientIdentity{Key: keys.Key}, Revision: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, first.ID); !errors.Is(err, mediaplayer.ErrNotFound) {
		t.Fatalf("unregistered device should be absent: %v", err)
	}
}

func TestMediaPlayerRegistrationRevision(t *testing.T) {
	repo := testutil.OpenMemoryDB(t).MediaPlayerClientRepository()
	providers := &pluginFixture{}
	ctx := context.Background()
	s := mediaplayer.New(providers, repo)
	keys := mediaplayer.NewClientKeys()
	id := mediaplayer.ID("lynx", keys.Key)
	remove := mediaplayer.Unregistration{ClientIdentity: mediaplayer.ClientIdentity{Key: keys.Key}, Revision: 2}
	if err := s.Unregister(ctx, remove); err != nil {
		t.Fatal(err)
	}
	// The opt-out fence survives a service restart, even when the registration did not yet exist.
	s = mediaplayer.New(providers, repo)
	reg := mediaplayer.Registration{Key: keys.Key, Owner: keys.Owner, Name: "Web", Platform: "web", Revision: 1}
	for _, revision := range []int64{1, 2} {
		reg.Revision = revision
		if _, err := s.Register(ctx, reg); !errors.Is(err, mediaplayer.ErrConflict) {
			t.Fatalf("stale registration revision %d: %v", revision, err)
		}
	}
	if _, err := s.Get(ctx, id); !errors.Is(err, mediaplayer.ErrNotFound) {
		t.Fatalf("disabled device visible: %v", err)
	}
	reg.Revision = 3
	first, err := s.Register(ctx, reg)
	if err != nil || first.ID != id {
		t.Fatalf("re-enable: %+v, %v", first, err)
	}
	if err := s.Unregister(ctx, remove); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, id); err != nil {
		t.Fatalf("stale opt-out removed a re-enabled device: %v", err)
	}
}

func TestMediaPlayerRejectsExpiredAndReplacedCommands(t *testing.T) {
	for _, reason := range []string{"deadline", "takeover"} {
		t.Run(reason, func(t *testing.T) {
			ctx := context.Background()
			s := mediaplayer.New(&pluginFixture{}, testutil.OpenMemoryDB(t).MediaPlayerClientRepository())
			keys := mediaplayer.NewClientKeys()
			reg := mediaplayer.Registration{Key: keys.Key, Owner: keys.Owner, Name: "Web", Platform: "web", Revision: 1}
			first, err := s.Register(ctx, reg)
			if err != nil {
				t.Fatal(err)
			}
			identity := mediaplayer.ClientIdentity{Key: keys.Key, Lease: first.Lease}
			report := mediaplayer.Exchange{
				ClientIdentity: identity, Sequence: 1,
				State: mediaplayer.State{Available: true, Capabilities: []string{"pause"}},
			}
			if _, err := s.Exchange(ctx, report); err != nil {
				t.Fatal(err)
			}
			var cancel context.CancelFunc
			controlCtx := ctx
			if reason == "deadline" {
				controlCtx, cancel = context.WithTimeout(ctx, 400*time.Millisecond)
				defer cancel()
			}
			ack := make(chan error, 1)
			go func() { ack <- s.Control(controlCtx, first.ID, mediaplayer.Action{Action: "pause"}) }()
			report.Sequence++
			pollCtx, cancelPoll := context.WithTimeout(ctx, time.Second)
			defer cancelPoll()
			delivery, err := s.Exchange(pollCtx, report)
			if err != nil || delivery.Command == nil {
				t.Fatalf("deliver: %+v, %v", delivery, err)
			}
			claim := mediaplayer.CommandClaim{ClientIdentity: identity, ID: delivery.Command.ID}
			if _, err := s.ClaimCommand(claim); err != nil {
				t.Fatal(err)
			}
			if reason == "takeover" {
				reg.Owner = mediaplayer.NewClientKeys().Owner
				reg.Takeover = true
				if _, err := s.Register(ctx, reg); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-ack; !errors.Is(err, mediaplayer.ErrUnavailable) {
				t.Fatalf("control: %v", err)
			}
			if _, err := s.ClaimCommand(claim); !errors.Is(err, mediaplayer.ErrConflict) {
				t.Fatalf("stale command still authorized: %v", err)
			}
		})
	}
}
