package app

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/logx"
	"boxbrowser/internal/netx"
	"boxbrowser/internal/transfer"
)

// ---- 测试环境：模拟的 Box + 模拟网络层白名单的 Transport ----

// permitSpy 站在 http.Client 和模拟服务器之间，按网络层白名单的规则检查写请求：
// 请求的 context 里没有覆盖它的有效写许可就拒绝（正式运行时由 netx.Guard 执行同样的检查，
// 这里只是因为模拟服务器不在 Box 的域名下，不能直接用 Guard）。
type permitSpy struct {
	next http.RoundTripper

	mu      sync.Mutex
	allowed []string // 放行的写请求："POST /upload/files/content"
	blocked []string
}

func (s *permitSpy) RoundTrip(req *http.Request) (*http.Response, error) {
	op, target, isWrite := classifyWrite(req)
	if isWrite {
		label := req.Method + " " + req.URL.Path
		ok := netx.PermitFrom(req.Context()).Allows(op, target)
		s.mu.Lock()
		if ok {
			s.allowed = append(s.allowed, label)
		} else {
			s.blocked = append(s.blocked, label)
		}
		s.mu.Unlock()
		if !ok {
			if req.Body != nil {
				req.Body.Close()
			}
			return nil, &netx.BlockedError{Method: req.Method, Host: req.URL.Host, Path: req.URL.Path, Reason: "no valid write permit"}
		}
	}
	return s.next.RoundTrip(req)
}

func classifyWrite(req *http.Request) (op netx.WriteOp, target string, isWrite bool) {
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	switch req.Method {
	case http.MethodPost:
		if len(parts) == 4 && parts[0] == "upload" { // /upload/files/{id}/content
			return netx.OpUpload, netx.FileTarget(parts[2]), true
		}
		return netx.OpUpload, "", true // /upload/files/content
	case http.MethodDelete:
		if len(parts) == 2 && parts[0] == "folders" {
			return netx.OpDelete, netx.FolderTarget(parts[1]), true
		}
		if len(parts) == 2 {
			return netx.OpDelete, netx.FileTarget(parts[1]), true
		}
		return netx.OpDelete, "?", true
	}
	return 0, "", false
}

func (s *permitSpy) lists() (allowed, blocked []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.allowed...), append([]string(nil), s.blocked...)
}

// fakeDrive 模拟 Box 上的一个文件夹：预检、上传、删除。
type fakeDrive struct {
	t  *testing.T
	mu sync.Mutex

	files      map[string]*driveFile // 名称 → 文件
	nextID     int
	deleted    []string          // "file 11 If-Match=3"
	deleteCode map[string]int    // ID → 删除时返回的状态码（默认 204）
	childCount map[string]int    // 文件夹 ID → 直接子项数
	requests   int               // 收到的请求总数
	uploadGate chan struct{}     // 非 nil 时，上传请求读完内容后等它关闭才应答
	uploading  chan struct{}     // 非 nil 时，每个上传请求到达时通知
	failUpload map[string][]int  // 名称 → 依次返回的状态码（内容照样存下来），用完后正常应答
	md5Seen    map[string]string // 名称 → 收到的 Content-MD5
}

type driveFile struct {
	id       string
	content  []byte
	versions int
}

func newFakeDrive(t *testing.T) *fakeDrive {
	return &fakeDrive{
		t: t, files: map[string]*driveFile{}, nextID: 900,
		deleteCode: map[string]int{}, childCount: map[string]int{},
		failUpload: map[string][]int{}, md5Seen: map[string]string{},
	}
}

func (d *fakeDrive) put(name, id, content string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.files[name] = &driveFile{id: id, content: []byte(content), versions: 1}
}

func (d *fakeDrive) file(name string) (driveFile, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, ok := d.files[name]
	if !ok {
		return driveFile{}, false
	}
	return *f, true
}

func (d *fakeDrive) requestCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.requests
}

func (d *fakeDrive) deletedList() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.deleted...)
}

func sha1Hex(b []byte) string {
	sum := sha1.Sum(b)
	return hex.EncodeToString(sum[:])
}

func (d *fakeDrive) conflictJSON(name string, f *driveFile) string {
	return fmt.Sprintf(`{"type":"error","status":409,"code":"item_name_in_use","message":"Item with the same name already exists",
		"context_info":{"conflicts":{"type":"file","id":%q,"name":%q,"etag":"1","sha1":%q}}}`, f.id, name, sha1Hex(f.content))
}

