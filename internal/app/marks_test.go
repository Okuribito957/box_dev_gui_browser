package app

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/marks"
)

// newMarksApp 创建一个已“连接”、带标记存储的 App。返回统计请求数的计数器。
func newMarksApp(t *testing.T, enterpriseID string) (*App, *uiLoop, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	a, ui := newTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	store, _ := marks.Open(filepath.Join(t.TempDir(), "marks.json"))
	a.marks = store
	a.sess.EnterpriseID = enterpriseID
	return a, ui, &requests
}

func fileContains(path, s string) bool {
	raw, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(raw), s)
}

var (
	tFolder = MarkTarget{Kind: boxapi.KindFolder, ID: "987654", Name: "20240614", Folder: "/dev/data/ch"}
	tFile   = MarkTarget{Kind: boxapi.KindFile, ID: "23523", Name: "a.zip", Folder: "/dev/data/md"}
	tLink   = MarkTarget{Kind: boxapi.KindWebLink, ID: "777", Name: "link", Folder: "/"}
)

func noteOf(a *App, t MarkTarget) string {
	m, _ := a.MarkOf(t.Kind, t.ID)
	return m.Note
}

func TestMarksScopeFollowsEnterprise(t *testing.T) {
	a, _, _ := newMarksApp(t, "100")
	if !a.MarksAvailable() || !a.MarksEditable() {
		t.Fatal("已连接且有标记存储时应可用")
	}
	if _, err := a.SetNote([]MarkTarget{tFolder}, "回归用"); err != nil {
		t.Fatal(err)
	}

	// 同一企业的另一个连接（另一个会话）看到同一份标记
	old := a.sess
	a.sess = &Session{Client: old.Client, User: &boxapi.User{ID: "u2"}, EnterpriseID: "100", ctx: old.ctx, cancel: old.cancel}
	if noteOf(a, tFolder) != "回归用" {
		t.Error("同一企业的连接应共用标记")
	}
	// 不同企业看不到
	a.sess = &Session{Client: old.Client, User: &boxapi.User{ID: "u2"}, EnterpriseID: "200", ctx: old.ctx, cancel: old.cancel}
	if noteOf(a, tFolder) != "" {
		t.Error("不同企业的连接不应看到对方的标记")
	}
	// 没有 enterpriseID：退回按用户
	a.sess = &Session{Client: old.Client, User: &boxapi.User{ID: "u3"}, ctx: old.ctx, cancel: old.cancel}
	a.SetNote([]MarkTarget{tFile}, "按用户")
	if a.scope().ID() != "user:u3" || noteOf(a, tFile) != "按用户" {
		t.Errorf("没有 enterpriseID 时应按用户分作用域: %s", a.scope().ID())
	}
	// 两者都没有：不可用
	a.sess = &Session{Client: old.Client, User: &boxapi.User{}, ctx: old.ctx, cancel: old.cancel}
	if a.MarksAvailable() {
		t.Error("既没有 enterpriseID 也没有用户 ID 时不应可用")
	}
	if _, err := a.SetNote([]MarkTarget{tFile}, "x"); !errors.Is(err, ErrMarksUnavailable) {
		t.Errorf("应返回 ErrMarksUnavailable: %v", err)
	}

	// 未连接
	a.sess = nil
	if a.MarksAvailable() || a.MarkCount() != 0 {
		t.Error("未连接时不应可用")
	}
	if _, ok := a.MarkOf(tFolder.Kind, tFolder.ID); ok {
		t.Error("未连接时不应返回标记")
	}
	a.sess = old // 交还给 Cleanup
}

func TestSetNoteAndClear(t *testing.T) {
	a, ui, requests := newMarksApp(t, "100")
	var changed int
	a.onMarksChanged = func() { changed++ }
	path := a.marks.Path()

	n, err := a.SetNote([]MarkTarget{tFolder, tFile, tLink}, "  多行\r\n备注\t ")
	if err != nil || n != 3 {
		t.Fatalf("SetNote = %d, %v", n, err)
	}
	if changed != 1 {
		t.Errorf("一次修改应通知界面一次，实际 %d 次", changed)
	}
	if noteOf(a, tFolder) != "多行 备注" {
		t.Errorf("备注应经过规范化: %q", noteOf(a, tFolder))
	}
	m, _ := a.MarkOf(tFolder.Kind, tFolder.ID)
	if m.Name != "20240614" || m.Path != "/dev/data/ch" {
		t.Errorf("应记下名称和路径的快照: %+v", m)
	}
	ui.until(func() bool { return fileContains(path, "多行 备注") && !a.marks.HasUnsaved() })
	if !fileContains(path, `"web_link:777"`) || !fileContains(path, `"folder:987654"`) {
		t.Error("记录键应带类型")
	}

	// 内容相同：没有变化，不通知、不写盘
	changed = 0
	if n, _ := a.SetNote([]MarkTarget{tFolder}, "多行 备注"); n != 0 || changed != 0 || a.marks.HasUnsaved() {
		t.Error("备注没变时不应产生改动")
	}

	// 清除：只清掉有备注的
	if n, err := a.ClearNotes([]MarkTarget{tFolder, tFile, {Kind: boxapi.KindFile, ID: "999"}}); err != nil || n != 2 {
		t.Fatalf("ClearNotes = %d, %v", n, err)
	}
	ui.until(func() bool { return !fileContains(path, "folder:987654") && !a.marks.HasUnsaved() })
	if noteOf(a, tLink) != "多行 备注" {
		t.Error("未清除的条目应保留备注")
	}

	// 规范化后为空等同于清除
	if n, _ := a.SetNote([]MarkTarget{tLink}, " \r\n "); n != 1 || noteOf(a, tLink) != "" {
		t.Error("规范化后为空的备注应清除原有备注")
	}

	if requests.Load() != 0 {
		t.Errorf("标记操作不应向 Box 发任何请求，实际 %d 次", requests.Load())
	}
}

