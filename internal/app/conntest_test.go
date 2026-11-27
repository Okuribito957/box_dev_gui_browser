package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/netx"
)

// ---- 连接检查用的模拟 Box ----

// fakeBox 模拟连接检查会访问的几个地址。
type fakeBox struct {
	srv *httptest.Server

	hangUser    chan struct{} // 非 nil 时，带令牌的 /users/me 一直挂起到它被关闭
	probeDelay  time.Duration // 探测上传/下载域名时的延迟
	missingRoot bool          // 起始文件夹返回 404
}

func newFakeBox(t *testing.T) *fakeBox {
	t.Helper()
	f := &fakeBox{}
	mux := http.NewServeMux()
	mux.HandleFunc("/users/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized) // 第 2 步的探测不带凭据
			return
		}
		if f.hangUser != nil {
			select {
			case <-f.hangUser:
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"type":"user","id":"7","name":"Tester","login":"tester@example.com"}`))
	})
	mux.HandleFunc("/folders/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if f.missingRoot {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"type":"error","status":404,"code":"not_found","message":"Not Found"}`))
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/folders/")
		w.Write([]byte(`{"type":"folder","id":"` + id + `","name":"start","path_collection":{"total_count":1,"entries":[{"type":"folder","id":"0","name":"All Files"}]}}`))
	})
	probe := func(w http.ResponseWriter, r *http.Request) {
		if f.probeDelay > 0 {
			select {
			case <-time.After(f.probeDelay):
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(http.StatusNotFound) // 任何 HTTP 响应都算放行
	}
	mux.HandleFunc("/up/", probe)
	mux.HandleFunc("/dl/", probe)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		if f.hangUser != nil {
			close(f.hangUser)
		}
		f.srv.Close()
	})
	return f
}

// env 返回指向模拟服务器的检查环境。
func (f *fakeBox) env(tokens boxapi.TokenProvider, timeout time.Duration) checkEnv {
	return checkEnv{
		hc:          f.srv.Client(),
		apiBase:     f.srv.URL,
		uploadURL:   f.srv.URL + "/up/",
		downloadURL: f.srv.URL + "/dl/",
		newClient:   f.factory(tokens),
		timeout:     timeout,
		probeWait:   2 * time.Second,
	}
}

func (f *fakeBox) factory(tokens boxapi.TokenProvider) clientFactory {
	return func(_ *http.Client, _ config.Profile) (*boxapi.Client, boxapi.TokenProvider, error) {
		c := boxapi.New(f.srv.Client(), tokens)
		c.SetBaseURL(f.srv.URL)
		return c, tokens, nil
	}
}

// blockingTokens 取令牌时一直等到调用方放弃。
type blockingTokens struct{}

func (blockingTokens) Token(ctx context.Context) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}
func (blockingTokens) Invalidate(string) {}

// stepRecorder 记录各阶段最终的状态和报告顺序。
type stepRecorder struct {
	mu    sync.Mutex
	final map[TestStage]TestStep
	order []TestStage // 各阶段第一次出现的顺序
}

func newStepRecorder() *stepRecorder {
	return &stepRecorder{final: map[TestStage]TestStep{}}
}

func (r *stepRecorder) report(s TestStep) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, seen := r.final[s.Stage]; !seen {
		r.order = append(r.order, s.Stage)
	}
	r.final[s.Stage] = s
}

func (r *stepRecorder) expect(t *testing.T, want map[TestStage]TestStatus) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.final) != len(want) {
		t.Errorf("报告了 %d 个阶段，应为 %d 个: %+v", len(r.final), len(want), r.final)
	}
	for stage, status := range want {
		got, ok := r.final[stage]
		if !ok {
			t.Errorf("阶段 %d 没有报告", stage)
		} else if got.Status != status {
			t.Errorf("阶段 %d 的状态为 %d，应为 %d（错误: %v）", stage, got.Status, status, got.Err)
		}
	}
	for i := 1; i < len(r.order); i++ {
		if r.order[i] < r.order[i-1] {
			t.Errorf("阶段应按顺序出现: %v", r.order)
		}
	}
}

