package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/cache"
	"boxbrowser/internal/config"
	"boxbrowser/internal/transfer"
)

// ---- 测试用的“UI 线程” ----

// uiLoop 模拟 walk 的消息循环：post 把函数排队，由测试协程（充当 UI 线程）取出执行。
type uiLoop struct {
	t  *testing.T
	ch chan func()
}

func newUILoop(t *testing.T) *uiLoop { return &uiLoop{t: t, ch: make(chan func(), 1024)} }

func (u *uiLoop) post(f func()) { u.ch <- f }

// until 执行排队的回调，直到 cond 成立。
func (u *uiLoop) until(cond func() bool) {
	u.t.Helper()
	deadline := time.After(5 * time.Second)
	for !cond() {
		select {
		case f := <-u.ch:
			f()
		case <-time.After(5 * time.Millisecond):
			// 条件也可能因后台状态变化而成立（没有回调到达），所以定时重新检查
		case <-deadline:
			u.t.Fatal("等待条件超时")
		}
	}
}

// drain 在一小段时间内执行所有到达的回调（用于断言“不应发生”的事情）。
func (u *uiLoop) drain(d time.Duration) {
	timer := time.After(d)
	for {
		select {
		case f := <-u.ch:
			f()
		case <-timer:
			return
		}
	}
}

// ---- 可控的文件夹数据源 ----

type listCall struct{ id, marker string }

type fakeLister struct {
	mu      sync.Mutex
	pages   map[string][][]boxapi.Item // 文件夹 ID → 各页
	calls   []listCall
	fail    map[listCall]error
	gate    chan struct{} // 非 nil 时，每次调用都要等一个放行信号
	started chan listCall // 非 nil 时，每次调用开始时通知
}

func newFakeLister() *fakeLister {
	return &fakeLister{pages: map[string][][]boxapi.Item{}, fail: map[listCall]error{}}
}

// addFolder 给文件夹准备 pages 页数据，每页 perPage 条。
func (f *fakeLister) addFolder(id string, pages, perPage int) {
	n := 0
	for p := 0; p < pages; p++ {
		page := make([]boxapi.Item, perPage)
		for i := range page {
			page[i] = boxapi.Item{ID: fmt.Sprintf("%s-%d", id, n), Name: fmt.Sprintf("item %d", n), Kind: boxapi.KindFile}
			n++
		}
		f.pages[id] = append(f.pages[id], page)
	}
}

func (f *fakeLister) ListFolder(ctx context.Context, id, marker string) ([]boxapi.Item, string, error) {
	call := listCall{id, marker}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	gate, started := f.gate, f.started
	f.mu.Unlock()
	if started != nil {
		started <- call
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.fail[call]; err != nil {
		return nil, "", err
	}
	idx := 0
	if marker != "" {
		fmt.Sscanf(marker, "p%d", &idx)
	}
	pages := f.pages[id]
	if idx >= len(pages) {
		return nil, "", nil
	}
	next := ""
	if idx+1 < len(pages) {
		next = fmt.Sprintf("p%d", idx+1)
	}
	return pages[idx], next, nil
}

func (f *fakeLister) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeLister) callList() []listCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]listCall(nil), f.calls...)
}

func newListingCacheForTest(ttl time.Duration) *cache.Cache[*listing] {
	return cache.New[*listing](FolderCacheItems, ttl)
}

func newStore(t *testing.T, l *fakeLister) (*folderStore, *uiLoop) {
	ui := newUILoop(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return newFolderStore(ctx, l, ui.post), ui
}

// ---- folderStore ----

func TestFolderLoadsAllPagesProgressively(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 3, 100)
	s, ui := newStore(t, l)

	var snaps []FolderSnapshot
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { snaps = append(snaps, fs) })
	if len(snaps) != 1 || !snaps[0].Loading || len(snaps[0].Items) != 0 {
		t.Fatalf("Watch 应立即同步给出“加载中”的空快照: %+v", snaps)
	}
	ui.until(func() bool { return !snaps[len(snaps)-1].Loading })

	// 第一页返回即刻显示，后续页继续追加
	var sizes []int
	for _, sn := range snaps[1:] {
		sizes = append(sizes, len(sn.Items))
	}
	if fmt.Sprint(sizes) != "[100 200 300]" {
		t.Fatalf("应每页回调一次并逐步追加，实际 %v", sizes)
	}
	last := snaps[len(snaps)-1]
	if !last.Complete || last.Capped || last.Err != nil {
		t.Fatalf("最后的快照应为“已全部加载”: %+v", last)
	}
	if fmt.Sprint(l.callList()) != "[{1 } {1 p1} {1 p2}]" {
		t.Fatalf("应按 marker 依次请求三页: %v", l.callList())
	}
}

