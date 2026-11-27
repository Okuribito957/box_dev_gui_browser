package netx

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strings"
)

// ErrKind 是网络错误的粗分类，界面层据此给出明确提示（设计文档 §5.2、§9.1）。
type ErrKind int

const (
	KindOther            ErrKind = iota
	KindCanceled                 // 请求被取消（切换文件夹等），不需要提示
	KindBlocked                  // 被白名单拒绝
	KindProxyUnreachable         // 连不上代理
	KindProxyAuth                // 代理要求认证（407）
	KindCert                     // 证书不受信任
	KindDNS                      // 域名解析失败
	KindTimeout                  // 超时
	KindConnect                  // 其他连接失败（被拒绝、被重置等）
)

// Classify 对错误做分类。err 为 nil 时返回 KindOther。
func Classify(err error) ErrKind {
	if err == nil {
		return KindOther
	}
	if errors.Is(err, context.Canceled) {
		return KindCanceled
	}
	var be *BlockedError
	if errors.As(err, &be) {
		return KindBlocked
	}

	// 证书问题：系统证书库里没有公司代理做 SSL 解密用的根证书时会走到这里
	var (
		unknownAuth x509.UnknownAuthorityError
		certInvalid x509.CertificateInvalidError
		hostErr     x509.HostnameError
		verifyErr   *tls.CertificateVerificationError
	)
	if errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || errors.As(err, &hostErr) || errors.As(err, &verifyErr) {
		return KindCert
	}

	msg := err.Error()
	// CONNECT 被代理以 407 拒绝时，net/http 返回的错误文本就是状态描述。
	// 不能只匹配数字 "407"：错误文本里带着请求 URL，文件 ID 中可能恰好含有这三个数字。
	if strings.Contains(msg, "Proxy Authentication Required") {
		return KindProxyAuth
	}

	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "proxyconnect" {
		return KindProxyUnreachable
	}
	if strings.Contains(msg, "proxyconnect") {
		return KindProxyUnreachable
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return KindDNS
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return KindTimeout
	}
	if opErr != nil {
		return KindConnect
	}
	return KindOther
}

// Retryable 判断网络层错误是否值得自动重试。
// 配置类问题（代理、证书、白名单）重试没有意义，应立刻提示用户。
func Retryable(err error) bool {
	switch Classify(err) {
	case KindCanceled, KindBlocked, KindProxyUnreachable, KindProxyAuth, KindCert:
		return false
	}
	return true
}