var rootProfile = config.Profile{Name: "t", RootFolderID: "0"}

// ---- 阶段与结果 ----

func TestCheckAllStagesPass(t *testing.T) {
	f := newFakeBox(t)
	rec := newStepRecorder()
	res := runConnectionCheck(context.Background(), f.env(staticTokens{}, 5*time.Second), rootProfile, CheckOptions{ProbeHosts: true}, rec.report)

	if !res.OK() || res.Warnings != 0 {
		t.Fatalf("应当连接成功且没有警告: %+v", res)
	}
	if res.User.Name != "Tester" {
		t.Errorf("结果里应带上用户信息: %+v", res.User)
	}
	rec.expect(t, map[TestStage]TestStatus{
		StageProxy: TestSkipped, StageTLS: TestOK, StageToken: TestOK, StageUser: TestOK,
		StageRootFolder: TestSkipped, StageUploadHost: TestOK, StageDownloadHost: TestOK,
	})
	if StageCount(CheckOptions{ProbeHosts: true}) != 7 || StageCount(CheckOptions{}) != 5 {
		t.Error("阶段数应为 7（测试连接）和 5（保存前检查）")
	}
}

func TestCheckWithoutHostProbesStopsAfterRootFolder(t *testing.T) {
	f := newFakeBox(t)
	rec := newStepRecorder()
	p := config.Profile{Name: "t", RootFolderID: "123"}
	res := runConnectionCheck(context.Background(), f.env(staticTokens{}, 5*time.Second), p, CheckOptions{}, rec.report)

	if !res.OK() {
		t.Fatalf("应当连接成功: %+v", res)
	}
	// 起始文件夹不是根目录时要访问它；不探测上传/下载域名时这两个阶段根本不出现
	rec.expect(t, map[TestStage]TestStatus{
		StageProxy: TestSkipped, StageTLS: TestOK, StageToken: TestOK, StageUser: TestOK, StageRootFolder: TestOK,
	})
	if rec.final[StageRootFolder].Info != "start" {
		t.Errorf("起始文件夹的补充信息应是它的名称: %q", rec.final[StageRootFolder].Info)
	}
}

func TestCheckRootFolderFailure(t *testing.T) {
	f := newFakeBox(t)
	f.missingRoot = true
	rec := newStepRecorder()
	p := config.Profile{Name: "t", RootFolderID: "123"}
	res := runConnectionCheck(context.Background(), f.env(staticTokens{}, 5*time.Second), p, CheckOptions{ProbeHosts: true}, rec.report)

	var rootErr *RootFolderError
	if res.OK() || res.FailedStage != StageRootFolder || !errors.As(res.Err, &rootErr) || rootErr.ID != "123" {
		t.Fatalf("应在“访问起始文件夹”失败: %+v", res)
	}
	if !boxapi.IsNotFound(res.Err) {
		t.Errorf("原始的 404 应当保留在错误链里: %v", res.Err)
	}
	rec.expect(t, map[TestStage]TestStatus{
		StageProxy: TestSkipped, StageTLS: TestOK, StageToken: TestOK, StageUser: TestOK,
		StageRootFolder: TestFailed, StageUploadHost: TestSkipped, StageDownloadHost: TestSkipped,
	})
}

func TestCheckProxyUnreachableSkipsTheRest(t *testing.T) {
	f := newFakeBox(t)
	env := f.env(staticTokens{}, 5*time.Second)
	env.proxyURL = &url.URL{Scheme: "http", Host: closedLocalAddr(t)}
	rec := newStepRecorder()
	res := runConnectionCheck(context.Background(), env, rootProfile, CheckOptions{}, rec.report)

	if res.OK() || res.FailedStage != StageProxy {
		t.Fatalf("应在“连接代理”失败: %+v", res)
	}
	if netx.Classify(res.Err) != netx.KindProxyUnreachable {
		t.Errorf("错误应归类为代理不可达: %v", res.Err)
	}
	rec.expect(t, map[TestStage]TestStatus{
		StageProxy: TestFailed, StageTLS: TestSkipped, StageToken: TestSkipped, StageUser: TestSkipped, StageRootFolder: TestSkipped,
	})
}

