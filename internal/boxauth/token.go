package boxauth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultTokenURL 是 Box 的令牌端点，同时也是 JWT 的 aud。
	DefaultTokenURL = "https://api.box.com/oauth2/token"

	assertionLifetime = 45 * time.Second // Box 要求 exp 不超过 60 秒
	refreshMargin     = 60 * time.Second // 剩余有效期不足该值时提前刷新
	fetchTimeout      = 30 * time.Second
)

// 身份类型，对应 JWT 的 box_sub_type。
const (
	SubjectUser       = "user"
	SubjectEnterprise = "enterprise"
)

// Subject 是令牌代表的身份。
type Subject struct {
	Type string // user / enterprise
	ID   string // 用户 ID 或 enterpriseID
}

// TokenError 是令牌端点返回的错误。
type TokenError struct {
	Status      int
	Code        string // 如 invalid_grant、invalid_client
	Description string
}

func (e *TokenError) Error() string {
	return fmt.Sprintf("boxauth: token request failed: HTTP %d %s: %s", e.Status, e.Code, e.Description)
}

// TokenSource 获取并缓存访问令牌。并发安全；并发的刷新会合并成一次请求。
type TokenSource struct {
	cfg      *Config
	sub      Subject
	hc       *http.Client
	tokenURL string
	now      func() time.Time

	mu       sync.Mutex
	token    string
	expiry   time.Time
	skew     time.Duration // 服务器时间 - 本机时间，由 Date 响应头修正
	inflight *fetchCall
}

type fetchCall struct {
	done  chan struct{}
	token string
	err   error
}

// NewTokenSource 创建令牌源。sub.Type 为 enterprise 且 ID 为空时使用配置里的 enterpriseID。
func NewTokenSource(cfg *Config, sub Subject, hc *http.Client) (*TokenSource, error) {
	switch sub.Type {
	case SubjectUser:
		if sub.ID == "" {
			return nil, fmt.Errorf("%w: user id is empty", ErrSubject)
		}
	case SubjectEnterprise:
		if sub.ID == "" {
			sub.ID = cfg.EnterpriseID
		}
		if sub.ID == "" {
			return nil, fmt.Errorf("%w: enterpriseID is empty in jwt config", ErrSubject)
		}
	default:
		return nil, fmt.Errorf("%w: unknown type %q", ErrSubject, sub.Type)
	}
	return &TokenSource{cfg: cfg, sub: sub, hc: hc, tokenURL: DefaultTokenURL, now: time.Now}, nil
}

// EnterpriseID 返回技术用户 JSON 里的 enterpriseID（可能为空）。
// 用例层用它给本地标记分作用域（二期设计 §3.3）。
func (ts *TokenSource) EnterpriseID() string { return ts.cfg.EnterpriseID }

// Token 返回有效的访问令牌，必要时向 Box 请求新令牌。
func (ts *TokenSource) Token(ctx context.Context) (string, error) {
	ts.mu.Lock()
	if ts.token != "" && ts.now().Add(refreshMargin).Before(ts.expiry) {
		tok := ts.token
		ts.mu.Unlock()
		return tok, nil
	}
	call := ts.inflight
	if call == nil {
		call = &fetchCall{done: make(chan struct{})}
		ts.inflight = call
		// 请求用独立的 context：发起者被取消（例如用户切换了文件夹）不应连累其他等待者
		go ts.fetch(call)
	}
	ts.mu.Unlock()

	select {
	case <-call.done:
		return call.token, call.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Invalidate 作废缓存的令牌（API 返回 401 时调用）。
// 只有缓存的仍是 tok 时才清除，避免把别的协程刚刷新到的新令牌也清掉。
func (ts *TokenSource) Invalidate(tok string) {
	ts.mu.Lock()
	if ts.token == tok {
		ts.token = ""
		ts.expiry = time.Time{}
	}
	ts.mu.Unlock()
}

func (ts *TokenSource) fetch(call *fetchCall) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()

	tok, lifetime, err := ts.request(ctx)
	// 时钟偏差：本机时间不准会导致 exp 被拒。用响应头 Date 修正后重试一次。
	if te, ok := err.(*tokenAttemptError); ok {
		if te.hasDate && te.shouldRetryWithSkew() {
			ts.mu.Lock()
			ts.skew = te.serverTime.Sub(te.localTime)
			ts.mu.Unlock()
			tok, lifetime, err = ts.request(ctx)
		}
		if te2, ok := err.(*tokenAttemptError); ok {
			err = te2.TokenError
		}
	}

	ts.mu.Lock()
	if err == nil {
		ts.token = tok
		ts.expiry = ts.now().Add(lifetime)
	}
	ts.inflight = nil
	ts.mu.Unlock()

	call.token, call.err = tok, err
	close(call.done)
}

// tokenAttemptError 在 TokenError 之外带上时间信息，供时钟偏差修正使用。
type tokenAttemptError struct {
	*TokenError
	hasDate    bool
	serverTime time.Time
	localTime  time.Time
}

func (e *tokenAttemptError) shouldRetryWithSkew() bool {
	if e.Status != http.StatusBadRequest {
		return false
	}
	diff := e.serverTime.Sub(e.localTime)
	if diff < 0 {
		diff = -diff
	}
	// Box 对 exp 的报错形如 "Please check the 'exp' claim"；偏差明显时也值得重试
	return strings.Contains(e.Description, "exp") || diff > 15*time.Second
}

func (ts *TokenSource) request(ctx context.Context) (token string, lifetime time.Duration, err error) {
	ts.mu.Lock()
	skew := ts.skew
	ts.mu.Unlock()

	localNow := ts.now()
	assertion, err := ts.assertion(localNow.Add(skew))
	if err != nil {
		return "", 0, err
	}
	form := url.Values{
		"grant_type":    {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":     {assertion},
		"client_id":     {ts.cfg.ClientID},
		"client_secret": {ts.cfg.ClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := ts.hc.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", 0, err
	}

	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		json.Unmarshal(body, &e)
		ae := &tokenAttemptError{
			TokenError: &TokenError{Status: resp.StatusCode, Code: e.Error, Description: e.Description},
			localTime:  localNow,
		}
		if d, perr := http.ParseTime(resp.Header.Get("Date")); perr == nil {
			ae.hasDate, ae.serverTime = true, d
		}
		return "", 0, ae
	}

	var ok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &ok); err != nil || ok.AccessToken == "" {
		return "", 0, &TokenError{Status: resp.StatusCode, Code: "bad_response", Description: "token response has no access_token"}
	}
	if ok.ExpiresIn <= 0 {
		ok.ExpiresIn = 3600
	}
	return ok.AccessToken, time.Duration(ok.ExpiresIn) * time.Second, nil
}

// assertion 组装并用 RS256 签名 JWT。
func (ts *TokenSource) assertion(now time.Time) (string, error) {
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	header, _ := json.Marshal(map[string]string{
		"alg": "RS256",
		"typ": "JWT",
		"kid": ts.cfg.PublicKeyID,
	})
	claims, _ := json.Marshal(map[string]any{
		"iss":          ts.cfg.ClientID,
		"sub":          ts.sub.ID,
		"box_sub_type": ts.sub.Type,
		"aud":          DefaultTokenURL,
		"jti":          hex.EncodeToString(jti),
		"exp":          now.Add(assertionLifetime).Unix(),
	})
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, ts.cfg.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}
