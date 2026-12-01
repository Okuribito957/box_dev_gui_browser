package ui

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lxn/walk"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
)

// 本文件是写操作界面（设计文档 §6.6–§6.8）中不依赖窗口的部分：
// 状态栏的模式文字、上传确认列表的模型、删除确认的输入校验和结果汇总。

// writeModeText 返回状态栏和工具栏上显示的模式文字。
func writeModeText(s app.WriteState) string {
	switch {
	case !s.Enabled && s.Tasks > 0:
		// 开关已关，但之前确认过的任务还在执行
		return fmt.Sprintf(strModeReadOnlyBusy, s.Tasks)
	case !s.Enabled:
		return strModeReadOnly
	case s.Tasks > 0:
		return fmt.Sprintf(strModeRWBusy, s.Tasks)
	case s.AutoOff > 0:
		return fmt.Sprintf(strModeRWCountdown, formatCountdown(s.Remaining))
	default:
		return strModeRW
	}
}

// formatCountdown 把剩余时间格式化为 "9:41"（向上取整到秒，避免还剩不到 1 秒时显示 0:00）。
func formatCountdown(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int((d + time.Second - 1) / time.Second)
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}

// ---- 上传确认 ----

// 上传确认列表的列号。
const (
	colUpName = iota
	colUpSize
	colUpNote
)

// uploadModel 是上传确认对话框里文件列表的模型。每行带一个复选框：
// 取消勾选即跳过该文件；无法上传的文件不能勾选。
type uploadModel struct {
	walk.TableModelBase
	plan      *app.UploadPlan
	onChanged func()
}

func (m *uploadModel) RowCount() int { return len(m.plan.Items) }

func (m *uploadModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.plan.Items) {
		return ""
	}
	it := &m.plan.Items[row]
	switch col {
	case colUpName:
		return it.Name
	case colUpSize:
		if it.Err != nil && it.Size == 0 {
			return ""
		}
		return formatSize(it.Size)
	case colUpNote:
		return uploadNote(it)
	}
	return ""
}

func uploadNote(it *app.PlannedUpload) string {
	switch {
	case it.Err != nil:
		return fmt.Sprintf(strUploadNoteErr, explainError(it.Err))
	case it.ConflictID != "" && it.Skip:
		return strUploadNoteVerNo
	case it.ConflictID != "":
		return strUploadNoteVer
	case it.Skip:
		return strUploadNoteSkip
	default:
		return strUploadNoteNew
	}
}

// Checked / SetChecked 实现 walk.ItemChecker。
func (m *uploadModel) Checked(row int) bool {
	if row < 0 || row >= len(m.plan.Items) {
		return false
	}
	return m.plan.Items[row].Uploadable()
}

func (m *uploadModel) SetChecked(row int, checked bool) error {
	if row < 0 || row >= len(m.plan.Items) {
		return nil
	}
	it := &m.plan.Items[row]
	if it.Err == nil { // 无法上传的文件保持不勾选
		it.Skip = !checked
	}
	m.PublishRowChanged(row)
	if m.onChanged != nil {
		m.onChanged()
	}
	return nil
}

// uploadSummary 返回确认对话框里的汇总文字，以及确认后实际会上传的文件数。
func uploadSummary(plan *app.UploadPlan) (text string, count int) {
	var size int64
	var versions, skipped, failed int
	for i := range plan.Items {
		it := &plan.Items[i]
		switch {
		case it.Err != nil:
			failed++
		case it.Skip:
			skipped++
		default:
			count++
			size += it.Size
			if it.ConflictID != "" {
				versions++
			}
		}
	}
	text = strUploadSumNone
	if count > 0 {
		text = fmt.Sprintf(strUploadSum, count, formatSize(size))
	}
	var extra []string
	if versions > 0 {
		extra = append(extra, fmt.Sprintf(strUploadSumVer, versions))
	}
	if skipped > 0 {
		extra = append(extra, fmt.Sprintf(strUploadSumSkip, skipped))
	}
	if failed > 0 {
		extra = append(extra, fmt.Sprintf(strUploadSumErr, failed))
	}
	if len(extra) > 0 {
		text += "（" + strings.Join(extra, "，") + "）"
	}
	return text, count
}

// ---- 删除确认 ----

// deleteChallenge 返回删除确认时要求用户手动输入的内容（设计文档 §6.8）：
// 单个文件不需要输入；单个文件夹要输入文件夹名称；多选要输入项目数量。
func deleteChallenge(items []app.DeleteItem) (prompt, want string, needed bool) {
	switch {
	case len(items) > 1:
		return fmt.Sprintf(strDeleteTypeCount, len(items)), strconv.Itoa(len(items)), true
	case len(items) == 1 && items[0].Item.Kind == boxapi.KindFolder:
		return strDeleteTypeName, strings.TrimSpace(items[0].Item.Name), true
	}
	return "", "", false
}

// challengeMet 判断用户的输入是否与要求一致（忽略首尾空白，区分大小写）。
func challengeMet(input, want string) bool {
	return strings.TrimSpace(input) == want
}

// deleteInfo 返回确认对话框里一个项目的“大小 / 内容”说明。
func deleteInfo(it *app.DeleteItem) string {
	if it.Item.Kind != boxapi.KindFolder {
		return formatSizeFull(it.Item.Size)
	}
	switch {
	case it.ChildCount < 0:
		return strDeleteChildrenUnk
	case it.ChildCount == 0:
		return strDeleteEmptyFolder
	default:
		return fmt.Sprintf(strDeleteChildren, it.ChildCount)
	}
}

// deleteTotals 返回多选删除时的汇总文字。
func deleteTotals(items []app.DeleteItem) string {
	folders := 0
	for i := range items {
		if items[i].Item.Kind == boxapi.KindFolder {
			folders++
		}
	}
	if folders == 0 {
		return fmt.Sprintf(strDeleteTotal, len(items))
	}
	return fmt.Sprintf(strDeleteTotalMixed, len(items), folders, len(items)-folders)
}

// deleteSummary 汇总删除结果：各类计数，以及在有失败或取消时给用户看的清单（CRLF 换行）。
func deleteSummary(results []app.DeleteResult) (ok, failed, canceled int, detail string) {
	var okLines, failLines, stopLines []string
	for i := range results {
		r := &results[i]
		switch {
		case r.Err == nil:
			ok++
			okLines = append(okLines, "  "+r.Item.Path)
		case errors.Is(r.Err, context.Canceled):
			canceled++
			stopLines = append(stopLines, "  "+r.Item.Path)
		default:
			failed++
			failLines = append(failLines, fmt.Sprintf("  %s\r\n      %s", r.Item.Path, explainError(r.Err)))
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, strDeleteResultHead, ok, failed, canceled)
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		b.WriteString("\r\n\r\n" + title + "\r\n" + strings.Join(lines, "\r\n"))
	}
	section(strDeleteResultFail, failLines)
	section(strDeleteResultStop, stopLines)
	section(strDeleteResultOK, okLines)
	return ok, failed, canceled, b.String()
}
