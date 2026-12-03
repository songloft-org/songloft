package services

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/models"
)

func TestParseSmartRuleValid(t *testing.T) {
	raw := `{"match":"any","conditions":[{"field":"genre","op":"eq","value":"Pop"},{"field":"added_at","op":"gte","value":"2024-01-01"}]}`
	rule, err := ParseSmartRule(raw)
	if err != nil {
		t.Fatalf("ParseSmartRule: %v", err)
	}
	if rule.Match != "any" || len(rule.Conditions) != 2 {
		t.Fatalf("unexpected rule: %+v", rule)
	}
	if _, err := json.Marshal(rule); err != nil {
		t.Fatalf("marshal rule: %v", err)
	}
}

func TestParseSmartRuleRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", ``, "不能为空"},
		{"bad json", `{`, "解析失败"},
		{"unknown field", `{"conditions":[{"field":"bpm","op":"eq","value":1}]}`, "白名单"},
		{"unknown op", `{"conditions":[{"field":"genre","op":"regex","value":"x"}]}`, "不支持"},
		{"contains number", `{"conditions":[{"field":"year","op":"contains","value":2000}]}`, "只可用于文本"},
		{"range on text", `{"conditions":[{"field":"genre","op":"gte","value":"Pop"}]}`, "大小比较"},
		{"bad match", `{"match":"none","conditions":[{"field":"genre","op":"eq","value":"Pop"}]}`, "match"},
		{"no conditions", `{"conditions":[]}`, "condition"},
		{"bad number", `{"conditions":[{"field":"year","op":"eq","value":"abc"}]}`, "数字"},
		{"bad rating", `{"conditions":[{"field":"rating","op":"eq","value":101}]}`, "0-100"},
		{"bad tag id", `{"conditions":[{"field":"tag_id","op":"gte","value":3}]}`, "eq/ne"},
		{"bad time", `{"conditions":[{"field":"added_at","op":"gte","value":"not-a-date"}]}`, "时间格式"},
		{"unknown key", `{"match":"all","foo":1,"conditions":[{"field":"genre","op":"eq","value":"Pop"}]}`, "解析失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseSmartRule(tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestSmartRuleMatches(t *testing.T) {
	base := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	song := &models.Song{
		ID: 1, Type: models.TypeLocal, Title: "夜曲", Artist: "周杰伦", Album: "十一月的萧邦",
		Genre: "Pop", Duration: 253.5, Year: 2005, Rating: 80, AddedAt: base,
	}
	tagIDs := map[int64]bool{7: true}

	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"eq text", `{"match":"all","conditions":[{"field":"genre","op":"eq","value":"pop"}]}`, true},
		{"ne text", `{"match":"all","conditions":[{"field":"genre","op":"ne","value":"Rock"}]}`, true},
		{"contains", `{"conditions":[{"field":"title","op":"contains","value":"夜"}]}`, true},
		{"gte duration", `{"conditions":[{"field":"duration","op":"gte","value":253.5}]}`, true},
		{"lt duration", `{"conditions":[{"field":"duration","op":"lt","value":200}]}`, false},
		{"gt year", `{"conditions":[{"field":"year","op":"gt","value":2005}]}`, false},
		{"lte year", `{"conditions":[{"field":"year","op":"lte","value":2005}]}`, true},
		{"time gte", `{"conditions":[{"field":"added_at","op":"gte","value":"2024-01-01"}]}`, true},
		{"time lt", `{"conditions":[{"field":"added_at","op":"lt","value":"2023-01-01"}]}`, false},
		{"tag eq", `{"conditions":[{"field":"tag_id","op":"eq","value":7}]}`, true},
		{"tag ne", `{"conditions":[{"field":"tag_id","op":"ne","value":7}]}`, false},
		{"all false", `{"match":"all","conditions":[{"field":"genre","op":"eq","value":"Pop"},{"field":"year","op":"eq","value":1999}]}`, false},
		{"any true", `{"match":"any","conditions":[{"field":"genre","op":"eq","value":"Rock"},{"field":"year","op":"eq","value":2005}]}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, err := ParseSmartRule(tc.raw)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := rule.Matches(song, tagIDs); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestSmartPlaylistServiceRefresh(t *testing.T) {
	ctx := context.Background()
	db := testutil.OpenMemoryDB(t)
	playlists := NewPlaylistService(db.PlaylistRepository(), db.PlaylistSongRepository(), db.SongRepository(), nil)
	playlists.SetTransactor(db)
	svc := NewSmartPlaylistService(db.SmartPlaylistRuleRepository(), db.SongRepository(), db.SongTagRepository(), playlists)

	songs := []*models.Song{
		{Type: models.TypeLocal, Title: "流行长歌", FilePath: "/m/a.mp3", Genre: "Pop", Duration: 260, AddedAt: time.Now()},
		{Type: models.TypeLocal, Title: "流行短歌", FilePath: "/m/b.mp3", Genre: "Pop", Duration: 120, AddedAt: time.Now()},
		{Type: models.TypeLocal, Title: "古典长歌", FilePath: "/m/c.mp3", Genre: "Classic", Duration: 300, AddedAt: time.Now()},
	}
	if err := db.SongRepository().BatchCreate(ctx, songs); err != nil {
		t.Fatalf("batch create songs: %v", err)
	}
	tagID, err := db.SongTagRepository().Create(ctx, "收藏", "")
	if err != nil {
		t.Fatalf("create tag: %v", err)
	}
	if err := db.SongTagRepository().LinkSongTag(ctx, songs[0].ID, tagID); err != nil {
		t.Fatalf("link tag: %v", err)
	}

	playlist := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "智能歌单"}
	if err := playlists.Create(ctx, playlist); err != nil {
		t.Fatalf("create playlist: %v", err)
	}

	raw := `{"match":"all","conditions":[{"field":"genre","op":"eq","value":"Pop"},{"field":"duration","op":"gte","value":200},{"field":"tag_id","op":"eq","value":` + jsonNumber(tagID) + `}]}`
	if err := svc.SetRule(ctx, playlist.ID, raw, true); err != nil {
		t.Fatalf("set rule: %v", err)
	}
	got, err := svc.GetRule(ctx, playlist.ID)
	if err != nil || !strings.Contains(got, `"genre"`) {
		t.Fatalf("get rule: %q, %v", got, err)
	}
	stored, err := db.PlaylistRepository().GetByID(ctx, playlist.ID)
	if err != nil {
		t.Fatalf("get playlist: %v", err)
	}
	if !stored.HasLabel(models.PlaylistLabelSmart) || string(stored.Rule) == "" {
		t.Fatalf("smart label/rule missing: %+v", stored)
	}

	count, err := svc.Refresh(ctx, playlist.ID)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if count != 1 {
		t.Fatalf("refreshed count = %d, want 1", count)
	}
	members, err := playlists.GetSongs(ctx, playlist.ID, database.PlaylistSongFilter{})
	if err != nil {
		t.Fatalf("get songs: %v", err)
	}
	if len(members) != 1 || members[0].ID != songs[0].ID {
		t.Fatalf("members = %+v", members)
	}
	rec, err := db.SmartPlaylistRuleRepository().Get(ctx, playlist.ID)
	if err != nil || rec.LastRefreshedAt == nil || rec.Version < 1 {
		t.Fatalf("rule record = %+v, %v", rec, err)
	}
}

func TestSmartPlaylistServiceInvalidRule(t *testing.T) {
	ctx := context.Background()
	db := testutil.OpenMemoryDB(t)
	playlists := NewPlaylistService(db.PlaylistRepository(), db.PlaylistSongRepository(), db.SongRepository(), nil)
	svc := NewSmartPlaylistService(db.SmartPlaylistRuleRepository(), db.SongRepository(), db.SongTagRepository(), playlists)
	playlist := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "普通歌单"}
	if err := playlists.Create(ctx, playlist); err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	if err := svc.SetRule(ctx, playlist.ID, `{"conditions":[{"field":"bpm","op":"eq","value":120}]}`, true); err == nil {
		t.Fatal("expected invalid field error")
	}
	if _, err := svc.Refresh(ctx, playlist.ID); err == nil || !strings.Contains(err.Error(), "没有智能规则") {
		t.Fatalf("want no-rule error, got %v", err)
	}
}

func jsonNumber(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}
