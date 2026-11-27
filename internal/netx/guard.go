package netx

import (
	"fmt"
	"net/http"
	"strings"
)

// BlockedError 表示请求被白名单拒绝，在发出之前就被拦下。
type BlockedError struct {
	Method string
	Host   string
	Path   string
	Reason string
}

func (e *BlockedError) Error() string {
	return fmt.Sprintf("netx: request blocked by whitelist (%s): %s %s%s", e.Reason, e.Method, e.Host, e.Path)
}

// Guard 是 Transport 包装器，按白名单放行请求（设计文档 §6.6 “网络层”）。
//
// 当前实现到 M2（只读）：
//   - 始终允许：对 Box 域名的 GET / HEAD / OPTIONS；POST api.box.com/oauth2/token
//   - 始终拒绝：其他一切（非 Box 域名、非 HTTPS、未列出的方法或路径）
//
// 上传和删除请求目前无条件拒绝，所以这一版程序在结构上发不出任何写请求。
// M3 会在这里增加“携带有效写许可才放行”的四条规则。
type Guard struct {
	Next http.RoundTripper
}

// RoundTrip 实现 http.RoundTripper。重定向产生的后续请求同样经过这里检查。
func (g *Guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := Check(req); err != nil {
		// RoundTripper 约定：即使出错也必须关闭请求体
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	return g.Next.RoundTrip(req)
}

// Check 判断请求是否在白名单内，不在则返回 *BlockedError。
func Check(req *http.Request) error {
	blocked := func(reason string) error {
		return &BlockedError{Method: req.Method, Host: req.URL.Host, Path: req.URL.Path, Reason: reason}
	}
	if req.URL.Scheme != "https" {
		return blocked("scheme is not https")
	}
	if p := req.URL.Port(); p != "" && p != "443" {
		return blocked("non-standard port")
	}
	host := strings.ToLower(req.URL.Hostname())
	if !IsBoxHost(host) {
		return blocked("host is not a Box domain")
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return nil
	case http.MethodPost:
		if host == "api.box.com" && req.URL.Path == "/oauth2/token" {
			return nil
		}
	}
	return blocked("write request is not permitted in read-only build")
}

// IsBoxHost 判断主机名是否属于 Box（box.com、boxcloud.com 及其子域名）。
func IsBoxHost(host string) bool {
	for _, d := range [...]string{"box.com", "boxcloud.com"} {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}
