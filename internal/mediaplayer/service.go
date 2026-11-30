package mediaplayer

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"songloft/internal/database/sqlc"

	"golang.org/x/sync/singleflight"
)

const (
	sampleInterval = 2 * time.Second
	leaseDuration  = 45 * time.Second
	exchangeWait   = 15 * time.Second
	actionWait     = 8 * time.Second
)

type Providers interface {
	MediaPlayerProviders(context.Context) []string
	ListMediaPlayers(context.Context, string) ([]Device, error)
	ControlMediaPlayer(context.Context, string, string, Action) error
}

type clientRepository interface {
	List(context.Context) ([]sqlc.ListMediaPlayerClientsRow, error)
	Upsert(context.Context, string, string, string, int64) (bool, error)
	Disable(context.Context, string, int64) (bool, error)
}

type target struct {
	provider string
	localID  string
	device   Device
}

type Service struct {
	closed    chan struct{}
	closeOnce sync.Once
	providers Providers
	repo      clientRepository

	mu            sync.Mutex
	leases        map[string]*lease
	plugins       map[string]map[string]target
	pluginSample  time.Time
	refresh       singleflight.Group
	current       Snapshot
	changed       chan struct{}
	subscriptions int
	sampleCancel  context.CancelFunc
}

func New(providers Providers, repo clientRepository) *Service {
	return &Service{
		providers: providers, repo: repo, leases: make(map[string]*lease), closed: make(chan struct{}),
		plugins: make(map[string]map[string]target), changed: make(chan struct{}),
	}
}

func (s *Service) Done() <-chan struct{} { return s.closed }

func (s *Service) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		close(s.closed)
		for id := range s.leases {
			s.closeLease(id)
		}
	})
}

func (s *Service) samplePlugins(ctx context.Context, force bool) {
	result := s.refresh.DoChan("plugins", func() (any, error) {
		s.mu.Lock()
		fresh := time.Since(s.pluginSample) < sampleInterval
		s.mu.Unlock()
		if fresh && !force {
			return nil, nil
		}

		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		names := s.providers.MediaPlayerProviders(ctx)
		type outcome struct {
			name  string
			items []Device
			err   error
		}
		results := make(chan outcome, len(names))
		for _, name := range names {
			go func() {
				items, err := s.providers.ListMediaPlayers(ctx, name)
				results <- outcome{name, items, err}
			}()
		}
		updated := make(map[string]map[string]target, len(names))
		for range names {
			result := <-results
			items := make(map[string]target)
			if result.err != nil {
				slog.Debug("media player provider unavailable", "provider", result.name, "error", result.err)
				s.mu.Lock()
				for id, old := range s.plugins[result.name] {
					old.device.Available = false
					items[id] = old
				}
				s.mu.Unlock()
			}
			for _, item := range result.items {
				key := item.ID
				if key == "" || len(key) > 512 || strings.TrimSpace(item.Name) == "" || (item.Type != "speaker" && item.Type != "group") {
					continue
				}
				item.ID = ID("plugin:"+result.name, key)
				item.State = item.State.normalized()
				items[item.ID] = target{result.name, key, item}
			}
			updated[result.name] = items
		}

		s.mu.Lock()
		s.plugins = updated
		s.pluginSample = time.Now()
		s.mu.Unlock()
		return nil, nil
	})
	select {
	case <-ctx.Done():
	case <-result:
	}
}

func (s *Service) refreshSnapshot(ctx context.Context) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.repo.List(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{Devices: make([]Device, 0, len(rows))}
	now := time.Now()
	for _, row := range rows {
		device := Device{ID: row.ID, Name: row.Name, Type: "client", Platform: row.Platform, State: State{}.normalized()}
		if active := s.leases[row.ID]; active != nil {
			if now.Before(active.expires) {
				device.State = active.state
			} else {
				s.closeLease(row.ID)
			}
		}
		snapshot.Devices = append(snapshot.Devices, device)
	}
	for _, items := range s.plugins {
		for _, item := range items {
			snapshot.Devices = append(snapshot.Devices, item.device)
		}
	}
	slices.SortFunc(snapshot.Devices, func(a, b Device) int { return strings.Compare(a.ID, b.ID) })
	if snapshotChanged(s.current, snapshot, now) {
		s.current = snapshot
		close(s.changed)
		s.changed = make(chan struct{})
	}
	return snapshot, nil
}