func TestMarksReadOnlyRejectsChanges(t *testing.T) {
	a, _, _ := newMarksApp(t, "100")
	path := filepath.Join(t.TempDir(), "marks.json")
	os.WriteFile(path, []byte(`{"version":9,"scopes":{"ent:100":{"items":{"file:23523":{"note":"新版"}}}}}`), 0o600)
	a.marks, _ = marks.Open(path)
	a.markScopeSess = nil

	if !a.MarksReadOnly() || a.MarksEditable() || !a.MarksAvailable() {
		t.Fatal("版本过新时应能查看、不能修改")
	}
	if noteOf(a, tFile) != "新版" {
		t.Error("只读时仍应能显示")
	}
	if _, err := a.SetNote([]MarkTarget{tFile}, "改"); !errors.Is(err, ErrMarksReadOnly) {
		t.Errorf("只读时应返回 ErrMarksReadOnly: %v", err)
	}
	a.TouchMarks("/x", []boxapi.Item{{ID: "23523", Name: "renamed", Kind: boxapi.KindFile}})
	if m, _ := a.MarkOf(tFile.Kind, tFile.ID); m.Name == "renamed" {
		t.Error("只读时不应更新快照")
	}
}

func TestTouchMarksSavesOnlyOnChange(t *testing.T) {
	a, ui, _ := newMarksApp(t, "100")
	a.SetNote([]MarkTarget{tFile}, "n")
	ui.until(func() bool { return !a.marks.HasUnsaved() })

	items := []boxapi.Item{
		{ID: "23523", Name: "a.zip", Kind: boxapi.KindFile},
		{ID: "23523", Name: "same id, folder", Kind: boxapi.KindFolder}, // 同 ID 的文件夹没有标记
		{ID: "1", Name: "other", Kind: boxapi.KindFile},
	}
	a.TouchMarks("/dev/data/md", items)
	if a.marks.HasUnsaved() {
		t.Fatal("名称和路径都没变时不应写盘")
	}
	if _, ok := a.MarkOf(boxapi.KindFolder, "23523"); ok {
		t.Error("没有标记的条目不应因 Touch 产生记录")
	}

	items[0].Name = "b.zip"
	a.TouchMarks("/moved", items)
	m, _ := a.MarkOf(tFile.Kind, tFile.ID)
	if m.Name != "b.zip" || m.Path != "/moved" || m.Note != "n" {
		t.Errorf("快照应更新: %+v", m)
	}
	ui.until(func() bool { return fileContains(a.marks.Path(), "b.zip") && !a.marks.HasUnsaved() })
}

func TestSaveMarksNow(t *testing.T) {
	a, _, _ := newMarksApp(t, "100")
	if err := a.SaveMarksNow(); err != nil {
		t.Fatalf("没有改动时应返回 nil: %v", err)
	}
	a.SetNote([]MarkTarget{tFile}, "退出前写的")
	// 不等后台写盘，直接同步保存
	if err := a.SaveMarksNow(); err != nil {
		t.Fatal(err)
	}
	if !fileContains(a.marks.Path(), "退出前写的") || a.marks.HasUnsaved() {
		t.Error("同步保存后文件里应有最新内容")
	}
}

func TestMarksSaveFailureIsReported(t *testing.T) {
	a, ui, _ := newMarksApp(t, "100")
	path := filepath.Join(t.TempDir(), "marks.json")
	a.marks, _ = marks.Open(path)
	a.markScopeSess = nil
	os.Mkdir(path, 0o755) // 目标是目录：写盘必然失败

	var failed error
	a.onMarksSaveFailed = func(err error) { failed = err }
	a.SetNote([]MarkTarget{tFile}, "n")
	ui.until(func() bool { return failed != nil })
	var saveErr *MarksSaveError
	if !errors.As(failed, &saveErr) {
		t.Errorf("应报告 MarksSaveError: %v", failed)
	}
	if !a.marks.HasUnsaved() {
		t.Error("写盘失败后改动应保留")
	}
	if err := a.SaveMarksNow(); !errors.As(err, &saveErr) {
		t.Errorf("退出时仍写不进去，应返回错误: %v", err)
	}
	os.Remove(path)
	if err := a.SaveMarksNow(); err != nil || !fileContains(path, `"n"`) {
		t.Errorf("恢复后应能写盘: %v", err)
	}
}

// entTokens 是带 enterpriseID 的令牌源（与 boxauth.TokenSource 一样实现 EnterpriseID）。
type entTokens struct{ staticTokens }

func (entTokens) EnterpriseID() string { return "ent-42" }

func TestConnectRecordsEnterpriseID(t *testing.T) {
	f := newFakeBox(t)
	a, ui := newTestApp(t, http.NotFoundHandler())
	a.newClient = f.factory(entTokens{})

	var sess *Session
	done := false
	a.Connect(config.Profile{Name: "t", RootFolderID: "0"}, func(s *Session, _ error) { sess, done = s, true })
	ui.until(func() bool { return done })
	if sess == nil || sess.EnterpriseID != "ent-42" {
		t.Fatalf("会话应记下 enterpriseID: %+v", sess)
	}
	if marksScopeID(sess) != "ent:ent-42" {
		t.Errorf("作用域 = %s", marksScopeID(sess))
	}
}