// closedLocalAddr 返回一个本机上没有人监听的地址。
func closedLocalAddr(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.Listener.Addr().String()
	srv.Close()
	return addr
}

// ---- 总期限 ----

func TestCheckTimesOutWhileGettingToken(t *testing.T) {
	f := newFakeBox(t)
	rec := newStepRecorder()
	start := time.Now()
	res := runConnectionCheck(context.Background(), f.env(blockingTokens{}, 80*time.Millisecond), rootProfile, CheckOptions{ProbeHosts: true}, rec.report)

	var timeout *ConnectTimeoutError
	if !errors.As(res.Err, &timeout) {
		t.Fatalf("总期限到期时应返回 ConnectTimeoutError: %v", res.Err)
	}
	if timeout.Stage != StageToken || timeout.Limit != 80*time.Millisecond || res.FailedStage != StageToken {
		t.Errorf("超时错误应指出停在“获取访问令牌”: %+v / %+v", timeout, res)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("到期后应立即返回，实际用了 %v", elapsed)
	}
	rec.expect(t, map[TestStage]TestStatus{
		StageProxy: TestSkipped, StageTLS: TestOK, StageToken: TestFailed, StageUser: TestSkipped,
		StageRootFolder: TestSkipped, StageUploadHost: TestSkipped, StageDownloadHost: TestSkipped,
	})
	if !errors.As(rec.final[StageToken].Err, &timeout) {
		t.Errorf("阶段报告里的错误也应是超时错误: %v", rec.final[StageToken].Err)
	}
}

func TestCheckTimesOutWhileReadingUser(t *testing.T) {
	f := newFakeBox(t)
	f.hangUser = make(chan struct{})
	res := runConnectionCheck(context.Background(), f.env(staticTokens{}, 150*time.Millisecond), rootProfile, CheckOptions{}, func(TestStep) {})

	var timeout *ConnectTimeoutError
	if !errors.As(res.Err, &timeout) || timeout.Stage != StageUser {
		t.Fatalf("应在“读取用户信息”超时: %v", res.Err)
	}
}

// selfTimedTokens 模拟真实的令牌源：取令牌的请求用它自己的期限，不理会调用方的 context，
// 到期时返回它自己的超时错误。真实环境里这个期限与连接的总期限相同（都是 30 秒），
// 先返回的常常是令牌这一侧的错误。
type selfTimedTokens struct{ after time.Duration }

func (s selfTimedTokens) Token(context.Context) (string, error) {
	time.Sleep(s.after)
	return "", &url.Error{Op: "Post", URL: "https://api.box.com/oauth2/token", Err: context.DeadlineExceeded}
}
func (selfTimedTokens) Invalidate(string) {}

func TestTimeoutIsRecognizedWhenTokenFetchReportsItsOwnDeadline(t *testing.T) {
	const limit = 100 * time.Millisecond
	f := newFakeBox(t)

	// 连接检查
	res := runConnectionCheck(context.Background(), f.env(selfTimedTokens{after: limit}, limit), rootProfile, CheckOptions{}, func(TestStep) {})
	var timeout *ConnectTimeoutError
	if !errors.As(res.Err, &timeout) || timeout.Stage != StageToken {
		t.Fatalf("总期限已到，应报告为连接超时而不是令牌请求自己的错误: %v", res.Err)
	}

	// 主窗口建立连接
	a, ui := newTestApp(t, http.NotFoundHandler())
	a.connectTimeout = limit
	a.newClient = f.factory(selfTimedTokens{after: limit})
	var err error
	done := false
	a.Connect(rootProfile, func(_ *Session, e error) { err, done = e, true })
	ui.until(func() bool { return done })
	if !errors.As(err, &timeout) || timeout.Stage != StageToken {
		t.Fatalf("Connect 同样应报告为连接超时: %v", err)
	}

	// 期限远未到时，令牌一侧的错误原样返回
	res = runConnectionCheck(context.Background(), f.env(selfTimedTokens{after: time.Millisecond}, 5*time.Second), rootProfile, CheckOptions{}, func(TestStep) {})
	if res.OK() || errors.As(res.Err, &timeout) {
		t.Fatalf("期限未到时不应报告为连接超时: %v", res.Err)
	}
}

