package boxapi

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"boxbrowser/internal/boxauth"
)

// fakeTokens 是可控的令牌源。
type fakeTokens struct {
	mu          sync.Mutex
	n           int
	invalidated []string
	err         error
}

func (f *fakeTokens) Token(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	return fmt.Sprintf("tok-%d", f.n), nil
}

func (f *fakeTokens) Invalidate(tok string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidated = append(f.invalidated, tok)
	f.n++
}

// newTestClient 返回指向模拟服务器的客户端；sleeps 记录每次重试等待的时长（不真的等待）。
func newTestClient(t *testing.T, h http.Handler) (c *Client, tokens *fakeTokens, sleeps *[]time.Duration) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tokens = &fakeTokens{}
	c = New(srv.Client(), tokens)
	c.baseURL = srv.URL
	var mu sync.Mutex
	var recorded []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		recorded = append(recorded, d)
		mu.Unlock()
		return ctx.Err()
	}
	return c, tokens, &recorded
}

func TestMe(t *testing.T) {
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/me" || r.Header.Get("Authorization") != "Bearer tok-0" {
			t.Errorf("请求不对: %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		if got := r.URL.Query().Get("fields"); got != userFields {
			t.Errorf("fields 不对: %q", got)
		}
		fmt.Fprint(w, `{"type":"user","id":"45536769001","name":"AppUserTestSSR","login":"a@boxdevedition.com","space_amount":1073741824,"space_used":1.5E8,"max_upload_size":5368709120}`)
	}))
	u, err := c.Me(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != "45536769001" || u.Name != "AppUserTestSSR" || u.SpaceAmount != 1<<30 || u.SpaceUsed != 150000000 {
		t.Fatalf("解析结果不对: %+v", u)
	}
}

func TestListFolderPaging(t *testing.T) {
	var queries []string
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/folders/123/items" {
			t.Errorf("路径不对: %s", r.URL.Path)
		}
		q := r.URL.Query()
		queries = append(queries, q.Get("marker"))
		if q.Get("usemarker") != "true" || q.Get("limit") != "1000" || q.Get("fields") != "type,id,name,size,modified_at,etag" {
			t.Errorf("查询参数不对: %s", r.URL.RawQuery)
		}
		switch q.Get("marker") {
		case "":
			fmt.Fprint(w, `{"entries":[
				{"type":"folder","id":"1","name":"dev","etag":"0","size":1.2E10,"modified_at":null},
				{"type":"file","id":"2","name":"a.zip","etag":"3","size":1258291,"modified_at":"2026-11-26T10:00:00-08:00"}
			],"limit":1000,"next_marker":"m2"}`)
		case "m2":
			fmt.Fprint(w, `{"entries":[{"type":"web_link","id":"3","name":"书签","etag":"1","modified_at":"2026-11-25T09:00:00+09:00"}],"limit":1000,"next_marker":""}`)
		}
	}))

	items, next, err := c.ListFolder(context.Background(), "123", "")
	if err != nil || next != "m2" || len(items) != 2 {
		t.Fatalf("第一页不对: %v next=%q err=%v", items, next, err)
	}
	if items[0].Kind != KindFolder || items[0].Size != 12000000000 || items[0].ModifiedAt != 0 {
		t.Errorf("文件夹条目不对（应容忍科学计数法和 null 时间）: %+v", items[0])
	}
	want := time.Date(2026, 11, 26, 18, 0, 0, 0, time.UTC).Unix()
	if items[1].Kind != KindFile || items[1].ETag != "3" || items[1].Size != 1258291 || items[1].ModifiedAt != want {
		t.Errorf("文件条目不对: %+v", items[1])
	}

	items, next, err = c.ListFolder(context.Background(), "123", next)
	if err != nil || next != "" || len(items) != 1 || items[0].Kind != KindWebLink || items[0].Name != "书签" {
		t.Fatalf("第二页不对: %v next=%q err=%v", items, next, err)
	}
	if len(queries) != 2 || queries[1] != "m2" {
		t.Fatalf("第二页应带上 marker: %v", queries)
	}
}

