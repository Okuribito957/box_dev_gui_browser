package ui

import (
	"sort"
	"strings"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
)

type nodeState uint8

const (
	nodeUnloaded nodeState = iota
	nodeLoading
	nodeLoaded
	nodeFailed
)

// treeNode 是树上的一个文件夹节点（或“加载中…”占位节点）。实现 walk.TreeItem。
type treeNode struct {
	tree     *folderTree
	id       string
	name     string
	parent   *treeNode
	children []*treeNode
	state    nodeState

	placeholder bool      // 占位节点：父节点尚未加载完时显示在其下
	holder      *treeNode // 本节点自己的占位子节点（懒创建）
	stop        func()    // 取消进行中的加载
	waiters     []func(ok bool)
}

func (n *treeNode) Text() string {
	if n.placeholder {
		if n.parent != nil && n.parent.state == nodeFailed {
			return strTreeFailed
		}
		return strTreeLoading
	}
	return n.name
}

func (n *treeNode) Parent() walk.TreeItem {
	if n.parent == nil {
		return nil // 必须返回真正的 nil 接口，而不是 (*treeNode)(nil)
	}
	return n.parent
}

// ChildCount / ChildAt：尚未加载完的节点只有一个占位子节点，这样它可以被展开，
// 展开后先看到“加载中…”，加载完成再换成真正的子文件夹。
func (n *treeNode) ChildCount() int {
	if n.placeholder {
		return 0
	}
	if n.state != nodeLoaded {
		return 1
	}
	return len(n.children)
}

func (n *treeNode) ChildAt(i int) walk.TreeItem {
	if n.state != nodeLoaded {
		if n.holder == nil {
			n.holder = &treeNode{tree: n.tree, parent: n, placeholder: true}
		}
		return n.holder
	}
	return n.children[i]
}

// HasChild 决定是否显示展开箭头：未加载过的文件夹先显示箭头，加载后若无子文件夹则箭头消失。
func (n *treeNode) HasChild() bool {
	if n.placeholder {
		return false
	}
	return n.state != nodeLoaded || len(n.children) > 0
}

func (n *treeNode) Image() interface{} {
	if n.placeholder {
		return nil
	}
	if ic := n.tree.shell.forFolder().icon; ic != nil {
		return ic
	}
	return nil
}

// path 返回从树根到本节点的路径（含自身）。
func (n *treeNode) path() []boxapi.PathEntry {
	depth := 0
	for p := n; p != nil; p = p.parent {
		depth++
	}
	out := make([]boxapi.PathEntry, depth)
	for p := n; p != nil; p = p.parent {
		depth--
		out[depth] = boxapi.PathEntry{ID: p.id, Name: p.name}
	}
	return out
}

func (n *treeNode) child(id string) *treeNode {
	for _, c := range n.children {
		if c.id == id {
			return c
		}
	}
	return nil
}

// treeModel 实现 walk.TreeModel。
type treeModel struct {
	walk.TreeModelBase
	root *treeNode
}

func (m *treeModel) LazyPopulation() bool { return true }

func (m *treeModel) RootCount() int {
	if m.root == nil {
		return 0
	}
	return 1
}

func (m *treeModel) RootAt(int) walk.TreeItem { return m.root }

// folderTree 把树控件、模型和加载逻辑绑在一起。只在 UI 线程使用。
type folderTree struct {
	view  *walk.TreeView
	model *treeModel
	shell *shellCache
	app   *app.App
	byID  map[string]*treeNode

	// defer_ 把函数推迟到当前消息处理完之后执行（walk 的 Synchronize），
	// 用于避免在树控件的通知回调里直接增删节点。
	defer_ func(func())

	// onSelect 在用户（而不是程序）选中一个文件夹节点时调用。
	onSelect func(n *treeNode)
	// onLoadError 在节点加载失败时调用。
	onLoadError func(n *treeNode, err error)

	suppress  int    // > 0 时忽略选中变化事件（程序自己在改选中项或重建节点）
	revealGen uint64 // 每次定位递增，使之前未完成的逐级展开失效
	gen       uint64 // 每次 reset 递增，使旧会话的加载回调失效
}

func newFolderTree(shell *shellCache, a *app.App, deferFn func(func())) *folderTree {
	return &folderTree{model: &treeModel{}, shell: shell, app: a, defer_: deferFn, byID: map[string]*treeNode{}}
}

// attach 在树控件创建后调用。
func (t *folderTree) attach(view *walk.TreeView) {
	t.view = view
	view.CurrentItemChanged().Attach(t.onCurrentItemChanged)
	view.ExpandedChanged().Attach(t.onExpandedChanged)
}