func TestCheckCanceledIsNotReportedAsTimeout(t *testing.T) {
	f := newFakeBox(t)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	res := runConnectionCheck(ctx, f.env(blockingTokens{}, 5*time.Second), rootProfile, CheckOptions{}, func(TestStep) {})

	var timeout *ConnectTimeoutError
	if res.OK() || errors.As(res.Err, &timeout) {
		t.Fatalf("被中止不应算成功，也不应算超时: %+v", res)
	}
}

// ---- 上传 / 下载域名的探测 ----

func TestHostProbeFailureIsOnlyAWarning(t *testing.T) {
	f := newFakeBox(t)
	env := f.env(staticTokens{}, 5*time.Second)
	env.uploadURL = "http://" + closedLocalAddr(t) + "/"
	rec := newStepRecorder()
	res := runConnectionCheck(context.Background(), env, rootProfile, CheckOptions{ProbeHosts: true}, rec.report)

	if !res.OK() || res.Warnings != 1 {
		t.Fatalf("探测失败只算警告，连接仍然成功: %+v", res)
	}
	rec.expect(t, map[TestStage]TestStatus{
		StageProxy: TestSkipped, StageTLS: TestOK, StageToken: TestOK, StageUser: TestOK,
		StageRootFolder: TestSkipped, StageUploadHost: TestWarning, StageDownloadHost: TestOK,
	})
	if rec.final[StageUploadHost].Err == nil {
		t.Error("警告应带上原始错误")
	}
}

func TestHostProbesDoNotCountAgainstConnectTimeout(t *testing.T) {
	f := newFakeBox(t)
	f.probeDelay = 300 * time.Millisecond // 比总期限长
	start := time.Now()
	res := runConnectionCheck(context.Background(), f.env(staticTokens{}, 150*time.Millisecond), rootProfile, CheckOptions{ProbeHosts: true}, func(TestStep) {})

	if !res.OK() || res.Warnings != 0 {
		t.Fatalf("探测不计入总期限，应当成功且没有警告: %+v", res)
	}
	// 两个探测同时进行：总耗时接近一个探测的时间，而不是两个之和
	if elapsed := time.Since(start); elapsed > 550*time.Millisecond {
		t.Errorf("两个探测应同时进行，实际用了 %v", elapsed)
	}
}

func TestHostProbeHasItsOwnTimeout(t *testing.T) {
	f := newFakeBox(t)
	f.probeDelay = 2 * time.Second
	env := f.env(staticTokens{}, 5*time.Second)
	env.probeWait = 80 * time.Millisecond
	res := runConnectionCheck(context.Background(), env, rootProfile, CheckOptions{ProbeHosts: true}, func(TestStep) {})

	if !res.OK() || res.Warnings != 2 {
		t.Fatalf("探测超时应记为两项警告: %+v", res)
	}
}

// ---- App.CheckConnection：回调都在 UI 线程，中止后不再回调 ----

func TestCheckConnectionDeliversStepsAndResult(t *testing.T) {
	a, ui := newTestApp(t, http.NotFoundHandler())
	a.runCheck = func(_ context.Context, _ netx.ProxyConfig, timeout time.Duration, _ config.Profile, opts CheckOptions, report func(TestStep)) CheckResult {
		if timeout != ConnectTimeout {
			t.Errorf("默认的总期限应为 %v，实际 %v", ConnectTimeout, timeout)
		}
		if !opts.ProbeHosts {
			t.Error("选项应原样传给检查过程")
		}
		report(TestStep{Stage: StageTLS, Status: TestOK})
		return CheckResult{User: &boxapi.User{Name: "Tester"}, Warnings: 1}
	}

	var steps []TestStep
	var result *CheckResult
	a.CheckConnection(rootProfile, netx.ProxyConfig{Mode: netx.ProxyNone}, CheckOptions{ProbeHosts: true}, CheckCallbacks{
		OnStep: func(s TestStep) { steps = append(steps, s) },
		Done:   func(r CheckResult) { result = &r },
	})
	ui.until(func() bool { return result != nil })

	if len(steps) != 1 || steps[0].Stage != StageTLS {
		t.Errorf("阶段进展应先于结果送达: %+v", steps)
	}
	if !result.OK() || result.Warnings != 1 {
		t.Errorf("结果不对: %+v", result)
	}
}

