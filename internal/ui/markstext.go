package ui

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

// 本文件是备注界面（二期设计 §4.2）中不依赖窗口的部分：编辑备注对话框的初始内容、
// 按钮的可用条件、计数和说明文字。对话框本身在 marksdlg.go。

// noteTarget 是编辑备注对话框里的一个条目。
type noteTarget struct {
	item   boxapi.Item
	path   string // 完整路径（含自身），显示用
	folder string // 所在文件夹的路径，记作快照
	note   string // 现有备注
}

// noteEdit 是一次编辑备注：选中的条目。
type noteEdit struct {
	targets []noteTarget
}

func (e *noteEdit) multi() bool { return len(e.targets) > 1 }

// initialText 返回输入框的初始内容：单项时是现有备注；多项时，
// 备注全部相同就填入它，否则留空。
func (e *noteEdit) initialText() string {
	if len(e.targets) == 0 {
		return ""
	}
	first := e.targets[0].note
	for _, t := range e.targets[1:] {
		if t.note != first {
			return ""
		}
	}
	return first
}

// canSave 报告“保存”是否可用：文本（规范化后）非空；单项时还要与原来的备注不同。
// 空文本不代表删除，删除用“清除备注”。
func (e *noteEdit) canSave(input string) bool {
	if len(e.targets) == 0 {
		return false
	}
	n := marks.NormalizeNote(input)
	if n == "" {
		return false
	}
	if !e.multi() {
		return n != e.targets[0].note
	}
	return true
}

// canClear 报告“清除备注”是否可用：选中项里至少有一个有备注。
func (e *noteEdit) canClear() bool {
	for _, t := range e.targets {
		if t.note != "" {
			return true
		}
	}
	return false
}

// noteCounter 返回输入框旁的计数，如 "15 / 200"。
func noteCounter(input string) string {
	return fmt.Sprintf(strNoteCounter, utf8.RuneCountInString(input), marks.MaxNoteLen)
}

// selectionText 返回多选时的标题行，如 "已选择 5 项（文件夹 3，文件 2）"。
func (e *noteEdit) selectionText() string {
	var folders, files, links int
	for _, t := range e.targets {
		switch t.item.Kind {
		case boxapi.KindFolder:
			folders++
		case boxapi.KindWebLink:
			links++
		default:
			files++
		}
	}
	var parts []string
	if folders > 0 {
		parts = append(parts, fmt.Sprintf(strKindNFolder, folders))
	}
	if files > 0 {
		parts = append(parts, fmt.Sprintf(strKindNFile, files))
	}
	if links > 0 {
		parts = append(parts, fmt.Sprintf(strKindNWebLink, links))
	}
	return fmt.Sprintf(strNoteSelected, len(e.targets), strings.Join(parts, "，"))
}

// namesText 返回多选时列出的名称：最多 max 个，每行一个，超出时最后一行是省略号。
func (e *noteEdit) namesText(max int) string {
	var b strings.Builder
	for i, t := range e.targets {
		if i > 0 {
			b.WriteString("\r\n")
		}
		if i == max {
			b.WriteString(strNoteMore)
			break
		}
		b.WriteString(t.item.Name)
	}
	return b.String()
}

// overwriteText 返回多选时输入框下方的说明：有多少项的现有备注会被覆盖。
func (e *noteEdit) overwriteText(input string) string {
	n := marks.NormalizeNote(input)
	over := 0
	for _, t := range e.targets {
		if t.note != "" && t.note != n {
			over++
		}
	}
	if over == 0 {
		return fmt.Sprintf(strNoteSame, len(e.targets))
	}
	return fmt.Sprintf(strNoteOverwrite, len(e.targets), over)
}

// markTargets 转换为用例层的参数。
func (e *noteEdit) markTargets() []app.MarkTarget {
	out := make([]app.MarkTarget, len(e.targets))
	for i, t := range e.targets {
		out[i] = app.MarkTarget{Kind: t.item.Kind, ID: t.item.ID, Name: t.item.Name, Folder: t.folder}
	}
	return out
}

// marksErrText 返回标记写盘失败的原因文字。
func marksErrText(err error) string {
	var se *app.MarksSaveError
	if errors.As(err, &se) {
		err = se.Err
	}
	if errors.Is(err, app.ErrMarksReadOnly) {
		return strMarksReadOnly
	}
	return err.Error()
}

// marksReportText 返回启动时读入标记文件遇到问题的提示（二期设计 §3.4）；没有问题时返回空串。
func marksReportText(rep marks.LoadReport, path string) string {
	switch {
	case rep.ReadErr != nil:
		return fmt.Sprintf(strMarksReadFailed, path, rep.ReadErr)
	case rep.Corrupt != nil && rep.RenamedTo == "":
		return fmt.Sprintf(strMarksCorruptKept, path, rep.RenameErr)
	case rep.Corrupt != nil && rep.Restored >= 0:
		return fmt.Sprintf(strMarksCorruptBak, rep.RenamedTo, rep.Restored)
	case rep.Corrupt != nil:
		return fmt.Sprintf(strMarksCorruptNone, rep.RenamedTo)
	case rep.TooNew > 0:
		return strMarksReadOnly
	}
	return ""
}
