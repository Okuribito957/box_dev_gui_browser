package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/netx"
)

// ConnectTimeout 是建立连接的总期限（设计文档 §5.2）：
// 连接检查的第 1–5 步、以及主窗口建立连接的全过程，都必须在这段时间内完成。
const ConnectTimeout = 30 * time.Second

// hostProbeTimeout 是探测上传 / 下载域名时每个探测的期限，不计入 ConnectTimeout。
const hostProbeTimeout = 10 * time.Second

// TestStage 是连接检查的阶段（设计文档 §5.2）。
type TestStage int

const (
	StageProxy        TestStage = iota // 连接代理（TCP）
	StageTLS                           // 经代理与 api.box.com 建立 TLS
	StageToken                         // 获取访问令牌
	StageUser                          // GET /users/me
	StageRootFolder                    // 访问起始文件夹
	StageUploadHost                    // 探测 upload.box.com 是否被代理放行
	StageDownloadHost                  // 探测 dl.boxcloud.com 是否被代理放行
	stageCount
)

// TestStatus 是某个阶段的结果。
type TestStatus int

const (
	TestRunning TestStatus = iota
	TestOK
	TestFailed  // 失败，后续阶段不再执行
	TestWarning // 失败但不影响浏览（上传/下载域名未放行）
	TestSkipped
)

// TestStep 是连接检查中一个阶段的进展。
type TestStep struct {
	Stage  TestStage
	Status TestStatus
	Info   string // 成功时的补充信息：代理地址、用户名等
	Err    error
}

// ConnectTimeoutError 表示在总期限内没能连上 Box。Stage 是到期时停在的阶段。
type ConnectTimeoutError struct {
	Stage TestStage
	Limit time.Duration
}

func (e *ConnectTimeoutError) Error() string {
	return fmt.Sprintf("app: not connected to Box within %v (stopped at stage %d)", e.Limit, int(e.Stage)+1)
}

// CheckOptions 控制连接检查的范围。
type CheckOptions struct {
	// ProbeHosts 为 true 时在连上之后继续探测上传 / 下载域名（第 6、7 步）。
	ProbeHosts bool
}

// CheckResult 是连接检查的汇总结果。
type CheckResult struct {
	User        *boxapi.User // 第 1–5 步全部通过时有值
	Err         error        // 第 1–5 步的失败原因；超时为 *ConnectTimeoutError
	FailedStage TestStage    // Err 不为 nil 时有意义
	Warnings    int          // 第 6、7 步里未通过的个数
}

// OK 表示已连上 Box（第 1–5 步全部通过）。
func (r CheckResult) OK() bool { return r.Err == nil && r.User != nil }

// CheckCallbacks 是连接检查的回调，全部在 UI 线程调用。
type CheckCallbacks struct {
	OnStep func(TestStep)
	// OnTick 在检查进行期间约每秒调用一次，供界面刷新“已用秒数”；可为 nil。
	OnTick func(elapsed time.Duration)
	Done   func(CheckResult)
}

// CheckConnection 用给定的连接配置和代理配置（可以是对话框里尚未保存的值）分阶段检查连接，
// 指出失败发生在哪一步。返回的函数用于中止检查；中止之后不再有任何回调。
//
// 检查使用独立的 Transport，不影响主窗口正在使用的连接；同样受请求白名单约束。
func (a *App) CheckConnection(p config.Profile, proxy netx.ProxyConfig, opts CheckOptions, cb CheckCallbacks) (cancel func()) {
	ctx, cancelCtx := context.WithCancel(context.Background())
	var stopped, finished bool // 仅在 UI 线程读写
	timeout := a.connectTimeout

	go func() {
		defer cancelCtx()
		start := time.Now()
		tickDone := make(chan struct{})
		if cb.OnTick != nil {
			go func() {
				t := time.NewTicker(time.Second)
				defer t.Stop()
				for {
					select {
					case <-t.C:
						elapsed := time.Since(start)
						a.post(func() {
							if !stopped && !finished {
								cb.OnTick(elapsed)
							}
						})
					case <-tickDone:
						return
					}
				}
			}()
		}

		res := a.runCheck(ctx, proxy, timeout, p, opts, func(s TestStep) {
			a.post(func() {
				if !stopped {
					cb.OnStep(s)
				}
			})
		})
		close(tickDone)

		switch {
		case ctx.Err() != nil:
			// 被中止：不记日志、不回调
		case res.OK():
			a.logf("连接检查 %q 通过: 用户 %s (%s)，警告 %d 项", p.Name, res.User.Name, res.User.Login, res.Warnings)
		default:
			a.logf("连接检查 %q 未通过（第 %d 步）: %v", p.Name, int(res.FailedStage)+1, res.Err)
		}
		a.post(func() {
			if !stopped {
				finished = true
				cb.Done(res)
			}
		})
	}()
	return func() {
		stopped = true
		cancelCtx()
	}
}

