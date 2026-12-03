package database

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"songloft/internal/models"
)

func TestSongFilterDurationAndAddedRanges(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()

	base := time.Date(2024, 1, 10, 0, 0, 0, 0, time.UTC)
	wantTimes := []time.Time{base, base.Add(time.Minute), base.AddDate(0, 1, 0)}
	songs := []*models.Song{
		{Type: models.TypeLocal, Title: "short-old", FilePath: "/m/1.mp3", Duration: 100},
		{Type: models.TypeLocal, Title: "long-old", FilePath: "/m/2.mp3", Duration: 300},
		{Type: models.TypeLocal, Title: "long-new", FilePath: "/m/3.mp3", Duration: 400},
	}
	// CreateSong 的 SQL 使用 DEFAULT CURRENT_TIMESTAMP，不接受 added_at 参数；
	// Create 还会把 model.AddedAt 覆盖为当前时间，所以先存目标时间，再显式改库。
	for i, song := range songs {
		if err := db.SongRepository().Create(ctx, song); err != nil {
			t.Fatalf("create song: %v", err)
		}
		// 第一首用 SQLite 默认的空格格式，其余用驱动的 RFC3339 格式，
		// 验证两种存储格式都能被 datetime() 正确比较。
		var added any = wantTimes[i]
		if i == 0 {
			added = "2024-01-10 00:00:00"
		}
		if _, err := db.(*SQLiteDB).DB().ExecContext(ctx,
			`UPDATE songs SET added_at = ? WHERE id = ?`, added, song.ID); err != nil {
			t.Fatalf("set added_at: %v", err)
		}
	}

	cases := []struct {
		name   string
		filter *SongFilter
		want   []int64
	}{
		{"min duration", &SongFilter{MinDuration: float64ptr(200)}, []int64{songs[1].ID, songs[2].ID}},
		{"max duration", &SongFilter{MaxDuration: float64ptr(200)}, []int64{songs[0].ID}},
		{"closed range", &SongFilter{MinDuration: float64ptr(100), MaxDuration: float64ptr(300)}, []int64{songs[0].ID, songs[1].ID}},
		{"inverted range", &SongFilter{MinDuration: float64ptr(300), MaxDuration: float64ptr(100)}, nil},
		{"added after", &SongFilter{AddedAfter: timePtr(base.AddDate(0, 0, 1))}, []int64{songs[2].ID}},
		{"added before", &SongFilter{AddedBefore: timePtr(base.AddDate(0, 0, 1))}, []int64{songs[0].ID, songs[1].ID}},
		{"inverted added", &SongFilter{AddedAfter: timePtr(base.AddDate(0, 1, 0)), AddedBefore: timePtr(base)}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := db.SongRepository().ListIDs(ctx, tc.filter)
			if err != nil {
				t.Fatalf("list ids: %v", err)
			}
			// ListIDs 默认按 added_at DESC，比较时忽略顺序。
			sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
			want := append([]int64(nil), tc.want...)
			sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
			if len(got) != len(want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != want[i] {
					t.Fatalf("got %v want %v", got, want)
				}
			}
		})
	}
}

func TestPlaylistParentCycleAndFilter(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()

	root := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "root"}
	if err := db.PlaylistRepository().Create(ctx, root); err != nil {
		t.Fatalf("create root: %v", err)
	}
	child := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "child", ParentID: &root.ID}
	if err := db.PlaylistRepository().Create(ctx, child); err != nil {
		t.Fatalf("create child: %v", err)
	}

	// 自引用直接拒绝。
	child.ParentID = &child.ID
	if err := db.PlaylistRepository().Update(ctx, child); !errors.Is(err, models.ErrPlaylistCycle) {
		t.Fatalf("self parent: %v", err)
	}
	// 子歌单作为父歌单会成环。
	child.ParentID = &child.ID
	root.ParentID = &child.ID
	if err := db.PlaylistRepository().Update(ctx, root); !errors.Is(err, models.ErrPlaylistCycle) {
		t.Fatalf("cycle parent: %v", err)
	}
	// 不存在的父歌单。
	missing := int64(9999)
	root.ParentID = &missing
	if err := db.PlaylistRepository().Update(ctx, root); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing parent: %v", err)
	}
	root.ParentID = nil
	child.ParentID = &root.ID

	// nil 保留原父节点；显式 0 移到根。
	if err := db.PlaylistRepository().Update(ctx, child); err != nil {
		t.Fatalf("update child: %v", err)
	}
	got, err := db.PlaylistRepository().GetByID(ctx, child.ID)
	if err != nil || got.ParentID == nil || *got.ParentID != root.ID {
		t.Fatalf("parent lost after unrelated update: %+v, %v", got, err)
	}
	zero := int64(0)
	child.ParentID = &zero
	if err := db.PlaylistRepository().Update(ctx, child); err != nil {
		t.Fatalf("move child to root: %v", err)
	}
	got, err = db.PlaylistRepository().GetByID(ctx, child.ID)
	if err != nil || got.ParentID != nil {
		t.Fatalf("child should be root now: %+v, %v", got, err)
	}

	// 重建父子关系后用 ParentID 过滤。
	child.ParentID = &root.ID
	if err := db.PlaylistRepository().Update(ctx, child); err != nil {
		t.Fatalf("reparent: %v", err)
	}
	byParent, err := db.PlaylistRepository().List(ctx, &PlaylistFilter{ParentID: &root.ID})
	if err != nil || len(byParent) != 1 || byParent[0].ID != child.ID {
		t.Fatalf("list by parent: %+v, %v", byParent, err)
	}
	// 迁移预置了 2 个内置歌单（收藏/电台收藏），它们也在根层级。
	roots, err := db.PlaylistRepository().List(ctx, &PlaylistFilter{ParentID: &zero})
	if err != nil || len(roots) != 3 {
		t.Fatalf("list roots: %+v, %v", roots, err)
	}
	foundRoot := false
	for _, p := range roots {
		if p.ID == root.ID {
			foundRoot = true
		}
	}
	if !foundRoot {
		t.Fatalf("root playlist missing from roots: %+v", roots)
	}

	nodes, err := db.PlaylistRepository().ListTreeNodes(ctx)
	if err != nil || len(nodes) != 4 {
		t.Fatalf("tree nodes: %+v, %v", nodes, err)
	}
}

func TestPlaylistParentDepthLimit(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()

	prev := int64(0)
	for i := 1; i <= maxPlaylistParentDepth+2; i++ {
		p := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "level-" + string(rune('a'+i))}
		if prev != 0 {
			parent := prev
			p.ParentID = &parent
		}
		if err := db.PlaylistRepository().Create(ctx, p); err != nil {
			if i == maxPlaylistParentDepth+2 && errors.Is(err, models.ErrPlaylistCycle) {
				return // 深度超限被正确拒绝
			}
			t.Fatalf("create level %d: %v", i, err)
		}
		prev = p.ID
	}
	t.Fatal("depth limit was not enforced")
}

func float64ptr(v float64) *float64  { return &v }
func timePtr(v time.Time) *time.Time { return &v }
