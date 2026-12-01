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

// Guard 是 Transport 包装器，按白名单放行请求（设计文档 §6.6 “网络层”）：
//   - 始终允许：对 Box 域名的 GET / HEAD / OPTIONS；POST api.box.com/oauth2/token
//   - 仅当请求的 context 携带有效写许可、且许可覆盖该操作和对象时允许：
//     POST upload.box.com/api/2.0/files/content、POST upload.box.com/api/2.0/files/{id}/content、
//     DELETE api.box.com/2.0/files/{id}、DELETE api.box.com/2.0/folders/{id}
//   - 始终拒绝：其他一切（非 Box 域名、非 HTTPS、未列出的方法或路径、删除根文件夹）
//
// 写许可只在用户确认之后由用例层签发，所以每一个写请求都能追溯到一次用户确认；
// 即使上层代码有缺陷，程序也发不出白名单之外的请求。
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

	// 写请求：必须是列出的四种之一，并且携带覆盖它的有效写许可
	op, target, ok := writeRule(req.Method, host, req.URL.Path)
	if !ok {
		return blocked("request is not on the whitelist")
	}
	permit := PermitFrom(req.Context())
	switch {
	case permit == nil:
		return blocked("write request without a write permit")
	case !permit.Valid():
		return blocked("write permit has been revoked")
	case !permit.Allows(op, target):
		return blocked("write permit does not cover this request")
	}
	return nil
}

// 上传和删除接口的路径前缀。
const (
	uploadPathPrefix = "/api/2.0/files/"
	apiFilesPrefix   = "/2.0/files/"
	apiFoldersPrefix = "/2.0/folders/"
)

// writeRule 判断请求是否属于白名单里的四种写请求，返回它需要的许可种类和对象。
func writeRule(method, host, path string) (op WriteOp, target string, ok bool) {
	switch {
	case method == http.MethodPost && host == "upload.box.com":
		rest, found := strings.CutPrefix(path, uploadPathPrefix)
		if !found {
			return 0, "", false
		}
		if rest == "content" { // 上传新文件
			return OpUpload, "", true
		}
		if id, found := strings.CutSuffix(rest, "/content"); found && isNumericID(id) { // 上传新版本
			return OpUpload, FileTarget(id), true
		}

	case method == http.MethodDelete && host == "api.box.com":
		if id, found := strings.CutPrefix(path, apiFilesPrefix); found && isNumericID(id) {
			return OpDelete, FileTarget(id), true
		}
		// 根文件夹（ID 0）在任何情况下都不允许删除
		if id, found := strings.CutPrefix(path, apiFoldersPrefix); found && isNumericID(id) && id != "0" {
			return OpDelete, FolderTarget(id), true
		}
	}
	return 0, "", false
}

// isNumericID 判断是否为 Box 的数字 ID（只含数字，所以路径里不可能再带别的段）。
func isNumericID(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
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
