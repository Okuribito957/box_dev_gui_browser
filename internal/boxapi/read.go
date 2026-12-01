package boxapi

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// ListPageSize 是列目录每页条数（接口上限）。
	ListPageSize = 1000
	// SearchPageSize 是搜索每页条数（接口上限）。
	SearchPageSize = 200

	userFields   = "id,name,login,space_amount,space_used,max_upload_size"
	listFields   = "type,id,name,size,modified_at,etag"
	searchFields = "type,id,name,size,modified_at,etag,path_collection"
	fileFields   = "type,id,name,extension,size,description,path_collection,parent," +
		"created_at,modified_at,content_created_at,content_modified_at," +
		"created_by,modified_by,owned_by,sha1,version_number,file_version,etag,lock,shared_link"
	folderFields = "type,id,name,size,description,path_collection,parent," +
		"created_at,modified_at,content_created_at,content_modified_at," +
		"created_by,modified_by,owned_by,etag,shared_link"
	webLinkFields = "type,id,name,url,description,path_collection,parent," +
		"created_at,modified_at,created_by,modified_by,owned_by,etag,shared_link"

	downloadBufSize = 256 << 10 // 固定 256 KB 缓冲区，内存占用与文件大小无关
)

// Me 返回当前身份的信息，同时用于验证连接。
func (c *Client) Me(ctx context.Context) (*User, error) {
	var raw struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		Login         string `json:"login"`
		SpaceAmount   apiInt `json:"space_amount"`
		SpaceUsed     apiInt `json:"space_used"`
		MaxUploadSize apiInt `json:"max_upload_size"`
	}
	if err := c.call(ctx, "/users/me", url.Values{"fields": {userFields}}, decodeJSON(&raw)); err != nil {
		return nil, err
	}
	return &User{
		ID: raw.ID, Name: raw.Name, Login: raw.Login,
		SpaceAmount: int64(raw.SpaceAmount), SpaceUsed: int64(raw.SpaceUsed), MaxUploadSize: int64(raw.MaxUploadSize),
	}, nil
}

// ListFolder 用 marker 分页列出文件夹的一页内容。
// marker 为空表示第一页；返回的 next 为空表示已到最后一页。
func (c *Client) ListFolder(ctx context.Context, folderID, marker string) (items []Item, next string, err error) {
	q := url.Values{
		"usemarker": {"true"},
		"limit":     {strconv.Itoa(ListPageSize)},
		"fields":    {listFields},
	}
	if marker != "" {
		q.Set("marker", marker)
	}
	var page struct {
		Entries    []rawItem `json:"entries"`
		NextMarker string    `json:"next_marker"`
	}
	if err := c.call(ctx, "/folders/"+url.PathEscape(folderID)+"/items", q, decodeJSON(&page)); err != nil {
		return nil, "", err
	}
	items = make([]Item, len(page.Entries))
	for i := range page.Entries {
		items[i] = page.Entries[i].item()
	}
	return items, page.NextMarker, nil
}

// FileInfo 返回文件的详细信息。
func (c *Client) FileInfo(ctx context.Context, id string) (*Detail, error) {
	return c.info(ctx, "/files/", id, fileFields)
}

// FolderInfo 返回文件夹的详细信息。
func (c *Client) FolderInfo(ctx context.Context, id string) (*Detail, error) {
	return c.info(ctx, "/folders/", id, folderFields)
}

// WebLinkInfo 返回 Web 链接（Box 书签）的详细信息。
func (c *Client) WebLinkInfo(ctx context.Context, id string) (*Detail, error) {
	return c.info(ctx, "/web_links/", id, webLinkFields)
}

// Info 按类型返回详细信息。
func (c *Client) Info(ctx context.Context, kind Kind, id string) (*Detail, error) {
	switch kind {
	case KindFolder:
		return c.FolderInfo(ctx, id)
	case KindWebLink:
		return c.WebLinkInfo(ctx, id)
	default:
		return c.FileInfo(ctx, id)
	}
}

func (c *Client) info(ctx context.Context, prefix, id, fields string) (*Detail, error) {
	var raw rawDetail
	if err := c.call(ctx, prefix+url.PathEscape(id), url.Values{"fields": {fields}}, decodeJSON(&raw)); err != nil {
		return nil, err
	}
	return raw.detail(), nil
}