func TestCheckConnectionNoCallbacksAfterCancel(t *testing.T) {
	a, ui := newTestApp(t, http.NotFoundHandler())
	entered := make(chan struct{})
	exited := make(chan struct{})
	a.runCheck = func(ctx context.Context, _ netx.ProxyConfig, _ time.Duration, _ config.Profile, _ CheckOptions, report func(TestStep)) CheckResult {
		close(entered)
		<-ctx.Done() // 中止检查会取消这个 context
		report(TestStep{Stage: StageTLS, Status: TestFailed, Err: ctx.Err()})
		close(exited)
		return CheckResult{Err: ctx.Err(), FailedStage: StageTLS}
	}

	called := false
	cancel := a.CheckConnection(rootProfile, netx.ProxyConfig{Mode: netx.ProxyNone}, CheckOptions{}, CheckCallbacks{
		OnStep: func(TestStep) { called = true },
		OnTick: func(time.Duration) { called = true },
		Done:   func(CheckResult) { called = true },
	})
	<-entered
	cancel()
	<-exited
	ui.drain(100 * time.Millisecond)
	if called {
		t.Error("中止之后不应再有任何回调")
	}
}

// ---- 主窗口建立连接：同样受总期限约束 ----

func TestConnectTimesOutWithStage(t *testing.T) {
	f := newFakeBox(t)
	a, ui := newTestApp(t, http.NotFoundHandler())
	a.connectTimeout = 80 * time.Millisecond
	a.newClient = f.factory(blockingTokens{})

	var err error
	done := false
	a.Connect(rootProfile, func(_ *Session, e error) { err, done = e, true })
	ui.until(func() bool { return done })

	var timeout *ConnectTimeoutError
	if !errors.As(err, &timeout) || timeout.Stage != StageToken {
		t.Fatalf("取令牌时到期，应返回停在“获取访问令牌”的超时错误: %v", err)
	}
	if a.Session() != nil {
		t.Error("连接失败后不应留下会话")
	}

	// 卡在读取用户信息
	f.hangUser = make(chan struct{})
	a.connectTimeout = 150 * time.Millisecond
	a.newClient = f.factory(staticTokens{})
	done = false
	a.Connect(rootProfile, func(_ *Session, e error) { err, done = e, true })
	ui.until(func() bool { return done })
	if !errors.As(err, &timeout) || timeout.Stage != StageUser {
		t.Fatalf("应返回停在“读取用户信息”的超时错误: %v", err)
	}
}

func TestConnectSucceedsWithStartFolder(t *testing.T) {
	f := newFakeBox(t)
	a, ui := newTestApp(t, http.NotFoundHandler())
	a.newClient = f.factory(staticTokens{})

	var sess *Session
	var err error
	done := false
	a.Connect(config.Profile{Name: "t", RootFolderID: "123"}, func(s *Session, e error) { sess, err, done = s, e, true })
	ui.until(func() bool { return done })

	if err != nil || sess == nil {
		t.Fatalf("应当连接成功: %v", err)
	}
	if sess.User.Name != "Tester" || sess.RootID != "123" || sess.RootName != "start" || len(sess.RootPath) != 1 {
		t.Errorf("会话信息不对: 用户=%+v 起始文件夹=%s %q 路径=%+v", sess.User, sess.RootID, sess.RootName, sess.RootPath)
	}

	// 起始文件夹打不开：不是超时，而是 RootFolderError
	f.missingRoot = true
	done = false
	a.Connect(config.Profile{Name: "t", RootFolderID: "123"}, func(s *Session, e error) { sess, err, done = s, e, true })
	ui.until(func() bool { return done })
	var rootErr *RootFolderError
	if !errors.As(err, &rootErr) {
		t.Fatalf("应返回 RootFolderError: %v", err)
	}
}
