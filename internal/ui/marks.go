package ui

import (
	"fmt"

	"github.com/lxn/walk"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

// 本文件是本地标记（二期设计 §4）在主窗口上的入口：编辑备注、备注列的显隐、
// 标记变化后的刷新，以及详情面板里“本地标记”分组的重绘。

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

// updateMarkActions 按当前状态启用或禁用标记相关的菜单项。
func (mw *mainWindow) updateMarkActions() {
	can := mw.app.MarksEditable() && len(mw.curPath) > 0 && len(mw.selectedItems()) > 0
	mw.actEditNote.SetEnabled(can)
	mw.actCtxEditNote.SetEnabled(can)
}

// noteTargets 返回列表里选中的条目（文件夹视图和搜索结果都可以）。
func (mw *mainWindow) noteTargets() []noteTarget {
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
		out = append(out, noteTarget{item: *it, path: mw.pathOfRow(row), folder: folder, note: mk.Note})
	}
	return out
}

// editNotes 打开编辑备注对话框（F2、“文件”菜单、右键菜单，二期设计 §4.2）。
// 备注只保存在本地，不向 Box 发请求。
func (mw *mainWindow) editNotes() {
	if !mw.app.MarksEditable() {
		return
	}
	e := &noteEdit{targets: mw.noteTargets()}
	if len(e.targets) == 0 {
		return
	}
	action, text := runNoteDialog(mw, e)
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

// onMarksChanged 在标记变化后刷新列表、详情面板和菜单项。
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
}

// onMarksSaveFailed 在标记写盘失败时于状态栏报错。改动仍在内存里，下次改动或退出时再试。
func (mw *mainWindow) onMarksSaveFailed(err error) {
	mw.showError(err)
}

func (mw *mainWindow) toggleNoteColumn() {
	mw.listView.Columns().At(colNote).SetVisible(mw.actShowNote.Checked())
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
