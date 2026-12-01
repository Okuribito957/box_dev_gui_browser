package boxapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// 写接口（设计文档 §6.7、§6.8、§7）。
//
// 这些方法本身不检查写操作开关：能否发出由网络层决定——请求的 ctx 里必须带着
// 用例层在用户确认后签发的写许可（netx.WithWritePermit），否则在发出前就被白名单拒绝。
// 上传预检（OPTIONS）和子项计数（GET）是只读请求，不需要许可。

// deleteTimeout 是删除请求每次尝试的期限。递归删除大文件夹可能比普通调用慢得多。
const deleteTimeout = 2 * time.Minute

// ErrUploadSource 表示上传内容的读取位置无法复位（401 之后需要从头重发）。
var ErrUploadSource = errors.New("box api: upload source cannot be rewound")

// Preflight 在上传前检查能否把 name（size 字节）上传到文件夹 parentID：
//   - 可以上传：返回 (nil, nil)；
//   - 目标文件夹里已有同名文件：返回该文件（可改为上传新版本），err 为 nil；
//   - 其他情况（无权限、超出大小限制、名称不合法、与文件夹重名……）：返回错误。
func (c *Client) Preflight(ctx context.Context, parentID, name string, size int64) (*Conflict, error) {
	body, err := json.Marshal(struct {
		Name   string `json:"name"`
		Parent struct {
			ID string `json:"id"`
		} `json:"parent"`
		Size int64 `json:"size"`
	}{Name: name, Parent: struct {
		ID string `json:"id"`
	}{parentID}, Size: size})
	if err != nil {
		return nil, err
	}
	err = c.do(ctx, apiRequest{method: http.MethodOptions, url: c.baseURL + "/files/content", body: body}, nil)
	if cf := ConflictOf(err); cf != nil && (cf.Type == "file" || cf.Type == "") {
		return cf, nil
	}
	return nil, err
}

// FolderItemCount 返回文件夹的直接子项数量（删除确认对话框里显示）。
func (c *Client) FolderItemCount(ctx context.Context, folderID string) (int, error) {
	var page struct {
		TotalCount int `json:"total_count"`
	}
	// 不用 marker 分页：只有按 offset 分页的响应里才有 total_count
	q := url.Values{"limit": {"1"}, "offset": {"0"}, "fields": {"id"}}
	if err := c.call(ctx, "/folders/"+url.PathEscape(folderID)+"/items", q, decodeJSON(&page)); err != nil {
		return 0, err
	}
	return page.TotalCount, nil
}

// UploadOptions 是上传的可选参数。
type UploadOptions struct {
	// SHA1 是内容的十六进制 SHA-1。非空时放在 Content-MD5 头里，Box 收到的内容与它不符就拒绝，
	// 不会留下损坏的文件。
	SHA1 string
	// ContentModifiedAt 是本地文件的修改时间，记入 Box 的“内容修改时间”；零值表示不设置。
	ContentModifiedAt time.Time
}

// Upload 把 r 的前 size 字节作为新文件 name 上传到文件夹 parentID，返回新建的文件。
// 目标文件夹里已有同名文件时返回 409（*APIError，Conflict 字段是那个文件）。
//
// 内容流式发送并带精确的 Content-Length：不把文件读入内存，也不使用 chunked 编码
// （部分企业代理会拒绝）。onProgress 每读出一块调用一次，参数是这一块的字节数；
// 请求因令牌失效被重发时会先以负数回退已报告的进度。
// 本方法没有总超时，也不重试（重试由传输队列负责，每次重新打开文件）。
func (c *Client) Upload(ctx context.Context, parentID, name string, r io.Reader, size int64, opt UploadOptions, onProgress func(n int64)) (*Item, error) {
	attrs := map[string]any{
		"name":   name,
		"parent": map[string]string{"id": parentID},
	}
	return c.upload(ctx, c.uploadURL+"/files/content", attrs, name, r, size, opt, onProgress)
}

// UploadVersion 把 r 的前 size 字节上传为文件 fileID 的新版本（旧版本保留在版本历史里）。
// name 只用作 multipart 里的文件名，不会改动 Box 上的名称。
func (c *Client) UploadVersion(ctx context.Context, fileID, name string, r io.Reader, size int64, opt UploadOptions, onProgress func(n int64)) (*Item, error) {
	return c.upload(ctx, c.uploadURL+"/files/"+url.PathEscape(fileID)+"/content", map[string]any{}, name, r, size, opt, onProgress)
}

