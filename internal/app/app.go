// Package app 是用例层：编排连接、导航、搜索、详情和传输。界面层只调用这一层，
// 本层不依赖任何 GUI 包（设计文档 §3.1）。
//
// 线程约定（设计文档 §3.3）：
//   - App 的方法都必须在 UI 线程调用，本身不做任何网络或磁盘 I/O，只负责启动工作协程；
//   - 传给各方法的回调总是在 UI 线程被调用（通过 Options.Post 投递）；
//   - 每类操作有自己的“代次”，回调执行前先比对代次，过期的结果直接丢弃。
package app

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/boxauth"
	"boxbrowser/internal/cache"
	"boxbrowser/internal/config"
	"boxbrowser/internal/logx"
	"boxbrowser/internal/marks"
	"boxbrowser/internal/netx"
	"boxbrowser/internal/transfer"
)

// ErrNotConnected 表示当前没有可用的连接。
var ErrNotConnected = errors.New("app: not connected")

const (
	detailDebounce  = 200 * time.Millisecond // 选中变化后延迟再请求详情
	detailCacheSize = 500
	detailCacheTTL  = 5 * time.Minute
	lookupTimeout   = 60 * time.Second
	rootFolderID    = "0"
)

// Options 是创建 App 的参数。
type Options struct {
	Settings     *config.Settings
	SettingsPath string
	Log          *logx.Logger // 可为 nil
	Audit        *logx.Logger // 审计日志（每次上传/删除一行）；可为 nil
	// Post 把函数投递到 UI 线程执行（walk 的 Synchronize）。
	Post func(func())
	// Marks 是本地标记（备注、收藏）的存储；为 nil 时标记功能不可用（二期设计 §3）。
	Marks *marks.Store
	// OnMarksChanged 在内存中的标记有变化时于 UI 线程调用：本程序改了标记、
	// 保存时合并进了别的进程的改动，或标记转为只读。
	OnMarksChanged func()
	// OnMarksSaveFailed 在标记写盘失败时于 UI 线程调用。改动仍在内存里，下次保存时重试。
	OnMarksSaveFailed func(error)
	// OnTransfersChanged 在传输任务有变化时于 UI 线程调用（已节流）。
	OnTransfersChanged func()
	// OnWriteChanged 在写操作开关的状态有变化时于 UI 线程调用：开关打开或关闭、
	// 写任务开始或结束；开关打开期间还会每秒调用一次，供界面刷新自动关闭的倒计时。
	OnWriteChanged func()
	// OnRemoteChanged 在某个文件夹的内容因本应用的上传或删除而变化后于 UI 线程调用
	// （该文件夹的缓存已失效）。短时间内可能对同一文件夹调用多次。
	OnRemoteChanged func(folderID string)
}

// Session 是一次已建立的连接。
type Session struct {
	Profile  config.Profile
	Client   *boxapi.Client
	User     *boxapi.User
	RootID   string             // 起始文件夹 ID
	RootName string             // 起始文件夹名称；RootID 为 "0" 时为空，由界面显示“所有文件”
	RootPath []boxapi.PathEntry // 起始文件夹的上级路径（RootID 为 "0" 时为空）
	// EnterpriseID 取自技术用户 JSON，可能为空。本地标记按它分作用域（二期设计 §3.3）。
	EnterpriseID string

	ctx     context.Context
	cancel  context.CancelFunc
	folders *folderStore
}

// App 是用例层的入口。
type App struct {
	Settings  *config.Settings
	Net       *netx.Manager
	Transfers *transfer.Manager

	settingsPath string
	log          *logx.Logger
	audit        *logx.Logger
	rawPost      func(func())
	closed       atomic.Bool

	// 写操作保护（见 write.go）。开关状态不持久化，每次启动都是关闭的。
	writeOn         bool
	writeDeadline   time.Time // 空闲到这一刻自动关闭；有写任务时不生效
	writeBatches    map[*writeBatch]struct{}
	writeTickStop   chan struct{}
	writeTickEvery  time.Duration
	now             func() time.Time // 测试里会替换
	onWriteChanged  func()
	onRemoteChanged func(folderID string)

	sess       *Session
	connGen    uint64
	connCancel context.CancelFunc
	// 建立连接的总期限和客户端的创建方式；测试里会替换
	connectTimeout time.Duration
	newClient      clientFactory
	runCheck       checkRunner

	navGen  uint64 // 导航代次：切换文件夹、发起搜索时递增
	navStop func()
	search  *searchRun

	lookupGen    uint64
	lookupCancel context.CancelFunc

	detailGen    uint64
	detailCancel context.CancelFunc
	detailTimer  *time.Timer
	details      *cache.Cache[*boxapi.Detail]

	// 本地标记（见 marks.go）
	marks             *marks.Store
	markScope         *marks.Scope
	markScopeSess     *Session // markScope 是按哪个会话选定的
	marksMu           sync.Mutex
	marksPending      atomic.Pointer[marks.SaveJob]
	onMarksChanged    func()
	onMarksSaveFailed func(error)

	saveMu      sync.Mutex
	savePending atomic.Pointer[config.Settings]
}

