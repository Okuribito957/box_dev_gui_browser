package boxauth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/youmark/pkcs8"
)

// testKey 整个测试只生成一次（RSA 密钥生成较慢）。
var testKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

// configJSON 生成与 Box 导出格式、加密算法都一致的测试用配置：
// PKCS#8 EncryptedPrivateKeyInfo / PBES2 / PBKDF2-HMAC-SHA256 / AES-256-CBC。
func configJSON(t *testing.T, passphraseForKey, passphraseInJSON string) []byte {
	t.Helper()
	der, err := pkcs8.MarshalPrivateKey(testKey(), []byte(passphraseForKey), pkcs8.DefaultOpts)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: der}))
	var f jwtConfigFile
	f.BoxAppSettings.ClientID = "client-abc"
	f.BoxAppSettings.ClientSecret = "secret-xyz"
	f.BoxAppSettings.AppAuth.PublicKeyID = "kid123"
	f.BoxAppSettings.AppAuth.PrivateKey = pemText
	f.BoxAppSettings.AppAuth.Passphrase = passphraseInJSON
	f.EnterpriseID = "265422673"
	data, _ := json.Marshal(f)
	return data
}

func mustConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := ParseConfig(configJSON(t, "pass", "pass"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestParseConfigDecryptsKey(t *testing.T) {
	cfg := mustConfig(t)
	if cfg.ClientID != "client-abc" || cfg.PublicKeyID != "kid123" || cfg.EnterpriseID != "265422673" {
		t.Fatalf("字段解析不对: %v", cfg)
	}
	if !cfg.key.Equal(testKey()) {
		t.Fatal("解密出的私钥与原始私钥不一致")
	}
	if s := cfg.String(); strings.Contains(s, "secret-xyz") {
		t.Fatalf("String() 不应包含 client secret: %s", s)
	}
}

func TestParseConfigWithBOM(t *testing.T) {
	data := append([]byte("\xef\xbb\xbf"), configJSON(t, "pass", "pass")...)
	if _, err := ParseConfig(data); err != nil {
		t.Fatalf("带 BOM 的文件应能解析: %v", err)
	}
}

func TestParseConfigErrors(t *testing.T) {
	if _, err := ParseConfig(configJSON(t, "right", "wrong")); !errors.Is(err, ErrKeyDecrypt) {
		t.Errorf("口令错误应报 ErrKeyDecrypt，实际 %v", err)
	}
	if _, err := ParseConfig([]byte(`{"boxAppSettings": {"clientID": "x"`)); !errors.Is(err, ErrConfigFormat) {
		t.Errorf("非法 JSON 应报 ErrConfigFormat，实际 %v", err)
	}
	_, err := ParseConfig([]byte(`{"boxAppSettings":{"clientID":"x"}}`))
	if !errors.Is(err, ErrConfigFormat) || !strings.Contains(err.Error(), "clientSecret") {
		t.Errorf("缺字段应指出缺了什么，实际 %v", err)
	}
	_, err = ParseConfig([]byte(`{"boxAppSettings":{"clientID":"x","clientSecret":"y","appAuth":{"publicKeyID":"k","privateKey":"not pem"}}}`))
	if !errors.Is(err, ErrConfigFormat) {
		t.Errorf("非 PEM 私钥应报 ErrConfigFormat，实际 %v", err)
	}
	if _, err := LoadConfig(t.TempDir() + `\nope.json`); !errors.Is(err, ErrConfigRead) {
		t.Errorf("文件不存在应报 ErrConfigRead，实际 %v", err)
	}
}

func TestParseUnencryptedKeys(t *testing.T) {
	p8, _ := x509.MarshalPKCS8PrivateKey(testKey())
	for typ, der := range map[string][]byte{
		"PRIVATE KEY":     p8,
		"RSA PRIVATE KEY": x509.MarshalPKCS1PrivateKey(testKey()),
	} {
		k, err := parsePrivateKey(string(pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})), "")
		if err != nil || !k.Equal(testKey()) {
			t.Errorf("%s 解析失败: %v", typ, err)
		}
	}
}

func TestNewTokenSourceSubject(t *testing.T) {
	cfg := mustConfig(t)
	if _, err := NewTokenSource(cfg, Subject{Type: SubjectUser}, http.DefaultClient); !errors.Is(err, ErrSubject) {
		t.Errorf("App User 模式缺少用户 ID 应报错，实际 %v", err)
	}
	if _, err := NewTokenSource(cfg, Subject{Type: "bogus", ID: "1"}, http.DefaultClient); !errors.Is(err, ErrSubject) {
		t.Errorf("未知身份类型应报错，实际 %v", err)
	}
	ts, err := NewTokenSource(cfg, Subject{Type: SubjectEnterprise}, http.DefaultClient)
	if err != nil || ts.sub.ID != "265422673" {
		t.Errorf("服务账号模式应使用配置里的 enterpriseID: %v, %v", ts, err)
	}
}

