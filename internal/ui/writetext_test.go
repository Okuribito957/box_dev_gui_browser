package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/transfer"
)

func TestWriteModeText(t *testing.T) {
	cases := []struct {
		state app.WriteState
		want  string
	}{
		{app.WriteState{}, "只读模式"},
		{app.WriteState{AutoOff: 10 * time.Minute}, "只读模式"},
		// 开关已关，之前确认的任务还在跑
		{app.WriteState{Tasks: 3}, "只读模式（3 个已确认的任务进行中）"},
		{app.WriteState{Enabled: true, AutoOff: 10 * time.Minute, Remaining: 9*time.Minute + 41*time.Second}, "读写模式（9:41 后自动关闭）"},
		{app.WriteState{Enabled: true, AutoOff: 10 * time.Minute, Remaining: 500 * time.Millisecond}, "读写模式（0:01 后自动关闭）"},
		{app.WriteState{Enabled: true, AutoOff: 10 * time.Minute, Tasks: 2}, "读写模式（2 个任务进行中，暂停计时）"},
		{app.WriteState{Enabled: true}, "读写模式"}, // 设置为不自动关闭
	}
	for _, c := range cases {
		if got := writeModeText(c.state); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.state, got, c.want)
		}
	}
}

func TestFormatCountdown(t *testing.T) {
	cases := map[time.Duration]string{
		10 * time.Minute:               "10:00",
		9*time.Minute + 59*time.Second: "9:59",
		61 * time.Second:               "1:01",
		time.Second:                    "0:01",
		1:                              "0:01", // 还剩一点点时不显示 0:00
		0:                              "0:00",
		-5 * time.Second:               "0:00",
		125 * time.Minute:              "125:00",
	}
	for d, want := range cases {
		if got := formatCountdown(d); got != want {
			t.Errorf("%v: got %q, want %q", d, got, want)
		}
	}
}

func testUploadPlan() *app.UploadPlan {
	return &app.UploadPlan{FolderID: "123", FolderPath: "/dev/data/md", Items: []app.PlannedUpload{
		{Name: "a.csv", Size: 1 << 20},
		{Name: "b.zip", Size: 11 << 20, ConflictID: "77"},
		{Name: "c.txt", Size: 200},
		{Name: "bad.txt", Err: &boxapi.APIError{Status: 403}},
	}}
}

func TestUploadModelAndSummary(t *testing.T) {
	plan := testUploadPlan()
	changes := 0
	m := &uploadModel{plan: plan, onChanged: func() { changes++ }}

	if m.RowCount() != 4 || !m.Checked(0) || !m.Checked(1) || m.Checked(3) {
		t.Fatal("可上传的文件默认勾选，无法上传的不勾选")
	}
	if got := m.Value(1, colUpNote); got != strUploadNoteVer {
		t.Errorf("同名文件的说明不对: %v", got)
	}
	if got := fmt.Sprint(m.Value(3, colUpNote)); !strings.Contains(got, "无法上传") || !strings.Contains(got, "无权限") {
		t.Errorf("无法上传的说明应带原因: %v", got)
	}
	text, count := uploadSummary(plan)
	if count != 3 || text != "将上传 3 个文件，共 12.0 MB（其中 1 个作为新版本，1 个无法上传）" {
		t.Errorf("汇总不对: %d %q", count, text)
	}

	// 把同名文件改为跳过
	m.SetChecked(1, false)
	if !plan.Items[1].Skip || m.Checked(1) || m.Value(1, colUpNote) != strUploadNoteVerNo || changes != 1 {
		t.Errorf("取消勾选应把该文件标为跳过并通知对话框: %+v", plan.Items[1])
	}
	text, count = uploadSummary(plan)
	if count != 2 || text != "将上传 2 个文件，共 1.00 MB（跳过 1 个，1 个无法上传）" {
		t.Errorf("汇总不对: %d %q", count, text)
	}

	// 无法上传的文件勾不上
	m.SetChecked(3, true)
	if m.Checked(3) || plan.Items[3].Uploadable() {
		t.Error("无法上传的文件不能被勾选")
	}

	// 全部跳过：没有可上传的，“上传”按钮据此置灰
	m.SetChecked(0, false)
	m.SetChecked(2, false)
	text, count = uploadSummary(plan)
	if count != 0 || !strings.HasPrefix(text, strUploadSumNone) {
		t.Errorf("全部跳过时应提示没有要上传的文件: %d %q", count, text)
	}

	// 再勾回来
	m.SetChecked(1, true)
	if plan.Items[1].Skip || m.Value(1, colUpNote) != strUploadNoteVer {
		t.Error("重新勾选应恢复为上传新版本")
	}
	// 越界的行不应出错
	m.SetChecked(99, true)
	if m.Checked(-1) || m.Value(99, 0) != "" {
		t.Error("越界的行应安全地返回空值")
	}
}

