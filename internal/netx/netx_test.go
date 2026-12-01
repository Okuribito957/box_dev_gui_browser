package netx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// ---- 白名单 ----

type recordingRT struct{ calls int }

func (r *recordingRT) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls++
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}, Request: req}, nil
}

type closeSpy struct {
	io.Reader
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }

func TestGuardRules(t *testing.T) {
	cases := []struct {
		method, url string
		allow       bool
	}{
		// 始终允许
		{"GET", "https://api.box.com/2.0/users/me", true},
		{"GET", "https://api.box.com/2.0/folders/0/items?limit=1000", true},
		{"GET", "https://api.box.com/2.0/files/123/content", true},
		{"GET", "https://dl.boxcloud.com/d/1/abc/download", true},
		{"GET", "https://public.boxcloud.com/x", true},
		{"HEAD", "https://upload.box.com/", true},
		{"OPTIONS", "https://api.box.com/2.0/files/content", true},
		{"POST", "https://api.box.com/oauth2/token", true},
		{"GET", "https://api.box.com:443/2.0/users/me", true},

		// 写请求：没有写许可时一律拒绝（带许可的情况见 TestGuardWritePermit）
		{"POST", "https://upload.box.com/api/2.0/files/content", false},
		{"POST", "https://upload.box.com/api/2.0/files/123/content", false},
		{"DELETE", "https://api.box.com/2.0/files/123", false},
		{"DELETE", "https://api.box.com/2.0/folders/123?recursive=true", false},
		{"PUT", "https://api.box.com/2.0/files/123", false},
		{"POST", "https://api.box.com/2.0/folders", false},
		{"POST", "https://api.box.com/2.0/users", false},
		{"DELETE", "https://api.box.com/2.0/folders/trash/items", false},
		{"POST", "https://upload.box.com/oauth2/token", false},
		{"POST", "https://api.box.com/oauth2/revoke", false},

		// 非 Box 域名、非 HTTPS、非标准端口
		{"GET", "https://example.com/", false},
		{"GET", "https://evilbox.com/", false},
		{"GET", "https://box.com.evil.example/", false},
		{"GET", "http://api.box.com/2.0/users/me", false},
		{"GET", "https://api.box.com:8443/2.0/users/me", false},
		{"POST", "https://example.com/oauth2/token", false},
	}
	for _, c := range cases {
		inner := &recordingRT{}
		g := &Guard{Next: inner}
		body := &closeSpy{Reader: strings.NewReader("x")}
		req, err := http.NewRequest(c.method, c.url, body)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := g.RoundTrip(req)
		if c.allow {
			if err != nil || inner.calls != 1 {
				t.Errorf("%s %s 应放行，实际 err=%v", c.method, c.url, err)
			}
			if resp != nil {
				resp.Body.Close()
			}
			continue
		}
		var be *BlockedError
		if !errors.As(err, &be) {
			t.Errorf("%s %s 应被拒绝，实际 err=%v", c.method, c.url, err)
			continue
		}
		if inner.calls != 0 {
			t.Errorf("%s %s 被拒绝的请求不应到达下层 Transport", c.method, c.url)
		}
		if !body.closed {
			t.Errorf("%s %s 被拒绝时也应关闭请求体", c.method, c.url)
		}
		if Classify(err) != KindBlocked || Retryable(err) {
			t.Errorf("%s %s 应分类为 KindBlocked 且不可重试", c.method, c.url)
		}
	}
}

