package ui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/lxn/walk"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
)

// ---- 导航 ----

// navigate 进入 path 指向的文件夹（path 是含自身的完整路径）。
// selectID 非空时，列表加载到该条目后选中它；force 为 true 时忽略缓存。
func (mw *mainWindow) navigate(path []boxapi.PathEntry, selectID string, force bool) {
	if mw.app.Session() == nil || len(path) == 0 {
		return
	}
	mw.curPath = append([]boxapi.PathEntry(nil), path...)
	mw.searching = false
	mw.pendingSelect = selectID
	mw.setSearchText("")
	mw.list.setFilter("")
	mw.setLocationColumn(false)
	mw.setMsg("")
	mw.updateCrumbs()

	mw.tree.reveal(mw.curPath)
	// 已缓存的文件夹会在 OpenFolder 返回前就同步回调，切换没有延迟
	mw.app.OpenFolder(mw.currentFolderID(), force, mw.onFolderSnapshot)
	mw.updateActions()
}

func (mw *mainWindow) currentFolderID() string {
	if len(mw.curPath) == 0 {
		return ""
	}
	return mw.curPath[len(mw.curPath)-1].ID
}

func (mw *mainWindow) onFolderSnapshot(snap app.FolderSnapshot) {
	mw.folderState = snap
	mw.fillList(func() { mw.list.setItems(snap.Items) })
	if !snap.Loading {
		// 加载已经结束：等待定位的条目到现在还没出现，就不会再出现了（例如刚被删除）。
		// 不清掉的话，之后每次重建列表都会去找它，反而丢掉当前的选中项
		mw.pendingSelect = ""
	}
	mw.loadMoreBtn.SetVisible(snap.Capped && !snap.Loading)
	mw.updateItemStatus()
	if snap.Err != nil {
		mw.showError(snap.Err)
	}
	// 一次列表请求同时得到了子文件夹：写回树上，展开节点时不必再请求
	if !snap.Loading && snap.Err == nil {
		mw.tree.applyListing(snap.FolderID, snap.Items)
		// 带标记的条目：名称或所在路径变了就更新快照（二期设计 §3.6）
		if snap.FolderID == mw.currentFolderID() {
			mw.app.TouchMarks(joinPath(mw.curPath, ""), snap.Items)
		}
	}
}

// fillList 执行会重建列表的操作，并在前后保持选中项：
// 重建会清空选中状态，这里按条目 ID 把它找回来（或选中等待定位的条目）。
func (mw *mainWindow) fillList(fill func()) {
	keepID := ""
	if it := mw.list.itemAt(mw.listView.CurrentIndex()); it != nil {
		keepID = it.ID
	}
	pending := mw.pendingSelect != ""
	if pending {
		keepID = mw.pendingSelect
	}

	mw.suppressDetail++
	fill()
	if row := mw.list.rowOf(keepID); row >= 0 {
		mw.listView.SetCurrentIndex(row)
		if pending {
			mw.listView.EnsureItemVisible(row)
			mw.pendingSelect = ""
		}
	}
	mw.suppressDetail--
	mw.updateDetail()
	mw.updateActions()
}

func (mw *mainWindow) refresh() {
	if mw.app.Session() == nil || len(mw.curPath) == 0 {
		return
	}
	if mw.searching {
		mw.runSearch(mw.searchText)
		return
	}
	keep := ""
	if it := mw.list.itemAt(mw.listView.CurrentIndex()); it != nil {
		keep = it.ID
	}
	mw.navigate(mw.curPath, keep, true)
}

func (mw *mainWindow) goUp() {
	if mw.searching {
		mw.navigate(mw.curPath, "", false) // 从搜索结果回到所在文件夹
		return
	}
	if len(mw.curPath) > 1 {
		// 回到上级后选中刚才所在的文件夹，方便继续用键盘浏览
		mw.navigate(mw.curPath[:len(mw.curPath)-1], mw.currentFolderID(), false)
	}
}

func (mw *mainWindow) loadMore() {
	if mw.searching || len(mw.curPath) == 0 {
		return
	}
	mw.loadMoreBtn.SetVisible(false)
	mw.app.ContinueFolder(mw.currentFolderID(), mw.onFolderSnapshot)
}

