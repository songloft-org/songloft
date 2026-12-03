package services

import "songloft/internal/models"

const maxPlaylistTreeDepth = 10

type playlistTreeNode struct {
	id       int64
	name     string
	parentID *int64
	position int
	children []*playlistTreeNode
}

// BuildPlaylistTree 把扁平歌单列表组装成嵌套树。
// 遇到父节点不存在、自引用或成环数据时把该节点提升为根节点，
// 保证输出一定是有穷树（不会让客户端递归渲染时死循环）。
func BuildPlaylistTree(nodes []models.PlaylistTreeNode) []models.PlaylistTreeNode {
	byID := make(map[int64]*playlistTreeNode, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = &playlistTreeNode{
			id: n.ID, name: n.Name, parentID: n.ParentID,
			position: n.Position, children: []*playlistTreeNode{},
		}
	}

	roots := make([]*playlistTreeNode, 0, len(nodes))
	for _, n := range nodes {
		node := byID[n.ID]
		parent := treeParent(node, byID)
		if parent == nil {
			roots = append(roots, node)
			continue
		}
		parent.children = append(parent.children, node)
	}

	result := make([]models.PlaylistTreeNode, 0, len(roots))
	for _, root := range roots {
		result = append(result, cloneTreeNode(root, 0))
	}
	return result
}

func treeParent(node *playlistTreeNode, byID map[int64]*playlistTreeNode) *playlistTreeNode {
	if node.parentID == nil || *node.parentID == 0 {
		return nil
	}
	parent := byID[*node.parentID]
	if parent == nil || parent == node {
		return nil
	}
	// 向上回溯，若父链回到自身则视为成环，提升为根节点。
	cur := parent
	for i := 0; i < maxPlaylistTreeDepth && cur != nil; i++ {
		if cur == node {
			return nil
		}
		if cur.parentID == nil || *cur.parentID == 0 {
			break
		}
		cur = byID[*cur.parentID]
	}
	return parent
}

func cloneTreeNode(node *playlistTreeNode, depth int) models.PlaylistTreeNode {
	clone := models.PlaylistTreeNode{
		ID: node.id, Name: node.name, ParentID: node.parentID,
		Position: node.position, Children: []models.PlaylistTreeNode{},
	}
	if depth < maxPlaylistTreeDepth {
		for _, child := range node.children {
			clone.Children = append(clone.Children, cloneTreeNode(child, depth+1))
		}
	}
	return clone
}