func (d *fakeDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.requests++
	d.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")

	switch {
	case r.Method == http.MethodOptions && r.URL.Path == "/files/content": // 预检
		var body struct {
			Name string `json:"name"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		d.mu.Lock()
		f := d.files[body.Name]
		d.mu.Unlock()
		if f != nil {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, d.conflictJSON(body.Name, f))
			return
		}
		if body.Name == "denied.txt" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"code":"access_denied_insufficient_permissions","status":403}`)
			return
		}
		fmt.Fprint(w, `{"upload_url":"x"}`)

	case r.Method == http.MethodPost && parts[0] == "upload":
		d.serveUpload(w, r, parts)

	case r.Method == http.MethodDelete && len(parts) == 2:
		kind := strings.TrimSuffix(parts[0], "s")
		d.mu.Lock()
		code := d.deleteCode[parts[1]]
		d.deleted = append(d.deleted, fmt.Sprintf("%s %s If-Match=%s recursive=%s", kind, parts[1], r.Header.Get("If-Match"), r.URL.Query().Get("recursive")))
		d.mu.Unlock()
		if code == 0 {
			code = http.StatusNoContent
		}
		w.WriteHeader(code)

	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "folders" && parts[2] == "items":
		if r.URL.Query().Get("limit") == "1" { // 子项计数
			d.mu.Lock()
			n, ok := d.childCount[parts[1]]
			d.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprintf(w, `{"total_count":%d,"entries":[]}`, n)
			return
		}
		fmt.Fprint(w, `{"entries":[],"next_marker":""}`)

	default:
		d.t.Errorf("模拟服务器收到了意料之外的请求: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}
}

func (d *fakeDrive) serveUpload(w http.ResponseWriter, r *http.Request, parts []string) {
	if d.uploading != nil {
		d.uploading <- struct{}{}
	}
	mr, err := r.MultipartReader()
	if err != nil {
		d.t.Errorf("上传请求不是 multipart: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var name string
	var content []byte
	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		data, _ := io.ReadAll(part)
		switch part.FormName() {
		case "attributes":
			var a struct {
				Name string `json:"name"`
			}
			json.Unmarshal(data, &a)
			name = a.Name
		case "file":
			content = data
			if name == "" {
				name = part.FileName()
			}
		}
	}
	if d.uploadGate != nil {
		select {
		case <-d.uploadGate:
		case <-r.Context().Done():
			return
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.md5Seen[name] = r.Header.Get("Content-MD5")
	f := d.files[name]
	switch {
	case len(parts) == 4: // /upload/files/{id}/content：新版本
		if f == nil || f.id != parts[2] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.content, f.versions = content, f.versions+1
	case f != nil: // 新文件但已有同名的
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, d.conflictJSON(name, f))
		return
	default:
		d.nextID++
		f = &driveFile{id: fmt.Sprint(d.nextID), content: content, versions: 1}
		d.files[name] = f
	}
	if codes := d.failUpload[name]; len(codes) > 0 {
		d.failUpload[name] = codes[1:]
		w.WriteHeader(codes[0]) // 内容已经存下了，但应答是失败：模拟“其实成功了、响应丢了”
		return
	}
	w.WriteHeader(http.StatusCreated)
	fmt.Fprintf(w, `{"total_count":1,"entries":[{"type":"file","id":%q,"name":%q,"etag":"%d","size":%d}]}`, f.id, name, f.versions, len(content))
}

// writeEnv 是写操作测试的环境。
type writeEnv struct {
	app   *App
	ui    *uiLoop
	drive *fakeDrive
	spy   *permitSpy
	audit string // audit.log 的路径

	writeChanges  int
	remoteChanged []string
}

func newWriteEnv(t *testing.T) *writeEnv {
	t.Helper()
	e := &writeEnv{drive: newFakeDrive(t), ui: newUILoop(t)}
	srv := httptest.NewServer(e.drive)
	t.Cleanup(srv.Close)
	e.spy = &permitSpy{next: srv.Client().Transport}
	hc := &http.Client{Transport: e.spy}

	dir := t.TempDir()
	e.audit = filepath.Join(dir, "audit.log")
	audit, err := logx.Open(e.audit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(audit.Close)

	a, err := New(Options{
		Settings:        config.Default(),
		SettingsPath:    filepath.Join(dir, "settings.json"),
		Audit:           audit,
		Post:            e.ui.post,
		OnWriteChanged:  func() { e.writeChanges++ },
		OnRemoteChanged: func(id string) { e.remoteChanged = append(e.remoteChanged, id) },
	})
	if err != nil {
		t.Fatal(err)
	}
	client := boxapi.New(hc, staticTokens{})
	client.SetBaseURL(srv.URL)
	client.SetUploadURL(srv.URL + "/upload")
	ctx, cancel := context.WithCancel(context.Background())
	a.sess = &Session{
		Profile: config.Profile{Name: "qas"},
		Client:  client,
		User:    &boxapi.User{Name: "AppUserX", Login: "x@example.com"},
		RootID:  "0", ctx: ctx, cancel: cancel,
	}
	a.sess.folders = newFolderStore(ctx, client, a.post)
	t.Cleanup(a.Close)
	e.app = a
	return e
}

func (e *writeEnv) auditText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(e.audit)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// onlyBatch 返回当前唯一的一批写任务。
func (e *writeEnv) onlyBatch(t *testing.T) *writeBatch {
	t.Helper()
	if len(e.app.writeBatches) != 1 {
		t.Fatalf("应恰好有一批写任务，实际 %d", len(e.app.writeBatches))
	}
	for b := range e.app.writeBatches {
		return b
	}
	return nil
}

func localFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *writeEnv) plan(t *testing.T, folderID string, paths ...string) *UploadPlan {
	t.Helper()
	var plan *UploadPlan
	var planErr error
	done := false
	e.app.PlanUploads(folderID, "/dev/data", paths, func(p *UploadPlan, err error) { plan, planErr, done = p, err, true })
	e.ui.until(func() bool { return done })
	if planErr != nil {
		t.Fatalf("规划上传失败: %v", planErr)
	}
	return plan
}

// ---- 开关与三层拦截 ----

func TestWriteIsOffByDefaultAndBlocksEverything(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	if a.WriteEnabled() || a.WriteState().Enabled {
		t.Fatal("开关默认应是关闭的")
	}
	src := localFile(t, t.TempDir(), "a.txt", "hello")
	del := []DeleteItem{{Item: boxapi.Item{ID: "11", Kind: boxapi.KindFile}, ParentID: "5"}}

	var planErr, prepErr error
	a.PlanUploads("5", "/dev", []string{src}, func(_ *UploadPlan, err error) { planErr = err })
	a.PrepareDelete(del, func(_ []DeleteItem, err error) { prepErr = err })
	if !errors.Is(planErr, ErrWriteDisabled) || !errors.Is(prepErr, ErrWriteDisabled) {
		t.Fatalf("开关关闭时规划上传 / 准备删除都应被拒绝: %v / %v", planErr, prepErr)
	}
	if _, err := a.StartUploads(&UploadPlan{FolderID: "5", Items: []PlannedUpload{{LocalPath: src, Name: "a.txt"}}}); !errors.Is(err, ErrWriteDisabled) {
		t.Fatalf("开关关闭时不能开始上传: %v", err)
	}
	called := false
	if err := a.Delete(del, nil, func([]DeleteResult) { called = true }); !errors.Is(err, ErrWriteDisabled) {
		t.Fatalf("开关关闭时不能删除: %v", err)
	}
	e.ui.drain(100 * time.Millisecond)
	if called || e.drive.requestCount() != 0 || a.Transfers.Active() != 0 || len(a.writeBatches) != 0 {
		t.Fatalf("被拒绝的操作不应发出任何请求或留下任务: requests=%d", e.drive.requestCount())
	}
}

func TestEnableWriteRequiresConnection(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	sess := a.sess
	a.sess = nil
	if err := a.EnableWrite(); !errors.Is(err, ErrNotConnected) || a.WriteEnabled() {
		t.Fatalf("未连接时不能打开开关: %v", err)
	}
	a.sess = sess
	if err := a.EnableWrite(); err != nil || !a.WriteEnabled() || e.writeChanges == 0 {
		t.Fatalf("已连接时应能打开并通知界面: %v", err)
	}
	if !strings.Contains(e.auditText(t), "操作=write_on") {
		t.Error("打开开关应记入审计日志")
	}
}

func TestDisconnectTurnsWriteOff(t *testing.T) {
	e := newWriteEnv(t)
	e.app.EnableWrite()
	e.app.Disconnect() // 切换连接时自动关闭
	if e.app.WriteEnabled() {
		t.Fatal("断开或切换连接后开关应关闭")
	}
	if !strings.Contains(e.auditText(t), "操作=write_off") {
		t.Error("关闭开关应记入审计日志")
	}
}

// 即使上层代码绕过了开关，写请求也过不了网络层：没有写许可的请求在发出前被真正的白名单拒绝。
// 这里用的是正式的 netx.Guard 和默认的 Box 地址；请求被拦在本机，不会产生任何网络访问。
func TestRealGuardBlocksWriteRequestsWithoutPermit(t *testing.T) {
	mgr, err := netx.NewManager(netx.ProxyConfig{Mode: netx.ProxyNone}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	client := boxapi.New(mgr.Client(), staticTokens{})
	ctx := context.Background()

	_, upErr := client.Upload(ctx, "123", "a.txt", strings.NewReader("x"), 1, boxapi.UploadOptions{}, nil)
	_, verErr := client.UploadVersion(ctx, "456", "a.txt", strings.NewReader("x"), 1, boxapi.UploadOptions{}, nil)
	for name, err := range map[string]error{
		"上传新文件": upErr,
		"上传新版本": verErr,
		"删除文件":  client.DeleteFile(ctx, "456", "1"),
		"删除文件夹": client.DeleteFolder(ctx, "789", "0"),
	} {
		if netx.Classify(err) != netx.KindBlocked {
			t.Errorf("%s: 没有写许可应被白名单拒绝，实际 %v", name, err)
		}
	}

	// 许可已失效、或者不覆盖这个对象，同样发不出去
	revoked := netx.NewWritePermit(netx.OpDelete, netx.FileTarget("456"))
	revoked.Revoke()
	if err := client.DeleteFile(netx.WithWritePermit(ctx, revoked), "456", "1"); netx.Classify(err) != netx.KindBlocked {
		t.Errorf("许可失效后应被拒绝: %v", err)
	}
	other := netx.NewWritePermit(netx.OpDelete, netx.FileTarget("999"))
	if err := client.DeleteFile(netx.WithWritePermit(ctx, other), "456", "1"); netx.Classify(err) != netx.KindBlocked {
		t.Errorf("许可不覆盖的对象应被拒绝: %v", err)
	}
}

// ---- 自动关闭 ----

func TestAutoOffAfterIdle(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	a.writeTickEvery = time.Hour // 不让真实的定时器介入，由测试直接推进

	a.EnableWrite()
	if s := a.WriteState(); s.AutoOff != 10*time.Minute || s.Remaining != 10*time.Minute {
		t.Fatalf("打开时应从完整的 10 分钟开始计时: %+v", s)
	}
	now = now.Add(9*time.Minute + 59*time.Second)
	a.onWriteTick()
	if s := a.WriteState(); !s.Enabled || s.Remaining != time.Second {
		t.Fatalf("没到时间不应关闭: %+v", s)
	}
	now = now.Add(time.Second)
	a.onWriteTick()
	if a.WriteEnabled() {
		t.Fatal("空闲满 10 分钟应自动关闭")
	}
	if !strings.Contains(e.auditText(t), "空闲超时自动关闭") {
		t.Error("自动关闭应记入审计日志并写明原因")
	}
}

func TestAutoOffPausesWhileTasksRunAndRestartsAfterwards(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	a.writeTickEvery = time.Hour

	a.EnableWrite()
	now = now.Add(8 * time.Minute)
	b, err := a.beginWrite(netx.OpUpload, nil, 2) // 用户确认了一批 2 个任务
	if err != nil {
		t.Fatal(err)
	}
	if s := a.WriteState(); s.Tasks != 2 {
		t.Fatalf("应有 2 个任务: %+v", s)
	}

	// 任务跑了很久，远超自动关闭的时长：计时暂停，开关保持打开
	now = now.Add(45 * time.Minute)
	a.onWriteTick()
	if !a.WriteEnabled() {
		t.Fatal("有未结束的写任务时不应自动关闭")
	}
	b.taskDone()
	a.onWriteTick()
	if s := a.WriteState(); !s.Enabled || s.Tasks != 1 || !b.permit.Valid() {
		t.Fatalf("还剩一个任务时仍应暂停，许可仍有效: %+v", s)
	}

	// 最后一个任务结束：许可失效，从完整的 10 分钟重新计时
	b.taskDone()
	if b.permit.Valid() {
		t.Fatal("一批任务全部结束后写许可应失效")
	}
	if s := a.WriteState(); !s.Enabled || s.Tasks != 0 || s.Remaining != 10*time.Minute {
		t.Fatalf("最后一个任务结束后应从完整时长重新计时: %+v", s)
	}
	now = now.Add(10*time.Minute - time.Second)
	a.onWriteTick()
	if !a.WriteEnabled() {
		t.Fatal("重新计时后没到时间不应关闭")
	}
	now = now.Add(time.Second)
	a.onWriteTick()
	if a.WriteEnabled() {
		t.Fatal("重新计时满 10 分钟应关闭")
	}
	b.taskDone() // 多余的调用不应出问题
}

func TestConfirmingAWriteResetsTheTimer(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	a.writeTickEvery = time.Hour
	a.EnableWrite()

	now = now.Add(9 * time.Minute)
	b, _ := a.beginWrite(netx.OpDelete, []string{netx.FileTarget("1")}, 1)
	b.taskDone() // 瞬间完成
	now = now.Add(9 * time.Minute)
	a.onWriteTick()
	if !a.WriteEnabled() {
		t.Fatal("每次确认写操作都应重置计时：距上次操作才 9 分钟")
	}
}

func TestAutoOffDisabledWhenZero(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	a.writeTickEvery = time.Hour
	a.Settings.Write.AutoOffMinutes = 0
	a.EnableWrite()
	now = now.Add(48 * time.Hour)
	a.onWriteTick()
	if s := a.WriteState(); !s.Enabled || s.AutoOff != 0 {
		t.Fatalf("设为 0 时不应自动关闭: %+v", s)
	}

	// 设置改成 5 分钟后立即生效，从新的时长开始计时
	a.Settings.Write.AutoOffMinutes = 5
	a.ApplyWriteSettings()
	if s := a.WriteState(); s.Remaining != 5*time.Minute {
		t.Fatalf("修改设置后应按新的时长重新计时: %+v", s)
	}
}

func TestWriteTickerTurnsOffThroughUIThread(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	a.writeTickEvery = 5 * time.Millisecond
	a.EnableWrite()
	a.writeDeadline = time.Now().Add(30 * time.Millisecond)
	e.ui.until(func() bool { return !a.WriteEnabled() })
	if a.writeTickStop != nil {
		t.Fatal("关闭后定时器应停止")
	}
}

// ---- 上传 ----

func TestUploadEndToEnd(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	e.drive.put("b.txt", "77", "old b") // 目标文件夹里已有同名文件
	e.drive.put("c.txt", "78", "old c")
	dir := t.TempDir()
	pa := localFile(t, dir, "a.txt", "content a")
	pb := localFile(t, dir, "b.txt", "new b")
	pc := localFile(t, dir, "c.txt", "new c")
	pd := localFile(t, dir, "denied.txt", "x")
	sub := filepath.Join(dir, "subdir")
	os.Mkdir(sub, 0o755)

	a.EnableWrite()
	plan := e.plan(t, "5", pa, pb, pc, pd, sub, filepath.Join(dir, "missing.txt"))
	got := plan.Items
	if got[0].Err != nil || got[0].ConflictID != "" || got[0].Size != 9 {
		t.Errorf("a.txt 应是可上传的新文件: %+v", got[0])
	}
	if got[1].Err != nil || got[1].ConflictID != "77" || got[2].ConflictID != "78" {
		t.Errorf("b.txt / c.txt 应检出同名文件: %+v %+v", got[1], got[2])
	}
	if boxapi.StatusOf(got[3].Err) != 403 {
		t.Errorf("预检被拒的文件应带上原因: %+v", got[3])
	}
	if !errors.Is(got[4].Err, transfer.ErrNotRegularFile) {
		t.Errorf("目录不能上传: %+v", got[4])
	}
	var le *transfer.LocalError
	if !errors.As(got[5].Err, &le) {
		t.Errorf("不存在的文件应是本地错误: %+v", got[5])
	}
	if allowed, _ := e.spy.lists(); len(allowed) != 0 {
		t.Fatalf("规划阶段不应发出任何写请求: %v", allowed)
	}

	plan.Items[2].Skip = true // 用户在确认对话框里把 c.txt 改成“跳过”
	started, err := a.StartUploads(plan)
	if err != nil || started != 2 {
		t.Fatalf("应有 2 个任务入队: %d %v", started, err)
	}
	b := e.onlyBatch(t)
	// 许可只覆盖确认过的内容：可以上传新文件、可以给 77 上传新版本；不能动 78，更不能删除
	if !b.permit.Allows(netx.OpUpload, "") || !b.permit.Allows(netx.OpUpload, netx.FileTarget("77")) {
		t.Fatal("许可应覆盖确认过的上传")
	}
	if b.permit.Allows(netx.OpUpload, netx.FileTarget("78")) || b.permit.Allows(netx.OpDelete, netx.FileTarget("77")) {
		t.Fatal("许可不应覆盖被跳过的文件，也不应允许删除")
	}
	if s := a.WriteState(); s.Tasks != 2 {
		t.Fatalf("应有 2 个进行中的写任务: %+v", s)
	}

	e.ui.until(func() bool { return a.WriteState().Tasks == 0 && a.Transfers.Active() == 0 })
	if f, ok := e.drive.file("a.txt"); !ok || string(f.content) != "content a" || f.versions != 1 {
		t.Errorf("a.txt 应作为新文件上传: %+v", f)
	}
	if f, _ := e.drive.file("b.txt"); string(f.content) != "new b" || f.versions != 2 || f.id != "77" {
		t.Errorf("b.txt 应成为 77 的新版本: %+v", f)
	}
	if f, _ := e.drive.file("c.txt"); string(f.content) != "old c" || f.versions != 1 {
		t.Errorf("c.txt 被跳过，不应改动: %+v", f)
	}
	if _, ok := e.drive.file("denied.txt"); ok {
		t.Error("预检被拒的文件不应上传")
	}
	if e.drive.md5Seen["a.txt"] != sha1Hex([]byte("content a")) {
		t.Errorf("上传应带上内容的 SHA-1 供 Box 校验: %q", e.drive.md5Seen["a.txt"])
	}

	allowed, blocked := e.spy.lists()
	if len(blocked) != 0 || len(allowed) != 2 {
		t.Fatalf("两个上传请求都应带着有效许可通过: allowed=%v blocked=%v", allowed, blocked)
	}
	if b.permit.Valid() || len(a.writeBatches) != 0 {
		t.Fatal("这一批任务结束后写许可应失效")
	}
	for _, task := range a.Transfers.Snapshot() {
		if task.State != transfer.StateDone || task.Kind != transfer.KindUpload || task.Dest != "Box: /dev/data" {
			t.Errorf("上传任务状态不对: %+v", task)
		}
	}
	if len(e.remoteChanged) != 2 || e.remoteChanged[0] != "5" {
		t.Errorf("每个文件上传成功后都应通知界面目标文件夹有变化: %v", e.remoteChanged)
	}

	audit := e.auditText(t)
	for _, want := range []string{
		`操作=upload ID=901 父文件夹=5 路径="/dev/data/a.txt" 大小=9`,
		`操作=upload_version ID=77 父文件夹=5 路径="/dev/data/b.txt" 大小=5`,
		`连接="qas" 用户="AppUserX (x@example.com)"`,
		"结果=成功",
	} {
		if !strings.Contains(audit, want) {
			t.Errorf("审计日志缺少 %q:\n%s", want, audit)
		}
	}
	if strings.Contains(audit, "c.txt") || strings.Contains(audit, "denied.txt") {
		t.Errorf("没有执行的上传不应出现在审计日志里:\n%s", audit)
	}
}

func TestStartUploadsWithNothingToUpload(t *testing.T) {
	e := newWriteEnv(t)
	e.app.EnableWrite()
	plan := &UploadPlan{FolderID: "5", FolderPath: "/dev", Items: []PlannedUpload{
		{Name: "a.txt", Skip: true},
		{Name: "b.txt", Err: errors.New("nope")},
	}}
	if n, err := e.app.StartUploads(plan); n != 0 || err != nil || len(e.app.writeBatches) != 0 {
		t.Fatalf("没有可上传的文件时不应签发许可: n=%d err=%v", n, err)
	}
}

func TestDuplicateNamesInOneUploadAreRejected(t *testing.T) {
	e := newWriteEnv(t)
	e.app.EnableWrite()
	p1 := localFile(t, t.TempDir(), "Same.txt", "1")
	p2 := localFile(t, t.TempDir(), "same.TXT", "2")
	plan := e.plan(t, "5", p1, p2)
	if plan.Items[0].Err != nil || !errors.Is(plan.Items[1].Err, ErrDuplicateUploadName) {
		t.Fatalf("同一批里重名的第二个文件应被拒绝: %+v", plan.Items)
	}
}

// 手动关闭开关只阻止发起新的写操作，不打断已确认、正在进行的上传。
func TestTurningSwitchOffDoesNotInterruptConfirmedUpload(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	e.drive.uploadGate = make(chan struct{})
	e.drive.uploading = make(chan struct{}, 4)
	dir := t.TempDir()
	pa := localFile(t, dir, "a.txt", "still uploading")
	pb := localFile(t, dir, "b.txt", "later")

	a.EnableWrite()
	planA := e.plan(t, "5", pa)
	planB := e.plan(t, "5", pb)
	if n, err := a.StartUploads(planA); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	<-e.drive.uploading // 上传请求已到达服务器，正在进行

	a.DisableWrite()
	if s := a.WriteState(); s.Enabled || s.Tasks != 1 {
		t.Fatalf("关闭后应显示为只读但仍有 1 个已确认的任务: %+v", s)
	}
	if _, err := a.StartUploads(planB); !errors.Is(err, ErrWriteDisabled) {
		t.Fatalf("关闭后不能发起新的上传: %v", err)
	}
	if !e.onlyBatch(t).permit.Valid() {
		t.Fatal("关闭开关不应让已签发的许可失效")
	}

	close(e.drive.uploadGate)
	e.ui.until(func() bool { return a.WriteState().Tasks == 0 })
	if f, ok := e.drive.file("a.txt"); !ok || string(f.content) != "still uploading" {
		t.Fatalf("已确认的上传应继续执行到成功: %+v", f)
	}
	if tasks := a.Transfers.Snapshot(); len(tasks) != 1 || tasks[0].State != transfer.StateDone {
		t.Fatalf("任务应成功: %+v", tasks)
	}
	if _, ok := e.drive.file("b.txt"); ok {
		t.Fatal("被拒绝的上传不应发生")
	}
	if a.WriteEnabled() {
		t.Fatal("任务结束后开关仍应保持关闭")
	}
}

func TestCancelWritesStopsConfirmedUploads(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	e.drive.uploadGate = make(chan struct{})
	e.drive.uploading = make(chan struct{}, 4)
	defer close(e.drive.uploadGate)
	a.Transfers.SetConcurrency(1)
	dir := t.TempDir()

	a.EnableWrite()
	plan := e.plan(t, "5", localFile(t, dir, "a.txt", "aaa"), localFile(t, dir, "b.txt", "bbb"))
	if n, _ := a.StartUploads(plan); n != 2 {
		t.Fatalf("应有 2 个任务: %d", n)
	}
	<-e.drive.uploading // 第一个在传，第二个在排队

	a.CancelWrites() // 用户在切换连接 / 退出前选择“取消任务并继续”
	e.ui.until(func() bool { return a.WriteState().Tasks == 0 && a.Transfers.Active() == 0 })
	for _, task := range a.Transfers.Snapshot() {
		if task.State != transfer.StateCanceled {
			t.Errorf("任务应为已取消: %+v", task)
		}
	}
	if len(a.writeBatches) != 0 {
		t.Fatal("任务取消后这一批应结束、许可失效")
	}
	if n := strings.Count(e.auditText(t), "结果=已取消"); n != 2 {
		t.Errorf("被取消的两个上传都应记入审计日志，实际 %d 行:\n%s", n, e.auditText(t))
	}
	if len(e.remoteChanged) != 0 {
		t.Error("没有成功的上传，不应通知界面刷新")
	}
}

// 上传其实已经成功、只是响应丢了：自动重试时撞上自己刚传的文件（409，内容相同），应按成功处理。
func TestUploadConflictWithIdenticalContentCountsAsSuccess(t *testing.T) {
	e := newWriteEnv(t)
	ctx := netx.WithWritePermit(context.Background(), netx.NewWritePermit(netx.OpUpload))
	content := "same bytes"
	e.drive.put("a.txt", "77", content)

	target := &uploadTarget{client: e.app.sess.Client, folderID: "5", name: "a.txt"}
	if err := target.Upload(ctx, strings.NewReader(content), int64(len(content)), sha1Hex([]byte(content)), time.Time{}, func(int64) {}); err != nil {
		t.Fatalf("同名且内容相同应视为已上传: %v", err)
	}
	if target.resultID() != "77" {
		t.Errorf("结果应指向那个已有的文件: %q", target.resultID())
	}

	// 同名但内容不同：是真正的冲突
	other := "different"
	target = &uploadTarget{client: e.app.sess.Client, folderID: "5", name: "a.txt"}
	err := target.Upload(ctx, strings.NewReader(other), int64(len(other)), sha1Hex([]byte(other)), time.Time{}, func(int64) {})
	if boxapi.StatusOf(err) != 409 {
		t.Fatalf("内容不同的同名文件应报冲突: %v", err)
	}
	if f, _ := e.drive.file("a.txt"); string(f.content) != content {
		t.Fatal("冲突时不应覆盖已有文件")
	}
}

// ---- 删除 ----

func TestDeleteEndToEnd(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	e.drive.childCount["22"] = 35
	e.drive.deleteCode["33"] = http.StatusPreconditionFailed // 列表加载后被别人改过
	items := []DeleteItem{
		{Item: boxapi.Item{ID: "11", Name: "a.zip", ETag: "3", Size: 1200, Kind: boxapi.KindFile}, Path: "/dev/a.zip", ParentID: "5"},
		{Item: boxapi.Item{ID: "22", Name: "20240614", ETag: "0", Kind: boxapi.KindFolder}, Path: "/dev/20240614", ParentID: "5"},
		{Item: boxapi.Item{ID: "33", Name: "c.txt", ETag: "7", Kind: boxapi.KindFile}, Path: "/dev/c.txt", ParentID: "5"},
		{Item: boxapi.Item{ID: "44", Name: "unknown", ETag: "1", Kind: boxapi.KindFolder}, Path: "/dev/unknown", ParentID: "5"},
	}
	a.EnableWrite()

	var prepared []DeleteItem
	a.PrepareDelete(items, func(p []DeleteItem, err error) {
		if err != nil {
			t.Error(err)
		}
		prepared = p
	})
	e.ui.until(func() bool { return prepared != nil })
	if prepared[1].ChildCount != 35 || prepared[3].ChildCount != -1 {
		t.Fatalf("文件夹应带上直接子项数量，取不到时为 -1: %+v", prepared)
	}
	if len(e.drive.deletedList()) != 0 {
		t.Fatal("准备阶段不应删除任何东西")
	}

	var progress []string
	var results []DeleteResult
	err := a.Delete(prepared,
		func(done, total int) {
			progress = append(progress, fmt.Sprintf("%d/%d tasks=%d", done, total, a.WriteState().Tasks))
		},
		func(r []DeleteResult) { results = r })
	if err != nil {
		t.Fatal(err)
	}
	b := e.onlyBatch(t)
	if !b.permit.Allows(netx.OpDelete, netx.FileTarget("11")) || !b.permit.Allows(netx.OpDelete, netx.FolderTarget("22")) {
		t.Fatal("许可应覆盖确认过的项目")
	}
	if b.permit.Allows(netx.OpDelete, netx.FileTarget("99")) || b.permit.Allows(netx.OpDelete, netx.FolderTarget("11")) || b.permit.Allows(netx.OpUpload, "") {
		t.Fatal("许可不应覆盖没确认过的对象，也不应允许上传")
	}
	e.ui.until(func() bool { return results != nil })

	want := []string{
		"file 11 If-Match=3 recursive=",
		"folder 22 If-Match=0 recursive=true",
		"file 33 If-Match=7 recursive=",
		"folder 44 If-Match=1 recursive=true",
	}
	if fmt.Sprint(e.drive.deletedList()) != fmt.Sprint(want) {
		t.Fatalf("删除请求不对:\n got %v\nwant %v", e.drive.deletedList(), want)
	}
	if results[0].Err != nil || results[1].Err != nil || boxapi.StatusOf(results[2].Err) != 412 || results[3].Err != nil {
		t.Fatalf("单项失败不应中断其余项: %+v", results)
	}
	// 每完成一项回调一次；回调时该项还没计入“已结束”，所以剩余任务数依次为 4、3、2、1
	if fmt.Sprint(progress) != "[1/4 tasks=4 2/4 tasks=3 3/4 tasks=2 4/4 tasks=1]" {
		t.Errorf("进度回调不对: %v", progress)
	}
	if allowed, blocked := e.spy.lists(); len(allowed) != 4 || len(blocked) != 0 {
		t.Fatalf("四个删除请求都应带着有效许可通过: %v / %v", allowed, blocked)
	}
	if b.permit.Valid() || a.WriteState().Tasks != 0 {
		t.Fatal("全部结束后许可应失效")
	}
	if len(e.remoteChanged) != 4 || e.remoteChanged[0] != "5" {
		t.Errorf("每一项处理完都应让所在文件夹刷新（包括 412：列表已过时）: %v", e.remoteChanged)
	}

	audit := e.auditText(t)
	for _, want := range []string{
		`操作=delete_file ID=11 父文件夹=5 路径="/dev/a.zip" 大小=1200 结果=成功`,
		`操作=delete_folder ID=22 父文件夹=5 路径="/dev/20240614" 大小=0 结果=成功`,
		`操作=delete_file ID=33 父文件夹=5 路径="/dev/c.txt" 大小=0 结果=失败: box api: HTTP 412`,
	} {
		if !strings.Contains(audit, want) {
			t.Errorf("审计日志缺少 %q:\n%s", want, audit)
		}
	}
}

func TestDeleteRefusesItemsOutsideItsScope(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	a.sess.RootID = "500"
	a.EnableWrite()
	cases := map[string]boxapi.Item{
		"Web 链接":  {ID: "1", Kind: boxapi.KindWebLink},
		"根文件夹":    {ID: "0", Kind: boxapi.KindFolder},
		"起始文件夹":   {ID: "500", Kind: boxapi.KindFolder},
		"非数字 ID":  {ID: "trash", Kind: boxapi.KindFolder},
		"空 ID":    {ID: "", Kind: boxapi.KindFile},
		"带路径的 ID": {ID: "1/versions/2", Kind: boxapi.KindFile},
	}
	for name, it := range cases {
		items := []DeleteItem{{Item: boxapi.Item{ID: "11", Kind: boxapi.KindFile}}, {Item: it}}
		if err := a.Delete(items, nil, func([]DeleteResult) { t.Errorf("%s: 不应执行", name) }); !errors.Is(err, ErrNotDeletable) {
			t.Errorf("%s: 应拒绝整批删除，实际 %v", name, err)
		}
		var prepErr error
		a.PrepareDelete(items, func(_ []DeleteItem, err error) { prepErr = err })
		if !errors.Is(prepErr, ErrNotDeletable) {
			t.Errorf("%s: 准备阶段也应拒绝，实际 %v", name, prepErr)
		}
	}
	e.ui.drain(50 * time.Millisecond)
	if len(e.drive.deletedList()) != 0 || len(a.writeBatches) != 0 {
		t.Fatal("被拒绝的删除不应发出请求或签发许可")
	}
}

func TestCancelWritesStopsRemainingDeletes(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	a.EnableWrite()
	items := make([]DeleteItem, 3)
	for i := range items {
		id := fmt.Sprint(11 + i)
		items[i] = DeleteItem{Item: boxapi.Item{ID: id, Kind: boxapi.KindFile}, Path: "/dev/" + id, ParentID: "5"}
	}
	var results []DeleteResult
	if err := a.Delete(items, func(done, _ int) {
		if done == 1 {
			a.CancelWrites() // 第一项完成后用户选择取消
		}
	}, func(r []DeleteResult) { results = r }); err != nil {
		t.Fatal(err)
	}
	e.ui.until(func() bool { return results != nil })
	if results[0].Err != nil {
		t.Fatalf("取消前已完成的项不受影响: %v", results[0].Err)
	}
	canceled := 0
	for _, r := range results[1:] {
		if errors.Is(r.Err, context.Canceled) {
			canceled++
		}
	}
	// 取消与第二项的请求之间有竞争：第二项可能已经发出。但第三项一定不会执行
	if canceled == 0 || !errors.Is(results[2].Err, context.Canceled) {
		t.Fatalf("取消后剩下的项不应再执行: %+v", results)
	}
	if n := len(e.drive.deletedList()); n > 2 {
		t.Fatalf("取消后不应继续发删除请求，实际 %d 个", n)
	}
	if a.WriteState().Tasks != 0 || len(a.writeBatches) != 0 {
		t.Fatal("结束后不应留下任务")
	}
	if !strings.Contains(e.auditText(t), "结果=已取消") {
		t.Error("被取消的项应记入审计日志")
	}
}

func TestWriteCallbacksAreDroppedAfterSessionChange(t *testing.T) {
	e := newWriteEnv(t)
	a := e.app
	e.drive.childCount["22"] = 1
	a.EnableWrite()
	called := false
	a.PrepareDelete([]DeleteItem{{Item: boxapi.Item{ID: "22", Kind: boxapi.KindFolder}}}, func([]DeleteItem, error) { called = true })
	a.PlanUploads("5", "/dev", []string{localFile(t, t.TempDir(), "a.txt", "x")}, func(*UploadPlan, error) { called = true })
	a.Disconnect() // 结果回来之前已切换连接
	e.ui.drain(200 * time.Millisecond)
	if called {
		t.Fatal("切换连接之后，之前的规划结果不应再交给界面")
	}
}