func TestUnauthorizedRefreshesTokenOnce(t *testing.T) {
	var auths []string
	c, tokens, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") == "Bearer tok-0" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"id":"1","name":"n"}`)
	}))
	if _, err := c.Me(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(auths) != 2 || auths[1] != "Bearer tok-1" {
		t.Fatalf("应作废旧令牌并用新令牌重试: %v", auths)
	}
	if len(tokens.invalidated) != 1 || tokens.invalidated[0] != "tok-0" {
		t.Fatalf("应作废 tok-0: %v", tokens.invalidated)
	}
}

func TestUnauthorizedTwiceGivesUp(t *testing.T) {
	var calls atomic.Int32
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	_, err := c.Me(context.Background())
	if StatusOf(err) != 401 || calls.Load() != 2 {
		t.Fatalf("401 只应重试一次: err=%v calls=%d", err, calls.Load())
	}
}

func TestRateLimitRetry(t *testing.T) {
	var calls atomic.Int32
	c, _, sleeps := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{"id":"1"}`)
	}))
	if _, err := c.Me(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || len(*sleeps) != 2 || (*sleeps)[0] != 7*time.Second {
		t.Fatalf("应按 Retry-After 等待后重试: calls=%d sleeps=%v", calls.Load(), *sleeps)
	}
}

func TestRateLimitGivesUpAfterFive(t *testing.T) {
	var calls atomic.Int32
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	_, err := c.Me(context.Background())
	if StatusOf(err) != 429 || calls.Load() != 6 {
		t.Fatalf("429 最多重试 5 次: err=%v calls=%d", err, calls.Load())
	}
}

func TestServerErrorBackoff(t *testing.T) {
	var calls atomic.Int32
	c, _, sleeps := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	_, err := c.Me(context.Background())
	if StatusOf(err) != 502 || calls.Load() != 4 {
		t.Fatalf("5xx 应重试 3 次后放弃: err=%v calls=%d", err, calls.Load())
	}
	want := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}
	if fmt.Sprint(*sleeps) != fmt.Sprint(want) {
		t.Fatalf("应指数退避 %v，实际 %v", want, *sleeps)
	}
}

func TestErrorMapping(t *testing.T) {
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/files/404"):
			w.WriteHeader(404)
			fmt.Fprint(w, `{"type":"error","status":404,"code":"not_found","message":"Not Found","request_id":"req123"}`)
		case strings.Contains(r.URL.Path, "/files/403"):
			w.WriteHeader(403)
			fmt.Fprint(w, `{"type":"error","status":403,"code":"access_denied_insufficient_permissions","message":"Access denied","request_id":"req456"}`)
		default:
			w.WriteHeader(400)
			fmt.Fprint(w, `<html>not json</html>`)
		}
	}))
	_, err := c.FileInfo(context.Background(), "404")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 404 || ae.Code != "not_found" || ae.RequestID != "req123" || !IsNotFound(err) {
		t.Errorf("404 映射不对: %+v", err)
	}
	if Retryable(err) {
		t.Error("404 不应重试")
	}
	_, err = c.FileInfo(context.Background(), "403")
	if StatusOf(err) != 403 || !strings.Contains(err.Error(), "access_denied") {
		t.Errorf("403 映射不对: %v", err)
	}
	_, err = c.FileInfo(context.Background(), "400")
	if !errors.As(err, &ae) || ae.Status != 400 || ae.Message != "Bad Request" {
		t.Errorf("非 JSON 的错误体应退回到状态文本: %+v", err)
	}
}

func TestTokenErrorIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	c, tokens, sleeps := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	tokens.err = &boxauth.TokenError{Status: 400, Code: "invalid_grant", Description: "Please check the 'sub' claim."}
	_, err := c.Me(context.Background())
	var te *boxauth.TokenError
	if !errors.As(err, &te) || calls.Load() != 0 || len(*sleeps) != 0 {
		t.Fatalf("令牌错误应直接返回、不重试: err=%v calls=%d sleeps=%v", err, calls.Load(), *sleeps)
	}
}

func TestContextCancelStopsCall(t *testing.T) {
	started := make(chan struct{})
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	_, err := c.Me(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应返回 context.Canceled，实际 %v", err)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	var cur, peak atomic.Int32
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		cur.Add(-1)
		fmt.Fprint(w, `{"id":"1"}`)
	}))
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); c.Me(context.Background()) }()
	}
	wg.Wait()
	if p := peak.Load(); p > maxConcurrent || p < 2 {
		t.Fatalf("并发峰值应不超过 %d，实际 %d", maxConcurrent, p)
	}
}

func TestFileInfoDetail(t *testing.T) {
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/files/23523" || r.URL.Query().Get("fields") != fileFields {
			t.Errorf("请求不对: %s ? %s", r.URL.Path, r.URL.RawQuery)
		}
		fmt.Fprint(w, `{
			"type":"file","id":"23523","etag":"5","name":"a.zip","extension":"zip","size":1258291,
			"description":"说明","sha1":"ab12cd","version_number":"6","file_version":{"type":"file_version","id":"777"},
			"path_collection":{"total_count":3,"entries":[{"type":"folder","id":"0","name":"All Files"},{"type":"folder","id":"10","name":"dev"},{"type":"folder","id":"11","name":"data"}]},
			"parent":{"type":"folder","id":"11","name":"data"},
			"created_at":"2026-11-20T01:02:03Z","modified_at":"2026-11-26T04:05:06Z",
			"content_created_at":"2026-11-19T00:00:00Z","content_modified_at":null,
			"created_by":{"type":"user","id":"1","name":"张三","login":"z@example.com"},
			"modified_by":{"type":"user","id":"","name":"","login":""},
			"owned_by":{"type":"user","id":"2","name":"Owner","login":"o@example.com"},
			"lock":{"type":"lock","id":"9","created_by":{"id":"1","name":"张三","login":"z@example.com"},"created_at":"2026-11-26T00:00:00Z","expires_at":null,"is_download_prevented":true},
			"shared_link":{"url":"https://app.box.com/s/xyz","access":"company","effective_access":"company","unshared_at":"2027-01-01T00:00:00Z","is_password_enabled":true,"download_count":3}
		}`)
	}))
	d, err := c.FileInfo(context.Background(), "23523")
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != KindFile || d.Name != "a.zip" || d.Size != 1258291 || d.SHA1 != "ab12cd" || d.VersionNumber != "6" || d.FileVersionID != "777" || d.ETag != "5" {
		t.Errorf("基本字段不对: %+v", d)
	}
	if len(d.Path) != 3 || d.Path[2].Name != "data" || d.ParentID != "11" {
		t.Errorf("路径不对: %+v parent=%s", d.Path, d.ParentID)
	}
	if d.CreatedBy == nil || d.CreatedBy.Name != "张三" || d.ModifiedBy != nil || d.OwnedBy.Login != "o@example.com" {
		t.Errorf("人员不对（空的 modified_by 应为 nil）: %+v %+v", d.CreatedBy, d.ModifiedBy)
	}
	if d.ContentModifiedAt.IsZero() == false || d.CreatedAt.Year() != 2026 {
		t.Errorf("时间不对: %v %v", d.CreatedAt, d.ContentModifiedAt)
	}
	if d.Lock == nil || !d.Lock.IsDownloadPrevented || d.Lock.By.Name != "张三" || !d.Lock.ExpiresAt.IsZero() {
		t.Errorf("锁定信息不对: %+v", d.Lock)
	}
	if d.SharedLink == nil || d.SharedLink.URL != "https://app.box.com/s/xyz" || d.SharedLink.Access != "company" || d.SharedLink.UnsharedAt.Year() != 2027 {
		t.Errorf("共享链接不对: %+v", d.SharedLink)
	}
	if it := d.Item(); it.ID != "23523" || it.Kind != KindFile || it.ModifiedAt != d.ModifiedAt.Unix() {
		t.Errorf("Item() 不对: %+v", it)
	}
}

func TestInfoDispatchAndNullSharedLink(t *testing.T) {
	var paths []string
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		fmt.Fprint(w, `{"type":"folder","id":"0","name":"All Files","path_collection":{"total_count":0,"entries":[]},"parent":null,"shared_link":null,"lock":null}`)
	}))
	for _, k := range []Kind{KindFolder, KindFile, KindWebLink} {
		d, err := c.Info(context.Background(), k, "5")
		if err != nil {
			t.Fatal(err)
		}
		if d.SharedLink != nil || d.Lock != nil || d.ParentID != "" || len(d.Path) != 0 {
			t.Errorf("null 字段应解析为空: %+v", d)
		}
	}
	if fmt.Sprint(paths) != "[/folders/5 /files/5 /web_links/5]" {
		t.Fatalf("按类型分发的路径不对: %v", paths)
	}
}

func TestSearchParameters(t *testing.T) {
	var got map[string]string
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = map[string]string{}
		for k, v := range r.URL.Query() {
			got[k] = v[0]
		}
		fmt.Fprint(w, `{"total_count":450,"limit":200,"offset":200,"entries":[
			{"type":"file","id":"9","name":"报告.xlsx","etag":"1","size":30720,"modified_at":"2026-11-25T00:00:00Z",
			 "path_collection":{"total_count":2,"entries":[{"id":"0","name":"All Files"},{"id":"10","name":"dev"}]}}
		]}`)
	}))

	page, err := c.Search(context.Background(), SearchQuery{
		Query: "报告", AncestorFolderID: "10", Type: "file", Extensions: []string{"xlsx", "csv"}, Offset: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"query": "报告", "limit": "200", "offset": "200", "fields": searchFields,
		"content_types": "name", "ancestor_folder_ids": "10", "type": "file", "file_extensions": "xlsx,csv",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("查询参数不对:\n got  %v\n want %v", got, want)
	}
	if page.Total != 450 || page.Offset != 200 || len(page.Hits) != 1 || page.Hits[0].Name != "报告.xlsx" ||
		len(page.Hits[0].Path) != 2 || page.Hits[0].Path[1].Name != "dev" {
		t.Errorf("结果解析不对: %+v", page)
	}

	// 范围为“全部”（根文件夹）且包含文件内容
	if _, err := c.Search(context.Background(), SearchQuery{Query: "x", AncestorFolderID: "0", IncludeContent: true}); err != nil {
		t.Fatal(err)
	}
	if _, has := got["ancestor_folder_ids"]; has {
		t.Error("范围为根文件夹时不应传 ancestor_folder_ids")
	}
	if _, has := got["type"]; has {
		t.Error("未指定类型时不应传 type")
	}
	if got["content_types"] != "name,description,file_content" || got["offset"] != "0" {
		t.Errorf("包含文件内容时的参数不对: %v", got)
	}
}

// downloadServer 模拟 api.box.com 的 /content（302）和下载域名。
func downloadServer(t *testing.T, content []byte, first func(n int32, w http.ResponseWriter) bool) (*Client, *fakeTokens, *[]string) {
	var dlAuth []string
	var mu sync.Mutex
	dl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		dlAuth = append(dlAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		w.Write(content)
	}))
	t.Cleanup(dl.Close)
	// 让下载域名与 API 域名不同（localhost 与 127.0.0.1），以验证跨域跳转时不带 Authorization
	dlURL := strings.Replace(dl.URL, "127.0.0.1", "localhost", 1)

	var calls atomic.Int32
	c, tokens, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/files/55/content" {
			t.Errorf("路径不对: %s", r.URL.Path)
		}
		n := calls.Add(1)
		if first != nil && first(n, w) {
			return
		}
		http.Redirect(w, r, dlURL+"/d/1/presigned", http.StatusFound)
	}))
	return c, tokens, &dlAuth
}

func TestDownloadFollowsRedirectWithoutLeakingToken(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789abcdef"), 70000) // 1.12 MB，大于缓冲区
	c, _, dlAuth := downloadServer(t, content, nil)

	var buf bytes.Buffer
	var progress, chunks int64
	err := c.Download(context.Background(), "55", &buf, func(n int64) { progress += n; chunks++ })
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), content) {
		t.Fatalf("内容不一致：收到 %d 字节，应为 %d", buf.Len(), len(content))
	}
	if progress != int64(len(content)) || chunks < 2 {
		t.Fatalf("进度累计不对: %d 字节 / %d 块", progress, chunks)
	}
	if len(*dlAuth) != 1 || (*dlAuth)[0] != "" {
		t.Fatalf("跳转到下载域名时不应携带 Authorization: %q", *dlAuth)
	}
	sum := sha1.Sum(buf.Bytes())
	want := sha1.Sum(content)
	if hex.EncodeToString(sum[:]) != hex.EncodeToString(want[:]) {
		t.Fatal("SHA-1 不一致")
	}
}

func TestDownloadWaitsWhenNotReady(t *testing.T) {
	c, _, _ := downloadServer(t, []byte("data"), func(n int32, w http.ResponseWriter) bool {
		if n <= 2 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusAccepted)
			return true
		}
		return false
	})
	var sleeps []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error { sleeps = append(sleeps, d); return nil }
	var buf bytes.Buffer
	if err := c.Download(context.Background(), "55", &buf, nil); err != nil || buf.String() != "data" {
		t.Fatalf("202 后应等待并重试: %q, %v", buf.String(), err)
	}
	if len(sleeps) != 2 || sleeps[0] != 3*time.Second {
		t.Fatalf("应按 Retry-After 等待: %v", sleeps)
	}
}

func TestDownloadNotReadyGivesUp(t *testing.T) {
	c, _, _ := downloadServer(t, nil, func(n int32, w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusAccepted)
		return true
	})
	err := c.Download(context.Background(), "55", &bytes.Buffer{}, nil)
	if !errors.Is(err, ErrNotReady) || !Retryable(err) {
		t.Fatalf("应返回可重试的 ErrNotReady，实际 %v", err)
	}
}

func TestDownloadErrorsAndTokenRefresh(t *testing.T) {
	c, tokens, _ := downloadServer(t, []byte("ok"), func(n int32, w http.ResponseWriter) bool {
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		return false
	})
	var buf bytes.Buffer
	if err := c.Download(context.Background(), "55", &buf, nil); err != nil || buf.String() != "ok" {
		t.Fatalf("401 后应刷新令牌并重试: %q, %v", buf.String(), err)
	}
	if len(tokens.invalidated) != 1 {
		t.Fatalf("应作废一次令牌: %v", tokens.invalidated)
	}

	c, _, _ = downloadServer(t, nil, func(n int32, w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"code":"not_found","message":"Not Found"}`)
		return true
	})
	if err := c.Download(context.Background(), "55", &bytes.Buffer{}, nil); !IsNotFound(err) {
		t.Fatalf("应返回 404: %v", err)
	}
}