func TestCachedFolderIsServedSynchronouslyWithoutRequest(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 2, 50)
	s, ui := newStore(t, l)

	var done bool
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { done = fs.Complete })
	ui.until(func() bool { return done })
	before := l.callCount()

	var got *FolderSnapshot
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { got = &fs })
	if got == nil || !got.Complete || got.Loading || len(got.Items) != 100 {
		t.Fatalf("缓存命中应在 Watch 返回前同步给出完整结果: %+v", got)
	}
	if l.callCount() != before {
		t.Fatal("缓存有效期内不应发请求")
	}
}

func TestCacheExpiresAfterTTL(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 1, 10)
	s, ui := newStore(t, l)
	s.cache = newListingCacheForTest(50 * time.Millisecond)

	var done bool
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { done = fs.Complete })
	ui.until(func() bool { return done })
	time.Sleep(80 * time.Millisecond)

	done = false
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { done = fs.Complete })
	ui.until(func() bool { return done })
	if l.callCount() != 2 {
		t.Fatalf("过期后应重新请求，实际请求 %d 次", l.callCount())
	}
}

func TestForceReloadIgnoresCache(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 1, 10)
	s, ui := newStore(t, l)

	var done bool
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { done = fs.Complete })
	ui.until(func() bool { return done })

	l.mu.Lock()
	l.pages["1"] = nil
	l.mu.Unlock()
	l.addFolder("1", 1, 3) // 服务端内容变了

	var last FolderSnapshot
	s.Watch("1", watchForce, func(fs FolderSnapshot) { last = fs })
	if !last.Loading || len(last.Items) != 0 {
		t.Fatalf("强制刷新应从空列表重新开始: %+v", last)
	}
	ui.until(func() bool { return last.Complete })
	if len(last.Items) != 3 || l.callCount() != 2 {
		t.Fatalf("强制刷新应重新请求并得到新内容: items=%d calls=%d", len(last.Items), l.callCount())
	}
}

func TestTreeAndListShareOneLoad(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 2, 10)
	l.gate = make(chan struct{})
	s, ui := newStore(t, l)

	// 列表进入文件夹的同时，树也展开了同一个节点
	var listDone, treeDone bool
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { listDone = fs.Complete })
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { treeDone = fs.Complete })
	close(l.gate)
	ui.until(func() bool { return listDone && treeDone })
	if l.callCount() != 2 {
		t.Fatalf("两个订阅者应共用一次加载（2 页 = 2 次请求），实际 %d 次", l.callCount())
	}
}

func TestLeavingFolderCancelsLoadAndResumesFromMarker(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 3, 10)
	l.gate = make(chan struct{})
	l.started = make(chan listCall, 16)
	s, ui := newStore(t, l)

	var last FolderSnapshot
	calls := 0
	stop := s.Watch("1", watchNormal, func(fs FolderSnapshot) { last = fs; calls++ })
	<-l.started
	l.gate <- struct{}{} // 放行第 1 页
	ui.until(func() bool { return len(last.Items) == 10 })
	<-l.started // 第 2 页的请求已发出、正在等待

	stop() // 用户离开了这个文件夹
	callsAtStop := calls
	ui.drain(100 * time.Millisecond)
	if calls != callsAtStop {
		t.Fatal("取消订阅后不应再收到回调")
	}
	if l.callCount() != 2 {
		t.Fatalf("离开后应中止加载，不再请求第 3 页；实际请求 %d 次", l.callCount())
	}

	// 回到这个文件夹：从已加载的第 1 页之后接着来，不重复请求第 1 页
	l.mu.Lock()
	l.gate, l.started = nil, nil
	l.mu.Unlock()
	var again FolderSnapshot
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { again = fs })
	if len(again.Items) != 10 || !again.Loading {
		t.Fatalf("回来时应先显示已加载的 10 条并继续加载: %+v", again)
	}
	ui.until(func() bool { return again.Complete })
	if len(again.Items) != 30 {
		t.Fatalf("应最终加载全部 30 条，实际 %d", len(again.Items))
	}
	got := l.callList()
	if fmt.Sprint(got[2:]) != "[{1 p1} {1 p2}]" {
		t.Fatalf("续传应从 marker p1 开始: %v", got)
	}
}