func snapshotChanged(before, after Snapshot, now time.Time) bool {
	if before.Devices == nil || len(before.Devices) != len(after.Devices) {
		return true
	}
	for i, a := range before.Devices {
		b := after.Devices[i]
		if (a.Position == nil) != (b.Position == nil) || (a.Position != nil && math.Abs(positionAt(a.State, now)-positionAt(b.State, now)) > 1) {
			return true
		}
		a.Position, a.PositionUpdatedAt = nil, nil
		b.Position, b.PositionUpdatedAt = nil, nil
		if !reflect.DeepEqual(a, b) {
			return true
		}
	}
	return false
}

func (s *Service) List(ctx context.Context) (Snapshot, error) {
	s.samplePlugins(ctx, false)
	return s.refreshSnapshot(ctx)
}

func (s *Service) Get(ctx context.Context, id string) (Device, error) {
	snapshot, err := s.List(ctx)
	if err != nil {
		return Device{}, err
	}
	for _, device := range snapshot.Devices {
		if device.ID == id {
			return device, nil
		}
	}
	return Device{}, ErrNotFound
}

// Subscribe returns the latest full snapshot and a signal invalidated by the
// next change. Each observer reads only the latest value after a slow write.
func (s *Service) Observe() (Snapshot, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, s.changed
}

func (s *Service) Subscribe() func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subscriptions++
	if s.subscriptions == 1 {
		ctx, cancel := context.WithCancel(context.Background())
		s.sampleCancel = cancel
		go func() {
			ticker := time.NewTicker(sampleInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-s.closed:
					return
				case <-ticker.C:
					_, _ = s.List(ctx)
				}
			}
		}()
	}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.subscriptions--
		if s.subscriptions == 0 {
			s.sampleCancel()
		}
	}
}

func (s *Service) Control(ctx context.Context, id string, action Action) error {
	if err := action.Validate(); err != nil {
		return err
	}
	device, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := device.State.checkAction(action); err != nil {
		return err
	}
	if device.Type == "client" {
		return s.controlClient(ctx, id, action)
	}

	s.mu.Lock()
	var selected target
	for _, items := range s.plugins {
		if item, found := items[id]; found {
			selected = item
			break
		}
	}
	s.mu.Unlock()
	if selected.provider == "" {
		return ErrNotFound
	}
	actionCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.providers.ControlMediaPlayer(actionCtx, selected.provider, selected.localID, action); err != nil {
		return err
	}
	go func() {
		refreshCtx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		s.samplePlugins(refreshCtx, true)
		_, _ = s.refreshSnapshot(refreshCtx)
	}()
	return nil
}

func validKey(key string) bool {
	value, err := base64.RawURLEncoding.Strict().DecodeString(key)
	return err == nil && len(value) == 32
}

type Registration struct {
	Key      string `json:"key"`
	Owner    string `json:"owner"`
	Name     string `json:"name"`
	Platform string `json:"platform" enums:"web,android,ios,harmony,windows,macos"`
	Takeover bool   `json:"takeover"`
	Revision int64  `json:"revision"`
}

type RegistrationResult struct {
	ID    string `json:"id"`
	Lease string `json:"lease"`
}

type ClientKeys struct {
	Key   string `json:"key"`
	Owner string `json:"owner"`
}

func NewClientKeys() ClientKeys {
	return ClientKeys{
		Key:   base64.RawURLEncoding.EncodeToString(randBytes()),
		Owner: base64.RawURLEncoding.EncodeToString(randBytes()),
	}
}

func randBytes() []byte {
	var value [32]byte
	rand.Read(value[:])
	return value[:]
}

type ClientIdentity struct {
	Key   string `json:"key"`
	Lease string `json:"lease"`
}

