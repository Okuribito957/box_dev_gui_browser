package boxapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// uploadSeen 是模拟服务器收到的一次上传请求。
type uploadSeen struct {
	path          string
	auth          string
	contentLength int64
	chunked       bool
	contentMD5    string
	partNames     []string // 各部分的顺序
	attributes    string
	fileName      string
	content       []byte
	bodyLen       int64 // 实际读到的请求体长度
}

// readUpload 解析 multipart 上传请求。
func readUpload(t *testing.T, r *http.Request) uploadSeen {
	t.Helper()
	seen := uploadSeen{
		path:          r.URL.Path,
		auth:          r.Header.Get("Authorization"),
		contentLength: r.ContentLength,
		chunked:       len(r.TransferEncoding) > 0,
		contentMD5:    r.Header.Get("Content-MD5"),
	}
	counter := &countingReader{r: r.Body}
	r.Body = io.NopCloser(counter)
	mr, err := r.MultipartReader()
	if err != nil {
		t.Errorf("不是合法的 multipart 请求: %v", err)
		return seen
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("读取 multipart 出错: %v", err)
			break
		}
		data, _ := io.ReadAll(part)
		seen.partNames = append(seen.partNames, part.FormName())
		switch part.FormName() {
		case "attributes":
			seen.attributes = string(data)
		case "file":
			seen.fileName, seen.content = part.FileName(), data
		}
	}
	seen.bodyLen = counter.n
	return seen
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

const uploadOK = `{"total_count":1,"entries":[{"type":"file","id":"900","name":"报告 a.txt","etag":"0","size":%d,"modified_at":"2026-11-30T10:00:00+09:00","sha1":"x"}]}`

func newUploadClient(t *testing.T, h http.Handler) (*Client, *fakeTokens) {
	t.Helper()
	c, tokens, _ := newTestClient(t, h)
	c.uploadURL = c.baseURL + "/upload"
	return c, tokens
}

func TestUploadSendsStreamedMultipartWithExactLength(t *testing.T) {
	content := bytes.Repeat([]byte("0123456789abcdef"), 40000) // 640 KB，比任何内部缓冲都大
	var seen uploadSeen
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("方法不对: %s", r.Method)
		}
		seen = readUpload(t, r)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, uploadOK, len(seen.content))
	}))

	var progress atomic.Int64
	modTime := time.Date(2026, 11, 29, 8, 30, 0, 0, time.FixedZone("JST", 9*3600))
	// 用不能 Seek 的 Reader：证明内容确实是流式读出的，而不是先整个读进内存
	item, err := c.Upload(context.Background(), "123", "报告 a.txt", io.MultiReader(bytes.NewReader(content)), int64(len(content)),
		UploadOptions{SHA1: "abc123", ContentModifiedAt: modTime}, func(n int64) { progress.Add(n) })
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "900" || item.Kind != KindFile || item.Size != int64(len(content)) {
		t.Errorf("返回的条目不对: %+v", item)
	}

	if seen.path != "/upload/files/content" || seen.auth != "Bearer tok-0" {
		t.Errorf("请求不对: path=%s auth=%q", seen.path, seen.auth)
	}
	// 精确的 Content-Length，不使用 chunked 编码（设计文档 §6.7）
	if seen.chunked || seen.contentLength <= 0 || seen.contentLength != seen.bodyLen {
		t.Errorf("应带精确的 Content-Length: chunked=%v header=%d 实际=%d", seen.chunked, seen.contentLength, seen.bodyLen)
	}
	// attributes 必须排在 file 之前
	if fmt.Sprint(seen.partNames) != "[attributes file]" {
		t.Errorf("multipart 各部分的顺序不对: %v", seen.partNames)
	}
	var attrs struct {
		Name   string `json:"name"`
		Parent struct {
			ID string `json:"id"`
		} `json:"parent"`
		ContentModifiedAt string `json:"content_modified_at"`
	}
	if err := json.Unmarshal([]byte(seen.attributes), &attrs); err != nil {
		t.Fatalf("attributes 不是合法 JSON: %q", seen.attributes)
	}
	if attrs.Name != "报告 a.txt" || attrs.Parent.ID != "123" || attrs.ContentModifiedAt != "2026-11-28T23:30:00Z" {
		t.Errorf("attributes 不对: %s", seen.attributes)
	}
	if seen.fileName != "报告 a.txt" || !bytes.Equal(seen.content, content) {
		t.Errorf("文件部分不对: name=%q len=%d", seen.fileName, len(seen.content))
	}
	if seen.contentMD5 != "abc123" {
		t.Errorf("Content-MD5 应带上 SHA-1: %q", seen.contentMD5)
	}
	if progress.Load() != int64(len(content)) {
		t.Errorf("进度合计应等于文件大小: %d", progress.Load())
	}
}

