package ui

import (
	"fmt"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

// noteAction 是编辑备注对话框的结果。
type noteAction int

const (
	noteCancel noteAction = iota
	noteSave
	noteClear
)

// 多选时列出的名称个数上限。
const noteNamesShown = 5

// runNoteDialog 显示编辑备注对话框（二期设计 §4.2），返回用户的选择和输入的文本。
//
// 三个按钮各管一件事：“保存”（默认按钮）把备注设为输入的内容，“清除备注”删除备注，
// “取消”不做任何修改。空文本不代表删除，所以输入框为空时按 Enter 什么也不发生。
func runNoteDialog(owner walk.Form, e *noteEdit) (noteAction, string) {
	if len(e.targets) == 0 {
		return noteCancel, ""
	}
	var (
		dlg                          *walk.Dialog
		input                        *walk.LineEdit
		counter, overwrite           *walk.Label
		saveBtn, clearBtn, cancelBtn *walk.PushButton
	)
	action, text := noteCancel, ""

	update := func() {
		if input == nil || counter == nil || saveBtn == nil {
			return // 控件创建过程中触发的变化通知
		}
		t := input.Text()
		counter.SetText(noteCounter(t))
		saveBtn.SetEnabled(e.canSave(t))
		if overwrite != nil {
			overwrite.SetText(e.overwriteText(t))
		}
	}

	var children []Widget
	if !e.multi() {
		t := &e.targets[0]
		bold := Font{Family: owner.Font().Family(), PointSize: owner.Font().PointSize(), Bold: true}
		children = append(children, Composite{
			Layout: Grid{Columns: 2, Margins: Margins{Left: 12, Top: 6, Right: 0, Bottom: 6}},
			Children: []Widget{
				Label{Text: strNoteType},
				Label{Text: kindName(t.item.Kind)},
				Label{Text: strNoteName},
				Label{Text: t.item.Name, Font: bold, NoPrefix: true},
				Label{Text: strNotePath},
				Label{Text: t.path, EllipsisMode: EllipsisPath, NoPrefix: true},
				Label{Text: strNoteID},
				Label{Text: t.item.ID},
			},
		})
	} else {
		children = append(children,
			Label{Text: e.selectionText()},
			Composite{
				Layout: VBox{Margins: Margins{Left: 12, Top: 2, Right: 0, Bottom: 6}},
				Children: []Widget{
					TextLabel{Text: e.namesText(noteNamesShown), NoPrefix: true},
				},
			},
		)
	}
	children = append(children, Composite{
		Layout: HBox{MarginsZero: true},
		Children: []Widget{
			Label{Text: strNoteLabel},
			LineEdit{AssignTo: &input, MaxLength: marks.MaxNoteLen, OnTextChanged: update},
			Label{AssignTo: &counter, MinSize: Size{Width: 64}, TextAlignment: AlignFar},
		},
	})
	if e.multi() {
		children = append(children, Label{AssignTo: &overwrite})
	}
	children = append(children,
		Label{Text: strNoteHint},
		VSpacer{},
		Composite{
			Layout: HBox{MarginsZero: true},
			Children: []Widget{
				HSpacer{},
				PushButton{AssignTo: &saveBtn, Text: strNoteSave, OnClicked: func() {
					// walk 按 Enter 时不看默认按钮是否可用，这里再核对一次
					if !e.canSave(input.Text()) {
						return
					}
					action, text = noteSave, input.Text()
					dlg.Accept()
				}},
				PushButton{AssignTo: &clearBtn, Text: strNoteClear, OnClicked: func() {
					if !e.canClear() {
						return
					}
					action = noteClear
					dlg.Accept()
				}},
				PushButton{AssignTo: &cancelBtn, Text: strNoteCancel, OnClicked: func() { dlg.Cancel() }},
			},
		},
	)

	minSize := Size{Width: 560, Height: 240}
	if e.multi() {
		minSize.Height = 300
	}
	if err := (Dialog{
		AssignTo:      &dlg,
		Icon:          owner.Icon(),
		Title:         strNoteTitle,
		DefaultButton: &saveBtn,
		CancelButton:  &cancelBtn,
		MinSize:       minSize,
		Layout:        VBox{},
		Children:      children,
	}).Create(owner); err != nil {
		return noteCancel, ""
	}
	input.SetText(e.initialText())
	clearBtn.SetEnabled(e.canClear())
	update()
	// 窗口显示之后才能设置焦点：落在输入框并全选已有的备注
	dlg.Starting().Attach(func() {
		input.SetFocus()
		input.SetTextSelection(0, -1)
	})
	if dlg.Run() != walk.DlgCmdOK {
		return noteCancel, ""
	}
	return action, text
}

// ---- “查看收藏夹”对话框（二期设计 §5.4）----

// favDialog 是打开中的“查看收藏夹”对话框。它是模态的；打开期间标记有变化时（对话框里的操作，
// 或保存时合并进了别的进程的改动），主窗口的 onMarksChanged 调用 refresh 更新表格。
type favDialog struct {
	mw    *mainWindow
	model *favModel

	dlg                                             *walk.Dialog
	tv                                              *walk.TableView
	summary                                         *walk.Label
	locateBtn, noteBtn, favBtn, removeBtn, closeBtn *walk.PushButton

	located *app.MarkEntry // 选择了“定位”的记录
}

// markRef 标识一条标记记录（用于在表格重置前后保持选中项）。
type markRef struct {
	kind boxapi.Kind
	id   string
}

// runFavDialog 显示“查看收藏夹”对话框。内容全部来自本地标记，打开对话框不发请求。
// 选择“定位”（按钮、双击或 Enter）时对话框关闭，返回那一条记录；直接关闭时 ok 为 false。
// 其余操作完成后对话框不关闭，表格和主窗口同步更新。
func (mw *mainWindow) runFavDialog(connName string) (located app.MarkEntry, ok bool) {
	d := &favDialog{mw: mw, model: newFavModel()}
	d.model.setEntries(mw.app.MarkEntries())
	var showFav *walk.RadioButton
	var filter *walk.LineEdit

	decl := Dialog{
		AssignTo:      &d.dlg,
		Icon:          mw.Icon(),
		Title:         fmt.Sprintf(strFavTitle, connName),
		DefaultButton: &d.locateBtn,
		CancelButton:  &d.closeBtn,
		MinSize:       Size{Width: 920, Height: 480},
		Layout:        VBox{},
		Children: []Widget{
			Composite{
				Layout: HBox{MarginsZero: true, Spacing: 8},
				Children: []Widget{
					Label{Text: strFavShow},
					RadioButton{AssignTo: &showFav, Text: strFavShowFav, OnClicked: func() { d.setShow(favShowFav) }},
					RadioButton{Text: strFavShowNote, OnClicked: func() { d.setShow(favShowNote) }},
					RadioButton{Text: strFavShowAll, OnClicked: func() { d.setShow(favShowAll) }},
					HSpacer{},
					Label{Text: strFavFilter},
					LineEdit{AssignTo: &filter, MinSize: Size{Width: 220}, MaxSize: Size{Width: 220}, OnTextChanged: func() {
						if filter != nil {
							d.setFilter(filter.Text())
						}
					}},
				},
			},
			TableView{
				AssignTo:       &d.tv,
				Model:          d.model,
				MultiSelection: true,
				Columns: []TableViewColumn{
					{Title: strColFav, Width: favColWidth, Alignment: AlignCenter},
					{Title: strColName, Width: 180},
					{Title: strColType, Width: 70},
					{Title: strColLocation, Width: 200},
					{Title: strColNote, Width: 210},
					{Title: strColID, Width: 110},
					{Title: strFavColState, Width: 60},
				},
				OnItemActivated:          d.locate,
				OnCurrentIndexChanged:    d.updateButtons,
				OnSelectedIndexesChanged: d.updateButtons,
			},
			Label{AssignTo: &d.summary},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					PushButton{AssignTo: &d.locateBtn, Text: strFavLocate, OnClicked: d.locate},
					PushButton{AssignTo: &d.noteBtn, Text: strCtxEditNote, OnClicked: d.editNotes},
					// 文字随选中项在“添加到收藏”和“取消收藏”之间切换：按较长的一种留出宽度
					PushButton{AssignTo: &d.favBtn, Text: strFavAdd, MinSize: Size{Width: 96}, OnClicked: d.toggleFav},
					PushButton{AssignTo: &d.removeBtn, Text: strFavRemoveMarks, OnClicked: d.removeMarks},
					HSpacer{},
					PushButton{AssignTo: &d.closeBtn, Text: strFavClose, OnClicked: func() { d.dlg.Cancel() }},
				},
			},
		},
	}
	if err := decl.Create(mw); err != nil {
		mw.showError(err)
		return app.MarkEntry{}, false
	}
	// 与主窗口的表格一样：模型重置后补一次整表重绘（设计文档 §16.3）
	d.model.RowsReset().Attach(func() { d.tv.Invalidate() })
	// walk 设置模型时按第 0 列（★）排序：改回默认的按名称排序（文件夹在前），列头的箭头随之移过去
	d.model.Sort(favColName, walk.SortAscending)
	showFav.SetChecked(true) // 每次打开都回到“收藏”
	d.updateButtons()

	mw.favDlg = d
	defer func() { mw.favDlg = nil }()
	// 窗口显示之后才能设置焦点：落在表格上，并选中第一行，方向键选择、Enter 定位
	d.dlg.Starting().Attach(func() {
		d.tv.SetFocus()
		if d.model.RowCount() > 0 {
			d.tv.SetCurrentIndex(0)
		}
	})
	if d.dlg.Run() != walk.DlgCmdOK || d.located == nil {
		return app.MarkEntry{}, false
	}
	return *d.located, true
}