func TestAutoLoadCapAndContinue(t *testing.T) {
	l := newFakeLister()
	l.addFolder("big", 25, 1000) // 25,000 条
	s, ui := newStore(t, l)

	var last FolderSnapshot
	s.Watch("big", watchNormal, func(fs FolderSnapshot) { last = fs })
	ui.until(func() bool { return !last.Loading })
	if !last.Capped || last.Complete || len(last.Items) != AutoLoadLimit {
		t.Fatalf("应在 %d 条处暂停: capped=%v complete=%v n=%d", AutoLoadLimit, last.Capped, last.Complete, len(last.Items))
	}
	if l.callCount() != 10 {
		t.Fatalf("达到上限后不应继续发请求，实际 %d 次", l.callCount())
	}

	// 再次进入（缓存内）：仍停在上限处，不自动继续
	var again FolderSnapshot
	s.Watch("big", watchNormal, func(fs FolderSnapshot) { again = fs })
	if !again.Capped || again.Loading || l.callCount() != 10 {
		t.Fatalf("未点“继续加载”时不应继续: %+v", again)
	}

	// 用户点“继续加载”：再加载一万条
	s.Watch("big", watchMore, func(fs FolderSnapshot) { last = fs })
	ui.until(func() bool { return !last.Loading })
	if !last.Capped || len(last.Items) != 2*AutoLoadLimit {
		t.Fatalf("继续加载后应停在 %d 条: n=%d", 2*AutoLoadLimit, len(last.Items))
	}
	s.Watch("big", watchMore, func(fs FolderSnapshot) { last = fs })
	ui.until(func() bool { return !last.Loading })
	if !last.Complete || last.Capped || len(last.Items) != 25000 {
		t.Fatalf("最后一轮应加载完: complete=%v n=%d", last.Complete, len(last.Items))
	}
}

func TestLoadErrorKeepsPartialResult(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 3, 10)
	boom := errors.New("HTTP 502")
	l.fail[listCall{"1", "p1"}] = boom
	s, ui := newStore(t, l)

	var last FolderSnapshot
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { last = fs })
	ui.until(func() bool { return !last.Loading })
	if !errors.Is(last.Err, boom) || len(last.Items) != 10 || last.Complete {
		t.Fatalf("出错时应保留已加载的部分并报告错误: %+v", last)
	}

	// 重试（再次进入）：从出错的那一页接着来
	l.mu.Lock()
	delete(l.fail, listCall{"1", "p1"})
	l.mu.Unlock()
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { last = fs })
	ui.until(func() bool { return last.Complete })
	if len(last.Items) != 30 || last.Err != nil {
		t.Fatalf("重试后应加载完: %+v", last)
	}
}

func TestFirstPageErrorIsNotCached(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 1, 5)
	l.fail[listCall{"1", ""}] = errors.New("HTTP 403")
	s, ui := newStore(t, l)

	var last FolderSnapshot
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { last = fs })
	ui.until(func() bool { return last.Err != nil })
	if last.Loading || len(last.Items) != 0 {
		t.Fatalf("首页失败: %+v", last)
	}
	l.mu.Lock()
	delete(l.fail, listCall{"1", ""})
	l.mu.Unlock()
	s.Watch("1", watchNormal, func(fs FolderSnapshot) { last = fs })
	ui.until(func() bool { return last.Complete })
	if len(last.Items) != 5 {
		t.Fatalf("失败不应被缓存，再次进入应重新请求: %+v", last)
	}
}

func TestSnapshotItemsAreNotAliased(t *testing.T) {
	l := newFakeLister()
	l.addFolder("1", 2, 3)
	l.gate = make(chan struct{})
	s, ui := newStore(t, l)

	var first []boxapi.Item
	var last FolderSnapshot
	s.Watch("1", watchNormal, func(fs FolderSnapshot) {
		if len(fs.Items) == 3 && first == nil {
			first = fs.Items
		}
		last = fs
	})
	l.gate <- struct{}{}
	ui.until(func() bool { return first != nil })
	// 使用方对快照 append 不应写到缓存的底层数组里
	_ = append(first, boxapi.Item{ID: "intruder"})
	l.gate <- struct{}{}
	ui.until(func() bool { return last.Complete })
	if last.Items[3].ID == "intruder" {
		t.Fatal("快照的切片容量应被限制，防止使用方 append 污染缓存")
	}
}