// 写许可规则（设计文档 §6.6）：四种写请求只有携带覆盖它的有效许可才放行。
func TestGuardWritePermit(t *testing.T) {
	const (
		uploadNew     = "https://upload.box.com/api/2.0/files/content"
		uploadVersion = "https://upload.box.com/api/2.0/files/123/content"
		deleteFile    = "https://api.box.com/2.0/files/123"
		deleteFolder  = "https://api.box.com/2.0/folders/456?recursive=true"
	)
	upload := func() *WritePermit { return NewWritePermit(OpUpload, FileTarget("123")) }
	del := func() *WritePermit { return NewWritePermit(OpDelete, FileTarget("123"), FolderTarget("456")) }
	revoked := func(p *WritePermit) *WritePermit { p.Revoke(); return p }

	cases := []struct {
		name        string
		permit      *WritePermit
		method, url string
		allow       bool
	}{
		{"上传许可：新文件", upload(), "POST", uploadNew, true},
		{"上传许可：确认过的文件的新版本", upload(), "POST", uploadVersion, true},
		{"上传许可：没确认过的文件的新版本", upload(), "POST", "https://upload.box.com/api/2.0/files/999/content", false},
		{"上传许可不能用来删除", upload(), "DELETE", deleteFile, false},
		{"不带对象的上传许可只能上传新文件", NewWritePermit(OpUpload), "POST", uploadVersion, false},

		{"删除许可：确认过的文件", del(), "DELETE", deleteFile, true},
		{"删除许可：确认过的文件夹", del(), "DELETE", deleteFolder, true},
		{"删除许可：没确认过的文件", del(), "DELETE", "https://api.box.com/2.0/files/124", false},
		{"删除许可：没确认过的文件夹", del(), "DELETE", "https://api.box.com/2.0/folders/457", false},
		{"删除许可：文件 ID 不能当文件夹 ID 用", del(), "DELETE", "https://api.box.com/2.0/folders/123", false},
		{"删除许可不能用来上传", del(), "POST", uploadNew, false},

		{"已失效的上传许可", revoked(upload()), "POST", uploadNew, false},
		{"已失效的删除许可", revoked(del()), "DELETE", deleteFile, false},

		// 有许可也发不出白名单之外的请求
		{"根文件夹永远不能删", NewWritePermit(OpDelete, FolderTarget("0")), "DELETE", "https://api.box.com/2.0/folders/0?recursive=true", false},
		{"回收站（永久删除）", del(), "DELETE", "https://api.box.com/2.0/files/123/trash", false},
		{"清空回收站", del(), "DELETE", "https://api.box.com/2.0/folders/trash/items", false},
		{"Web 链接", del(), "DELETE", "https://api.box.com/2.0/web_links/123", false},
		{"删除请求发到上传域名", del(), "DELETE", "https://upload.box.com/2.0/files/123", false},
		{"上传请求发到 API 域名", upload(), "POST", "https://api.box.com/api/2.0/files/content", false},
		{"新建文件夹", NewWritePermit(OpUpload | OpDelete), "POST", "https://api.box.com/2.0/folders", false},
		{"改名/移动", NewWritePermit(OpUpload|OpDelete, FileTarget("123")), "PUT", "https://api.box.com/2.0/files/123", false},
		{"分块上传会话", upload(), "POST", "https://upload.box.com/api/2.0/files/upload_sessions", false},
		{"路径里夹带别的段", del(), "DELETE", "https://api.box.com/2.0/files/123/versions/1", false},
		{"非 Box 域名", NewWritePermit(OpUpload), "POST", "https://upload.box.com.evil.example/api/2.0/files/content", false},
		{"非 HTTPS", NewWritePermit(OpUpload), "POST", "http://upload.box.com/api/2.0/files/content", false},
	}
	for _, c := range cases {
		inner := &recordingRT{}
		g := &Guard{Next: inner}
		req, err := http.NewRequestWithContext(WithWritePermit(context.Background(), c.permit), c.method, c.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := g.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		if c.allow {
			if err != nil || inner.calls != 1 {
				t.Errorf("%s: %s %s 应放行，实际 err=%v", c.name, c.method, c.url, err)
			}
			continue
		}
		if Classify(err) != KindBlocked || inner.calls != 0 {
			t.Errorf("%s: %s %s 应被拒绝且不到达下层，实际 err=%v calls=%d", c.name, c.method, c.url, err, inner.calls)
		}
	}
}

// 许可在请求发出前失效（这一批任务已结束）：之后用同一个 context 再发请求会被拒绝。
func TestGuardPermitRevokedBetweenRequests(t *testing.T) {
	permit := NewWritePermit(OpDelete, FileTarget("1"))
	ctx := WithWritePermit(context.Background(), permit)
	inner := &recordingRT{}
	g := &Guard{Next: inner}
	send := func() error {
		req, _ := http.NewRequestWithContext(ctx, "DELETE", "https://api.box.com/2.0/files/1", nil)
		resp, err := g.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}
	if err := send(); err != nil {
		t.Fatalf("许可有效时应放行: %v", err)
	}
	permit.Revoke()
	if err := send(); Classify(err) != KindBlocked {
		t.Fatalf("许可失效后应被拒绝: %v", err)
	}
	if inner.calls != 1 {
		t.Fatalf("只有第一次请求应到达下层，实际 %d 次", inner.calls)
	}
	// 只读请求不需要许可
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.box.com/2.0/files/1", nil)
	if resp, err := g.RoundTrip(req); err != nil {
		t.Fatalf("只读请求不受许可影响: %v", err)
	} else {
		resp.Body.Close()
	}
}

func TestWritePermitNilSafe(t *testing.T) {
	var p *WritePermit
	if p.Valid() || p.Allows(OpUpload, "") {
		t.Fatal("nil 许可不应有效")
	}
	p.Revoke() // 不应 panic
	if PermitFrom(context.Background()) != nil {
		t.Fatal("没有许可的 context 应返回 nil")
	}
}

func TestGuardedManagerBlocksNonBoxHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("请求不应到达服务器")
	}))
	defer srv.Close()
	m, err := NewManager(ProxyConfig{Mode: ProxyNone}, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Client().Get(srv.URL)
	if Classify(err) != KindBlocked {
		t.Fatalf("应被白名单拒绝，实际 %v", err)
	}
}

