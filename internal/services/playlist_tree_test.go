package services

import (
	"testing"

	"songloft/internal/models"
)

func int64ptr(v int64) *int64 { return &v }

func TestBuildPlaylistTree(t *testing.T) {
	nodes := []models.PlaylistTreeNode{
		{ID: 1, Name: "root", Position: 1, Children: []models.PlaylistTreeNode{}},
		{ID: 2, Name: "child-a", ParentID: int64ptr(1), Position: 2, Children: []models.PlaylistTreeNode{}},
		{ID: 3, Name: "grandchild", ParentID: int64ptr(2), Position: 3, Children: []models.PlaylistTreeNode{}},
		{ID: 4, Name: "child-b", ParentID: int64ptr(1), Position: 4, Children: []models.PlaylistTreeNode{}},
		{ID: 5, Name: "another-root", Position: 5, Children: []models.PlaylistTreeNode{}},
	}
	tree := BuildPlaylistTree(nodes)
	if len(tree) != 2 {
		t.Fatalf("roots = %d, want 2", len(tree))
	}
	if tree[0].ID != 1 || len(tree[0].Children) != 2 {
		t.Fatalf("root 1 = %+v", tree[0])
	}
	if tree[0].Children[0].ID != 2 || len(tree[0].Children[0].Children) != 1 {
		t.Fatalf("child-a = %+v", tree[0].Children[0])
	}
	if tree[0].Children[0].Children[0].ID != 3 {
		t.Fatalf("grandchild = %+v", tree[0].Children[0].Children[0])
	}
	if tree[0].Children[1].ID != 4 || tree[1].ID != 5 {
		t.Fatalf("unexpected tree: %+v", tree)
	}
}

func TestBuildPlaylistTreeBreaksCycles(t *testing.T) {
	// 1 -> 2 -> 3 -> 1 形成环；环上所有节点都被提升为根，输出仍为有穷树。
	nodes := []models.PlaylistTreeNode{
		{ID: 1, Name: "one", ParentID: int64ptr(3), Position: 1},
		{ID: 2, Name: "two", ParentID: int64ptr(1), Position: 2},
		{ID: 3, Name: "three", ParentID: int64ptr(2), Position: 3},
		{ID: 4, Name: "self", ParentID: int64ptr(4), Position: 4},
		{ID: 5, Name: "missing-parent", ParentID: int64ptr(999), Position: 5},
	}
	tree := BuildPlaylistTree(nodes)
	if len(tree) != 5 {
		t.Fatalf("roots = %d, want 5 (cycle members promoted), got %+v", len(tree), tree)
	}
	count := 0
	var walk func([]models.PlaylistTreeNode)
	walk = func(list []models.PlaylistTreeNode) {
		for _, n := range list {
			count++
			if count > len(nodes) {
				t.Fatal("tree contains duplicate nodes / cycle")
			}
			walk(n.Children)
		}
	}
	walk(tree)
	if count != len(nodes) {
		t.Fatalf("visited %d nodes, want %d", count, len(nodes))
	}
}