// ---- App 级别：用模拟的 Box 服务器 ----

type staticTokens struct{}

func (staticTokens) Token(context.Context) (string, error) { return "tok", nil }
func (staticTokens) Invalidate(string)                     {}

// newTestApp 创建一个已“连接”到模拟服务器的 App。
func newTestApp(t *testing.T, h http.Handler) (*App, *uiLoop) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	ui := newUILoop(t)
	a, err := New(Options{
		Settings:     config.Default(),
		SettingsPath: filepath.Join(t.TempDir(), "settings.json"),
		Post:         ui.post,
	})
	if err != nil {
		t.Fatal(err)
	}
	client := boxapi.New(srv.Client(), staticTokens{})
	client.SetBaseURL(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	a.sess = &Session{Client: client, User: &boxapi.User{}, RootID: "0", ctx: ctx, cancel: cancel}
	a.sess.folders = newFolderStore(ctx, client, a.post)
	t.Cleanup(a.Close)
	return a, ui
}

func TestNavigationDropsStaleResults(t *testing.T) {
	releaseSlow := make(chan struct{})
	a, ui := newTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/folders/slow/") {
			select {
			case <-releaseSlow:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, `{"entries":[{"type":"file","id":"s1","name":"slow.txt"}],"next_marker":""}`)
			return
		}
		fmt.Fprint(w, `{"entries":[{"type":"file","id":"f1","name":"fast.txt"}],"next_marker":""}`)
	}))

	var slowCalls int
	a.OpenFolder("slow", false, func(fs FolderSnapshot) {
		if !fs.Loading {
			slowCalls++
		}
	})
	// 用户没等慢的那个返回就切到了别的文件夹
	var fast FolderSnapshot
	a.OpenFolder("fast", false, func(fs FolderSnapshot) { fast = fs })
	ui.until(func() bool { return fast.Complete })
	close(releaseSlow)
	ui.drain(150 * time.Millisecond)

	if slowCalls != 0 {
		t.Fatal("已离开的文件夹的结果不应再到达界面")
	}
	if len(fast.Items) != 1 || fast.Items[0].Name != "fast.txt" {
		t.Fatalf("当前文件夹的内容不对: %+v", fast)
	}
}

func TestSearchPagingAndCancel(t *testing.T) {
	var offsets []string
	var mu sync.Mutex
	a, ui := newTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			fmt.Fprint(w, `{"entries":[],"next_marker":""}`)
			return
		}
		off := r.URL.Query().Get("offset")
		mu.Lock()
		offsets = append(offsets, off)
		mu.Unlock()
		switch off {
		case "0":
			fmt.Fprint(w, `{"total_count":3,"offset":0,"limit":200,"entries":[{"type":"file","id":"1","name":"a"},{"type":"file","id":"2","name":"b"}]}`)
		case "2":
			fmt.Fprint(w, `{"total_count":3,"offset":2,"limit":200,"entries":[{"type":"folder","id":"3","name":"c"}]}`)
		}
	}))

	var last SearchSnapshot
	var first *SearchSnapshot
	a.Search(boxapi.SearchQuery{Query: "x"}, func(s SearchSnapshot) {
		if first == nil {
			first = &s
		}
		last = s
	})
	if first == nil || !first.Loading {
		t.Fatal("Search 应立即同步回调一次“搜索中”")
	}
	ui.until(func() bool { return !last.Loading })
	if len(last.Hits) != 2 || last.Total != 3 || !last.More {
		t.Fatalf("第一页不对: %+v", last)
	}

	a.SearchMore()
	a.SearchMore() // 正在加载时的重复调用应被忽略
	ui.until(func() bool { return !last.Loading })
	if len(last.Hits) != 3 || last.More || last.Hits[2].Kind != boxapi.KindFolder {
		t.Fatalf("第二页不对: %+v", last)
	}
	a.SearchMore() // 没有更多了
	ui.drain(50 * time.Millisecond)
	mu.Lock()
	got := fmt.Sprint(offsets)
	mu.Unlock()
	if got != "[0 2]" {
		t.Fatalf("应恰好请求两页: %s", got)
	}

	// 搜索结果显示期间进入文件夹：搜索状态被清除
	var fs FolderSnapshot
	a.OpenFolder("0", false, func(s FolderSnapshot) { fs = s })
	ui.until(func() bool { return fs.Complete })
	a.SearchMore()
	ui.drain(50 * time.Millisecond)
	mu.Lock()
	n := len(offsets)
	mu.Unlock()
	if n != 2 {
		t.Fatal("离开搜索后 SearchMore 不应再发请求")
	}
}