// selectedRows 返回选中的行；没有多选时退回到当前行（与主窗口的列表相同）。
func (d *favDialog) selectedRows() []int {
	rows := d.tv.SelectedIndexes()
	if len(rows) == 0 {
		if i := d.tv.CurrentIndex(); i >= 0 && d.model.entryAt(i) != nil {
			rows = []int{i}
		}
	}
	return rows
}

// targets 返回选中的记录（作为操作对象）。
func (d *favDialog) targets() []noteTarget {
	rows := d.selectedRows()
	out := make([]noteTarget, 0, len(rows))
	for _, row := range rows {
		if e := d.model.entryAt(row); e != nil {
			out = append(out, entryTarget(e))
		}
	}
	return out
}

// updateButtons 按选中项更新按钮的可用状态和文字，以及汇总行。
func (d *favDialog) updateButtons() {
	if d.tv == nil || d.removeBtn == nil {
		return // 控件创建过程中触发的通知
	}
	targets := d.targets()
	can := d.mw.app.MarksEditable() && len(targets) > 0
	d.locateBtn.SetEnabled(len(targets) == 1)
	d.noteBtn.SetEnabled(can)
	d.favBtn.SetEnabled(can)
	d.favBtn.SetText(favActionText(allFav(targets), false))
	d.removeBtn.SetEnabled(can)
	d.summary.SetText(d.model.summary())
}

