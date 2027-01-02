package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"songloft/internal/database/testutil"
	"songloft/internal/mediaplayer"
	"songloft/internal/models"
)

type outputFixture struct {
	plays   []mediaplayer.PlayRequest
	actions []mediaplayer.Action
	session string
}

func (p *outputFixture) MediaPlayerProviders(context.Context) []string { return []string{"audio"} }
func (p *outputFixture) ListMediaPlayers(context.Context, string) ([]mediaplayer.Device, error) {
	d := mediaplayer.Device{ID: "room", Type: "renderer", Name: "Room", State: mediaplayer.State{
		Available: true, PlaybackState: "idle", SupportedSources: []string{"song", "playlist", "queue", "radio", "invalid"}, QueueMode: "provider",
	}}
	if p.session != "" {
		d.SessionID = p.session
		d.PlaybackState = "playing"
		d.Capabilities = []string{"play_at", "get_queue", "seek", "set_play_mode", "stop", "set_volume", "next", "previous"}
		d.Queue = &mediaplayer.QueueSummary{Revision: 1, Total: 3, CurrentIndex: 2}
	}
	return []mediaplayer.Device{d}, nil
}
func (p *outputFixture) PlayMedia(_ context.Context, entry, id string, req mediaplayer.PlayRequest) (mediaplayer.PlayResult, error) {
	if entry != "audio" || id != "room" {
		return mediaplayer.PlayResult{}, mediaplayer.ErrNotFound
	}
	p.plays = append(p.plays, req)
	p.session = fmt.Sprintf("s%d", len(p.plays))
	return mediaplayer.PlayResult{SessionID: p.session, PlaybackState: "playing"}, nil
}
func (p *outputFixture) ControlMediaPlayer(_ context.Context, _, _ string, a mediaplayer.Action) error {
	p.actions = append(p.actions, a)
	return nil
}
func (p *outputFixture) MediaQueue(_ context.Context, _, _ string, q mediaplayer.QueueQuery) (mediaplayer.Queue, error) {
	if q.SessionID != p.session || q.QueueRevision != 1 {
		return mediaplayer.Queue{}, mediaplayer.ErrConflict
	}
	page := mediaplayer.Queue{QueueSummary: mediaplayer.QueueSummary{Revision: 1, Total: 3, CurrentIndex: 2}, SessionID: p.session, Items: []mediaplayer.QueueItem{}}
	cover := "/api/v1/songs/1/cover?access_token=redacted"
	for i := q.Offset; i < 3 && i-q.Offset < q.Limit; i++ {
		page.Items = append(page.Items, mediaplayer.QueueItem{Index: i, Media: mediaplayer.Media{SongID: int64(1 + i%2), CoverURL: &cover}})
	}
	return page, nil
}

