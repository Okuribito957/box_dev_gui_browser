package boxapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"boxbrowser/internal/boxauth"
	"boxbrowser/internal/netx"
)

const (
	// DefaultBaseURL 是 Box API 的根地址。
	DefaultBaseURL = "https://api.box.com/2.0"

	requestTimeout = 30 * time.Second // 普通 API 调用的请求级超时（下载不受此限）
	maxConcurrent  = 6                // API 并发上限
	maxTempRetries = 3                // 5xx / 网络抖动的重试次数
	maxRateRetries = 5                // 429 的重试次数
	maxNotReady    = 10               // 下载返回 202（文件尚未就绪）的等待次数
)

// TokenProvider 提供访问令牌，由 boxauth.TokenSource 实现。
type TokenProvider interface {
	Token(ctx context.Context) (string, error)
	Invalidate(token string)
}

// APIError 是 Box 返回的错误响应（设计文档 §9.1）。
type APIError struct {
	Status     int
	Code       string
	Message    string
	RequestID  string
	RetryAfter time.Duration // 仅 429 / 202 等带 Retry-After 时有值
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("box api: HTTP %d", e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.RequestID != "" {
		s += " (request_id " + e.RequestID + ")"
	}
	return s
}

// ErrNotReady 表示文件内容长时间未就绪（下载持续返回 202）。
var ErrNotReady = errors.New("box api: file content is not ready yet")

// StatusOf 返回错误对应的 HTTP 状态码；不是 API 错误时返回 0。
func StatusOf(err error) int {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// IsNotFound 判断是否为 404。
func IsNotFound(err error) bool { return StatusOf(err) == http.StatusNotFound }

// Retryable 判断错误是否值得稍后重试（供传输层使用）。
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotReady) {
		return true
	}
	if st := StatusOf(err); st != 0 {
		return st == http.StatusTooManyRequests || st >= 500
	}
	return netx.Retryable(err)
}

// Client 是 Box API 客户端。并发安全。
type Client struct {
	hc      *http.Client
	tokens  TokenProvider
	baseURL string
	sem     chan struct{}

	// Logf 记录重试等事件；可为 nil。不会收到令牌或请求头。
	Logf func(format string, args ...any)

	backoffBase time.Duration
	sleep       func(ctx context.Context, d time.Duration) error
}

// New 创建客户端。hc 应来自 netx.Manager，以便共用连接和代理设置。
func New(hc *http.Client, tokens TokenProvider) *Client {
	return &Client{
		hc:          hc,
		tokens:      tokens,
		baseURL:     DefaultBaseURL,
		sem:         make(chan struct{}, maxConcurrent),
		backoffBase: 500 * time.Millisecond,
		sleep:       sleepCtx,
	}
}

// SetBaseURL 修改 API 根地址（默认 DefaultBaseURL）。用于测试时指向模拟服务器；
// 正式运行时请求还要经过 netx 的白名单，指向非 Box 域名的地址发不出去。
func (c *Client) SetBaseURL(u string) { c.baseURL = strings.TrimSuffix(u, "/") }

// BaseURL 返回当前的 API 根地址。
func (c *Client) BaseURL() string { return c.baseURL }

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

func (c *Client) backoff(attempt int) time.Duration {
	return c.backoffBase << attempt // 0.5s, 1s, 2s
}

// send 带上令牌发出一次请求，返回响应和所用的令牌（401 时用来作废）。
func (c *Client) send(ctx context.Context, method, rawURL string) (*http.Response, string, error) {
	tok, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	// 不设置 Accept-Encoding：由 Transport 自动协商并透明解压 gzip
	resp, err := c.hc.Do(req)
	return resp, tok, err
}

// call 执行一次 GET 类 API 调用，含并发限制、超时和按 §9.1 的重试；
// 成功（2xx）时把响应交给 handle 解码。
func (c *Client) call(ctx context.Context, path string, query url.Values, handle func(*http.Response) error) error {
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	rawURL := c.baseURL + path
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}

	var (
		authRetried bool
		rateRetries int
		tempRetries int
	)
	for {
		actx, cancel := context.WithTimeout(ctx, requestTimeout)
		resp, tok, err := c.send(actx, http.MethodGet, rawURL)
		if err == nil && resp.StatusCode/100 == 2 {
			err = handle(resp)
			resp.Body.Close()
			cancel()
			if err != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}

		var wait time.Duration
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return ctx.Err() // 调用方取消或超时，原样返回
			}
			if !netx.Retryable(err) || isTokenError(err) || tempRetries >= maxTempRetries {
				return err
			}
			wait = c.backoff(tempRetries)
			tempRetries++
			c.logf("重试 %d/%d（网络错误）GET %s: %v", tempRetries, maxTempRetries, path, err)
		} else {
			apiErr := readAPIError(resp)
			cancel()
			switch {
			case apiErr.Status == http.StatusUnauthorized && !authRetried:
				// 令牌失效：作废缓存，重新取令牌后重试一次
				authRetried = true
				c.tokens.Invalidate(tok)
				c.logf("令牌失效，重新获取后重试 GET %s", path)
			case apiErr.Status == http.StatusTooManyRequests && rateRetries < maxRateRetries:
				rateRetries++
				wait = apiErr.RetryAfter
				if wait <= 0 {
					wait = time.Second
				}
				c.logf("重试 %d/%d（429，等待 %v）GET %s", rateRetries, maxRateRetries, wait, path)
			case apiErr.Status >= 500 && tempRetries < maxTempRetries:
				wait = c.backoff(tempRetries)
				tempRetries++
				c.logf("重试 %d/%d（HTTP %d）GET %s", tempRetries, maxTempRetries, apiErr.Status, path)
			default:
				return apiErr
			}
		}
		if wait > 0 {
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
		}
	}
}

// isTokenError 判断错误是否来自令牌端点。令牌请求被拒（配置错误）重试没有意义。
func isTokenError(err error) bool {
	var te *boxauth.TokenError
	return errors.As(err, &te)
}

// readAPIError 把非 2xx 响应转成 *APIError，并关闭响应体。
func readAPIError(resp *http.Response) *APIError {
	defer resp.Body.Close()
	e := &APIError{Status: resp.StatusCode}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && secs >= 0 {
			e.RetryAfter = time.Duration(secs) * time.Second
		}
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var raw struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
		// 令牌类错误用的是 OAuth 的字段名
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if json.Unmarshal(body, &raw) == nil {
		e.Code, e.Message, e.RequestID = raw.Code, raw.Message, raw.RequestID
		if e.Code == "" {
			e.Code = raw.Error
		}
		if e.Message == "" {
			e.Message = raw.ErrorDescription
		}
	}
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
	}
	if e.RequestID == "" {
		e.RequestID = resp.Header.Get("Box-Request-Id")
	}
	return e
}

func decodeJSON(v any) func(*http.Response) error {
	return func(resp *http.Response) error {
		// 流式解码，不把整个响应体读进内存
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			return fmt.Errorf("box api: cannot decode response: %w", err)
		}
		return nil
	}
}