// FileChecksum 返回文件的大小和 SHA-1，下载前用来准备校验。
func (c *Client) FileChecksum(ctx context.Context, id string) (size int64, sha1 string, err error) {
	var raw struct {
		Size apiInt `json:"size"`
		SHA1 string `json:"sha1"`
	}
	if err := c.call(ctx, "/files/"+url.PathEscape(id), url.Values{"fields": {"size,sha1"}}, decodeJSON(&raw)); err != nil {
		return 0, "", err
	}
	return int64(raw.Size), raw.SHA1, nil
}

// Search 执行一页 Box 搜索。注意 Box 的搜索索引有延迟，刚上传的文件可能搜不到。
func (c *Client) Search(ctx context.Context, sq SearchQuery) (*SearchPage, error) {
	limit := sq.Limit
	if limit <= 0 || limit > SearchPageSize {
		limit = SearchPageSize
	}
	q := url.Values{
		"query":  {sq.Query},
		"limit":  {strconv.Itoa(limit)},
		"offset": {strconv.Itoa(sq.Offset)},
		"fields": {searchFields},
	}
	if sq.IncludeContent {
		q.Set("content_types", "name,description,file_content")
	} else {
		q.Set("content_types", "name")
	}
	if sq.AncestorFolderID != "" && sq.AncestorFolderID != "0" {
		q.Set("ancestor_folder_ids", sq.AncestorFolderID)
	}
	if sq.Type != "" {
		q.Set("type", sq.Type)
	}
	if len(sq.Extensions) > 0 {
		q.Set("file_extensions", strings.Join(sq.Extensions, ","))
	}
	var page struct {
		TotalCount int       `json:"total_count"`
		Offset     int       `json:"offset"`
		Limit      int       `json:"limit"`
		Entries    []rawItem `json:"entries"`
	}
	if err := c.call(ctx, "/search", q, decodeJSON(&page)); err != nil {
		return nil, err
	}
	out := &SearchPage{Total: page.TotalCount, Offset: page.Offset, Limit: page.Limit, Hits: make([]SearchHit, len(page.Entries))}
	if out.Limit <= 0 {
		out.Limit = limit
	}
	for i := range page.Entries {
		out.Hits[i] = SearchHit{Item: page.Entries[i].item(), Path: page.Entries[i].Path.entries()}
	}
	return out, nil
}

var downloadBufPool = sync.Pool{New: func() any { b := make([]byte, downloadBufSize); return &b }}

// Download 把文件内容流式写入 w。onProgress 每写入一块调用一次，参数是这一块的字节数。
//
// Box 对 /content 返回 302 跳转到 dl.boxcloud.com 的预签名地址，http.Client 自动跟随；
// 跨域跳转时 Go 会去掉 Authorization 头，令牌不会泄露给下载域名。
// 本方法没有总超时（大文件可能传很久），只受 ctx 和 Transport 层的超时约束。
func (c *Client) Download(ctx context.Context, fileID string, w io.Writer, onProgress func(n int64)) error {
	rawURL := c.baseURL + "/files/" + url.PathEscape(fileID) + "/content"
	authRetried := false
	notReady := 0
	for {
		resp, tok, err := c.send(ctx, http.MethodGet, rawURL, nil, nil)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		switch {
		case resp.StatusCode == http.StatusOK:
			err := copyBody(ctx, w, resp.Body, onProgress)
			resp.Body.Close()
			return err

		case resp.StatusCode == http.StatusAccepted:
			// 文件尚未就绪：按 Retry-After 等待
			apiErr := readAPIError(resp)
			notReady++
			if notReady > maxNotReady {
				return ErrNotReady
			}
			wait := apiErr.RetryAfter
			if wait <= 0 {
				wait = 2 * time.Second
			}
			if wait > 30*time.Second {
				wait = 30 * time.Second
			}
			c.logf("文件 %s 尚未就绪（202），%v 后重试", fileID, wait)
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}

		case resp.StatusCode == http.StatusUnauthorized && !authRetried:
			readAPIError(resp)
			authRetried = true
			c.tokens.Invalidate(tok)

		default:
			return readAPIError(resp)
		}
	}
}

func copyBody(ctx context.Context, w io.Writer, r io.Reader, onProgress func(n int64)) error {
	bufp := downloadBufPool.Get().(*[]byte)
	defer downloadBufPool.Put(bufp)
	buf := *bufp
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if onProgress != nil {
				onProgress(int64(n))
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return rerr
		}
	}
}