// onTreeSelect 在用户点选树节点时调用。
func (mw *mainWindow) onTreeSelect(n *treeNode) {
	// 推迟到树控件处理完这次选中通知之后再导航：导航会更新这个节点的子项，
	// 不应在通知回调内进行
	mw.Synchronize(func() {
		if mw.tree.node(n.id) != n || mw.app.Session() == nil {
			return
		}
		if !mw.searching && n.id == mw.currentFolderID() {
			return
		}
		path := append([]boxapi.PathEntry(nil), mw.app.Session().RootPath...)
		mw.navigate(append(path, n.path()...), "", false)
	})
}

func (mw *mainWindow) onTreeKey(key walk.Key) {
	if key == walk.KeyBack {
		mw.goUp()
	}
}

// ---- 路径栏 ----

// crumbText 转义路径段，使其可以安全地放进 LinkLabel（SysLink 控件会解析尖括号标签）。
func crumbText(s string) string {
	return strings.NewReplacer("<", "＜", ">", "＞").Replace(s)
}

func (mw *mainWindow) updateCrumbs() {
	if len(mw.curPath) == 0 {
		mw.crumbs.SetText(" ")
		return
	}
	var b strings.Builder
	if mw.searching {
		fmt.Fprintf(&b, strCrumbSearch, crumbText(mw.searchText), crumbText(mw.searchScope))
		b.WriteString(strCrumbSeparator)
		fmt.Fprintf(&b, `<a id="back">%s</a>`, strExitSearch)
		b.WriteString(":  ")
	}
	last := len(mw.curPath) - 1
	for i, e := range mw.curPath {
		if i > 0 {
			b.WriteString(strCrumbSeparator)
		}
		name := crumbText(displayName(e))
		if i == last && !mw.searching {
			b.WriteString(name) // 当前文件夹不做成链接
		} else {
			fmt.Fprintf(&b, `<a id="%d">%s</a>`, i, name)
		}
	}
	mw.crumbs.SetText(b.String())
}

func (mw *mainWindow) onCrumbClicked(link *walk.LinkLabelLink) {
	id := link.Id()
	if id == "back" {
		mw.navigate(mw.curPath, "", false)
		return
	}
	i, err := strconv.Atoi(id)
	if err != nil || i < 0 || i >= len(mw.curPath) {
		return
	}
	selectID := ""
	if i+1 < len(mw.curPath) {
		selectID = mw.curPath[i+1].ID
	}
	mw.navigate(mw.curPath[:i+1], selectID, false)
}

// ---- 搜索框：本地过滤 / Box 搜索 / ID 直达（设计文档 §6.4）----

// setSearchText 由程序设置搜索框内容，不触发过滤。
func (mw *mainWindow) setSearchText(text string) {
	if mw.searchEdit.Text() == text {
		return
	}
	mw.suppressFilter++
	mw.searchEdit.SetText(text)
	mw.suppressFilter--
}

// onSearchTextChanged：输入时即时在已加载的条目中做本地过滤，零延迟、不发请求。
func (mw *mainWindow) onSearchTextChanged() {
	if mw.suppressFilter > 0 {
		return
	}
	text := mw.searchEdit.Text()
	if mw.searching && strings.TrimSpace(text) == mw.searchText {
		text = "" // 搜索框里仍是这次搜索的查询词：不作为过滤条件
	}
	mw.fillList(func() { mw.list.setFilter(text) })
	mw.updateItemStatus()
}

func (mw *mainWindow) onSearchKey(key walk.Key) {
	switch key {
	case walk.KeyReturn:
		mw.submitSearch()
	case walk.KeyEscape:
		if mw.searching {
			mw.navigate(mw.curPath, "", false)
		} else if mw.searchEdit.Text() != "" {
			mw.searchEdit.SetText("")
		}
	case walk.KeyDown:
		mw.listView.SetFocus()
	}
}