func TestUploadEmptyFile(t *testing.T) {
	var seen uploadSeen
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = readUpload(t, r)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, uploadOK, 0)
	}))
	if _, err := c.Upload(context.Background(), "1", "empty.txt", strings.NewReader(""), 0, UploadOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if len(seen.content) != 0 || seen.contentLength != seen.bodyLen || seen.chunked {
		t.Errorf("空文件也应带精确长度: %+v", seen)
	}
	if strings.Contains(seen.attributes, "content_modified_at") || seen.contentMD5 != "" {
		t.Errorf("没有给出的可选项不应发送: attrs=%s md5=%q", seen.attributes, seen.contentMD5)
	}
}

func TestUploadSendsOnlyDeclaredSize(t *testing.T) {
	// 文件在取大小之后又变长了：只发送声明的那么多字节
	var seen uploadSeen
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = readUpload(t, r)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, uploadOK, len(seen.content))
	}))
	if _, err := c.Upload(context.Background(), "1", "a.txt", strings.NewReader("hello world, and more"), 11, UploadOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if string(seen.content) != "hello world" {
		t.Errorf("应只发送前 11 字节: %q", seen.content)
	}
}

func TestUploadShorterThanDeclaredFails(t *testing.T) {
	// 文件比声明的短：请求体凑不够 Content-Length，Transport 报错，不会当作成功
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, uploadOK, 0)
	}))
	if _, err := c.Upload(context.Background(), "1", "a.txt", strings.NewReader("short"), 100, UploadOptions{}, nil); err == nil {
		t.Fatal("内容不足时应返回错误")
	}
}

func TestUploadVersion(t *testing.T) {
	var seen uploadSeen
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = readUpload(t, r)
		fmt.Fprintf(w, uploadOK, len(seen.content))
	}))
	modTime := time.Date(2026, 11, 30, 1, 2, 3, 0, time.UTC)
	item, err := c.UploadVersion(context.Background(), "555", "b.zip", strings.NewReader("v2"), 2, UploadOptions{ContentModifiedAt: modTime}, nil)
	if err != nil || item.ID != "900" {
		t.Fatalf("上传新版本失败: %+v %v", item, err)
	}
	if seen.path != "/upload/files/555/content" {
		t.Errorf("路径不对: %s", seen.path)
	}
	// 新版本不带 name / parent：不能顺带改名或移动
	if strings.Contains(seen.attributes, `"name"`) || strings.Contains(seen.attributes, `"parent"`) {
		t.Errorf("新版本的 attributes 不应包含 name / parent: %s", seen.attributes)
	}
	if !strings.Contains(seen.attributes, `"content_modified_at":"2026-11-30T01:02:03Z"`) || string(seen.content) != "v2" {
		t.Errorf("请求内容不对: attrs=%s content=%q", seen.attributes, seen.content)
	}
}

func TestUploadVersionWithoutAttributes(t *testing.T) {
	var seen uploadSeen
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = readUpload(t, r)
		fmt.Fprintf(w, uploadOK, len(seen.content))
	}))
	if _, err := c.UploadVersion(context.Background(), "555", "b.zip", strings.NewReader("v2"), 2, UploadOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seen.partNames) != "[file]" || seen.contentLength != seen.bodyLen {
		t.Errorf("没有属性时应只有 file 部分且长度精确: %v %d/%d", seen.partNames, seen.contentLength, seen.bodyLen)
	}
}