// decodeJWT 校验签名并返回 header 和 claims。
func decodeJWT(t *testing.T, jwt string) (header, claims map[string]any) {
	t.Helper()
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT 应有三段，实际 %d", len(parts))
	}
	enc := base64.RawURLEncoding
	sig, err := enc.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&testKey().PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("签名校验失败: %v", err)
	}
	for i, dst := range []*map[string]any{&header, &claims} {
		raw, err := enc.DecodeString(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatal(err)
		}
	}
	return
}

// tokenServer 模拟 Box 的令牌端点。
type tokenServer struct {
	*httptest.Server
	calls   atomic.Int32
	handler func(n int32, w http.ResponseWriter, r *http.Request)
	lastJWT atomic.Value
}

func newTokenServer(t *testing.T, handler func(n int32, w http.ResponseWriter, r *http.Request)) *tokenServer {
	s := &tokenServer{handler: handler}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := s.calls.Add(1)
		r.ParseForm()
		s.lastJWT.Store(r.PostForm.Get("assertion"))
		if s.handler != nil {
			s.handler(n, w, r)
			return
		}
		fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":3600,"token_type":"bearer"}`, n)
	}))
	t.Cleanup(s.Close)
	return s
}

func newSource(t *testing.T, srv *tokenServer, sub Subject) *TokenSource {
	t.Helper()
	ts, err := NewTokenSource(mustConfig(t), sub, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ts.tokenURL = srv.URL
	return ts
}

func TestTokenRequestAndJWTContents(t *testing.T) {
	var form map[string]string
	srv := newTokenServer(t, func(n int32, w http.ResponseWriter, r *http.Request) {
		form = map[string]string{
			"grant_type":    r.PostForm.Get("grant_type"),
			"client_id":     r.PostForm.Get("client_id"),
			"client_secret": r.PostForm.Get("client_secret"),
			"content_type":  r.Header.Get("Content-Type"),
			"method":        r.Method,
		}
		fmt.Fprint(w, `{"access_token":"tok-1","expires_in":3600}`)
	})
	ts := newSource(t, srv, Subject{Type: SubjectUser, ID: "45536769001"})
	before := time.Now()
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "tok-1" {
		t.Fatalf("取令牌失败: %q, %v", tok, err)
	}

	if form["method"] != "POST" || form["grant_type"] != "urn:ietf:params:oauth:grant-type:jwt-bearer" ||
		form["client_id"] != "client-abc" || form["client_secret"] != "secret-xyz" ||
		form["content_type"] != "application/x-www-form-urlencoded" {
		t.Fatalf("表单参数不对: %v", form)
	}

	header, claims := decodeJWT(t, srv.lastJWT.Load().(string))
	if header["alg"] != "RS256" || header["typ"] != "JWT" || header["kid"] != "kid123" {
		t.Errorf("header 不对: %v", header)
	}
	if claims["iss"] != "client-abc" || claims["sub"] != "45536769001" || claims["box_sub_type"] != "user" {
		t.Errorf("claims 不对: %v", claims)
	}
	if claims["aud"] != "https://api.box.com/oauth2/token" {
		t.Errorf("aud 不对: %v", claims["aud"])
	}
	if jti, _ := claims["jti"].(string); len(jti) != 32 {
		t.Errorf("jti 应为 32 位十六进制串: %v", claims["jti"])
	}
	exp := time.Unix(int64(claims["exp"].(float64)), 0)
	if d := exp.Sub(before); d < 40*time.Second || d > 60*time.Second {
		t.Errorf("exp 应为当前时间 + 45 秒左右，实际 +%v", d)
	}
}

func TestEnterpriseSubjectClaims(t *testing.T) {
	srv := newTokenServer(t, nil)
	ts := newSource(t, srv, Subject{Type: SubjectEnterprise})
	if _, err := ts.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, claims := decodeJWT(t, srv.lastJWT.Load().(string))
	if claims["sub"] != "265422673" || claims["box_sub_type"] != "enterprise" {
		t.Errorf("服务账号模式的 claims 不对: %v", claims)
	}
}

func TestTokenIsCachedAndRefreshedBeforeExpiry(t *testing.T) {
	srv := newTokenServer(t, nil)
	ts := newSource(t, srv, Subject{Type: SubjectUser, ID: "1"})
	clock := time.Now()
	ts.now = func() time.Time { return clock }

	for i := 0; i < 3; i++ {
		if tok, _ := ts.Token(context.Background()); tok != "tok-1" {
			t.Fatalf("应使用缓存的令牌，实际 %q", tok)
		}
	}
	if srv.calls.Load() != 1 {
		t.Fatalf("缓存有效期内只应请求一次，实际 %d", srv.calls.Load())
	}

	clock = clock.Add(3600*time.Second - 61*time.Second) // 剩余 61 秒：仍用缓存
	if tok, _ := ts.Token(context.Background()); tok != "tok-1" {
		t.Fatalf("剩余 61 秒时应仍用缓存，实际 %q", tok)
	}
	clock = clock.Add(2 * time.Second) // 剩余 59 秒：提前刷新
	if tok, _ := ts.Token(context.Background()); tok != "tok-2" {
		t.Fatalf("剩余不足 60 秒时应刷新，实际 %q", tok)
	}
}

func TestConcurrentRefreshIsMerged(t *testing.T) {
	release := make(chan struct{})
	srv := newTokenServer(t, func(n int32, w http.ResponseWriter, r *http.Request) {
		<-release
		fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":3600}`, n)
	})
	ts := newSource(t, srv, Subject{Type: SubjectUser, ID: "1"})

	var wg sync.WaitGroup
	results := make([]string, 20)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = ts.Token(context.Background())
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	if srv.calls.Load() != 1 {
		t.Fatalf("并发刷新应合并为一次请求，实际 %d", srv.calls.Load())
	}
	for _, r := range results {
		if r != "tok-1" {
			t.Fatalf("所有等待者应拿到同一个令牌: %v", results)
		}
	}
}

func TestCallerCancelDoesNotBreakOthers(t *testing.T) {
	release := make(chan struct{})
	srv := newTokenServer(t, func(n int32, w http.ResponseWriter, r *http.Request) {
		<-release
		fmt.Fprint(w, `{"access_token":"tok-1","expires_in":3600}`)
	})
	ts := newSource(t, srv, Subject{Type: SubjectUser, ID: "1"})

	ctx, cancel := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() { _, err := ts.Token(ctx); firstErr <- err }()
	second := make(chan string, 1)
	time.Sleep(50 * time.Millisecond)
	go func() { tok, _ := ts.Token(context.Background()); second <- tok }()
	time.Sleep(50 * time.Millisecond)

	cancel() // 第一个调用者取消
	if err := <-firstErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("被取消的调用者应得到 context.Canceled，实际 %v", err)
	}
	close(release)
	if tok := <-second; tok != "tok-1" {
		t.Fatalf("其他等待者不应受影响，实际 %q", tok)
	}
}