func folderItem(name string, children int) app.DeleteItem {
	return app.DeleteItem{Item: boxapi.Item{ID: "987654", Name: name, Kind: boxapi.KindFolder}, Path: "/dev/" + name, ChildCount: children}
}

func fileItem(name string, size int64) app.DeleteItem {
	return app.DeleteItem{Item: boxapi.Item{ID: "111", Name: name, Size: size, Kind: boxapi.KindFile}, Path: "/dev/" + name}
}

func TestDeleteChallenge(t *testing.T) {
	// 单个文件：不需要输入
	if _, _, needed := deleteChallenge([]app.DeleteItem{fileItem("a.zip", 10)}); needed {
		t.Error("单个文件不应要求输入")
	}
	// 单个文件夹：输入文件夹名称
	prompt, want, needed := deleteChallenge([]app.DeleteItem{folderItem("20240614", 35)})
	if !needed || want != "20240614" || prompt != strDeleteTypeName {
		t.Errorf("单个文件夹应要求输入名称: %q %q %v", prompt, want, needed)
	}
	// 多选（即使全是文件）：输入项目数量
	prompt, want, needed = deleteChallenge([]app.DeleteItem{fileItem("a", 1), fileItem("b", 2), folderItem("c", 0)})
	if !needed || want != "3" || !strings.Contains(prompt, "3") {
		t.Errorf("多选应要求输入项目数量: %q %q %v", prompt, want, needed)
	}
	if _, _, needed := deleteChallenge(nil); needed {
		t.Error("没有项目时不需要输入")
	}

	for input, ok := range map[string]bool{
		"20240614":   true,
		" 20240614 ": true, // 首尾空白不计
		"2024061":    false,
		"202406140":  false,
		"":           false,
	} {
		if challengeMet(input, "20240614") != ok {
			t.Errorf("输入 %q 的判定应为 %v", input, ok)
		}
	}
	if challengeMet("readme", "README") {
		t.Error("名称区分大小写")
	}
}

func TestDeleteInfoAndTotals(t *testing.T) {
	f := folderItem("x", 35)
	if got := deleteInfo(&f); got != "35 个直接子项，将递归删除其全部内容" {
		t.Errorf("文件夹说明不对: %q", got)
	}
	f = folderItem("x", 0)
	if got := deleteInfo(&f); got != strDeleteEmptyFolder {
		t.Errorf("空文件夹说明不对: %q", got)
	}
	f = folderItem("x", -1)
	if got := deleteInfo(&f); got != strDeleteChildrenUnk {
		t.Errorf("子项数量未知时的说明不对: %q", got)
	}
	file := fileItem("a.zip", 1258291)
	if got := deleteInfo(&file); got != "1.20 MB（1,258,291 字节）" {
		t.Errorf("文件说明不对: %q", got)
	}

	if got := deleteTotals([]app.DeleteItem{fileItem("a", 1), fileItem("b", 1)}); got != "共 2 个项目" {
		t.Errorf("汇总不对: %q", got)
	}
	got := deleteTotals([]app.DeleteItem{fileItem("a", 1), folderItem("b", 1), folderItem("c", 1)})
	if got != "共 3 个项目（2 个文件夹、1 个文件）；文件夹将连同其全部内容一起删除" {
		t.Errorf("汇总不对: %q", got)
	}
}

