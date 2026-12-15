package ui

import (
	"fmt"

	"github.com/lxn/walk"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

// 本文件是本地标记（二期设计 §4、§5）在主窗口上的入口：编辑备注、收藏、打开“查看收藏夹”、
// 定位收藏项、备注列和收藏列的显隐、标记变化后的刷新，以及详情面板里“本地标记”分组的重绘。

// detailState 是详情面板当前显示的单个条目，供标记变化时重绘使用。
type detailState struct {
	valid    bool
	item     boxapi.Item
	typeName string
	fullPath string
	full     *boxapi.Detail // 详情请求返回之前为 nil，此时显示预览
}

// renderDetail 按当前条目和它的本地标记重新生成详情面板的内容。
func (mw *mainWindow) renderDetail() {
	c := &mw.detailCur
	if !c.valid {
		return
	}
	var mk *marks.Mark
	if m, ok := mw.app.MarkOf(c.item.Kind, c.item.ID); ok {
		mk = &m
	}
	if c.full != nil {
		rows, path := detailRows(c.full, c.typeName, mk)
		mw.detail.set(rows, c.full.ID, path)
		return
	}
	mw.detail.set(previewRows(&c.item, c.typeName, c.fullPath, mk), c.item.ID, c.fullPath)
}

// updateMarkActions 按当前状态启用或禁用标记相关的菜单项，并更新随状态变化的文字。
// 编辑备注、收藏：已连接、有选中项、标记可修改；不需要写操作开关（二期设计 §4.2、§5.1）。
func (mw *mainWindow) updateMarkActions() {
	editable := mw.app.MarksEditable() && len(mw.curPath) > 0
	n, remove := mw.selectionFavState()
	can := editable && n > 0
	mw.actEditNote.SetEnabled(can)
	mw.actCtxEditNote.SetEnabled(can)
	mw.actFav.SetEnabled(can)
	mw.actCtxFav.SetEnabled(can)
	mw.actFav.SetText(favActionText(remove, true))
	mw.actCtxFav.SetText(favActionText(remove, false))

	// “收藏夹”菜单：未连接时两项都置灰；根文件夹不能收藏
	mw.actViewFavs.SetEnabled(mw.app.MarksAvailable() && len(mw.curPath) > 0)
	cur, ok := mw.currentFolderTarget()
	mw.actFavCur.SetEnabled(editable && ok)
	if ok && cur.fav {
		mw.actFavCur.SetText(strMenuUnfavCur)
	} else {
		mw.actFavCur.SetText(strMenuFavCur)
	}
}

// selectionFavState 返回列表里选中的条目数，以及它们是否全部已收藏。
// 选中状态每次变化都会调用，所以只查标记，不拼路径。
func (mw *mainWindow) selectionFavState() (n int, all bool) {
	all = true
	for _, row := range mw.selectedRows() {
		it := mw.list.itemAt(row)
		if it == nil {
			continue
		}
		n++
		if mk, _ := mw.app.MarkOf(it.Kind, it.ID); !mk.Fav {
			all = false
		}
	}
	return n, all && n > 0
}

// selectedTargets 返回列表里选中的条目（文件夹视图和搜索结果都可以）。
func (mw *mainWindow) selectedTargets() []noteTarget {
	rows := mw.selectedRows()
	out := make([]noteTarget, 0, len(rows))
	for _, row := range rows {
		it := mw.list.itemAt(row)
		if it == nil {
			continue
		}
		folder := joinPath(mw.curPath, "")
		if h := mw.list.hitAt(row); h != nil {
			folder = joinPath(h.Path, "")
		}
		mk, _ := mw.app.MarkOf(it.Kind, it.ID)
		out = append(out, noteTarget{item: *it, path: mw.pathOfRow(row), folder: folder, note: mk.Note, fav: mk.Fav})
	}
	return out
}

// currentFolderTarget 返回正在浏览的文件夹本身（“收藏当前文件夹”的对象，二期设计 §5.1）。
// 未连接或在根文件夹（ID 0）时返回 false：根文件夹不能收藏。
func (mw *mainWindow) currentFolderTarget() (noteTarget, bool) {
	if len(mw.curPath) == 0 {
		return noteTarget{}, false
	}
	cur := mw.curPath[len(mw.curPath)-1]
	if cur.ID == "0" {
		return noteTarget{}, false
	}
	mk, _ := mw.app.MarkOf(boxapi.KindFolder, cur.ID)
	return noteTarget{
		item:   boxapi.Item{ID: cur.ID, Name: cur.Name, Kind: boxapi.KindFolder},
		path:   joinPath(mw.curPath, ""),
		folder: joinPath(mw.curPath[:len(mw.curPath)-1], ""),
		note:   mk.Note,
		fav:    mk.Fav,
	}, true
}

// editNotes 打开编辑备注对话框（F2、“文件”菜单、右键菜单，二期设计 §4.2）。
// 备注只保存在本地，不向 Box 发请求。
func (mw *mainWindow) editNotes() {
	if !mw.app.MarksEditable() {
		return
	}
	mw.editNotesOf(mw, mw.selectedTargets())
}

// editNotesOf 对 targets 打开编辑备注对话框并保存结果。owner 是对话框的所有者：
// 主窗口，或“查看收藏夹”对话框（§5.4，多选时即批量编辑）。
func (mw *mainWindow) editNotesOf(owner walk.Form, targets []noteTarget) {
	e := &noteEdit{targets: targets}
	if len(e.targets) == 0 {
		return
	}
	action, text := runNoteDialog(owner, e)
	switch action {
	case noteSave:
		if _, err := mw.app.SetNote(e.markTargets(), text); err != nil {
			mw.showError(err)
			return
		}
		mw.setMsg(strNoteSaved)
	case noteClear:
		n, err := mw.app.ClearNotes(e.markTargets())
		if err != nil {
			mw.showError(err)
			return
		}
		mw.setMsg(fmt.Sprintf(strNoteCleared, n))
	}
}

// toggleFavorites 收藏或取消收藏列表里选中的条目（Ctrl+D、“文件”菜单、右键菜单，二期设计 §5.1）。
func (mw *mainWindow) toggleFavorites() {
	if !mw.app.MarksEditable() || len(mw.curPath) == 0 {
		return
	}
	mw.applyFavorite(mw.selectedTargets())
}

// toggleCurrentFolderFav 收藏或取消收藏正在浏览的文件夹本身（“收藏夹”菜单）。
func (mw *mainWindow) toggleCurrentFolderFav() {
	if !mw.app.MarksEditable() {
		return
	}
	if t, ok := mw.currentFolderTarget(); ok {
		mw.applyFavorite([]noteTarget{t})
	}
}

// applyFavorite 按二期设计 §5.1 的规则收藏或取消收藏：条目全部已收藏时取消收藏，
// 否则收藏其中还没收藏的。立即生效，不确认；结果显示在状态栏。
func (mw *mainWindow) applyFavorite(targets []noteTarget) {
	if len(targets) == 0 {
		return
	}
	fav := !allFav(targets)
	n, err := mw.app.SetFavorite(toMarkTargets(targets), fav)
	if err != nil {
		mw.showError(err)
		return
	}
	mw.setMsg(favResultText(fav, n))
}

// openFavorites 打开“查看收藏夹”对话框（Ctrl+B，二期设计 §5.4）；选择了“定位”时，
// 对话框关闭之后定位那一项。
func (mw *mainWindow) openFavorites() {
	sess := mw.app.Session()
	if sess == nil || !mw.app.MarksAvailable() || mw.favDlg != nil {
		return
	}
	if e, ok := mw.runFavDialog(sess.Profile.Name); ok {
		mw.locateMark(e)
	}
}

// locateMark 定位收藏项（二期设计 §5.5）：按记录的类型和 ID 向 Box 取一次详情，成功后
// 文件夹直接进入，文件或 Web 链接进入它所在的文件夹并选中它（复用 ID 直达的定位逻辑）。
// 这是“查找”而不是导航：查找期间和失败之后，当前视图保持不变。
func (mw *mainWindow) locateMark(e app.MarkEntry) {
	name := e.Mark.Name
	if name == "" {
		name = e.ID
	}
	mw.setMsg(fmt.Sprintf(strFavLocating, name))
	mw.app.LookupKind(e.Kind, e.ID, func(d *boxapi.Detail, err error) {
		if err != nil {
			mw.showError(newLocateError(e.ID, err)) // 404 / 403 带上 ID 提示，其余按通常的错误处理
			return
		}
		mw.locateDetail(d)
		mw.setMsg(fmt.Sprintf(strStatusLocated, d.Name, d.ID))
	})
}

// onMarksChanged 在标记变化后刷新列表、详情面板、菜单项，以及打开中的“查看收藏夹”对话框。
func (mw *mainWindow) onMarksChanged() {
	if mw.list.dependsOnMarks() {
		// 行的顺序或去留可能变化：重建列表（保持当前行）
		mw.fillList(func() { mw.list.rebuild() })
		mw.updateItemStatus()
	} else {
		// 只重绘，保持多选状态和滚动位置
		mw.listView.Invalidate()
	}
	mw.renderDetail()
	mw.updateActions()
	if mw.favDlg != nil {
		mw.favDlg.refresh()
	}
}

// onMarksSaveFailed 在标记写盘失败时于状态栏报错。改动仍在内存里，下次改动或退出时再试。
func (mw *mainWindow) onMarksSaveFailed(err error) {
	mw.showError(err)
}

func (mw *mainWindow) toggleNoteColumn() {
	mw.listView.Columns().At(colNote).SetVisible(mw.actShowNote.Checked())
}

func (mw *mainWindow) toggleFavColumn() {
	mw.listView.Columns().At(colFav).SetVisible(mw.actShowFav.Checked())
}

// showMarksReport 在启动时提示读入标记文件遇到的问题（二期设计 §3.4）。
func (mw *mainWindow) showMarksReport() {
	if mw.opts.Marks == nil {
		return
	}
	if text := marksReportText(mw.opts.MarksReport, mw.opts.Marks.Path()); text != "" {
		walk.MsgBox(mw, appTitle, text, walk.MsgBoxIconWarning)
	}
}

// saveMarksOnExit 在退出时同步保存标记；仍然失败时提示（否则使用者不知道备注没存上）。
// 此时主窗口已经销毁，提示框没有所有者。
func saveMarksOnExit(a *app.App) {
	if err := a.SaveMarksNow(); err != nil {
		walk.MsgBox(nil, appTitle, fmt.Sprintf(strMarksExitFailed, marksErrText(err)), walk.MsgBoxIconWarning)
	}
}