// New 创建 App。代理配置无效时退回直连并返回警告错误（App 仍然可用）。
func New(opts Options) (*App, error) {
	a := &App{
		Settings:     opts.Settings,
		settingsPath: opts.SettingsPath,
		log:          opts.Log,
		audit:        opts.Audit,
		rawPost:      opts.Post,
		details:      cache.New[*boxapi.Detail](detailCacheSize, detailCacheTTL),

		writeBatches:    make(map[*writeBatch]struct{}),
		writeTickEvery:  time.Second,
		now:             time.Now,
		onWriteChanged:  opts.OnWriteChanged,
		onRemoteChanged: opts.OnRemoteChanged,

		connectTimeout: ConnectTimeout,
		newClient:      newClient,
		runCheck:       checkWithProxy,

		marks:             opts.Marks,
		onMarksChanged:    opts.OnMarksChanged,
		onMarksSaveFailed: opts.OnMarksSaveFailed,
	}
	a.backupMarks()

	var warn error
	proxy, err := ProxyConfigFrom(opts.Settings.Proxy)
	if err != nil {
		warn = err
	}
	mgr, err := netx.NewManager(proxy, true)
	if err != nil {
		warn = err
		mgr, _ = netx.NewManager(netx.ProxyConfig{Mode: netx.ProxyNone}, true)
	}
	a.Net = mgr

	onChange := opts.OnTransfersChanged
	a.Transfers = transfer.NewManager(transfer.Options{
		Concurrency: opts.Settings.Transfer.Concurrency,
		Retryable:   boxapi.Retryable,
		Logf:        a.logf,
		OnChange: func() {
			if onChange != nil {
				a.post(onChange)
			}
		},
	})
	return a, warn
}

// ProxyConfigFrom 把设置里的代理配置转换成网络层使用的形式（解密密码）。
// 密码解密失败时返回的配置不带密码，同时返回错误。
func ProxyConfigFrom(p config.Proxy) (netx.ProxyConfig, error) {
	cfg := netx.ProxyConfig{Mode: p.Mode, Host: p.Host, Port: p.Port, Username: p.Username}
	if p.Mode != config.ProxyManual || p.PasswordEnc == "" {
		return cfg, nil
	}
	pw, err := config.Unprotect(p.PasswordEnc)
	if err != nil {
		return cfg, err
	}
	cfg.Password = pw
	return cfg, nil
}

// post 把回调投递到 UI 线程；程序退出后不再投递。
func (a *App) post(f func()) {
	if a.closed.Load() {
		return
	}
	a.rawPost(func() {
		if !a.closed.Load() {
			f()
		}
	})
}

func (a *App) logf(format string, args ...any) {
	a.log.Printf(format, args...)
}

// Logf 写一行应用日志（界面层用来记录它自己发现的错误）。
func (a *App) Logf(format string, args ...any) { a.logf(format, args...) }

// Session 返回当前连接；未连接时为 nil。
func (a *App) Session() *Session { return a.sess }

// ---- 设置 ----

// SaveSettings 在后台保存设置。连续多次调用时只有最新的一份会真正写盘。
func (a *App) SaveSettings() {
	a.savePending.Store(a.Settings.Clone())
	go a.flushSettings()
}

// SaveSettingsNow 同步保存设置（退出程序时调用）。
func (a *App) SaveSettingsNow() error {
	a.savePending.Store(a.Settings.Clone())
	return a.flushSettings()
}

func (a *App) flushSettings() error {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	s := a.savePending.Swap(nil)
	if s == nil {
		return nil // 已被另一次保存带走
	}
	err := config.Save(a.settingsPath, s)
	if err != nil {
		a.logf("保存设置失败: %v", err)
	}
	return err
}

// ApplyNetworkSettings 让当前设置里的代理和并发数立即生效，无需重启。
func (a *App) ApplyNetworkSettings() error {
	a.Transfers.SetConcurrency(a.Settings.Transfer.Concurrency)
	proxy, err := ProxyConfigFrom(a.Settings.Proxy)
	if err != nil {
		return err
	}
	if err := a.Net.SetProxy(proxy); err != nil {
		return err
	}
	a.logf("代理设置已更新: 模式=%s %s", proxy.Mode, proxy.Label())
	return nil
}

// ApplyWriteSettings 让设置里的自动关闭时长立即生效：开关开着且没有任务时，从新的时长重新计时。
func (a *App) ApplyWriteSettings() {
	if a.writeOn && len(a.writeBatches) == 0 {
		a.resetWriteDeadline()
		a.notifyWrite()
	}
}

// ---- 连接 ----

