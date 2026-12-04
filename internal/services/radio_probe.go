package services

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"songloft/internal/database"
	"songloft/internal/models"
)

const (
	radioProbeTimeout      = 5 * time.Second
	radioProbeWorkers      = 4
	radioImportProbeBudget = 3 * time.Second
)

// RadioSourceProbe checks a small prefix from otherwise unclassified live sources.
type RadioSourceProbe struct {
	allowlist func() []string
	slots     chan struct{}
	batchMu   sync.Mutex
}

func NewRadioSourceProbe(allowlist func() []string) *RadioSourceProbe {
	return &RadioSourceProbe{allowlist: allowlist, slots: make(chan struct{}, radioProbeWorkers)}
}

func (p *RadioSourceProbe) detect(ctx context.Context, source string) models.RadioMode {
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return models.RadioModeAuto
	}
	ctx, cancel := context.WithTimeout(ctx, radioProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return models.RadioModeAuto
	}
	gateway := &hlsPullGateway{allowlist: p.allowlist}
	if gateway.check(ctx, req.URL) != nil || gateway.initSourceClient() != nil {
		return models.RadioModeAuto
	}
	defer gateway.transport.CloseIdleConnections()
	req.Header.Set("User-Agent", "Songloft/1.0")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Referer", req.URL.Scheme+"://"+req.URL.Host+"/")
	resp, err := gateway.client.Do(req)
	if err != nil {
		return models.RadioModeAuto
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return models.RadioModeAuto
	}
	var prefix [64]byte
	for used := 0; used < len(prefix); {
		n, readErr := resp.Body.Read(prefix[used:])
		used += n
		content := bytes.TrimSpace(bytes.TrimPrefix(prefix[:used], []byte{0xef, 0xbb, 0xbf}))
		switch {
		case bytes.HasPrefix(content, []byte("#EXTM3U")):
			return models.RadioModeHLS
		case bytes.HasPrefix(content, []byte("FLV")):
			return models.RadioModeFLV
		}
		if readErr != nil {
			break
		}
	}
	return models.RadioModeAuto
}

func needsRadioProbe(song *models.Song) bool {
	return song.Type == models.TypeRadio && song.URL != "" && models.RadioModeFromURL(song.URL) == models.RadioModeAuto
}

func (p *RadioSourceProbe) probe(ctx context.Context, songs []*models.Song, accept func(int, models.RadioMode)) {
	var probes errgroup.Group
	probes.SetLimit(radioProbeWorkers)
	for i, song := range songs {
		if ctx.Err() != nil {
			break
		}
		if !needsRadioProbe(song) {
			continue
		}
		probes.Go(func() error {
			if mode := p.detect(ctx, song.URL); mode != models.RadioModeAuto {
				accept(i, mode)
			}
			return nil
		})
	}
	_ = probes.Wait()
}

// RefreshRadioModes saves detections for existing auto-mode stations as probes finish.
func (s *SongService) RefreshRadioModes(ctx context.Context, songs []*models.Song) {
	if s.radioProbe == nil {
		return
	}
	var auto []*models.Song
	for _, song := range songs {
		if song.RadioMode == models.RadioModeAuto {
			auto = append(auto, song)
		}
	}
	s.radioProbe.probe(ctx, auto, func(i int, mode models.RadioMode) {
		song := auto[i]
		updated, err := s.songs.UpdateRadioDetectedMode(ctx, song.ID, song.URL, mode)
		if err != nil && ctx.Err() == nil {
			slog.Debug("radio mode detection could not be saved", "song_id", song.ID)
		}
		if updated {
			song.RadioDetectedMode = mode
		}
	})
}

func (s *SongService) updateAutoRadioModeBatch(ctx context.Context, ids []int64, songs []*models.Song, isVideo *bool) (int64, error) {
	if s.radioProbe == nil || !slices.ContainsFunc(songs, needsRadioProbe) {
		return s.songs.UpdateRadioModeBatch(ctx, ids, models.RadioModeAuto, isVideo)
	}
	if s.tx == nil {
		return 0, fmt.Errorf("radio mode batch requires a transactor")
	}
	if !s.radioProbe.batchMu.TryLock() {
		return 0, ErrRadioProbeBusy
	}
	defer s.radioProbe.batchMu.Unlock()

	results := make([]models.RadioMode, len(songs))
	s.radioProbe.probe(ctx, songs, func(i int, mode models.RadioMode) { results[i] = mode })
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	var updated int64
	err := s.tx.RunInTx(ctx, func(ctx context.Context, uow *database.UnitOfWork) error {
		current, err := uow.Songs.ListByIDs(ctx, ids)
		if err != nil {
			return err
		}
		if len(current) != len(songs) {
			return ErrRadioModeBatchChanged
		}
		byID := make(map[int64]*models.Song, len(current))
		for _, station := range current {
			byID[station.ID] = station
		}
		for _, station := range songs {
			latest := byID[station.ID]
			if latest == nil || latest.Type != station.Type || latest.URL != station.URL || latest.RadioMode != station.RadioMode || latest.RadioDetectedMode != station.RadioDetectedMode ||
				(isVideo != nil && latest.IsVideo != station.IsVideo) {
				return ErrRadioModeBatchChanged
			}
		}
		updated, err = uow.Songs.UpdateRadioModeBatch(ctx, ids, models.RadioModeAuto, isVideo)
		if err != nil {
			return err
		}
		for i, mode := range results {
			if mode != models.RadioModeAuto {
				if _, err := uow.Songs.UpdateRadioDetectedMode(ctx, songs[i].ID, songs[i].URL, mode); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return updated, nil
}
