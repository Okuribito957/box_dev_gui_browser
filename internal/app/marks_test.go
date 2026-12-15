package app

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/marks"
	"boxbrowser/internal/netx"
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

// ---- 收藏（二期设计 §5）----

func favOf(a *App, t MarkTarget) bool {
	m, _ := a.MarkOf(t.Kind, t.ID)
	return m.Fav
}

func TestSetFavoriteAndRemoveMarks(t *testing.T) {
	a, ui, requests := newMarksApp(t, "100")
	var changed int
	a.onMarksChanged = func() { changed++ }
	path := a.marks.Path()

	a.SetNote([]MarkTarget{tFile}, "基线数据")
	changed = 0
	n, err := a.SetFavorite([]MarkTarget{tFolder, tFile}, true)
	if err != nil || n != 2 || changed != 1 {
		t.Fatalf("SetFavorite = %d, %v（通知 %d 次）", n, err, changed)
	}
	m, _ := a.MarkOf(tFolder.Kind, tFolder.ID)
	if !m.Fav || m.FavAt.IsZero() || m.Name != "20240614" || m.Path != "/dev/data/ch" {
		t.Errorf("收藏应记下时间和快照: %+v", m)
	}
	ui.until(func() bool { return fileContains(path, `"fav": true`) && !a.marks.HasUnsaved() })

	// 部分已收藏：只收藏还没收藏的
	if n, _ := a.SetFavorite([]MarkTarget{tFolder, tFile, tLink}, true); n != 1 || !favOf(a, tLink) {
		t.Errorf("只应收藏还没收藏的条目: %d", n)
	}

	// 取消收藏：没有备注的记录随之删除，有备注的保留备注
	if n, _ := a.SetFavorite([]MarkTarget{tFolder, tFile}, false); n != 2 {
		t.Errorf("取消收藏 %d 项，应为 2", n)
	}
	if _, ok := a.MarkOf(tFolder.Kind, tFolder.ID); ok {
		t.Error("取消收藏后既没有收藏也没有备注的记录应删除")
	}
	if m, _ := a.MarkOf(tFile.Kind, tFile.ID); m.Fav || m.Note != "基线数据" {
		t.Errorf("取消收藏只去掉收藏，备注保留: %+v", m)
	}
	ui.until(func() bool { return !fileContains(path, "folder:987654") && !a.marks.HasUnsaved() })

	// 删除标记：收藏和备注一起删除；没有记录的条目不计数
	changed = 0
	n, err = a.RemoveMarks([]MarkTarget{tFile, tLink, tFolder})
	if err != nil || n != 2 || changed != 1 || a.MarkCount() != 0 {
		t.Fatalf("RemoveMarks = %d, %v（通知 %d 次，剩余 %d 项）", n, err, changed, a.MarkCount())
	}
	ui.until(func() bool { return !fileContains(path, "file:23523") && !a.marks.HasUnsaved() })
	if n, _ := a.RemoveMarks([]MarkTarget{tFile}); n != 0 {
		t.Error("没有记录时不应计数")
	}
	if requests.Load() != 0 {
		t.Errorf("收藏和删除标记不应向 Box 发任何请求，实际 %d 次", requests.Load())
	}
}

func TestFavoriteRejectedWhenUnavailableOrReadOnly(t *testing.T) {
	a, _, _ := newMarksApp(t, "100")
	old := a.sess
	a.sess = nil
	if _, err := a.SetFavorite([]MarkTarget{tFile}, true); !errors.Is(err, ErrMarksUnavailable) {
		t.Errorf("未连接时应返回 ErrMarksUnavailable: %v", err)
	}
	if _, err := a.RemoveMarks([]MarkTarget{tFile}); !errors.Is(err, ErrMarksUnavailable) {
		t.Errorf("未连接时应返回 ErrMarksUnavailable: %v", err)
	}
	if a.MarkEntries() != nil {
		t.Error("未连接时不应列出标记")
	}
	a.sess = old

	path := filepath.Join(t.TempDir(), "marks.json")
	os.WriteFile(path, []byte(`{"version":9,"scopes":{"ent:100":{"items":{"file:23523":{"fav":true}}}}}`), 0o600)
	a.marks, _ = marks.Open(path)
	a.markScopeSess = nil
	if _, err := a.SetFavorite([]MarkTarget{tFile}, false); !errors.Is(err, ErrMarksReadOnly) {
		t.Errorf("只读时应返回 ErrMarksReadOnly: %v", err)
	}
	if _, err := a.RemoveMarks([]MarkTarget{tFile}); !errors.Is(err, ErrMarksReadOnly) {
		t.Errorf("只读时应返回 ErrMarksReadOnly: %v", err)
	}
	if !favOf(a, tFile) || len(a.MarkEntries()) != 1 {
		t.Error("只读时仍应能查看")
	}
}