// Connect 用指定的连接配置建立会话：读取 JSON → 取令牌 → GET /users/me → 取起始文件夹信息。
// 之前的会话及其全部未完成的请求会被取消。整个过程受 ConnectTimeout 限制，
// 到期仍未连上时错误为 *ConnectTimeoutError。
func (a *App) Connect(p config.Profile, fn func(*Session, error)) {
	a.Disconnect()
	a.connGen++
	gen := a.connGen
	ctx, cancel := context.WithCancel(context.Background())
	a.connCancel = cancel
	hc := a.Net.Client()

	go func() {
		sess, err := a.dial(ctx, hc, p)
		a.post(func() {
			if gen != a.connGen {
				if sess != nil {
					sess.cancel()
				}
				return
			}
			a.connCancel = nil
			if err != nil {
				cancel()
				a.logf("连接 %q 失败: %v", p.Name, err)
				fn(nil, err)
				return
			}
			a.sess = sess
			a.logf("连接 %q 成功: 用户 %s (%s, ID %s)，起始文件夹 %s", p.Name, sess.User.Name, sess.User.Login, sess.User.ID, sess.RootID)
			fn(sess, nil)
		})
	}()
}

func (a *App) dial(ctx context.Context, hc *http.Client, p config.Profile) (*Session, error) {
	client, tokens, err := a.newClient(hc, p)
	if err != nil {
		return nil, err
	}
	client.Logf = a.logf

	// 总期限（设计文档 §5.2）。stage 记录当前进行到哪一步，超时的时候告诉用户停在哪里。
	deadline, tcancel := newConnectDeadline(ctx, a.connectTimeout)
	defer tcancel()
	tctx := deadline.ctx
	stage := StageToken
	timedOut := deadline.exceeded
	timeoutErr := func() error { return &ConnectTimeoutError{Stage: stage, Limit: a.connectTimeout} }

	if _, err := tokens.Token(tctx); err != nil {
		if timedOut() {
			return nil, timeoutErr()
		}
		return nil, err
	}
	stage = StageUser
	user, err := client.Me(tctx)
	if err != nil {
		if timedOut() {
			return nil, timeoutErr()
		}
		return nil, err
	}

	sess := &Session{Profile: p, Client: client, User: user, RootID: p.RootFolderID}
	if e, ok := tokens.(interface{ EnterpriseID() string }); ok {
		sess.EnterpriseID = e.EnterpriseID()
	}
	if sess.RootID == "" {
		sess.RootID = rootFolderID
	}
	if sess.RootID != rootFolderID {
		stage = StageRootFolder
		d, err := client.FolderInfo(tctx, sess.RootID)
		if err != nil {
			if timedOut() {
				return nil, timeoutErr()
			}
			return nil, &RootFolderError{ID: sess.RootID, Err: err}
		}
		sess.RootName, sess.RootPath = d.Name, d.Path
	}
	sess.ctx, sess.cancel = context.WithCancel(context.Background())
	sess.folders = newFolderStore(sess.ctx, client, a.post)
	return sess, nil
}

// RootFolderError 表示连接本身正常，但起始文件夹无法访问。
type RootFolderError struct {
	ID  string
	Err error
}

func (e *RootFolderError) Error() string {
	return "app: cannot open root folder " + e.ID + ": " + e.Err.Error()
}
func (e *RootFolderError) Unwrap() error { return e.Err }

// Disconnect 结束当前会话：取消全部未完成的请求并清空缓存，并关闭写操作开关。
// 进行中的下载不受影响；已确认的上传/删除任务绑定在发起时的客户端和写许可上，也会继续执行到结束
// （界面在切换连接前会先询问是等待还是取消，见 CancelWrites）。
func (a *App) Disconnect() {
	a.setWriteOff(writeOffDisconnect)
	a.connGen++
	if a.connCancel != nil {
		a.connCancel()
		a.connCancel = nil
	}
	a.endNav()
	a.cancelLookup()
	a.CancelDetail()
	a.details.Clear()
	if a.sess != nil {
		a.sess.cancel()
		a.sess = nil
	}
}

// Close 在退出程序时调用：停止投递回调、取消全部请求和传输。
func (a *App) Close() {
	a.closed.Store(true) // 先停止回调：窗口此时可能已经销毁
	a.Disconnect()
	a.revokeAllWrites()
	a.Transfers.Close()
	a.Net.Close()
}

// clientFactory 按连接配置创建 Box 客户端及其令牌源。
type clientFactory func(hc *http.Client, p config.Profile) (*boxapi.Client, boxapi.TokenProvider, error)

// newClient 是正式使用的 clientFactory：读取并解析技术用户 JSON。
func newClient(hc *http.Client, p config.Profile) (*boxapi.Client, boxapi.TokenProvider, error) {
	cfg, err := boxauth.LoadConfig(p.JWTConfigPath)
	if err != nil {
		return nil, nil, err
	}
	sub := boxauth.Subject{Type: boxauth.SubjectEnterprise}
	if p.SubjectType != config.SubjectEnterprise {
		sub = boxauth.Subject{Type: boxauth.SubjectUser, ID: p.UserID}
	}
	tokens, err := boxauth.NewTokenSource(cfg, sub, hc)
	if err != nil {
		return nil, nil, err
	}
	return boxapi.New(hc, tokens), tokens, nil
}
