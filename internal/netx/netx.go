// Package netx 是全应用唯一的 HTTP 出口：
// 构建带代理和超时的 Transport、支持不重启切换代理，并用白名单拦截设计范围之外的请求。
package netx

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 代理模式，取值与 settings.json 的 proxy.mode 一致。
const (
	ProxyNone   = "none"
	ProxyManual = "manual"
	ProxyEnv    = "env"
)

// 超时只设在 Transport 层（设计文档 §5.3）。不设 Client.Timeout，否则大文件传输会被掐断。
const (
	DialTimeout           = 10 * time.Second
	TLSHandshakeTimeout   = 10 * time.Second
	ResponseHeaderTimeout = 60 * time.Second
	IdleConnTimeout       = 90 * time.Second
)

// ProxyConfig 是明文形式的代理配置（密码已解密，只存在于内存）。
type ProxyConfig struct {
	Mode     string
	Host     string
	Port     int
	Username string
	Password string
}

// ErrProxyConfig 表示手动代理的主机或端口无效。
var ErrProxyConfig = errors.New("netx: invalid proxy host or port")

// URL 返回手动代理的地址；非手动模式返回 nil。
func (p ProxyConfig) URL() (*url.URL, error) {
	if p.Mode != ProxyManual {
		return nil, nil
	}
	// 用户可能把 "http://host/" 整个粘进来，去掉协议前缀和结尾的斜杠
	host := strings.TrimSpace(p.Host)
	host = strings.TrimPrefix(strings.TrimPrefix(host, "http://"), "https://")
	host = strings.TrimSuffix(host, "/")
	if host == "" || p.Port <= 0 || p.Port > 65535 || strings.ContainsAny(host, " /\\@?#") {
		return nil, ErrProxyConfig
	}
	u := &url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(p.Port))}
	if p.Username != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	return u, nil
}

// Label 返回用于状态栏的简短描述（不含用户名和密码）。
func (p ProxyConfig) Label() string {
	switch p.Mode {
	case ProxyManual:
		return net.JoinHostPort(strings.TrimSpace(p.Host), strconv.Itoa(p.Port))
	case ProxyEnv:
		return "env"
	default:
		return ""
	}
}

// NewTransport 按代理配置构建 Transport。
func NewTransport(cfg ProxyConfig) (*http.Transport, error) {
	t := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: DialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   TLSHandshakeTimeout,
		ResponseHeaderTimeout: ResponseHeaderTimeout,
		IdleConnTimeout:       IdleConnTimeout,
		ExpectContinueTimeout: time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		// TLSClientConfig 留空：使用 Windows 系统证书库，强制校验，不提供跳过选项
	}
	switch cfg.Mode {
	case ProxyManual:
		u, err := cfg.URL()
		if err != nil {
			return nil, err
		}
		t.Proxy = http.ProxyURL(u)
	case ProxyEnv:
		t.Proxy = http.ProxyFromEnvironment
	}
	return t, nil
}

// Manager 持有全应用共用的 http.Client。代理变更时只替换底层 Transport，
// Client 本身不变，所以已经拿到 Client 的各层无需感知。
type Manager struct {
	mu     sync.RWMutex
	cfg    ProxyConfig
	tr     *http.Transport
	client *http.Client
}

// NewManager 创建管理器。guarded 为 true 时启用请求白名单（正式运行必须为 true）。
func NewManager(cfg ProxyConfig, guarded bool) (*Manager, error) {
	tr, err := NewTransport(cfg)
	if err != nil {
		return nil, err
	}
	m := &Manager{cfg: cfg, tr: tr}
	var rt http.RoundTripper = switchable{m}
	if guarded {
		rt = &Guard{Next: rt}
	}
	m.client = &http.Client{Transport: rt}
	return m, nil
}

// Client 返回共用的 http.Client。
func (m *Manager) Client() *http.Client { return m.client }

// Proxy 返回当前代理配置。
func (m *Manager) Proxy() ProxyConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// SetProxy 立即切换代理：重建 Transport 并关闭旧的空闲连接。
// 正在进行的请求（例如下载）继续使用旧连接直到结束。
func (m *Manager) SetProxy(cfg ProxyConfig) error {
	tr, err := NewTransport(cfg)
	if err != nil {
		return err
	}
	m.mu.Lock()
	old := m.tr
	m.tr, m.cfg = tr, cfg
	m.mu.Unlock()
	old.CloseIdleConnections()
	return nil
}

// ProxyFor 返回访问 target 时实际使用的代理地址；直连返回 nil。
func (m *Manager) ProxyFor(target string) (*url.URL, error) {
	m.mu.RLock()
	tr := m.tr
	m.mu.RUnlock()
	if tr.Proxy == nil {
		return nil, nil
	}
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	return tr.Proxy(&http.Request{URL: u, Header: http.Header{}})
}

// Close 关闭空闲连接。
func (m *Manager) Close() {
	m.mu.RLock()
	tr := m.tr
	m.mu.RUnlock()
	tr.CloseIdleConnections()
}

// switchable 把请求转给 Manager 当前的 Transport。
type switchable struct{ m *Manager }

func (s switchable) RoundTrip(req *http.Request) (*http.Response, error) {
	s.m.mu.RLock()
	tr := s.m.tr
	s.m.mu.RUnlock()
	return tr.RoundTrip(req)
}

// DialProxy 尝试与代理建立 TCP 连接，用于连接测试的第一步。
func DialProxy(u *url.URL, timeout time.Duration) error {
	if u == nil {
		return nil
	}
	host := u.Host
	if u.Port() == "" {
		port := "80"
		if u.Scheme == "https" {
			port = "443"
		}
		host = net.JoinHostPort(u.Hostname(), port)
	}
	conn, err := net.DialTimeout("tcp", host, timeout)
	if err != nil {
		return fmt.Errorf("proxyconnect %s: %w", host, err)
	}
	conn.Close()
	return nil
}