func TestLookupFileThenFolder(t *testing.T) {
	var paths []string
	var mu sync.Mutex
	a, ui := newTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/files/111":
			fmt.Fprint(w, `{"type":"file","id":"111","name":"a.txt","etag":"1"}`)
		case "/folders/222":
			fmt.Fprint(w, `{"type":"folder","id":"222","name":"dir","etag":"0"}`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"code":"not_found","message":"Not Found"}`)
		}
	}))

	var d *boxapi.Detail
	var err error
	done := false
	cb := func(dd *boxapi.Detail, e error) { d, err, done = dd, e, true }

	a.Lookup("111", cb)
	ui.until(func() bool { return done })
	if err != nil || d.Kind != boxapi.KindFile || d.Name != "a.txt" {
		t.Fatalf("文件 ID 应直接命中: %+v %v", d, err)
	}

	done = false
	a.Lookup("222", cb)
	ui.until(func() bool { return done })
	if err != nil || d.Kind != boxapi.KindFolder || d.Name != "dir" {
		t.Fatalf("文件 404 后应按文件夹 ID 查: %+v %v", d, err)
	}

	done = false
	a.Lookup("333", cb)
	ui.until(func() bool { return done })
	if !boxapi.IsNotFound(err) {
		t.Fatalf("都找不到时应返回 404: %v", err)
	}
	mu.Lock()
	got := fmt.Sprint(paths)
	mu.Unlock()
	if got != "[/files/111 /files/222 /folders/222 /files/333 /folders/333]" {
		t.Fatalf("查找顺序不对: %s", got)
	}

	// 查找结果进入详情缓存：随后显示详情时不必再请求
	cached := a.Detail(boxapi.KindFile, "111", "1", func(*boxapi.Detail, error) {})
	if !cached {
		t.Fatal("Lookup 的结果应进入详情缓存")
	}
}

func TestDetailDebounceAndCache(t *testing.T) {
	var requested []string
	var mu sync.Mutex
	a, ui := newTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"type":"file","id":%q,"name":"f%s","etag":"1"}`, id, id)
	}))

	// 方向键连续移动：1 → 2 → 3 → 4，只有最后停留的那一行应发请求
	var got []*boxapi.Detail
	for _, id := range []string{"1", "2", "3", "4"} {
		a.Detail(boxapi.KindFile, id, "1", func(d *boxapi.Detail, err error) { got = append(got, d) })
		time.Sleep(20 * time.Millisecond)
	}
	ui.until(func() bool { return len(got) > 0 })
	ui.drain(100 * time.Millisecond)
	mu.Lock()
	reqs := fmt.Sprint(requested)
	mu.Unlock()
	if reqs != "[/files/4]" || len(got) != 1 || got[0].ID != "4" {
		t.Fatalf("防抖后只应请求最后选中的条目: requests=%s results=%d", reqs, len(got))
	}

	// 再次选中同一项（etag 未变）：命中缓存，同步返回，不发请求
	var again *boxapi.Detail
	if !a.Detail(boxapi.KindFile, "4", "1", func(d *boxapi.Detail, err error) { again = d }) || again == nil {
		t.Fatal("缓存命中应同步回调")
	}
	// etag 变了：缓存不命中
	if a.Detail(boxapi.KindFile, "4", "2", func(*boxapi.Detail, error) {}) {
		t.Fatal("etag 变化后不应命中缓存")
	}
	a.CancelDetail()
	ui.drain(300 * time.Millisecond)
	mu.Lock()
	n := len(requested)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("防抖窗口内被取消的请求不应发出，实际共 %d 次", n)
	}
}