// reset 清空树并以新的根节点重建（连接成功或断开时调用）。rootID 为空表示清空。
func (t *folderTree) reset(rootID, rootName string) {
	t.gen++
	t.revealGen++
	for _, n := range t.byID {
		if n.stop != nil {
			n.stop()
			n.stop = nil
		}
	}
	t.byID = map[string]*treeNode{}
	t.model.root = nil
	if rootID != "" {
		t.model.root = &treeNode{tree: t, id: rootID, name: rootName}
		t.byID[rootID] = t.model.root
	}
	t.suppress++
	t.model.PublishItemsReset(nil)
	t.suppress--
}

func (t *folderTree) root() *treeNode { return t.model.root }

func (t *folderTree) onCurrentItemChanged() {
	if t.suppress > 0 {
		return
	}
	n, _ := t.view.CurrentItem().(*treeNode)
	if n == nil {
		return
	}
	if n.placeholder {
		// 点了“加载失败”的占位行：重试
		if p := n.parent; p != nil && p.state == nodeFailed {
			t.defer_(func() { t.ensureLoaded(p, nil) })
		}
		return
	}
	if t.onSelect != nil {
		t.onSelect(n)
	}
}

func (t *folderTree) onExpandedChanged(item walk.TreeItem) {
	n, _ := item.(*treeNode)
	if n == nil || n.placeholder || !t.view.Expanded(n) {
		return
	}
	if n.state == nodeUnloaded || n.state == nodeFailed {
		// 推迟到展开通知处理完之后再加载：缓存命中时加载是同步完成的，
		// 不能在通知回调里就去替换这个节点的子项
		t.defer_(func() { t.ensureLoaded(n, nil) })
	}
}

// ensureLoaded 保证节点的子文件夹已加载，完成后调用 done（可为 nil）。
// 与列表对同一文件夹的加载会合并成一次请求（见 app.WatchFolder）。
func (t *folderTree) ensureLoaded(n *treeNode, done func(ok bool)) {
	if n.state == nodeLoaded {
		if done != nil {
			done(true)
		}
		return
	}
	if done != nil {
		n.waiters = append(n.waiters, done)
	}
	if n.state == nodeLoading {
		return
	}
	n.state = nodeLoading
	if n.holder != nil {
		t.model.PublishItemChanged(n.holder) // “加载失败” → “加载中…”
	}
	gen := t.gen
	var stop func()
	finished := false
	stop = t.app.WatchFolder(n.id, func(snap app.FolderSnapshot) {
		if gen != t.gen || snap.Loading {
			return // 树只在全部加载完之后才更新，避免分页期间反复重建子节点
		}
		finished = true
		if stop != nil {
			stop()
		}
		n.stop = nil
		if snap.Err != nil && len(snap.Items) == 0 {
			t.fail(n, snap.Err)
			return
		}
		t.apply(n, snap.Items)
	})
	if !finished {
		n.stop = stop
	} else {
		stop()
	}
}

// reload 重新加载一个已经加载过的节点的子文件夹（它的内容在服务端变了，缓存已失效）。
// 加载期间节点保持原样，完成后才替换子项。还没加载过的节点不用处理：展开时自然会取到最新内容。
func (t *folderTree) reload(id string) {
	n := t.byID[id]
	if n == nil || n.state != nodeLoaded || n.stop != nil {
		return
	}
	gen := t.gen
	var stop func()
	finished := false
	stop = t.app.WatchFolder(id, func(snap app.FolderSnapshot) {
		if gen != t.gen || snap.Loading {
			return
		}
		finished = true
		if stop != nil {
			stop()
		}
		n.stop = nil
		if snap.Err == nil && t.byID[id] == n {
			t.apply(n, snap.Items)
		}
	})
	if !finished {
		n.stop = stop
	} else {
		stop()
	}
}

func (t *folderTree) fail(n *treeNode, err error) {
	n.state = nodeFailed
	if n.holder != nil {
		t.model.PublishItemChanged(n.holder)
	}
	waiters := n.waiters
	n.waiters = nil
	for _, w := range waiters {
		w(false)
	}
	if t.onLoadError != nil {
		t.onLoadError(n, err)
	}
}

// applyListing 用某个文件夹的完整列表更新树上对应的节点（如果该文件夹在树上）。
// 列表加载完成时由主窗口调用，所以进入一个文件夹之后，它在树上的子节点也就有了，不必再请求一次。
func (t *folderTree) applyListing(folderID string, items []boxapi.Item) {
	if n := t.byID[folderID]; n != nil {
		if n.stop != nil { // 树自己也在等这个文件夹：结果已经有了，不用等了
			n.stop()
			n.stop = nil
		}
		t.apply(n, items)
	}
}