// submitSearch 在按 Enter 或点“搜索”时调用。
func (mw *mainWindow) submitSearch() {
	if mw.app.Session() == nil || len(mw.curPath) == 0 {
		return
	}
	text := strings.TrimSpace(mw.searchEdit.Text())
	if text == "" {
		if mw.searching {
			mw.navigate(mw.curPath, "", false)
		}
		return
	}
	if config.IsNumericID(text) {
		mw.lookupID(text)
		return
	}
	mw.runSearch(text)
}

// lookupID 是 ID 直达：先按文件 ID 查，404 再按文件夹 ID 查；都没有则退回按名称搜索
// （纯数字也可能是文件夹名，例如 20240614）。
func (mw *mainWindow) lookupID(id string) {
	mw.setMsg(fmt.Sprintf(strStatusLookup, id))
	mw.app.Lookup(id, func(d *boxapi.Detail, err error) {
		switch {
		case err == nil:
			mw.locateDetail(d)
			mw.setMsg(fmt.Sprintf(strStatusLocated, d.Name, d.ID))
		case boxapi.IsNotFound(err):
			mw.runSearch(id)
			mw.setMsg(fmt.Sprintf(strStatusLookupMiss, id))
		default:
			mw.showError(err)
		}
	})
}

func (mw *mainWindow) runSearch(text string) {
	q := boxapi.SearchQuery{Query: text, IncludeContent: mw.contentCheck.Checked()}
	mw.searchScope = strScopeAll
	if mw.scopeCombo.CurrentIndex() == 0 {
		q.AncestorFolderID = mw.currentFolderID()
		if q.AncestorFolderID != "0" {
			mw.searchScope = displayName(mw.curPath[len(mw.curPath)-1])
		}
	}
	switch mw.typeCombo.CurrentIndex() {
	case 1:
		q.Type = "file"
	case 2:
		q.Type = "folder"
	}
	for _, ext := range strings.FieldsFunc(mw.extEdit.Text(), func(r rune) bool { return r == ',' || r == ' ' || r == ';' || r == '，' }) {
		if ext = strings.TrimPrefix(strings.TrimSpace(ext), "."); ext != "" {
			q.Extensions = append(q.Extensions, ext)
		}
	}

	mw.searching = true
	mw.searchText = text
	mw.pendingSelect = ""
	mw.setSearchText(text)
	mw.list.setFilter("")
	mw.setLocationColumn(true)
	mw.loadMoreBtn.SetVisible(false)
	mw.setMsg("")
	mw.updateCrumbs()
	mw.app.Search(q, mw.onSearchSnapshot)
	mw.updateActions()
}

func (mw *mainWindow) onSearchSnapshot(s app.SearchSnapshot) {
	mw.searchState = s
	mw.fillList(func() { mw.list.setHits(s.Hits) })
	mw.updateItemStatus()
	if s.Err != nil {
		mw.showError(s.Err)
	}
}

// onLastSearchRowShown：搜索结果的最后一行进入可见区域，说明滚动到底了，自动加载下一页。
// 这个回调发生在列表索取单元格内容的过程中，所以推迟到之后再发起加载。
func (mw *mainWindow) onLastSearchRowShown() {
	if mw.moreScheduled || !mw.searching || !mw.searchState.More || mw.searchState.Loading {
		return
	}
	mw.moreScheduled = true
	mw.Synchronize(func() {
		mw.moreScheduled = false
		mw.app.SearchMore()
	})
}

func (mw *mainWindow) setLocationColumn(visible bool) {
	col := mw.listView.Columns().At(colLocation)
	if col.Visible() != visible {
		col.SetVisible(visible)
	}
}

// updateItemStatus 更新状态栏的条目计数。
func (mw *mainWindow) updateItemStatus() {
	if len(mw.curPath) == 0 {
		mw.sbItems.SetText("")
		return
	}
	shown, total := mw.list.RowCount(), mw.list.total()
	var text string
	switch {
	case mw.searching && mw.searchState.Loading && total == 0:
		text = fmt.Sprintf(strStatusSearching, mw.searchText)
	case mw.searching:
		text = fmt.Sprintf(strStatusSearchDone, mw.searchText, total, mw.searchState.Total)
		if shown != total {
			text += "，" + fmt.Sprintf(strStatusItemsOf, shown, total)
		}
	case mw.folderState.Loading:
		text = fmt.Sprintf(strStatusLoading, total)
	case mw.folderState.Capped:
		text = fmt.Sprintf(strStatusCapped, total)
	case shown != total:
		text = fmt.Sprintf(strStatusItemsOf, shown, total)
	default:
		text = fmt.Sprintf(strStatusItems, total)
	}
	if n := len(mw.listView.SelectedIndexes()); n > 1 {
		text += fmt.Sprintf(strStatusSelected, n)
	}
	mw.sbItems.SetText(text)
}