func TestUploadNameConflict(t *testing.T) {
	var calls atomic.Int32
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"type":"error","status":409,"code":"item_name_in_use","message":"Item with the same name already exists",
			"context_info":{"conflicts":{"type":"file","id":"777","name":"a.txt","etag":"4","sha1":"ABCDEF"}},"request_id":"r1"}`)
	}))
	_, err := c.Upload(context.Background(), "1", "a.txt", strings.NewReader("x"), 1, UploadOptions{}, nil)
	cf := ConflictOf(err)
	if StatusOf(err) != 409 || cf == nil || cf.ID != "777" || cf.Type != "file" || cf.SHA1 != "ABCDEF" || cf.ETag != "4" {
		t.Fatalf("应返回 409 并带上同名文件: err=%v conflict=%+v", err, cf)
	}
	if calls.Load() != 1 || Retryable(err) {
		t.Fatalf("重名不应重试: calls=%d", calls.Load())
	}
}

func TestUploadDoesNotRetryServerErrors(t *testing.T) {
	// 上传本身不重试（请求体是流，重试由传输队列负责：重新打开文件、从头再来）
	var calls atomic.Int32
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusBadGateway)
	}))
	_, err := c.Upload(context.Background(), "1", "a.txt", strings.NewReader("x"), 1, UploadOptions{}, nil)
	if StatusOf(err) != 502 || calls.Load() != 1 || !Retryable(err) {
		t.Fatalf("应原样返回 502 且只请求一次: err=%v calls=%d", err, calls.Load())
	}
}

func TestUploadRefreshesTokenAndResendsFromStart(t *testing.T) {
	content := bytes.Repeat([]byte("xyz"), 100000) // 300 KB
	var mu sync.Mutex
	var auths []string
	var got []byte
	c, tokens := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer tok-0" {
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		seen := readUpload(t, r)
		mu.Lock()
		got = seen.content
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, uploadOK, len(seen.content))
	}))

	var progress atomic.Int64
	var sawRollback atomic.Bool
	_, err := c.Upload(context.Background(), "1", "a.bin", bytes.NewReader(content), int64(len(content)), UploadOptions{}, func(n int64) {
		if n < 0 {
			sawRollback.Store(true)
		}
		progress.Add(n)
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(auths) != 2 || auths[1] != "Bearer tok-1" || len(tokens.invalidated) != 1 {
		t.Fatalf("应作废旧令牌并用新令牌重发一次: %v", auths)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("重发的内容应是完整的文件: 收到 %d 字节", len(got))
	}
	if !sawRollback.Load() || progress.Load() != int64(len(content)) {
		t.Fatalf("重发前应回退进度，最终合计等于文件大小: rollback=%v total=%d", sawRollback.Load(), progress.Load())
	}
}

func TestUploadUnauthorizedWithoutSeekableSourceFails(t *testing.T) {
	var calls atomic.Int32
	c, tokens := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	_, err := c.Upload(context.Background(), "1", "a.txt", io.MultiReader(strings.NewReader("x")), 1, UploadOptions{}, nil)
	if StatusOf(err) != 401 || calls.Load() != 1 {
		t.Fatalf("读取位置无法复位时不应重发: err=%v calls=%d", err, calls.Load())
	}
	if len(tokens.invalidated) != 1 {
		t.Fatal("仍应作废失效的令牌，让下一次尝试拿到新的")
	}
}

func TestUploadCanceled(t *testing.T) {
	release := make(chan struct{})
	c, _ := newUploadClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err := c.Upload(ctx, "1", "a.txt", strings.NewReader("x"), 1, UploadOptions{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消时应返回 context.Canceled: %v", err)
	}
}

func TestPreflight(t *testing.T) {
	var body string
	status := http.StatusOK
	reply := ""
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodOptions || r.URL.Path != "/files/content" {
			t.Errorf("请求不对: %s %s", r.Method, r.URL.Path)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type 不对: %q", ct)
		}
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.WriteHeader(status)
		fmt.Fprint(w, reply)
	}))

	// 可以上传
	reply = `{"upload_url":"https://upload.box.com/api/2.0/files/content","upload_token":null}`
	cf, err := c.Preflight(context.Background(), "123", `a "b".txt`, 1258291)
	if err != nil || cf != nil {
		t.Fatalf("预检通过时应返回 (nil, nil): %+v %v", cf, err)
	}
	var sent struct {
		Name   string `json:"name"`
		Parent struct {
			ID string `json:"id"`
		} `json:"parent"`
		Size int64 `json:"size"`
	}
	if json.Unmarshal([]byte(body), &sent) != nil || sent.Name != `a "b".txt` || sent.Parent.ID != "123" || sent.Size != 1258291 {
		t.Fatalf("预检的请求体不对: %s", body)
	}

	// 已有同名文件：返回它，供上传为新版本
	status = http.StatusConflict
	reply = `{"code":"item_name_in_use","status":409,"context_info":{"conflicts":{"type":"file","id":"777","name":"a.txt","etag":"2","sha1":"aa"}}}`
	cf, err = c.Preflight(context.Background(), "123", "a.txt", 10)
	if err != nil || cf == nil || cf.ID != "777" {
		t.Fatalf("重名时应返回同名文件: %+v %v", cf, err)
	}

	// 与文件夹重名：不能当作新版本，是错误
	reply = `{"code":"item_name_in_use","status":409,"context_info":{"conflicts":[{"type":"folder","id":"888","name":"a.txt"}]}}`
	cf, err = c.Preflight(context.Background(), "123", "a.txt", 10)
	if cf != nil || StatusOf(err) != 409 || ConflictOf(err) == nil || ConflictOf(err).Type != "folder" {
		t.Fatalf("与文件夹重名应返回错误: %+v %v", cf, err)
	}

	// 其他拒绝原因原样返回
	status = http.StatusForbidden
	reply = `{"code":"access_denied_insufficient_permissions","status":403,"message":"Access denied"}`
	if _, err = c.Preflight(context.Background(), "123", "a.txt", 10); StatusOf(err) != 403 {
		t.Fatalf("应返回 403: %v", err)
	}
}

func TestFolderItemCount(t *testing.T) {
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/folders/42/items" || q.Get("limit") != "1" || q.Get("offset") != "0" || q.Has("usemarker") {
			t.Errorf("请求不对: %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"total_count":35,"entries":[{"type":"file","id":"1"}],"offset":0,"limit":1}`)
	}))
	n, err := c.FolderItemCount(context.Background(), "42")
	if err != nil || n != 35 {
		t.Fatalf("子项数量不对: %d %v", n, err)
	}
}