// apply 把 items 中的子文件夹设为节点 n 的子节点。已有的子节点对象会被复用（保留它们已加载的子树）。
func (t *folderTree) apply(n *treeNode, items []boxapi.Item) {
	folders := make([]*boxapi.Item, 0, 16)
	for i := range items {
		if items[i].Kind == boxapi.KindFolder {
			folders = append(folders, &items[i])
		}
	}
	sort.SliceStable(folders, func(i, j int) bool {
		a, b := strings.ToLower(folders[i].Name), strings.ToLower(folders[j].Name)
		if a != b {
			return a < b
		}
		return compareID(folders[i].ID, folders[j].ID) < 0
	})

	wasLoaded := n.state == nodeLoaded
	changed := !wasLoaded || len(folders) != len(n.children)
	next := make([]*treeNode, len(folders))
	kept := make(map[*treeNode]bool, len(folders))
	var renamed []*treeNode
	for i, f := range folders {
		c := n.child(f.ID)
		if c == nil {
			c = &treeNode{tree: t, id: f.ID, name: f.Name, parent: n}
			t.byID[f.ID] = c
			changed = true
		} else {
			if c.name != f.Name {
				c.name = f.Name
				renamed = append(renamed, c)
			}
			if !changed && n.children[i] != c {
				changed = true // 顺序变了
			}
		}
		kept[c] = true
		next[i] = c
	}
	for _, c := range n.children {
		if !kept[c] {
			t.forget(c) // 这个子文件夹已不存在
		}
	}

	n.state = nodeLoaded
	if changed {
		expanded := t.view.Expanded(n)
		current, _ := t.view.CurrentItem().(*treeNode)
		n.children = next
		n.holder = nil

		t.suppress++
		t.model.PublishItemsReset(n)
		// 子项全部被替换后，控件会把父节点收起来：恢复展开状态。根节点首次加载后默认展开。
		if len(next) > 0 && (expanded || (!wasLoaded && n.parent == nil)) {
			t.view.SetExpanded(n, true)
		}
		if len(next) == 0 {
			t.model.PublishItemChanged(n) // 让控件重新询问“是否有子项”，去掉展开箭头
		}
		// 重建子项可能让原来选中的后代节点从控件里消失：重新选中它
		if current != nil && !current.placeholder && t.byID[current.id] == current && t.view.CurrentItem() != walk.TreeItem(current) {
			t.view.SetCurrentItem(current)
		}
		t.suppress--
	} else {
		for _, c := range renamed {
			t.model.PublishItemChanged(c)
		}
	}

	waiters := n.waiters
	n.waiters = nil
	for _, w := range waiters {
		w(true)
	}
}

// forget 把节点及其子树从索引中移除，并取消它们进行中的加载。
func (t *folderTree) forget(n *treeNode) {
	if n.stop != nil {
		n.stop()
		n.stop = nil
	}
	for _, w := range n.waiters {
		w(false)
	}
	n.waiters = nil
	if t.byID[n.id] == n {
		delete(t.byID, n.id)
	}
	for _, c := range n.children {
		t.forget(c)
	}
}

// reveal 在树上逐级展开到 path 指向的文件夹并选中它（不触发 onSelect）。
// path 是从最顶层到目标文件夹的完整路径；其中树根之上的部分会被忽略。
// 目标不在这棵树下时（例如起始文件夹不是根目录，而目标在别处），清除树上的选中项。
func (t *folderTree) reveal(path []boxapi.PathEntry) {
	t.revealGen++
	gen := t.revealGen
	root := t.model.root
	if root == nil {
		return
	}
	start := -1
	for i, e := range path {
		if e.ID == root.id {
			start = i
			break
		}
	}
	if start < 0 {
		t.clearSelection()
		return
	}
	t.revealFrom(gen, root, path[start+1:])
}

func (t *folderTree) revealFrom(gen uint64, n *treeNode, rest []boxapi.PathEntry) {
	for len(rest) > 0 {
		if n.state != nodeLoaded {
			// 这一级还没加载：加载完再继续。期间如果用户又去了别处，gen 会变，本次定位作废
			t.ensureLoaded(n, func(ok bool) {
				if gen != t.revealGen {
					return
				}
				if !ok {
					t.selectNode(n)
					return
				}
				t.revealFrom(gen, n, rest)
			})
			return
		}
		c := n.child(rest[0].ID)
		if c == nil {
			break // 路径上的这一级不在树里（列表被截断或刚被删除）：停在已找到的最深一级
		}
		n, rest = c, rest[1:]
	}
	t.selectNode(n)
}

// selectNode 选中节点并滚动到可见位置，不触发 onSelect。
func (t *folderTree) selectNode(n *treeNode) {
	t.suppress++
	defer func() { t.suppress-- }()
	if t.view.CurrentItem() != walk.TreeItem(n) {
		if err := t.view.SetCurrentItem(n); err != nil {
			return
		}
	}
	t.view.EnsureVisible(n)
}

func (t *folderTree) clearSelection() {
	t.suppress++
	win.SendMessage(t.view.Handle(), win.TVM_SELECTITEM, win.TVGN_CARET, 0)
	t.suppress--
}

// node 返回文件夹 ID 对应的树节点；该文件夹不在树上时返回 nil。
func (t *folderTree) node(id string) *treeNode { return t.byID[id] }
