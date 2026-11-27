package app

import (
	"context"
	"strconv"
	"time"

	"boxbrowser/internal/boxapi"
)

// ---- 导航：文件夹 ----

// endNav 结束当前导航：递增代次并取消上一次未完成的请求，避免慢响应覆盖新界面。
func (a *App) endNav() {
	a.navGen++
	if a.navStop != nil {
		a.navStop()
		a.navStop = nil
	}
	a.search = nil
}

// OpenFolder 进入文件夹。force 为 true 时忽略缓存（F5）。
// fn 会被调用多次：先是已有内容（缓存命中时就是全部），之后每加载一页一次。
func (a *App) OpenFolder(id string, force bool, fn func(FolderSnapshot)) {
	mode := watchNormal
	if force {
		mode = watchForce
	}
	a.openFolder(id, mode, fn)
}

// ContinueFolder 越过自动加载上限，继续加载当前文件夹的后续条目。
func (a *App) ContinueFolder(id string, fn func(FolderSnapshot)) {
	a.openFolder(id, watchMore, fn)
}

func (a *App) openFolder(id string, mode watchMode, fn func(FolderSnapshot)) {
	a.endNav()
	if a.sess == nil {
		fn(FolderSnapshot{FolderID: id, Err: ErrNotConnected})
		return
	}
	gen := a.navGen
	// 注意：Watch 可能在返回前就同步调用回调，所以先登记代次再调用
	stop := a.sess.folders.Watch(id, mode, func(s FolderSnapshot) {
		if gen == a.navGen {
			fn(s)
		}
	})
	if gen == a.navGen { // 回调里没有触发新的导航
		a.navStop = stop
	} else {
		stop()
	}
}

// WatchFolder 订阅文件夹内容而不改变当前导航，供树节点展开时使用。
// 与 OpenFolder 对同一文件夹的请求会合并，不会重复发出。
func (a *App) WatchFolder(id string, fn func(FolderSnapshot)) (stop func()) {
	if a.sess == nil {
		fn(FolderSnapshot{FolderID: id, Err: ErrNotConnected})
		return func() {}
	}
	return a.sess.folders.Watch(id, watchNormal, fn)
}

// InvalidateFolder 使某个文件夹的缓存失效。
func (a *App) InvalidateFolder(id string) {
	if a.sess != nil {
		a.sess.folders.Invalidate(id)
	}
}

// ---- 导航：Box 搜索 ----

// SearchSnapshot 是搜索结果在某一时刻的状态。
type SearchSnapshot struct {
	Query   boxapi.SearchQuery
	Hits    []boxapi.SearchHit // 只读；只追加
	Total   int                // Box 报告的总命中数
	Loading bool
	More    bool // 还有下一页
	Err     error
}

type searchRun struct {
	gen     uint64
	ctx     context.Context
	query   boxapi.SearchQuery
	hits    []boxapi.SearchHit
	total   int
	loading bool
	more    bool
	fn      func(SearchSnapshot)
}

func (r *searchRun) snapshot(err error) SearchSnapshot {
	n := len(r.hits)
	return SearchSnapshot{Query: r.query, Hits: r.hits[:n:n], Total: r.total, Loading: r.loading, More: r.more, Err: err}
}

// Search 发起 Box 搜索并加载第一页。它是一次新的导航：之前的文件夹加载或搜索会被取消。
func (a *App) Search(q boxapi.SearchQuery, fn func(SearchSnapshot)) {
	a.endNav()
	if a.sess == nil {
		fn(SearchSnapshot{Query: q, Err: ErrNotConnected})
		return
	}
	ctx, cancel := context.WithCancel(a.sess.ctx)
	a.navStop = cancel
	q.Offset = 0
	a.search = &searchRun{gen: a.navGen, ctx: ctx, query: q, fn: fn}
	a.searchPage(a.search)
}