type failingWriter struct{ err error }

func (f failingWriter) Write(p []byte) (int, error) { return 0, f.err }

func TestDownloadWriteErrorAndCancel(t *testing.T) {
	c, _, _ := downloadServer(t, []byte("data"), nil)
	diskFull := errors.New("disk full")
	if err := c.Download(context.Background(), "55", failingWriter{diskFull}, nil); !errors.Is(err, diskFull) {
		t.Fatalf("写入失败应原样返回: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Download(ctx, "55", &bytes.Buffer{}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应返回 context.Canceled: %v", err)
	}
}

func TestFileChecksum(t *testing.T) {
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("fields") != "size,sha1" {
			t.Errorf("fields 不对: %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"type":"file","id":"1","etag":"0","size":42,"sha1":"da39a3ee"}`)
	}))
	size, sum, err := c.FileChecksum(context.Background(), "1")
	if err != nil || size != 42 || sum != "da39a3ee" {
		t.Fatalf("got %d %q %v", size, sum, err)
	}
}

func TestRetryable(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{&APIError{Status: 429}, true},
		{&APIError{Status: 503}, true},
		{&APIError{Status: 403}, false},
		{&APIError{Status: 404}, false},
		{context.Canceled, false},
		{errors.New("unexpected EOF"), true},
	}
	for _, c := range cases {
		if got := Retryable(c.err); got != c.want {
			t.Errorf("Retryable(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}