func TestDeleteSummary(t *testing.T) {
	results := []app.DeleteResult{
		{Item: fileItem("ok.txt", 1)},
		{Item: fileItem("changed.txt", 1), Err: &boxapi.APIError{Status: 412}},
		{Item: folderItem("gone", 0), Err: &boxapi.APIError{Status: 404}},
		{Item: fileItem("skipped.txt", 1), Err: context.Canceled},
	}
	ok, failed, canceled, detail := deleteSummary(results)
	if ok != 1 || failed != 2 || canceled != 1 {
		t.Fatalf("计数不对: %d %d %d", ok, failed, canceled)
	}
	for _, want := range []string{
		"成功 1 项，失败 2 项，取消 1 项。",
		"/dev/changed.txt\r\n      内容已变更（HTTP 412），刷新后重试",
		"/dev/gone\r\n      项目不存在（HTTP 404）",
		strDeleteResultStop + "\r\n  /dev/skipped.txt",
		strDeleteResultOK + "\r\n  /dev/ok.txt",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("结果清单缺少 %q:\n%s", want, detail)
		}
	}
	// 失败的排在最前面
	if strings.Index(detail, strDeleteResultFail) > strings.Index(detail, strDeleteResultOK) {
		t.Error("失败清单应排在成功清单之前")
	}

	ok, failed, canceled, _ = deleteSummary([]app.DeleteResult{{Item: fileItem("a", 1)}, {Item: fileItem("b", 1)}})
	if ok != 2 || failed != 0 || canceled != 0 {
		t.Errorf("全部成功时的计数不对: %d %d %d", ok, failed, canceled)
	}
}

func TestExplainWriteErrors(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{app.ErrWriteDisabled, "写操作开关已关闭"},
		{app.ErrNotDeletable, "不可删除"},
		{app.ErrDuplicateUploadName, "重名"},
		{&transfer.LocalError{Err: fmt.Errorf("%w: C:\\x", transfer.ErrNotRegularFile)}, "不是普通文件"},
		{&transfer.LocalError{Err: errors.New("access denied")}, "读写本地文件失败"},
		{&boxapi.APIError{Status: 409, Code: "item_name_in_use"}, "已存在同名"},
		{&boxapi.APIError{Status: 413, Code: "file_size_limit_exceeded"}, "单文件上限"},
		{&boxapi.APIError{Status: 403, Code: "storage_limit_exceeded"}, "存储空间不足"},
		{&boxapi.APIError{Status: 400, Code: "bad_digest"}, "校验值不一致"},
		{&boxapi.APIError{Status: 412, Code: "precondition_failed"}, "内容已变更（HTTP 412），刷新后重试"},
		{&boxapi.APIError{Status: 403, Code: "access_denied_insufficient_permissions"}, "无权限"},
		{boxapi.ErrUploadSource, "无法重新读取本地文件"},
	}
	for _, c := range cases {
		if got := explainError(c.err); !strings.Contains(got, c.want) {
			t.Errorf("%v: got %q, 应包含 %q", c.err, got, c.want)
		}
	}
}

func TestTransferStateTextForUploads(t *testing.T) {
	if got := transferStateText(transfer.Task{Kind: transfer.KindUpload, State: transfer.StateRunning, Attempt: 1}); got != "上传中" {
		t.Errorf("got %q", got)
	}
	if got := transferStateText(transfer.Task{Kind: transfer.KindUpload, State: transfer.StateRunning, Attempt: 2}); got != "上传中（第 2 次尝试）" {
		t.Errorf("got %q", got)
	}
	if got := transferStateText(transfer.Task{Kind: transfer.KindDownload, State: transfer.StateRunning, Attempt: 1}); got != "下载中" {
		t.Errorf("got %q", got)
	}
}
