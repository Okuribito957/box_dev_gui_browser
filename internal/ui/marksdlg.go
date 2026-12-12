package ui

import (
	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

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
