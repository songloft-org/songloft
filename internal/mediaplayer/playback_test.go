package mediaplayer_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"songloft/internal/database/testutil"
	"songloft/internal/mediaplayer"
	"songloft/internal/models"
)

type concurrentOutput struct {
	pluginFixture
	calls   atomic.Int32
	samples atomic.Int32
	started chan struct{}
	resume  chan struct{}
	stale   chan struct{}
	refresh chan struct{}
}

type blockingControl struct {
	pluginFixture
	calls   atomic.Int32
	started chan struct{}
	resume  chan struct{}
}

type interruptedControl struct {
	pluginFixture
	calls int
}

func (p *interruptedControl) ControlMediaPlayer(context.Context, string, string, mediaplayer.Action) error {
	p.calls++
	switch p.calls {
	case 1:
		panic("provider failed")
	case 2:
		return context.DeadlineExceeded
	}
	return nil
}

func TestMediaPlayerInterruptedControlReleasesDevice(t *testing.T) {
	p := &interruptedControl{}
	s := mediaplayer.New(p, testutil.OpenMemoryDB(t))
	defer s.Close()
	call := func(key string) error {
		return s.Control(t.Context(), mediaplayer.ID("plugin:miot", "speaker:01"), mediaplayer.Action{Action: "play", RequestID: key})
	}
	func() {
		defer func() {
			if recover() != "provider failed" {
				t.Fatal("provider panic did not reach recovery")
			}
		}()
		_ = call("one")
	}()
	if err := call("one"); !errors.Is(err, mediaplayer.ErrUnavailable) {
		t.Fatalf("replayed uncertain action: %v", err)
	}
	for range 2 {
		if err := call("two"); !errors.Is(err, mediaplayer.ErrTimeout) {
			t.Fatalf("timeout receipt: %v", err)
		}
	}
	if err := call("three"); err != nil || p.calls != 3 {
		t.Fatalf("device still busy or dispatched twice: %d, %v", p.calls, err)
	}
}

func (p *blockingControl) ControlMediaPlayer(ctx context.Context, _, _ string, a mediaplayer.Action) error {
	if a.RequestID != "" {
		return errors.New("host request ID leaked to provider")
	}
	if p.calls.Add(1) == 1 {
		close(p.started)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.resume:
		return ctx.Err()
	}
}

func TestMediaPlayerActionReceiptSurvivesDisconnect(t *testing.T) {
	p := &blockingControl{started: make(chan struct{}), resume: make(chan struct{})}
	s := mediaplayer.New(p, testutil.OpenMemoryDB(t))
	defer s.Close()
	id := mediaplayer.ID("plugin:miot", "speaker:01")
	action := mediaplayer.Action{Action: "play", RequestID: "tap-1"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- s.Control(ctx, id, action) }()
	select {
	case <-p.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not start")
	}
	other := mediaplayer.Action{Action: "play", RequestID: "tap-2"}
	if err := s.Control(t.Context(), id, other); !errors.Is(err, mediaplayer.ErrConflict) {
		t.Fatalf("different action overlapped dispatch: %v", err)
	}
	cancel()
	if err := s.Control(ctx, id, action); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter lost its own cancellation: %v", err)
	}
	retry := make(chan error, 1)
	go func() { retry <- s.Control(t.Context(), id, action) }()
	close(p.resume)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-retry; err != nil || p.calls.Load() != 1 {
		t.Fatalf("retry dispatched twice: %d, %v", p.calls.Load(), err)
	}
	if err := s.Control(t.Context(), id, other); err != nil || p.calls.Load() != 2 {
		t.Fatalf("lost a second intentional tap: %d, %v", p.calls.Load(), err)
	}
}