// keepSelection 执行会重置表格的操作，并在前后按记录保持选中项（重置会清空选中状态）。
func (d *favDialog) keepSelection(reset func()) {
	if d.tv == nil || d.removeBtn == nil {
		reset() // 控件创建过程中触发的通知
		return
	}
	var keep []markRef
	for _, row := range d.selectedRows() {
		if e := d.model.entryAt(row); e != nil {
			keep = append(keep, markRef{e.Kind, e.ID})
		}
	}
	reset()
	var rows []int
	for _, k := range keep {
		if row := d.model.rowOf(k.kind, k.id); row >= 0 {
			rows = append(rows, row)
		}
	}
	switch {
	case len(rows) == 1:
		d.tv.SetCurrentIndex(rows[0])
	case len(rows) > 1:
		d.tv.SetSelectedIndexes(rows)
	}
	d.updateButtons()
}

// refresh 在标记有变化后重新读取记录（不发请求）。
func (d *favDialog) refresh() {
	d.keepSelection(func() { d.model.setEntries(d.mw.app.MarkEntries()) })
}

func (d *favDialog) setShow(v favView) {
	d.keepSelection(func() { d.model.setShow(v) })
}

func (d *favDialog) setFilter(text string) {
	d.keepSelection(func() { d.model.setFilter(text) })
}

// locate 选择“定位”：只在选中一项时有效（Enter 时 walk 不看按钮是否可用，这里再核对一次）。
func (d *favDialog) locate() {
	rows := d.selectedRows()
	if len(rows) != 1 {
		return
	}
	e := d.model.entryAt(rows[0])
	if e == nil {
		return
	}
	located := *e
	d.located = &located
	d.dlg.Accept()
}

func (d *favDialog) editNotes() {
	if d.mw.app.MarksEditable() {
		d.mw.editNotesOf(d.dlg, d.targets())
	}
}

func (d *favDialog) toggleFav() {
	if d.mw.app.MarksEditable() {
		d.mw.applyFavorite(d.targets())
	}
}

// removeMarks 删除选中项的全部标记（收藏和备注一起）；选中项里有备注时先确认，默认按钮为“否”。
func (d *favDialog) removeMarks() {
	targets := d.targets()
	if !d.mw.app.MarksEditable() || len(targets) == 0 {
		return
	}
	if text, ask := removeMarksConfirm(targets); ask {
		if walk.MsgBox(d.dlg, strConfirmTitle, text,
			walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2) != win.IDYES {
			return
		}
	}
	n, err := d.mw.app.RemoveMarks(toMarkTargets(targets))
	if err != nil {
		d.mw.showError(err)
		return
	}
	d.mw.setMsg(fmt.Sprintf(strMarksRemoved, n))
}
