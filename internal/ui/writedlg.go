package ui

import (
	"fmt"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
)

// 写操作的确认对话框（设计文档 §6.6–§6.8）。所有对话框的默认按钮都是“取消”一侧：
// 误按 Enter 不会触发上传或删除。

// confirmUpload 显示上传确认对话框。用户可以取消勾选来跳过个别文件（结果写回 plan）。
// 返回 true 表示用户点了“上传”。
func confirmUpload(owner walk.Form, conn string, plan *app.UploadPlan) bool {
	var (
		dlg       *walk.Dialog
		tv        *walk.TableView
		sumLabel  *walk.Label
		okBtn     *walk.PushButton
		cancelBtn *walk.PushButton
	)
	model := &uploadModel{plan: plan}
	refresh := func() {
		text, count := uploadSummary(plan)
		sumLabel.SetText(text)
		okBtn.SetEnabled(count > 0)
	}
	model.onChanged = refresh

	decl := Dialog{
		AssignTo:      &dlg,
		Icon:          owner.Icon(),
		Title:         strUploadTitle,
		DefaultButton: &cancelBtn,
		CancelButton:  &cancelBtn,
		MinSize:       Size{Width: 680, Height: 440},
		Layout:        VBox{},
		Children: []Widget{
			Composite{
				Layout: Grid{Columns: 2, MarginsZero: true},
				Children: []Widget{
					Label{Text: strUploadConn},
					Label{Text: conn},
					Label{Text: strUploadTarget},
					Label{Text: fmt.Sprintf(strUploadTargetFmt, plan.FolderPath, plan.FolderID), EllipsisMode: EllipsisPath},
				},
			},
			TableView{
				AssignTo:                 &tv,
				Model:                    model,
				CheckBoxes:               true,
				NotSortableByHeaderClick: true,
				LastColumnStretched:      true,
				Columns: []TableViewColumn{
					{Title: strUploadColName, Width: 260},
					{Title: strUploadColSize, Width: 80, Alignment: AlignFar},
					{Title: strUploadColNote, Width: 300},
				},
				StyleCell: func(style *walk.CellStyle) {
					row := style.Row()
					if row < 0 || row >= len(plan.Items) {
						return
					}
					switch it := &plan.Items[row]; {
					case it.Err != nil:
						style.TextColor = walk.RGB(170, 40, 40)
					case it.Skip:
						style.TextColor = walk.RGB(130, 130, 130)
					case it.ConflictID != "" && style.Col() == colUpNote:
						style.TextColor = walk.RGB(170, 90, 0)
					}
				},
			},
			Label{AssignTo: &sumLabel},
			TextLabel{Text: strUploadHint, TextColor: walk.RGB(96, 96, 96)},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					HSpacer{},
					PushButton{AssignTo: &okBtn, Text: strUploadConfirm, OnClicked: func() { dlg.Accept() }},
					PushButton{AssignTo: &cancelBtn, Text: strUploadCancel, OnClicked: func() { dlg.Cancel() }},
				},
			},
		},
	}
	if err := decl.Create(owner); err != nil {
		return false
	}
	// 与主窗口的表格一样：模型重置后补一次整表重绘（设计文档 §16.3）
	model.RowsReset().Attach(func() { tv.Invalidate() })
	refresh()
	// 窗口显示之后才能设置焦点：落在“取消”上
	dlg.Starting().Attach(func() { cancelBtn.SetFocus() })
	return dlg.Run() == walk.DlgCmdOK
}

// deleteListModel 是多选删除时确认对话框里的列表。
type deleteListModel struct {
	walk.TableModelBase
	items []app.DeleteItem
}

func (m *deleteListModel) RowCount() int { return len(m.items) }

func (m *deleteListModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.items) {
		return ""
	}
	it := &m.items[row]
	switch col {
	case 0:
		return kindName(it.Item.Kind)
	case 1:
		return it.Item.Name
	case 2:
		return deleteInfo(it)
	case 3:
		return it.Item.ID
	}
	return ""
}