func (p *concurrentOutput) MediaPlayerProviders(context.Context) []string { return []string{"output"} }
func (p *concurrentOutput) ListMediaPlayers(ctx context.Context, _ string) ([]mediaplayer.Device, error) {
	sample := p.samples.Add(1)
	name := "updated"
	if sample == 1 {
		name = "stale"
		close(p.stale)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.refresh:
		}
	}
	if sample > 2 {
		name = "changed"
	}
	return []mediaplayer.Device{{ID: "speaker", Type: "speaker", Name: name, State: mediaplayer.State{Available: true, PlaybackState: "idle", SupportedSources: []string{"song"}}}}, nil
}
func (p *concurrentOutput) PlayMedia(ctx context.Context, _, _ string, _ mediaplayer.PlayRequest) (mediaplayer.PlayResult, error) {
	if p.calls.Add(1) == 1 {
		close(p.started)
	}
	select {
	case <-ctx.Done():
		return mediaplayer.PlayResult{}, ctx.Err()
	case <-p.resume:
	}
	if err := ctx.Err(); err != nil {
		return mediaplayer.PlayResult{}, err
	}
	return mediaplayer.PlayResult{SessionID: "abc", PlaybackState: "playing"}, nil
}

func TestMediaPlayerLostConnectionCanReplayReceipt(t *testing.T) {
	db := testutil.OpenMemoryDB(t)
	song := &models.Song{Title: "Audio", FilePath: "/music/b.mp3", Type: models.TypeLocal}
	if err := db.SongRepository().Create(t.Context(), song); err != nil {
		t.Fatal(err)
	}
	p := &concurrentOutput{started: make(chan struct{}), resume: make(chan struct{}), stale: make(chan struct{}), refresh: make(chan struct{})}
	close(p.refresh)
	s := mediaplayer.New(p, db)
	defer s.Close()
	id := mediaplayer.ID("plugin:output", "speaker")
	req := mediaplayer.PlayRequest{RequestID: "connection-lost", Source: mediaplayer.Source{Type: "song", SongID: song.ID}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.Play(ctx, id, req)
	}()
	select {
	case <-p.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider did not start")
	}
	cancel()
	close(p.resume)
	<-done
	result, err := s.Play(t.Context(), id, req)
	if err != nil || result.SessionID != "abc" || p.calls.Load() != 1 {
		t.Fatalf("retry after disconnect: %+v, %v, calls=%d", result, err, p.calls.Load())
	}
}

func TestMediaPlayerCoalescesNotificationsAndRetries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db := testutil.OpenMemoryDB(t)
	song := &models.Song{Title: "A", FilePath: "/music/a.mp3", Type: models.TypeLocal}
	if err := db.SongRepository().Create(ctx, song); err != nil {
		t.Fatal(err)
	}
	p := &concurrentOutput{started: make(chan struct{}), resume: make(chan struct{}), stale: make(chan struct{}), refresh: make(chan struct{})}
	s := mediaplayer.New(p, db)
	defer s.Close()
	id := mediaplayer.ID("plugin:output", "speaker")
	initial := make(chan mediaplayer.Device, 1)
	go func() { d, _ := s.Get(ctx, id); initial <- d }()
	select {
	case <-p.stale:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	s.Invalidate()
	close(p.refresh)
	if d := <-initial; d.Name != "updated" {
		t.Fatalf("stale snapshot applied: %+v", d)
	}
	unsubscribe := s.Subscribe()
	defer unsubscribe()
	_, changed := s.Observe()
	for range 20 {
		s.Invalidate()
	}
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	snapshot, _ := s.Observe()
	if p.samples.Load() != 3 || snapshot.Devices[0].Name != "changed" {
		t.Fatalf("samples %d, snapshot %+v", p.samples.Load(), snapshot)
	}
	req := mediaplayer.PlayRequest{RequestID: "same", Source: mediaplayer.Source{Type: "song", SongID: song.ID}}
	results := make(chan error, 12)
	for range cap(results) {
		go func() {
			result, err := s.Play(ctx, id, req)
			if err == nil && result.SessionID != "abc" {
				err = errors.New("wrong receipt")
			}
			results <- err
		}()
	}
	select {
	case <-p.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	other := req
	other.RequestID = "different"
	if _, err := s.Play(ctx, id, other); !errors.Is(err, mediaplayer.ErrConflict) {
		t.Fatalf("concurrent play: %v", err)
	}
	close(p.resume)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if p.calls.Load() != 1 {
		t.Fatalf("provider called %d times", p.calls.Load())
	}
}