func TestInvalidate(t *testing.T) {
	srv := newTokenServer(t, nil)
	ts := newSource(t, srv, Subject{Type: SubjectUser, ID: "1"})
	tok1, _ := ts.Token(context.Background())

	ts.Invalidate("some-other-token") // 不是当前令牌：不应清除
	if tok, _ := ts.Token(context.Background()); tok != tok1 || srv.calls.Load() != 1 {
		t.Fatal("作废别的令牌不应影响当前缓存")
	}
	ts.Invalidate(tok1)
	if tok, _ := ts.Token(context.Background()); tok != "tok-2" {
		t.Fatalf("作废后应重新获取，实际 %q", tok)
	}
}

func TestClockSkewRetry(t *testing.T) {
	// 服务器时间比本机快 10 分钟：第一次请求的 exp 在服务器看来已过期
	serverAhead := 10 * time.Minute
	var exps []time.Time
	var srv *tokenServer
	srv = newTokenServer(t, func(n int32, w http.ResponseWriter, r *http.Request) {
		_, claims := decodeJWT(t, r.PostForm.Get("assertion"))
		exp := time.Unix(int64(claims["exp"].(float64)), 0)
		exps = append(exps, exp)
		serverNow := time.Now().Add(serverAhead)
		w.Header().Set("Date", serverNow.UTC().Format(http.TimeFormat))
		if exp.Before(serverNow) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"Please check the 'exp' claim."}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"tok-ok","expires_in":3600}`)
	})
	ts := newSource(t, srv, Subject{Type: SubjectUser, ID: "1"})
	tok, err := ts.Token(context.Background())
	if err != nil || tok != "tok-ok" {
		t.Fatalf("修正时钟偏差后应成功: %q, %v", tok, err)
	}
	if srv.calls.Load() != 2 {
		t.Fatalf("应恰好重试一次，实际请求 %d 次", srv.calls.Load())
	}
	if d := exps[1].Sub(exps[0]); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("第二次的 exp 应按服务器时间修正约 10 分钟，实际 %v", d)
	}
}

func TestTokenErrorIsReportedWithoutEndlessRetry(t *testing.T) {
	srv := newTokenServer(t, func(n int32, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant","error_description":"Please check the 'sub' claim."}`)
	})
	ts := newSource(t, srv, Subject{Type: SubjectUser, ID: "999"})
	_, err := ts.Token(context.Background())
	var te *TokenError
	if !errors.As(err, &te) {
		t.Fatalf("应返回 *TokenError，实际 %T %v", err, err)
	}
	if te.Status != 400 || te.Code != "invalid_grant" || !strings.Contains(te.Description, "sub") {
		t.Fatalf("错误内容不对: %+v", te)
	}
	if srv.calls.Load() != 1 {
		t.Fatalf("与时钟无关的错误不应重试，实际请求 %d 次", srv.calls.Load())
	}
	// 失败不应被缓存：下次调用重新请求
	ts.Token(context.Background())
	if srv.calls.Load() != 2 {
		t.Fatalf("失败后再次调用应重新请求，实际 %d 次", srv.calls.Load())
	}
}