// SearchMore 加载下一页搜索结果（列表滚动到底时调用）。没有更多或正在加载时什么都不做。
func (a *App) SearchMore() {
	if r := a.search; r != nil && !r.loading && r.more {
		a.searchPage(r)
	}
}

func (a *App) searchPage(r *searchRun) {
	client := a.sess.Client
	q := r.query
	q.Offset = len(r.hits)
	r.loading = true
	r.fn(r.snapshot(nil))

	go func() {
		page, err := client.Search(r.ctx, q)
		a.post(func() {
			if r.gen != a.navGen {
				return
			}
			r.loading = false
			if err != nil {
				a.logf("搜索失败 query=%q: %v", q.Query, err)
				r.fn(r.snapshot(err))
				return
			}
			r.hits = append(r.hits, page.Hits...)
			r.total = page.Total
			r.more = len(page.Hits) > 0 && len(r.hits) < page.Total
			r.fn(r.snapshot(nil))
		})
	}()
}

// ---- ID 直达 ----

func (a *App) cancelLookup() {
	a.lookupGen++
	if a.lookupCancel != nil {
		a.lookupCancel()
		a.lookupCancel = nil
	}
}

// Lookup 按 ID 查找条目：先按文件 ID 查，404 再按文件夹 ID 查（对应 Java 侧的 printFilePathById）。
// 它不是导航：查找期间和查找失败后当前视图保持不变，由调用方在成功后决定如何定位。
func (a *App) Lookup(id string, fn func(*boxapi.Detail, error)) {
	a.cancelLookup()
	if a.sess == nil {
		fn(nil, ErrNotConnected)
		return
	}
	gen := a.lookupGen
	ctx, cancel := context.WithTimeout(a.sess.ctx, lookupTimeout)
	a.lookupCancel = cancel
	client := a.sess.Client

	go func() {
		d, err := client.FileInfo(ctx, id)
		if boxapi.IsNotFound(err) {
			d, err = client.FolderInfo(ctx, id)
		}
		if err == nil {
			a.details.Put(detailKey(d.Kind, d.ID, d.ETag), d, 1)
		}
		a.post(func() {
			if gen != a.lookupGen {
				return
			}
			cancel()
			a.lookupCancel = nil
			fn(d, err)
		})
	}()
}

// ---- 详细信息 ----

func detailKey(kind boxapi.Kind, id, etag string) string {
	return strconv.Itoa(int(kind)) + ":" + id + ":" + etag
}

// CancelDetail 取消尚未完成的详情请求（选中项变化或清空时调用）。
func (a *App) CancelDetail() {
	a.detailGen++
	if a.detailTimer != nil {
		a.detailTimer.Stop()
		a.detailTimer = nil
	}
	if a.detailCancel != nil {
		a.detailCancel()
		a.detailCancel = nil
	}
}

// Detail 请求条目的详细信息。结果按 id + etag 缓存，命中时在返回前同步回调；
// 否则延迟 200 ms 再发请求——方向键连续移动选中项时，中间经过的行不会各发一次请求。
// 返回值表示是否已同步给出结果。
func (a *App) Detail(kind boxapi.Kind, id, etag string, fn func(*boxapi.Detail, error)) (cached bool) {
	a.CancelDetail()
	if a.sess == nil {
		fn(nil, ErrNotConnected)
		return true
	}
	key := detailKey(kind, id, etag)
	if d, ok := a.details.Get(key); ok {
		fn(d, nil)
		return true
	}
	gen := a.detailGen
	ctx, cancel := context.WithCancel(a.sess.ctx)
	a.detailCancel = cancel
	client := a.sess.Client

	a.detailTimer = time.AfterFunc(detailDebounce, func() {
		d, err := client.Info(ctx, kind, id)
		if err == nil {
			a.details.Put(key, d, 1)
		}
		a.post(func() {
			if gen != a.detailGen {
				return
			}
			fn(d, err)
		})
	})
	return false
}