// ---- 代理配置 ----

func TestProxyConfigURL(t *testing.T) {
	u, err := ProxyConfig{Mode: ProxyManual, Host: " 10.10.71.232 ", Port: 8080}.URL()
	if err != nil || u.String() != "http://10.10.71.232:8080" {
		t.Fatalf("got %v, %v", u, err)
	}
	u, err = ProxyConfig{Mode: ProxyManual, Host: "http://proxy.example.local/", Port: 3128, Username: "u", Password: "p@:/"}.URL()
	if err != nil || u.Host != "proxy.example.local:3128" {
		t.Fatalf("got %v, %v", u, err)
	}
	if pw, _ := u.User.Password(); pw != "p@:/" || u.User.Username() != "u" {
		t.Fatalf("凭据未保留: %v", u.User)
	}
	for _, bad := range []ProxyConfig{
		{Mode: ProxyManual, Host: "", Port: 8080},
		{Mode: ProxyManual, Host: "h", Port: 0},
		{Mode: ProxyManual, Host: "h", Port: 70000},
		{Mode: ProxyManual, Host: "a b", Port: 8080},
		{Mode: ProxyManual, Host: "h/path", Port: 8080},
	} {
		if _, err := bad.URL(); !errors.Is(err, ErrProxyConfig) {
			t.Errorf("%+v 应报 ErrProxyConfig，实际 %v", bad, err)
		}
		if _, err := NewManager(bad, true); err == nil {
			t.Errorf("%+v 不应能创建 Manager", bad)
		}
	}
	if u, err := (ProxyConfig{Mode: ProxyNone, Host: "h", Port: 1}).URL(); u != nil || err != nil {
		t.Fatal("非手动模式应返回 nil")
	}
	if got := (ProxyConfig{Mode: ProxyManual, Host: "h", Port: 8080, Username: "u", Password: "secret"}).Label(); got != "h:8080" {
		t.Fatalf("Label 不应包含凭据: %q", got)
	}
}

// ---- 经本地 CONNECT 代理访问 HTTPS ----

// connectProxy 是一个只支持 CONNECT 的最小代理，可选要求 Basic 认证。
type connectProxy struct {
	srv      *httptest.Server
	connects atomic.Int32
	wantAuth string // 非空时要求 Proxy-Authorization 等于该值
}

func newConnectProxy(t *testing.T, user, pass string) *connectProxy {
	p := &connectProxy{}
	if user != "" {
		p.wantAuth = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		if p.wantAuth != "" && r.Header.Get("Proxy-Authorization") != p.wantAuth {
			w.Header().Set("Proxy-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		p.connects.Add(1)
		dst, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		src, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			dst.Close()
			return
		}
		src.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() { io.Copy(dst, src); dst.Close() }()
		go func() { io.Copy(src, dst); src.Close() }()
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *connectProxy) config(user, pass string) ProxyConfig {
	u, _ := url.Parse(p.srv.URL)
	port, _ := strconv.Atoi(u.Port())
	return ProxyConfig{Mode: ProxyManual, Host: u.Hostname(), Port: port, Username: user, Password: pass}
}

func newTLSTarget(t *testing.T) (*httptest.Server, *x509.CertPool) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello")
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, pool
}

// trust 让测试用的 Manager 信任 httptest 的自签名证书。
func trust(m *Manager, pool *x509.CertPool) {
	m.mu.Lock()
	m.tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	m.mu.Unlock()
}

func get(t *testing.T, m *Manager, url string) (string, error) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), "GET", url, nil)
	resp, err := m.Client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

func TestHTTPSThroughProxy(t *testing.T) {
	target, pool := newTLSTarget(t)
	proxy := newConnectProxy(t, "", "")
	m, err := NewManager(proxy.config("", ""), false)
	if err != nil {
		t.Fatal(err)
	}
	trust(m, pool)
	body, err := get(t, m, target.URL)
	if err != nil || body != "hello" {
		t.Fatalf("经代理访问失败: %q, %v", body, err)
	}
	if proxy.connects.Load() != 1 {
		t.Fatalf("应经过代理的 CONNECT 隧道，实际次数 %d", proxy.connects.Load())
	}
	// 连接复用：第二次请求不应再发 CONNECT
	if _, err := get(t, m, target.URL); err != nil {
		t.Fatal(err)
	}
	if proxy.connects.Load() != 1 {
		t.Fatalf("第二次请求应复用连接，CONNECT 次数 %d", proxy.connects.Load())
	}
	if u, _ := m.ProxyFor(target.URL); u == nil || u.Host != strings.TrimPrefix(proxy.srv.URL, "http://") {
		t.Fatalf("ProxyFor 结果不对: %v", u)
	}
}