func TestMarkEntries(t *testing.T) {
	a, _, _ := newMarksApp(t, "100")
	path := filepath.Join(t.TempDir(), "marks.json")
	os.WriteFile(path, []byte(`{"version":1,"scopes":{
		"ent:100":{"items":{
			"folder:1":{"name":"d","path":"/x","fav":true},
			"file:2":{"name":"a.zip","note":"n"},
			"web_link:3":{"name":"l","fav":true,"missing":true},
			"box_note:4":{"name":"unknown type","fav":true},
			"bad-key":{"fav":true}}},
		"ent:200":{"items":{"file:9":{"fav":true}}}}}`), 0o600)
	a.marks, _ = marks.Open(path)
	a.markScopeSess = nil

	got := a.MarkEntries()
	var keys []string
	for _, e := range got {
		keys = append(keys, fmt.Sprintf("%s:%s", e.Kind.APIName(), e.ID))
	}
	if strings.Join(keys, ",") != "file:2,folder:1,web_link:3" {
		t.Fatalf("只列出当前作用域里类型认识的记录: %v", keys)
	}
	for _, e := range got {
		switch e.ID {
		case "1":
			if e.Kind != boxapi.KindFolder || !e.Mark.Fav || e.Mark.Path != "/x" {
				t.Errorf("文件夹记录: %+v", e)
			}
		case "3":
			if e.Kind != boxapi.KindWebLink || !e.Mark.Missing {
				t.Errorf("Web 链接记录: %+v", e)
			}
		}
	}
}

func TestFolderPathText(t *testing.T) {
	cases := []struct {
		path []boxapi.PathEntry
		want string
	}{
		{nil, "/"},
		{[]boxapi.PathEntry{{ID: "0", Name: "All Files"}}, "/"},
		{[]boxapi.PathEntry{{ID: "0", Name: "All Files"}, {ID: "1", Name: "dev"}, {ID: "2", Name: "data"}}, "/dev/data"},
	}
	for _, c := range cases {
		if got := folderPathText(c.path); got != c.want {
			t.Errorf("folderPathText(%v) = %q, want %q", c.path, got, c.want)
		}
	}
}

// ---- 定位收藏项（二期设计 §5.5）----

func TestLookupKind(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	a, ui := newTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/folders/987654":
			fmt.Fprint(w, `{"type":"folder","id":"987654","name":"renamed","etag":"3",
				"path_collection":{"entries":[{"id":"0","name":"All Files"},{"id":"5","name":"moved"}]}}`)
		case "/web_links/777":
			fmt.Fprint(w, `{"type":"web_link","id":"777","name":"link","etag":"0","url":"https://example.com",
				"path_collection":{"entries":[{"id":"0","name":"All Files"}]}}`)
		case "/files/403":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"code":"access_denied_insufficient_permissions","message":"Access denied"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"code":"not_found","message":"Not Found"}`)
		}
	}))
	store, _ := marks.Open(filepath.Join(t.TempDir(), "marks.json"))
	a.marks = store
	a.sess.EnterpriseID = "100"
	var changed int
	a.onMarksChanged = func() { changed++ }

	gone := MarkTarget{Kind: boxapi.KindFile, ID: "555", Name: "old.csv", Folder: "/dev/tmp"}
	denied := MarkTarget{Kind: boxapi.KindFile, ID: "403", Name: "secret", Folder: "/"}
	a.SetFavorite([]MarkTarget{tFolder, tLink, gone, denied}, true)

	lookup := func(tg MarkTarget) (*boxapi.Detail, error) {
		t.Helper()
		var d *boxapi.Detail
		var err error
		done := false
		a.LookupKind(tg.Kind, tg.ID, func(dd *boxapi.Detail, e error) { d, err, done = dd, e, true })
		ui.until(func() bool { return done })
		return d, err
	}

	// 404：标为不存在，不删除记录
	changed = 0
	if _, err := lookup(gone); !boxapi.IsNotFound(err) {
		t.Fatalf("应返回 404: %v", err)
	}
	if m, ok := a.MarkOf(gone.Kind, gone.ID); !ok || !m.Missing || !m.Fav {
		t.Errorf("404 时应标为不存在并保留收藏: %+v %v", m, ok)
	}
	if changed != 1 {
		t.Errorf("标为不存在应通知界面一次，实际 %d 次", changed)
	}

	// 403：返回错误，不改标记
	changed = 0
	if _, err := lookup(denied); boxapi.StatusOf(err) != http.StatusForbidden {
		t.Fatalf("应返回 403: %v", err)
	}
	if m, _ := a.MarkOf(denied.Kind, denied.ID); m.Missing || changed != 0 {
		t.Errorf("403 时不应改动标记: %+v（通知 %d 次）", m, changed)
	}

	// 成功：快照按 Box 的回答更新（改名、移动），并清除“不存在”
	a.marks.Scope("ent:100").SetMissing(markKey(tFolder.Kind, tFolder.ID))
	d, err := lookup(tFolder)
	if err != nil || d.Kind != boxapi.KindFolder || d.Name != "renamed" {
		t.Fatalf("文件夹应按类型直接取到: %+v %v", d, err)
	}
	m, _ := a.MarkOf(tFolder.Kind, tFolder.ID)
	if m.Name != "renamed" || m.Path != "/moved" || m.Missing || !m.Fav {
		t.Errorf("成功后应更新快照、清除不存在: %+v", m)
	}
	if !a.Detail(boxapi.KindFolder, "987654", "3", func(*boxapi.Detail, error) {}) {
		t.Error("定位的结果应进入详情缓存")
	}

	// 快照没有变化时不写盘
	if _, err := lookup(tLink); err != nil {
		t.Fatal(err)
	}
	ui.until(func() bool { return !a.marks.HasUnsaved() })
	changed = 0
	lookup(tLink)
	if changed != 0 || a.marks.HasUnsaved() {
		t.Error("快照没有变化时不应产生改动")
	}

	mu.Lock()
	got := strings.Join(paths, ",")
	mu.Unlock()
	want := "GET /files/555,GET /files/403,GET /folders/987654,GET /web_links/777,GET /web_links/777"
	if got != want {
		t.Errorf("已知类型时只按该类型查一次:\n got %s\nwant %s", got, want)
	}
}

func TestLookupKindSharesGenerationWithLookup(t *testing.T) {
	release := make(chan struct{})
	a, ui := newTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/folders/1" {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code":"not_found"}`)
	}))
	store, _ := marks.Open(filepath.Join(t.TempDir(), "marks.json"))
	a.marks = store
	a.sess.EnterpriseID = "100"
	a.SetFavorite([]MarkTarget{{Kind: boxapi.KindFolder, ID: "1", Name: "d"}}, true)

	slowDone := false
	a.LookupKind(boxapi.KindFolder, "1", func(*boxapi.Detail, error) { slowDone = true })
	// 用户没等结果就做了 ID 直达：先发起的定位被取消，结果不再送达，也不改标记
	var lookupErr error
	done := false
	a.Lookup("2", func(_ *boxapi.Detail, err error) { lookupErr, done = err, true })
	ui.until(func() bool { return done })
	close(release)
	ui.drain(100 * time.Millisecond)
	if slowDone {
		t.Error("被取代的定位不应再回调")
	}
	if m, _ := a.MarkOf(boxapi.KindFolder, "1"); m.Missing {
		t.Error("被取代的定位不应改动标记")
	}
	if !boxapi.IsNotFound(lookupErr) {
		t.Errorf("ID 直达应正常完成: %v", lookupErr)
	}

	// 未连接
	old := a.sess
	a.sess = nil
	var err error
	a.LookupKind(boxapi.KindFile, "1", func(_ *boxapi.Detail, e error) { err = e })
	if !errors.Is(err, ErrNotConnected) {
		t.Errorf("未连接时应返回 ErrNotConnected: %v", err)
	}
	a.sess = old
}