// ---- 列表操作 ----

func (mw *mainWindow) onListSelectionChanged() {
	if mw.suppressDetail > 0 {
		return
	}
	mw.updateDetail()
	mw.updateItemStatus()
	mw.updateActions()
}

func (mw *mainWindow) onListKey(key walk.Key) {
	switch {
	case key == walk.KeyBack:
		mw.goUp()
	case key == walk.KeyC && walk.ControlDown():
		mw.copyNames()
	case key == walk.KeyDelete:
		mw.deleteSelected() // 开关关闭或在搜索结果里时什么都不做
	case key == walk.KeyEscape && mw.searching:
		mw.navigate(mw.curPath, "", false)
	}
}

// selectedRows 返回选中的行；没有多选时退回到当前行。
func (mw *mainWindow) selectedRows() []int {
	rows := mw.listView.SelectedIndexes()
	if len(rows) == 0 {
		if i := mw.listView.CurrentIndex(); i >= 0 {
			rows = []int{i}
		}
	}
	return rows
}

func (mw *mainWindow) selectedItems() []boxapi.Item {
	rows := mw.selectedRows()
	items := make([]boxapi.Item, 0, len(rows))
	for _, row := range rows {
		if it := mw.list.itemAt(row); it != nil {
			items = append(items, *it)
		}
	}
	return items
}

// pathOfRow 返回某一行的完整路径文本。
func (mw *mainWindow) pathOfRow(row int) string {
	it := mw.list.itemAt(row)
	if it == nil {
		return ""
	}
	if h := mw.list.hitAt(row); h != nil {
		return joinPath(h.Path, it.Name)
	}
	return joinPath(mw.curPath, it.Name)
}

// activateCurrent 处理双击或 Enter：文件夹 → 进入；文件 → 下载；搜索结果 → 定位。
func (mw *mainWindow) activateCurrent() {
	row := mw.listView.CurrentIndex()
	it := mw.list.itemAt(row)
	if it == nil {
		return
	}
	if mw.searching {
		mw.locateRow(row)
		return
	}
	switch it.Kind {
	case boxapi.KindFolder:
		path := append(append([]boxapi.PathEntry(nil), mw.curPath...), boxapi.PathEntry{ID: it.ID, Name: it.Name})
		mw.navigate(path, "", false)
	case boxapi.KindFile:
		mw.downloadSelected(false)
	}
}

func (mw *mainWindow) locateCurrent() {
	mw.locateRow(mw.listView.CurrentIndex())
}

// locateRow 定位搜索结果：按它的路径在树上逐级展开到所在文件夹，并在列表中选中它。
func (mw *mainWindow) locateRow(row int) {
	h := mw.list.hitAt(row)
	if h == nil {
		return // 文件夹视图里的条目本来就在它所在的文件夹中
	}
	if len(h.Path) == 0 {
		mw.lookupID(h.ID) // 搜索结果没带路径（少见）：按 ID 查一次
		return
	}
	mw.navigate(h.Path, h.ID, false)
}

// locateDetail 定位 ID 直达查到的条目：文件 → 进入其所在文件夹并选中；文件夹 → 直接进入。
func (mw *mainWindow) locateDetail(d *boxapi.Detail) {
	if d.Kind == boxapi.KindFolder {
		path := append(append([]boxapi.PathEntry(nil), d.Path...), boxapi.PathEntry{ID: d.ID, Name: d.Name})
		mw.navigate(path, "", false)
		return
	}
	if len(d.Path) == 0 {
		return
	}
	mw.navigate(d.Path, d.ID, false)
}