// checkEnv 是连接检查依赖的外部环境。单独列出来是为了让测试可以替换成模拟服务器。
type checkEnv struct {
	hc          *http.Client
	proxyURL    *url.URL // 访问 Box 时使用的代理；直连为 nil
	apiBase     string
	uploadURL   string
	downloadURL string
	newClient   clientFactory
	timeout     time.Duration // 第 1–5 步的总期限
	probeWait   time.Duration // 第 6、7 步每个探测的期限
}

// checkRunner 执行一次完整的连接检查。正式使用的是 checkWithProxy；测试里会替换。
type checkRunner func(ctx context.Context, proxy netx.ProxyConfig, timeout time.Duration, p config.Profile, opts CheckOptions, report func(TestStep)) CheckResult

// checkWithProxy 按代理配置建立独立的 Transport，然后执行连接检查。
func checkWithProxy(ctx context.Context, proxy netx.ProxyConfig, timeout time.Duration, p config.Profile, opts CheckOptions, report func(TestStep)) CheckResult {
	mgr, err := netx.NewManager(proxy, true)
	var proxyURL *url.URL
	if err == nil {
		defer mgr.Close()
		proxyURL, err = mgr.ProxyFor(boxapi.DefaultBaseURL)
	}
	if err != nil {
		report(TestStep{Stage: StageProxy, Status: TestFailed, Err: err})
		skipStages(StageTLS, opts, report)
		return CheckResult{Err: err, FailedStage: StageProxy}
	}
	return runConnectionCheck(ctx, checkEnv{
		hc:          mgr.Client(),
		proxyURL:    proxyURL,
		apiBase:     boxapi.DefaultBaseURL,
		uploadURL:   "https://upload.box.com/",
		downloadURL: "https://dl.boxcloud.com/",
		newClient:   newClient,
		timeout:     timeout,
		probeWait:   hostProbeTimeout,
	}, p, opts, report)
}

// lastStage 返回本次检查要执行的最后一个阶段。
func lastStage(opts CheckOptions) TestStage {
	if opts.ProbeHosts {
		return StageDownloadHost
	}
	return StageRootFolder
}

// StageCount 返回本次检查包含的阶段数。
func StageCount(opts CheckOptions) int { return int(lastStage(opts)) + 1 }

func skipStages(from TestStage, opts CheckOptions, report func(TestStep)) {
	for s := from; s <= lastStage(opts); s++ {
		report(TestStep{Stage: s, Status: TestSkipped})
	}
}

// connectDeadline 是建立连接的总期限：一个带期限的 context，外加“是否已到期”的判定。
type connectDeadline struct {
	parent context.Context
	ctx    context.Context
	start  time.Time
	limit  time.Duration
}

func newConnectDeadline(parent context.Context, limit time.Duration) (connectDeadline, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, limit)
	return connectDeadline{parent: parent, ctx: ctx, start: time.Now(), limit: limit}, cancel
}

// exceeded 判断刚刚发生的失败是否因为总期限已到（而不是被调用方取消）。
//
// 不能只看 ctx.Err()：取令牌的请求用的是它自己的 context 和它自己的期限（见 boxauth），
// 两个期限相同时，先返回的可能是那一侧的超时错误，而此刻 ctx 还没来得及标记为到期。
// 所以已用时间达到期限也算到期。
func (d connectDeadline) exceeded() bool {
	if d.parent.Err() != nil {
		return false
	}
	return errors.Is(d.ctx.Err(), context.DeadlineExceeded) || time.Since(d.start) >= d.limit
}