// guardRecorder 站在正式的 netx.Guard 之后、代替网络：记录到达的请求，按路径给出固定的回答。
type guardRecorder struct {
	mu   sync.Mutex
	seen []string
}

func (g *guardRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	g.mu.Lock()
	g.seen = append(g.seen, req.Method+" "+req.URL.Host+req.URL.Path)
	g.mu.Unlock()
	status, body := http.StatusNotFound, `{"code":"not_found"}`
	if req.URL.Path == "/2.0/folders/987654" {
		status, body = http.StatusOK, `{"type":"folder","id":"987654","name":"20240614","etag":"1"}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

// 标记的全部操作经过正式的白名单（netx.Guard）时，只出现定位用的 GET（二期设计 §2、§10.1）。
func TestMarksOnlyIssueGetThroughRealGuard(t *testing.T) {
	a, ui, _ := newMarksApp(t, "100")
	rec := &guardRecorder{}
	// 默认的 Box 地址：请求经过正式的白名单，再由 rec 代替网络作答
	a.sess.Client = boxapi.New(&http.Client{Transport: &netx.Guard{Next: rec}}, staticTokens{})

	a.SetNote([]MarkTarget{tFolder, tFile}, "n")
	a.SetFavorite([]MarkTarget{tFolder, tFile, tLink}, true)
	a.TouchMarks("/moved", []boxapi.Item{{ID: tFile.ID, Name: "b.zip", Kind: boxapi.KindFile}})
	a.ClearNotes([]MarkTarget{tFile})
	a.SetFavorite([]MarkTarget{tLink}, false)
	for _, tg := range []MarkTarget{tFolder, tFile} {
		done := false
		var err error
		a.LookupKind(tg.Kind, tg.ID, func(_ *boxapi.Detail, e error) { err, done = e, true })
		ui.until(func() bool { return done })
		if netx.Classify(err) == netx.KindBlocked {
			t.Fatalf("定位用的 GET 不应被白名单拦截: %v", err)
		}
	}
	a.RemoveMarks([]MarkTarget{tFile})
	if err := a.SaveMarksNow(); err != nil {
		t.Fatal(err)
	}

	rec.mu.Lock()
	got := strings.Join(rec.seen, ",")
	rec.mu.Unlock()
	if got != "GET api.box.com/2.0/folders/987654,GET api.box.com/2.0/files/23523" {
		t.Errorf("只应出现定位用的 GET 请求: %s", got)
	}
	if m, _ := a.MarkOf(tFolder.Kind, tFolder.ID); !m.Fav || m.Missing {
		t.Errorf("定位成功后标记应保持: %+v", m)
	}
}