func TestNotConnected(t *testing.T) {
	ui := newUILoop(t)
	a, _ := New(Options{Settings: config.Default(), SettingsPath: filepath.Join(t.TempDir(), "s.json"), Post: ui.post})
	defer a.Close()

	var fsErr, searchErr, lookupErr, detailErr error
	a.OpenFolder("0", false, func(s FolderSnapshot) { fsErr = s.Err })
	a.Search(boxapi.SearchQuery{Query: "x"}, func(s SearchSnapshot) { searchErr = s.Err })
	a.Lookup("1", func(_ *boxapi.Detail, err error) { lookupErr = err })
	a.Detail(boxapi.KindFile, "1", "", func(_ *boxapi.Detail, err error) { detailErr = err })
	for _, err := range []error{fsErr, searchErr, lookupErr, detailErr} {
		if !errors.Is(err, ErrNotConnected) {
			t.Fatalf("未连接时应返回 ErrNotConnected，实际 %v", err)
		}
	}
}

// ---- 设置 ----

func TestSaveSettingsWritesLatest(t *testing.T) {
	ui := newUILoop(t)
	path := filepath.Join(t.TempDir(), "sub", "settings.json")
	a, _ := New(Options{Settings: config.Default(), SettingsPath: path, Post: ui.post})
	defer a.Close()

	for i := 1; i <= 20; i++ {
		a.Settings.Transfer.DownloadDir = fmt.Sprintf(`C:\dl\%d`, i)
		a.SaveSettings()
	}
	a.Settings.Transfer.DownloadDir = `C:\dl\final`
	if err := a.SaveSettingsNow(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // 让后台的保存协程都跑完
	got, err := config.Load(path)
	if err != nil || got.Transfer.DownloadDir != `C:\dl\final` {
		t.Fatalf("磁盘上应是最新的设置: %+v %v", got.Transfer, err)
	}
}

func TestProxyConfigFrom(t *testing.T) {
	enc, err := config.Protect("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ProxyConfigFrom(config.Proxy{Mode: config.ProxyManual, Host: "h", Port: 8080, Username: "u", PasswordEnc: enc})
	if err != nil || cfg.Password != "s3cret" || cfg.Username != "u" || cfg.Host != "h" {
		t.Fatalf("应解密出代理密码: %+v %v", cfg, err)
	}
	cfg, err = ProxyConfigFrom(config.Proxy{Mode: config.ProxyManual, Host: "h", Port: 8080, PasswordEnc: "garbage"})
	if err == nil || cfg.Password != "" || cfg.Host != "h" {
		t.Fatalf("解密失败应报错并返回不带密码的配置: %+v %v", cfg, err)
	}
	cfg, err = ProxyConfigFrom(config.Proxy{Mode: config.ProxyNone, PasswordEnc: "garbage"})
	if err != nil || cfg.Mode != config.ProxyNone {
		t.Fatalf("非手动模式不应尝试解密: %+v %v", cfg, err)
	}
}

// ---- 下载规划 ----

func TestPlanDownloads(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "exists.txt"), []byte("old"), 0o644)
	os.WriteFile(filepath.Join(dir, "dup (1).txt"), []byte("old"), 0o644)

	files := []boxapi.Item{
		{ID: "1", Name: "new.txt", Size: 10, Kind: boxapi.KindFile},
		{ID: "2", Name: "exists.txt", Kind: boxapi.KindFile},
		{ID: "3", Name: "dup.txt", Kind: boxapi.KindFile},
		{ID: "4", Name: "dup.txt", Kind: boxapi.KindFile}, // 同一批里重名（来自不同文件夹）
		{ID: "5", Name: `a:b?.txt`, Kind: boxapi.KindFile},
		{ID: "6", Name: "busy.txt", Kind: boxapi.KindFile},
		{ID: "7", Name: "DUP.TXT", Kind: boxapi.KindFile}, // 只有大小写不同，在 Windows 上也算重名
	}
	reserved := map[string]struct{}{transfer.PathKey(filepath.Join(dir, "busy.txt")): {}}
	plan, err := planDownloads(files, dir, reserved)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		name   string
		exists bool
	}{
		{"new.txt", false},
		{"exists.txt", true}, // 与磁盘上的文件冲突：交给用户决定
		{"dup.txt", false},
		{"dup (2).txt", false},  // 批内重名自动改名，并避开磁盘上已有的 dup (1).txt
		{"a_b_.txt", false},     // 非法字符已替换
		{"busy (1).txt", false}, // 与进行中的任务撞名
		{"DUP (3).TXT", false},
	}
	if len(plan) != len(want) {
		t.Fatalf("计划条数不对: %d", len(plan))
	}
	for i, w := range want {
		if filepath.Base(plan[i].Dest) != w.name || plan[i].Exists != w.exists || filepath.Dir(plan[i].Dest) != dir {
			t.Errorf("第 %d 项: got %q exists=%v, want %q exists=%v", i, filepath.Base(plan[i].Dest), plan[i].Exists, w.name, w.exists)
		}
	}
	if plan[0].FileID != "1" || plan[0].Size != 10 || plan[4].Name != `a:b?.txt` {
		t.Errorf("应保留 Box 上的原始信息: %+v", plan[0])
	}
}

func TestPlanDownloadsBadDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "afile")
	os.WriteFile(file, nil, 0o644)
	if _, err := planDownloads([]boxapi.Item{{ID: "1", Name: "a", Kind: boxapi.KindFile}}, file, map[string]struct{}{}); !errors.Is(err, ErrDownloadDir) {
		t.Fatalf("保存目录是一个文件时应报错: %v", err)
	}
	// 目录不存在不算错：下载时会自动创建
	if _, err := planDownloads(nil, filepath.Join(t.TempDir(), "not", "yet"), map[string]struct{}{}); err != nil {
		t.Fatalf("目录不存在不应报错: %v", err)
	}
}

func TestDownloadEndToEnd(t *testing.T) {
	content := map[string]string{"1": "content one", "2": "content two", "3": "content three", "4": "content four"}
	var downloads atomic.Int32
	var srvURL string
	a, ui := newTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		switch {
		case len(parts) == 2 && parts[0] == "files": // 取大小和 SHA-1
			body := content[parts[1]]
			fmt.Fprintf(w, `{"size":%d,"sha1":""}`, len(body))
		case len(parts) == 3 && parts[2] == "content": // 302 到“下载域名”
			http.Redirect(w, r, srvURL+"/dl/"+parts[1], http.StatusFound)
		case len(parts) == 2 && parts[0] == "dl":
			downloads.Add(1)
			fmt.Fprint(w, content[parts[1]])
		}
	}))
	srvURL = a.sess.Client.BaseURL()

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("old b"), 0o644)
	os.WriteFile(filepath.Join(dir, "c.txt"), []byte("old c"), 0o644)
	os.WriteFile(filepath.Join(dir, "d.txt"), []byte("old d"), 0o644)

	items := []boxapi.Item{
		{ID: "1", Name: "a.txt", Kind: boxapi.KindFile},
		{ID: "2", Name: "b.txt", Kind: boxapi.KindFile},
		{ID: "3", Name: "c.txt", Kind: boxapi.KindFile},
		{ID: "4", Name: "d.txt", Kind: boxapi.KindFile},
		{ID: "9", Name: "folder", Kind: boxapi.KindFolder}, // 文件夹被忽略（第二阶段）
	}
	var plan []PlannedDownload
	a.PlanDownloads(items, dir, func(p []PlannedDownload, err error) {
		if err != nil {
			t.Error(err)
		}
		plan = p
	})
	ui.until(func() bool { return plan != nil })
	if len(plan) != 4 || plan[0].Exists || !plan[1].Exists || !plan[2].Exists || !plan[3].Exists {
		t.Fatalf("计划不对: %+v", plan)
	}

	plan[1].Action = ConflictOverwrite
	plan[2].Action = ConflictRename
	plan[3].Action = ConflictSkip
	started := -1
	a.StartDownloads(plan, func(n int) { started = n })
	ui.until(func() bool { return started >= 0 })
	if started != 3 {
		t.Fatalf("应有 3 个任务入队（1 个跳过），实际 %d", started)
	}
	ui.until(func() bool { return a.Transfers.Active() == 0 })

	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return string(b)
	}
	if read("a.txt") != "content one" {
		t.Errorf("a.txt 内容不对: %q", read("a.txt"))
	}
	if read("b.txt") != "content two" {
		t.Errorf("b.txt 应被覆盖: %q", read("b.txt"))
	}
	if read("c.txt") != "old c" || read("c (1).txt") != "content three" {
		t.Errorf("c.txt 应保留原文件并另存为 c (1).txt: %q / %q", read("c.txt"), read("c (1).txt"))
	}
	if read("d.txt") != "old d" || downloads.Load() != 3 {
		t.Errorf("d.txt 应被跳过: %q，下载次数 %d", read("d.txt"), downloads.Load())
	}
	for _, task := range a.Transfers.Snapshot() {
		if task.State != transfer.StateDone {
			t.Errorf("任务未成功: %+v", task)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			t.Errorf("不应留下 .part 文件: %s", e.Name())
		}
	}
}