// confirmDelete 显示删除确认对话框，返回 true 表示用户点了“删除”。
//
// 单个文件：显示名称、路径、ID、大小。文件夹或多选：列出全部对象，文件夹标明将递归删除及直接子项数量，
// 并且必须手动输入文件夹名称（多选时输入项目数量）之后“删除”按钮才可用。
func confirmDelete(owner walk.Form, conn, location string, items []app.DeleteItem) bool {
	if len(items) == 0 {
		return false
	}
	var (
		dlg       *walk.Dialog
		input     *walk.LineEdit
		okBtn     *walk.PushButton
		cancelBtn *walk.PushButton
	)
	prompt, want, needInput := deleteChallenge(items)

	children := []Widget{
		TextLabel{Text: strDeleteIntro},
		Composite{
			Layout: Grid{Columns: 2, MarginsZero: true},
			Children: []Widget{
				Label{Text: strUploadConn},
				Label{Text: conn},
			},
		},
	}
	minSize := Size{Width: 560, Height: 300}

	if len(items) == 1 {
		it := &items[0]
		infoLabel := strDeleteSize
		if it.Item.Kind == boxapi.KindFolder {
			infoLabel = strDeleteContent
		}
		bold := Font{Family: owner.Font().Family(), PointSize: owner.Font().PointSize(), Bold: true}
		children = append(children, Composite{
			Layout: Grid{Columns: 2, Margins: Margins{Left: 12, Top: 6, Right: 0, Bottom: 6}},
			Children: []Widget{
				Label{Text: strDeleteType},
				Label{Text: kindName(it.Item.Kind)},
				Label{Text: strDeleteName},
				Label{Text: it.Item.Name, Font: bold, NoPrefix: true},
				Label{Text: strDeletePath},
				Label{Text: it.Path, EllipsisMode: EllipsisPath, NoPrefix: true},
				Label{Text: strDeleteID},
				Label{Text: it.Item.ID},
				Label{Text: infoLabel},
				Label{Text: deleteInfo(it)},
			},
		})
	} else {
		minSize = Size{Width: 700, Height: 460}
		children = append(children,
			Composite{
				Layout: Grid{Columns: 2, MarginsZero: true},
				Children: []Widget{
					Label{Text: strDeleteLocation},
					Label{Text: location, EllipsisMode: EllipsisPath, NoPrefix: true},
				},
			},
			TableView{
				Model:                    &deleteListModel{items: items},
				NotSortableByHeaderClick: true,
				LastColumnStretched:      true,
				Columns: []TableViewColumn{
					{Title: strDeleteType, Width: 70},
					{Title: strDeleteName, Width: 240},
					{Title: strDeleteColInfo, Width: 250},
					{Title: strDeleteID, Width: 110},
				},
			},
			Label{Text: deleteTotals(items)},
		)
	}

	if needInput {
		children = append(children, Composite{
			Layout: HBox{MarginsZero: true},
			Children: []Widget{
				Label{Text: prompt},
				LineEdit{AssignTo: &input, OnTextChanged: func() {
					okBtn.SetEnabled(challengeMet(input.Text(), want))
				}},
			},
		})
	}
	children = append(children,
		VSpacer{},
		Composite{
			Layout: HBox{MarginsZero: true},
			Children: []Widget{
				HSpacer{},
				PushButton{AssignTo: &okBtn, Text: strDeleteConfirm, Enabled: !needInput, OnClicked: func() {
					// 再核对一次输入：按钮状态只是界面提示，不能作为唯一的防线
					if needInput && !challengeMet(input.Text(), want) {
						return
					}
					dlg.Accept()
				}},
				PushButton{AssignTo: &cancelBtn, Text: strDeleteCancel, OnClicked: func() { dlg.Cancel() }},
			},
		},
	)

	decl := Dialog{
		AssignTo:     &dlg,
		Icon:         owner.Icon(),
		Title:        strDeleteTitle,
		CancelButton: &cancelBtn,
		MinSize:      minSize,
		Layout:       VBox{},
		Children:     children,
	}
	if !needInput {
		decl.DefaultButton = &cancelBtn
	}
	// 需要手动输入时不设默认按钮：输入完按 Enter 既不会删除，也不会让对话框悄悄关掉
	// （那样用户会以为已经删了）。必须明确地点“删除”或“取消”。
	if err := decl.Create(owner); err != nil {
		return false
	}
	// 窗口显示之后才能设置焦点：需要输入时落在输入框，否则落在“取消”上
	dlg.Starting().Attach(func() {
		if needInput {
			input.SetFocus()
		} else {
			cancelBtn.SetFocus()
		}
	})
	return dlg.Run() == walk.DlgCmdOK
}

// askWaitOrCancel 在还有已确认的写任务时询问：等待任务完成，还是取消任务并继续。
// 返回 true 表示用户选择取消任务并继续。默认按钮是“等待任务完成”。
func askWaitOrCancel(owner walk.Form, msg string) bool {
	var dlg *walk.Dialog
	var waitBtn *walk.PushButton
	result, err := Dialog{
		AssignTo:      &dlg,
		Icon:          owner.Icon(),
		Title:         strWriteBusyTitle,
		DefaultButton: &waitBtn,
		CancelButton:  &waitBtn,
		MinSize:       Size{Width: 520, Height: 220},
		Layout:        VBox{},
		Children: []Widget{
			TextLabel{Text: msg},
			VSpacer{},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					HSpacer{},
					PushButton{AssignTo: &waitBtn, Text: strWriteBusyWait, OnClicked: func() { dlg.Cancel() }},
					PushButton{Text: strWriteBusyCancel, OnClicked: func() { dlg.Accept() }},
				},
			},
		},
	}.Run(owner)
	return err == nil && result == walk.DlgCmdOK
}