func runConnectionCheck(ctx context.Context, env checkEnv, p config.Profile, opts CheckOptions, report func(TestStep)) CheckResult {
	// 第 1–5 步共用一个总期限
	deadline, cancel := newConnectDeadline(ctx, env.timeout)
	defer cancel()
	dctx := deadline.ctx

	// fail 报告某一步失败并跳过其后的全部阶段。总期限已到时，把错误换成超时错误。
	fail := func(stage TestStage, info string, err error) CheckResult {
		if deadline.exceeded() {
			err = &ConnectTimeoutError{Stage: stage, Limit: env.timeout}
		}
		report(TestStep{Stage: stage, Status: TestFailed, Info: info, Err: err})
		skipStages(stage+1, opts, report)
		return CheckResult{Err: err, FailedStage: stage}
	}

	// 1. 连接代理（TCP）
	report(TestStep{Stage: StageProxy, Status: TestRunning})
	if env.proxyURL == nil {
		report(TestStep{Stage: StageProxy, Status: TestSkipped})
	} else {
		wait := netx.DialTimeout
		if env.timeout < wait {
			wait = env.timeout
		}
		if err := netx.DialProxy(env.proxyURL, wait); err != nil {
			return fail(StageProxy, env.proxyURL.Host, err)
		}
		report(TestStep{Stage: StageProxy, Status: TestOK, Info: env.proxyURL.Host})
	}
	if ctx.Err() != nil {
		return CheckResult{Err: ctx.Err(), FailedStage: StageTLS}
	}

	// 2. 经代理与 api.box.com 建立 TLS：不带令牌请求一次，收到任何 HTTP 响应都说明链路和证书没问题
	report(TestStep{Stage: StageTLS, Status: TestRunning})
	status, err := probe(dctx, env.hc, http.MethodGet, env.apiBase+"/users/me")
	if err != nil {
		return fail(StageTLS, "", err)
	}
	report(TestStep{Stage: StageTLS, Status: TestOK, Info: fmt.Sprintf("HTTP %d", status)})

	// 3. 获取访问令牌（含读取 JSON、解密私钥）
	report(TestStep{Stage: StageToken, Status: TestRunning})
	client, tokens, err := env.newClient(env.hc, p)
	if err == nil {
		client.SetBaseURL(env.apiBase)
		_, err = tokens.Token(dctx)
	}
	if err != nil {
		return fail(StageToken, "", err)
	}
	report(TestStep{Stage: StageToken, Status: TestOK})

	// 4. GET /users/me
	report(TestStep{Stage: StageUser, Status: TestRunning})
	user, err := client.Me(dctx)
	if err != nil {
		return fail(StageUser, "", err)
	}
	report(TestStep{Stage: StageUser, Status: TestOK, Info: fmt.Sprintf("%s (%s)", user.Name, user.Login)})

	// 5. 访问起始文件夹（根目录不必检查）
	report(TestStep{Stage: StageRootFolder, Status: TestRunning})
	if p.RootFolderID == "" || p.RootFolderID == rootFolderID {
		report(TestStep{Stage: StageRootFolder, Status: TestSkipped})
	} else {
		d, err := client.FolderInfo(dctx, p.RootFolderID)
		if err != nil {
			return fail(StageRootFolder, "ID "+p.RootFolderID, &RootFolderError{ID: p.RootFolderID, Err: err})
		}
		report(TestStep{Stage: StageRootFolder, Status: TestOK, Info: d.Name})
	}
	cancel() // 已连上，总期限到此为止

	res := CheckResult{User: user}
	if !opts.ProbeHosts || ctx.Err() != nil {
		return res
	}

	// 6、7. 上传和下载用的是另外两个域名，代理可能只放行了 api.box.com。
	// 两个探测同时进行，各自计时，只产生警告。
	hosts := [...]struct {
		stage TestStage
		url   string
	}{
		{StageUploadHost, env.uploadURL},
		{StageDownloadHost, env.downloadURL},
	}
	steps := make([]TestStep, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		report(TestStep{Stage: h.stage, Status: TestRunning})
		wg.Add(1)
		go func() {
			defer wg.Done()
			pctx, pcancel := context.WithTimeout(ctx, env.probeWait)
			defer pcancel()
			status, err := probe(pctx, env.hc, http.MethodHead, h.url)
			if err != nil {
				steps[i] = TestStep{Stage: h.stage, Status: TestWarning, Err: err}
				return
			}
			steps[i] = TestStep{Stage: h.stage, Status: TestOK, Info: fmt.Sprintf("HTTP %d", status)}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return res
	}
	for _, s := range steps {
		if s.Status == TestWarning {
			res.Warnings++
		}
		report(s)
	}
	return res
}

// probe 发一个不带凭据的请求，只关心能否拿到 HTTP 响应。期限由 ctx 决定。
func probe(ctx context.Context, hc *http.Client, method, url string) (status int, err error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}