func (mw *mainWindow) copyNames() {
	var parts []string
	for _, it := range mw.selectedItems() {
		parts = append(parts, it.Name)
	}
	mw.copyText(strings.Join(parts, "\r\n"))
}

func (mw *mainWindow) copyIDs() {
	var parts []string
	for _, it := range mw.selectedItems() {
		parts = append(parts, it.ID)
	}
	mw.copyText(strings.Join(parts, "\r\n"))
}

func (mw *mainWindow) copyPaths() {
	var parts []string
	for _, row := range mw.selectedRows() {
		if p := mw.pathOfRow(row); p != "" {
			parts = append(parts, p)
		}
	}
	mw.copyText(strings.Join(parts, "\r\n"))
}

// ---- 详细信息面板（设计文档 §6.3）----

func (mw *mainWindow) updateDetail() {
	rows := mw.listView.SelectedIndexes()
	if len(rows) == 0 {
		if i := mw.listView.CurrentIndex(); i >= 0 && mw.list.itemAt(i) != nil {
			rows = []int{i}
		}
	}
	switch {
	case len(rows) == 0:
		mw.detailCur = detailState{}
		mw.setDetailKey("")
		mw.app.CancelDetail()
		mw.detail.clear(strDetailEmpty)
		return
	case len(rows) > 1:
		var total int64
		for _, r := range rows {
			if it := mw.list.itemAt(r); it != nil && it.Kind == boxapi.KindFile {
				total += it.Size
			}
		}
		mw.detailCur = detailState{}
		mw.setDetailKey("")
		mw.app.CancelDetail()
		mw.detail.clear(fmt.Sprintf(strDetailMulti, len(rows), formatSize(total)))
		return
	}

	it := mw.list.itemAt(rows[0])
	if it == nil {
		return
	}
	key := fmt.Sprintf("%d:%s:%s", it.Kind, it.ID, it.ETag)
	if key == mw.detailKey {
		return // 还是同一项（例如列表分页加载时的重建）：不重复请求、不闪烁
	}
	mw.setDetailKey(key)

	typeName := mw.shell.forItem(it.Kind, it.Name).typeName
	fullPath := mw.pathOfRow(rows[0])
	item := *it
	// 先用列表里已有的信息填充，面板立刻有内容；详情返回后再替换。
	// 详情请求带 200 ms 防抖，并按 id + etag 缓存。本地标记两种情况都立即显示。
	mw.detailCur = detailState{valid: true, item: item, typeName: typeName, fullPath: fullPath}
	mw.renderDetail()
	mw.app.Detail(item.Kind, item.ID, item.ETag, func(d *boxapi.Detail, err error) {
		if key != mw.detailKey {
			return
		}
		if err != nil {
			mw.showError(err)
			return
		}
		mw.detailCur.full = d
		mw.renderDetail()
	})
}

func (mw *mainWindow) setDetailKey(key string) { mw.detailKey = key }

// styleDetailCell 把分组标题行显示为粗体加浅色底。
func (mw *mainWindow) styleDetailCell(style *walk.CellStyle) {
	row := style.Row()
	if row < 0 || row >= len(mw.detail.rows) {
		return
	}
	if mw.detail.rows[row].hint {
		style.TextColor = walk.RGB(110, 110, 110)
		return
	}
	if !mw.detail.rows[row].header {
		return
	}
	style.BackgroundColor = walk.RGB(232, 238, 247)
	if mw.boldFont != nil {
		style.Font = mw.boldFont
	}
}

func (mw *mainWindow) copyDetailID()   { mw.copyText(mw.detail.id) }
func (mw *mainWindow) copyDetailPath() { mw.copyText(mw.detail.path) }
func (mw *mainWindow) copyDetailAll()  { mw.copyText(mw.detail.text()) }

func (mw *mainWindow) copyDetailValue() {
	row := mw.detailView.CurrentIndex()
	if row >= 0 && row < len(mw.detail.rows) && !mw.detail.rows[row].header && !mw.detail.rows[row].hint {
		mw.copyText(mw.detail.rows[row].value)
	}
}