type Unregistration struct {
	ClientIdentity
	Revision int64 `json:"revision,omitempty"`
}

type lease struct {
	token    string
	owner    string
	revision int64
	expires  time.Time
	sequence uint64
	state    State
	pending  *pendingAction
	signal   chan struct{}
	done     chan struct{}
}

type Command struct {
	ID string `json:"id"`
	Action
}

type CommandClaim struct {
	ClientIdentity
	ID string `json:"id"`
}

type CommandResult struct {
	ID     string `json:"id"`
	Result string `json:"result" enums:"accepted,conflict,interaction_required,unavailable"`
}

type Exchange struct {
	ClientIdentity
	Sequence uint64         `json:"sequence"`
	State    State          `json:"state"`
	Ack      *CommandResult `json:"ack,omitempty"`
}

type ExchangeResult struct {
	Command *Command `json:"command"`
}

func (l *lease) wake() {
	close(l.signal)
	l.signal = make(chan struct{})
}

type pendingAction struct {
	ctx       context.Context
	command   Command
	delivered bool
	claimed   bool
	deadline  time.Time
	result    chan error
}

func (p *pendingAction) valid(now time.Time) bool {
	return p.ctx.Err() == nil && now.Before(p.deadline)
}

func (s *Service) closeLease(id string) {
	if active := s.leases[id]; active != nil {
		delete(s.leases, id)
		close(active.done)
	}
}

func (s *Service) Register(ctx context.Context, input Registration) (RegistrationResult, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !validKey(input.Key) || !validKey(input.Owner) || input.Revision < 1 || input.Name == "" || len(input.Name) > 240 ||
		!slices.Contains([]string{"web", "android", "ios", "harmony", "windows", "macos"}, input.Platform) {
		return RegistrationResult{}, ErrInvalid
	}
	id := ID("lynx", input.Key)
	s.mu.Lock()
	active := s.leases[id]
	if active != nil && time.Now().Before(active.expires) && active.owner != input.Owner && input.Revision <= active.revision && !input.Takeover {
		s.mu.Unlock()
		return RegistrationResult{}, ErrConflict
	}
	stored, err := s.repo.Upsert(ctx, id, input.Name, input.Platform, input.Revision)
	if err != nil || !stored {
		s.mu.Unlock()
		if err != nil {
			return RegistrationResult{}, err
		}
		return RegistrationResult{}, ErrConflict
	}
	// Retries from the same owner can recover a lost registration response.
	if active == nil || !time.Now().Before(active.expires) || active.owner != input.Owner || input.Revision != active.revision {
		s.closeLease(id)
		active = &lease{
			token: rand.Text(), owner: input.Owner, revision: input.Revision, signal: make(chan struct{}), done: make(chan struct{}),
			state: State{}.normalized(),
		}
		s.leases[id] = active
	}
	active.expires = time.Now().Add(leaseDuration)
	result := RegistrationResult{ID: id, Lease: active.token}
	s.mu.Unlock()
	_, _ = s.refreshSnapshot(ctx)
	return result, nil
}

func (s *Service) Unregister(ctx context.Context, input Unregistration) error {
	if !validKey(input.Key) || (input.Lease == "" && input.Revision < 1) {
		return ErrInvalid
	}
	id := ID("lynx", input.Key)
	s.mu.Lock()
	if input.Lease == "" {
		stored, err := s.repo.Disable(ctx, id, input.Revision)
		if err != nil || !stored {
			s.mu.Unlock()
			return err
		}
	} else if active := s.leases[id]; active == nil || active.token != input.Lease {
		s.mu.Unlock()
		return nil
	}
	s.closeLease(id)
	s.mu.Unlock()
	_, _ = s.refreshSnapshot(ctx)
	return nil
}