func (c *Client) upload(ctx context.Context, rawURL string, attrs map[string]any, filename string, r io.Reader, size int64, opt UploadOptions, onProgress func(n int64)) (*Item, error) {
	if !opt.ContentModifiedAt.IsZero() {
		attrs["content_modified_at"] = opt.ContentModifiedAt.UTC().Format(time.RFC3339)
	}
	var attrJSON []byte
	if len(attrs) > 0 {
		var err error
		if attrJSON, err = json.Marshal(attrs); err != nil {
			return nil, err
		}
	}
	head, tail, contentType, err := multipartEnvelope(attrJSON, filename)
	if err != nil {
		return nil, err
	}

	// 记住起始位置：令牌失效（401）时要从头重发一次
	seeker, _ := r.(io.Seeker)
	var start int64
	if seeker != nil {
		if start, err = seeker.Seek(0, io.SeekCurrent); err != nil {
			seeker = nil
		}
	}

	authRetried := false
	for {
		tok, err := c.tokens.Token(ctx)
		if err != nil {
			return nil, err
		}
		body := newUploadBody(head, io.LimitReader(r, size), tail, onProgress)
		// 本次尝试结束后不再报告进度：Transport 可能在 Do 返回之后还读了几下请求体
		defer body.detach()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, body)
		if err != nil {
			return nil, err
		}
		// 精确的长度：头 + 文件 + 尾。文件实际比 size 短时 Transport 会报错，不会发出残缺的请求体
		req.ContentLength = int64(len(head)) + size + int64(len(tail))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", contentType)
		if opt.SHA1 != "" {
			req.Header.Set("Content-MD5", opt.SHA1) // 头的名字叫 MD5，Box 要求的值是 SHA-1
		}

		resp, err := c.hc.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		if resp.StatusCode/100 == 2 {
			var out struct {
				Entries []rawItem `json:"entries"`
			}
			err := json.NewDecoder(resp.Body).Decode(&out)
			resp.Body.Close()
			if err != nil {
				return nil, fmt.Errorf("box api: cannot decode response: %w", err)
			}
			if len(out.Entries) == 0 {
				return nil, errors.New("box api: upload response has no entries")
			}
			it := out.Entries[0].item()
			return &it, nil
		}

		apiErr := readAPIError(resp)
		if apiErr.Status != http.StatusUnauthorized || authRetried {
			return nil, apiErr
		}
		// 令牌失效：作废缓存，把读取位置和进度复位后重发一次
		authRetried = true
		c.tokens.Invalidate(tok)
		if seeker == nil {
			return nil, apiErr
		}
		// Transport 可能在返回响应之后才放下请求体：等它关闭请求体之后才能挪动读取位置
		select {
		case <-body.closed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		sent := body.detach()
		if _, err := seeker.Seek(start, io.SeekStart); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUploadSource, err)
		}
		if onProgress != nil && sent > 0 {
			onProgress(-sent)
		}
		c.logf("令牌失效，重新获取后重新上传 %s", filename)
	}
}

// uploadBody 是上传请求体：multipart 头 + 文件内容 + multipart 尾。
// 它统计已读出的文件字节数并报告进度，并在被 Transport 关闭时发出信号。
type uploadBody struct {
	r          io.Reader
	onProgress func(n int64)
	sent       atomic.Int64
	detached   atomic.Bool
	closeOnce  sync.Once
	closed     chan struct{}
}

func newUploadBody(head []byte, content io.Reader, tail []byte, onProgress func(n int64)) *uploadBody {
	b := &uploadBody{onProgress: onProgress, closed: make(chan struct{})}
	b.r = io.MultiReader(bytes.NewReader(head), &progressReader{r: content, fn: b.report}, bytes.NewReader(tail))
	return b
}

func (b *uploadBody) report(n int64) {
	if b.detached.Load() {
		return
	}
	b.sent.Add(n)
	if b.onProgress != nil {
		b.onProgress(n)
	}
}

func (b *uploadBody) Read(p []byte) (int, error) {
	if b.detached.Load() {
		return 0, io.ErrClosedPipe
	}
	return b.r.Read(p)
}

func (b *uploadBody) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

// detach 让请求体停止读取和报告进度，返回已报告的文件字节数。
func (b *uploadBody) detach() int64 {
	b.detached.Store(true)
	return b.sent.Load()
}

// multipartEnvelope 生成 multipart/form-data 请求体里文件内容之前和之后的部分。
// attributes 部分必须排在 file 部分之前（Box 的要求）；attrs 为空时不写这一部分。
// 头尾都很小，放在内存里；文件内容夹在中间流式发送，所以总长度可以事先算出来。
func multipartEnvelope(attrs []byte, filename string) (head, tail []byte, contentType string, err error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if len(attrs) > 0 {
		part, err := w.CreateFormField("attributes")
		if err != nil {
			return nil, nil, "", err
		}
		if _, err := part.Write(attrs); err != nil {
			return nil, nil, "", err
		}
	}
	if _, err := w.CreateFormFile("file", filename); err != nil {
		return nil, nil, "", err
	}
	head = append([]byte(nil), buf.Bytes()...)
	// 与 multipart.Writer.Close 写出的结尾一致
	tail = []byte("\r\n--" + w.Boundary() + "--\r\n")
	return head, tail, w.FormDataContentType(), nil
}

// progressReader 在每次读出数据后报告字节数。
type progressReader struct {
	r  io.Reader
	fn func(n int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.fn(int64(n))
	}
	return n, err
}

// DeleteFile 把文件移入回收站。etag 非空时带 If-Match：文件在列表加载之后被改过则返回 412。
func (c *Client) DeleteFile(ctx context.Context, id, etag string) error {
	return c.remove(ctx, c.baseURL+"/files/"+url.PathEscape(id), etag)
}

// DeleteFolder 把文件夹连同其全部内容移入回收站。etag 的含义同 DeleteFile。
func (c *Client) DeleteFolder(ctx context.Context, id, etag string) error {
	return c.remove(ctx, c.baseURL+"/folders/"+url.PathEscape(id)+"?recursive=true", etag)
}

func (c *Client) remove(ctx context.Context, rawURL, etag string) error {
	r := apiRequest{method: http.MethodDelete, url: rawURL, timeout: deleteTimeout, goneOK: true}
	if etag != "" {
		r.header = map[string]string{"If-Match": etag}
	}
	return c.do(ctx, r, nil)
}