func TestProxyBasicAuth(t *testing.T) {
	target, pool := newTLSTarget(t)
	proxy := newConnectProxy(t, "alice", "s3cret")

	// 没带凭据 → 407
	m, _ := NewManager(proxy.config("", ""), false)
	trust(m, pool)
	_, err := get(t, m, target.URL)
	if Classify(err) != KindProxyAuth {
		t.Fatalf("应分类为 KindProxyAuth，实际 %v (%v)", Classify(err), err)
	}
	if Retryable(err) {
		t.Fatal("407 不应自动重试")
	}

	// 带上凭据 → 成功
	m, _ = NewManager(proxy.config("alice", "s3cret"), false)
	trust(m, pool)
	if body, err := get(t, m, target.URL); err != nil || body != "hello" {
		t.Fatalf("带凭据应成功: %q, %v", body, err)
	}
}

func TestProxyUnreachable(t *testing.T) {
	// 占一个端口再关掉，得到一个确定没人监听的地址
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	target, pool := newTLSTarget(t)
	cfg := ProxyConfig{Mode: ProxyManual, Host: "127.0.0.1", Port: port}
	m, _ := NewManager(cfg, false)
	trust(m, pool)
	_, err := get(t, m, target.URL)
	if Classify(err) != KindProxyUnreachable {
		t.Fatalf("应分类为 KindProxyUnreachable，实际 %v (%v)", Classify(err), err)
	}
	u, _ := cfg.URL()
	if err := DialProxy(u, DialTimeout); Classify(err) != KindProxyUnreachable {
		t.Fatalf("DialProxy 应报代理不可达，实际 %v", err)
	}
}

func TestUntrustedCertificate(t *testing.T) {
	target, _ := newTLSTarget(t)
	m, _ := NewManager(ProxyConfig{Mode: ProxyNone}, false) // 不信任测试证书
	_, err := get(t, m, target.URL)
	if Classify(err) != KindCert {
		t.Fatalf("应分类为 KindCert，实际 %v (%v)", Classify(err), err)
	}
	if Retryable(err) {
		t.Fatal("证书错误不应自动重试")
	}
}

func TestSetProxyTakesEffectImmediately(t *testing.T) {
	target, pool := newTLSTarget(t)
	proxy := newConnectProxy(t, "", "")

	m, _ := NewManager(ProxyConfig{Mode: ProxyNone}, false)
	trust(m, pool)
	client := m.Client()
	if _, err := get(t, m, target.URL); err != nil {
		t.Fatal(err)
	}
	if proxy.connects.Load() != 0 {
		t.Fatal("直连模式不应经过代理")
	}

	if err := m.SetProxy(proxy.config("", "")); err != nil {
		t.Fatal(err)
	}
	trust(m, pool)
	if m.Client() != client {
		t.Fatal("切换代理后 Client 应保持为同一个实例")
	}
	if _, err := get(t, m, target.URL); err != nil {
		t.Fatal(err)
	}
	if proxy.connects.Load() != 1 {
		t.Fatalf("切换后应立即走代理，CONNECT 次数 %d", proxy.connects.Load())
	}
	if m.Proxy().Mode != ProxyManual {
		t.Fatal("Proxy() 应返回新配置")
	}
	// 无效配置不应破坏现有 Transport
	if err := m.SetProxy(ProxyConfig{Mode: ProxyManual, Host: "", Port: 0}); err == nil {
		t.Fatal("无效配置应报错")
	}
	if _, err := get(t, m, target.URL); err != nil {
		t.Fatalf("无效配置后原连接应仍可用: %v", err)
	}
}

func TestClassifyMisc(t *testing.T) {
	if Classify(context.Canceled) != KindCanceled || Retryable(context.Canceled) {
		t.Error("取消应分类为 KindCanceled 且不重试")
	}
	if Classify(context.DeadlineExceeded) != KindTimeout || !Retryable(context.DeadlineExceeded) {
		t.Error("超时应分类为 KindTimeout 且可重试")
	}
	if Classify(&net.DNSError{Err: "no such host", Name: "x"}) != KindDNS {
		t.Error("DNS 错误分类不对")
	}
	// URL 中含有 407 字样不应被误判为代理认证失败
	e := &url.Error{Op: "Get", URL: "https://api.box.com/2.0/files/1407123", Err: errors.New("unexpected EOF")}
	if Classify(e) == KindProxyAuth {
		t.Error("不应把 URL 里的 407 误判为代理认证")
	}
}