func (s *Service) Exchange(ctx context.Context, input Exchange) (ExchangeResult, error) {
	if !validKey(input.Key) || input.Lease == "" || input.Sequence == 0 {
		return ExchangeResult{}, ErrInvalid
	}
	id := ID("lynx", input.Key)
	s.mu.Lock()
	active := s.leases[id]
	if active == nil || active.token != input.Lease || !time.Now().Before(active.expires) || input.Sequence <= active.sequence {
		s.mu.Unlock()
		return ExchangeResult{}, ErrConflict
	}
	first := active.sequence == 0
	active.expires = time.Now().Add(leaseDuration)
	active.sequence = input.Sequence
	active.wake()
	active.state = input.State.normalized()
	if input.Ack != nil && active.pending != nil && active.pending.claimed && active.pending.valid(time.Now()) && active.pending.command.ID == input.Ack.ID {
		active.pending.result <- commandError(input.Ack.Result)
		active.pending = nil
	}
	s.mu.Unlock()
	if _, err := s.refreshSnapshot(ctx); err != nil {
		return ExchangeResult{}, err
	}

	timer := time.NewTimer(exchangeWait)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if s.leases[id] != active || active.sequence != input.Sequence {
			s.mu.Unlock()
			return ExchangeResult{}, ErrConflict
		}
		pending := active.pending
		if pending != nil && !pending.delivered && pending.valid(time.Now()) {
			pending.delivered = true
			command := pending.command
			s.mu.Unlock()
			return ExchangeResult{Command: &command}, nil
		}
		signal := active.signal
		s.mu.Unlock()
		if first {
			return ExchangeResult{}, nil
		}
		select {
		case <-ctx.Done():
			return ExchangeResult{}, ctx.Err()
		case <-active.done:
			return ExchangeResult{}, ErrConflict
		case <-s.closed:
			return ExchangeResult{}, ErrUnavailable
		case <-signal:
		case <-timer.C:
			return ExchangeResult{}, nil
		}
	}
}

// ClaimCommand authorizes the delivered command against the current lease and
// deadline. The caller rechecks it after asynchronous playback preparation.
type CommandPermit struct {
	RemainingMS int64 `json:"remaining_ms"`
}

func (s *Service) ClaimCommand(input CommandClaim) (CommandPermit, error) {
	if !validKey(input.Key) || input.Lease == "" || input.ID == "" {
		return CommandPermit{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	active := s.leases[ID("lynx", input.Key)]
	now := time.Now()
	if active == nil || active.token != input.Lease || !now.Before(active.expires) {
		return CommandPermit{}, ErrConflict
	}
	pending := active.pending
	if pending == nil || !pending.delivered || pending.command.ID != input.ID || !pending.valid(now) {
		return CommandPermit{}, ErrConflict
	}
	pending.claimed = true
	return CommandPermit{RemainingMS: pending.deadline.Sub(now).Milliseconds()}, nil
}

func commandError(result string) error {
	switch result {
	case "accepted":
		return nil
	case "interaction_required":
		return ErrInteraction
	case "unavailable":
		return ErrUnavailable
	default:
		return ErrConflict
	}
}

func (s *Service) controlClient(ctx context.Context, id string, action Action) error {
	s.mu.Lock()
	active := s.leases[id]
	if active == nil || !time.Now().Before(active.expires) {
		s.mu.Unlock()
		return ErrUnavailable
	}
	if err := active.state.checkAction(action); err != nil {
		s.mu.Unlock()
		return err
	}
	if active.pending != nil {
		s.mu.Unlock()
		return ErrConflict
	}
	pending := &pendingAction{
		ctx:      ctx,
		command:  Command{ID: rand.Text(), Action: action},
		result:   make(chan error, 1),
		deadline: time.Now().Add(actionWait),
	}
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(pending.deadline) {
		pending.deadline = deadline
	}
	active.pending = pending
	active.wake()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if active.pending == pending {
			active.pending = nil
		}
	}()

	timer := time.NewTimer(time.Until(pending.deadline))
	defer timer.Stop()
	select {
	case err := <-pending.result:
		return err
	case <-active.done:
		return ErrUnavailable
	case <-timer.C:
		return fmt.Errorf("%w: command acknowledgement timed out", ErrUnavailable)
	case <-ctx.Done():
		return errors.Join(ErrUnavailable, ctx.Err())
	}
}