func TestMediaPlayerOutputAPI(t *testing.T) {
	ctx := context.Background()
	db := testutil.OpenMemoryDB(t)
	for i, typ := range []string{models.TypeLocal, models.TypeLocal, models.TypeRadio} {
		song := &models.Song{Type: typ, Title: fmt.Sprint(i), FilePath: fmt.Sprintf("/music/%d.mp3", i), URL: fmt.Sprintf("https://example.org/%d", i)}
		if err := db.SongRepository().Create(ctx, song); err != nil {
			t.Fatal(err)
		}
		if i != 1 {
			if err := db.PlaylistSongRepository().AddSong(ctx, int64(i/2+1), song.ID, 1); err != nil {
				t.Fatal(err)
			}
		}
	}
	p := &outputFixture{}
	service := mediaplayer.New(p, db)
	t.Cleanup(service.Close)
	h := NewMediaPlayersHandler(service, nil)
	router := chi.NewRouter()
	router.Post("/{id}/play", h.Play)
	router.Get("/{id}/queue", h.Queue)
	router.Post("/{id}/actions", h.Control)
	call := func(path, body string, want int) string {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, "/"+mediaplayer.ID("plugin:audio", "room")+path, strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("%s %.200s: status %d want %d: %s", path, body, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	call("/play", `{"source":{"type":"song","song_id":1}}`, 400)
	call("/play", `{"request_id":"a","source":{"type":"song","url":"other"}}`, 400)
	call("/play", `{"request_id":"a","source":{"type":"queue","song_ids":[1]}}`, 400)
	call("/play", `{"request_id":"a","source":{"type":"playlist","playlist_id":1,"song_id":2}}`, 409)
	call("/play", `{"request_id":"a","source":{"type":"song","song_id":3}}`, 409)
	call("/play", `{"request_id":"a","source":{"type":"radio","song_id":3},"position":1}`, 400)
	call("/play", `{"request_id":"a","source":{"type":"queue","song_ids":[1,99],"start_index":0}}`, 404)
	call("/play", `{"request_id":"a","source":{"type":"queue","song_ids":[`+strings.Repeat("1,", 2000)+`1],"start_index":0}}`, 413)
	call("/play", strings.Repeat(" ", 65536)+"{}", 413)
	call("/play", `{"request_id":"a","source":{"type":"song","song_id":1}}{}`, 400)
	if len(p.plays) > 0 {
		t.Fatal("invalid play reached provider")
	}
	input := `{"request_id":"r","expected_session_id":"","source":{"type":"queue","song_ids":[1,2,1],"start_index":2},"position":2.5,"play_mode":"loop"}`
	result := call("/play", input, 200)
	if call("/play", input, 200) != result || len(p.plays) != 1 || !slices.Equal(p.plays[0].Source.SongIDs, []int64{1, 2, 1}) {
		t.Fatal("incorrect replay or queue")
	}
	call("/play", strings.Replace(input, "2.5", "3", 1), 409)
	call("/play", strings.Replace(input, `"r"`, `"other"`, 1), 409)
	call("/queue?offset=-1", "", 400)
	call("/queue?limit=101", "", 400)
	call("/queue?queue_revision=2", "", 409)
	call("/queue?session_id=old", "", 409)
	var page mediaplayer.Queue
	if err := json.Unmarshal([]byte(call("/queue?offset=1&limit=2", "", 200)), &page); err != nil || len(page.Items) != 2 || page.Items[1].Index != 2 || page.Items[0].CoverURL != nil {
		t.Fatalf("queue %+v %v", page, err)
	}
	call("/actions", `{"action":"seek","position":0,"session_id":"s1"}`, 204)
	call("/actions", `{"action":"set_play_mode","play_mode":"singlePlay"}`, 204)
	call("/actions", `{"action":"set_volume","volume":0}`, 204)
	call("/actions", `{"action":"play_at","index":0,"queue_revision":1,"session_id":"s1"}`, 204)
	call("/actions", `{"action":"play_at","index":3,"queue_revision":1,"session_id":"s1"}`, 409)
	call("/actions", `{"action":"play_at","index":0,"queue_revision":2,"session_id":"s1"}`, 409)
	call("/actions", `{"action":"stop","session_id":"old"}`, 409)
	call("/actions", `{"action":"seek","position":-1}`, 400)
	call("/actions", `{"action":"set_play_mode","play_mode":"invalid"}`, 400)
	call("/actions", `{"action":"next","volume":1}`, 400)
	if len(p.actions) != 4 {
		t.Fatalf("invalid actions reached provider: %+v", p.actions)
	}
	const next = `{"action":"next","session_id":"s1"}`
	// A transport may replay a POST even when the application never retries it.
	// The earlier play used the same ID in a separate operation namespace.
	call("/actions?request_id=r", next, 204)
	call("/actions?request_id=r", next, 204)
	call("/actions?request_id=r", `{"action":"previous","session_id":"s1"}`, 409)
	call("/actions?request_id=r", `{"action":"next","session_id":"s2"}`, 409)
	call("/actions?request_id=tap2", next, 204)
	for _, value := range []string{"", "%20", "%xx", "x&request_id=y", strings.Repeat("x", 129)} {
		call("/actions?request_id="+value, next, 400)
	}
	if len(p.actions) != 6 {
		t.Fatalf("two distinct taps must dispatch twice, got %+v", p.actions[4:])
	}
	call("/play", `{"request_id":"radio","source":{"type":"radio","song_id":3}}`, 200)
	call("/actions?request_id=r", next, 204)
	if len(p.actions) != 6 {
		t.Fatal("replayed control reached a replacement session")
	}
	call("/play", `{"request_id":"station","source":{"type":"playlist","playlist_id":2,"song_id":3}}`, 200)
	call("/play", `{"request_id":"album","source":{"type":"playlist","playlist_id":1,"song_id":1}}`, 200)
	call("/play", `{"request_id":"song","source":{"type":"song","song_id":1}}`, 200)
}