func TestDeleteFileAndFolder(t *testing.T) {
	type seen struct{ method, path, query, ifMatch string }
	var got []seen
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("If-Match")})
		w.WriteHeader(http.StatusNoContent)
	}))
	if err := c.DeleteFile(context.Background(), "11", "3"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFolder(context.Background(), "22", "0"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFile(context.Background(), "33", ""); err != nil {
		t.Fatal(err)
	}
	want := []seen{
		{"DELETE", "/files/11", "", "3"},
		{"DELETE", "/folders/22", "recursive=true", "0"},
		{"DELETE", "/files/33", "", ""}, // 没有 etag 时不带 If-Match
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("删除请求不对:\n got %v\nwant %v", got, want)
	}
}

func TestDeletePreconditionFailedIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusPreconditionFailed)
		fmt.Fprint(w, `{"code":"precondition_failed","status":412}`)
	}))
	err := c.DeleteFile(context.Background(), "11", "3")
	if StatusOf(err) != 412 || calls.Load() != 1 {
		t.Fatalf("412 应原样返回且不重试: err=%v calls=%d", err, calls.Load())
	}
}

func TestDeleteNotFoundOnFirstAttemptIsAnError(t *testing.T) {
	c, _, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	if err := c.DeleteFile(context.Background(), "11", ""); !IsNotFound(err) {
		t.Fatalf("第一次就 404 说明对象本来就不在了，应如实报告: %v", err)
	}
}

func TestDeleteGoneAfterUncertainFailureCountsAsSuccess(t *testing.T) {
	// 第一次删除其实已生效，但响应是 502；重试时得到 404：对象已经不在了，就是成功
	var calls atomic.Int32
	c, _, sleeps := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	if err := c.DeleteFolder(context.Background(), "22", "0"); err != nil {
		t.Fatalf("不确定的失败之后重试得到 404 应视为成功: %v", err)
	}
	if calls.Load() != 2 || len(*sleeps) != 1 {
		t.Fatalf("应重试一次: calls=%d sleeps=%v", calls.Load(), *sleeps)
	}
}

func TestDeleteRetriesRateLimitAndUnauthorized(t *testing.T) {
	var calls atomic.Int32
	c, tokens, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusUnauthorized)
		case 2:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		case 3:
			// 被 401 / 429 拒绝的请求没有生效，所以这时的 404 不能当作成功
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	err := c.DeleteFile(context.Background(), "11", "")
	if !IsNotFound(err) || calls.Load() != 3 || len(tokens.invalidated) != 1 {
		t.Fatalf("401 / 429 之后的 404 应如实报告: err=%v calls=%d", err, calls.Load())
	}
}

func TestConflictParsing(t *testing.T) {
	if parseConflict(nil) != nil || parseConflict([]byte(`null`)) != nil || parseConflict([]byte(`[]`)) != nil || parseConflict([]byte(`{}`)) != nil {
		t.Fatal("没有冲突信息时应返回 nil")
	}
	if cf := parseConflict([]byte(` [{"type":"folder","id":"5","name":"x"}, {"id":"6"}]`)); cf == nil || cf.ID != "5" || cf.Type != "folder" {
		t.Fatalf("数组形式应取第一个: %+v", cf)
	}
	if ConflictOf(errors.New("x")) != nil || ConflictOf(&APIError{Status: 404, Conflict: &Conflict{ID: "1"}}) != nil {
		t.Fatal("只有 409 才算重名")
	}
}
