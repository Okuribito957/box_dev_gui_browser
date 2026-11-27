package app

import (
	"context"
	"sync"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/cache"
)

const (
	// FolderTTL 内再次进入同一文件夹直接使用缓存，不发请求（F5 强制刷新）。
	FolderTTL = 60 * time.Second
	// FolderCacheItems 是文件夹列表缓存的总条目上限。
	FolderCacheItems = 50000
	// AutoLoadLimit 是单个文件夹自动加载的条目上限，超出后需用户点“继续加载”。
	AutoLoadLimit = 10000
)

// FolderSnapshot 是某个文件夹列表在某一时刻的状态。
type FolderSnapshot struct {
	FolderID string
	Items    []boxapi.Item // 只读，与缓存共享底层数组；条目只追加、不修改
	Loading  bool          // 后续页仍在加载
	Complete bool          // 已全部加载
	Capped   bool          // 达到自动加载上限而暂停，可“继续加载”
	Err      error         // 加载出错（Items 中是出错前已加载的部分）
}

type watchMode int

const (
	watchNormal watchMode = iota
	watchForce            // 忽略缓存重新加载（F5）
	watchMore             // 越过自动加载上限继续加载
)

// folderLister 是 folderStore 依赖的接口，由 *boxapi.Client 实现。
type folderLister interface {
	ListFolder(ctx context.Context, folderID, marker string) (items []boxapi.Item, next string, err error)
}

// listing 是一个文件夹已加载的内容。所有字段由 folderStore.mu 保护。
type listing struct {
	items    []boxapi.Item
	marker   string // 下一页的 marker
	complete bool
	capped   bool
}

// folderLoad 是一次进行中的加载。树（展开节点）和列表（进入文件夹）对同一个文件夹的请求
// 会挂到同一个 folderLoad 上，所以不会重复请求（设计文档 §6.2 “加载策略”）。
type folderLoad struct {
	l      *listing
	cancel context.CancelFunc
	subs   map[*folderSub]struct{}
	limit  int // 本轮加载到多少条为止
}

// folderSub 是一个订阅者。active 只在 UI 线程读写。
type folderSub struct {
	fn     func(FolderSnapshot)
	active bool
}

// folderStore 负责文件夹列表的加载、缓存和去重。每个会话一个实例。
type folderStore struct {
	ctx    context.Context // 会话级 context；切换连接时取消
	client folderLister
	post   func(func()) // 把回调投递到 UI 线程
	cache  *cache.Cache[*listing]

	mu    sync.Mutex
	loads map[string]*folderLoad
}

func newFolderStore(ctx context.Context, client folderLister, post func(func())) *folderStore {
	return &folderStore{
		ctx:    ctx,
		client: client,
		post:   post,
		cache:  cache.New[*listing](FolderCacheItems, FolderTTL),
		loads:  make(map[string]*folderLoad),
	}
}

func snapshotOf(id string, l *listing, loading bool, err error) FolderSnapshot {
	n := len(l.items)
	return FolderSnapshot{
		FolderID: id,
		Items:    l.items[:n:n], // 限制容量，防止使用方 append 时写到共享数组里
		Loading:  loading,
		Complete: l.complete,
		Capped:   l.capped,
		Err:      err,
	}
}

// Watch 订阅文件夹 id 的内容。必须在 UI 线程调用；fn 也总是在 UI 线程被调用：
//   - 缓存有效：在 Watch 返回前同步调用一次（所以已缓存文件夹的切换没有延迟）；
//   - 否则：先同步给出当前已有的部分（可能为空，Loading 为 true），之后每加载一页调用一次。
//
// 返回的 stop 用于取消订阅；一个加载的所有订阅者都取消后，请求会被中止。
func (s *folderStore) Watch(id string, mode watchMode, fn func(FolderSnapshot)) (stop func()) {
	sub := &folderSub{fn: fn, active: true}

	s.mu.Lock()
	ld := s.loads[id]
	if ld == nil {
		var l *listing
		if mode != watchForce {
			l, _ = s.cache.Get(id)
		}
		if l != nil && (l.complete || (l.capped && mode != watchMore)) {
			snap := snapshotOf(id, l, false, nil)
			s.mu.Unlock()
			fn(snap)
			return func() { sub.active = false }
		}
		if l == nil {
			l = &listing{}
		}
		// 到这里 l 要么是全新的，要么是上次被取消/出错而只加载了一部分，或是用户要求越过上限：
		// 从已有的 marker 接着加载，不重复请求前面的页。
		l.capped = false
		ctx, cancel := context.WithCancel(s.ctx)
		ld = &folderLoad{
			l:      l,
			cancel: cancel,
			subs:   make(map[*folderSub]struct{}),
			limit:  (len(l.items)/AutoLoadLimit + 1) * AutoLoadLimit,
		}
		s.loads[id] = ld
		go s.run(ctx, id, ld)
	}
	ld.subs[sub] = struct{}{}
	snap := snapshotOf(id, ld.l, true, nil)
	s.mu.Unlock()

	fn(snap)
	return func() {
		sub.active = false
		s.mu.Lock()
		if s.loads[id] == ld {
			delete(ld.subs, sub)
			if len(ld.subs) == 0 {
				// 没人关心了（例如用户已离开该文件夹）：中止请求。
				// 已加载的部分留在缓存里，下次从 marker 接着来。
				ld.cancel()
				delete(s.loads, id)
			}
		}
		s.mu.Unlock()
	}
}

// run 在工作协程中逐页加载，直到加载完、达到上限、出错或被取消。
func (s *folderStore) run(ctx context.Context, id string, ld *folderLoad) {
	defer ld.cancel()
	for {
		s.mu.Lock()
		marker := ld.l.marker
		s.mu.Unlock()

		items, next, err := s.client.ListFolder(ctx, id, marker)

		s.mu.Lock()
		if s.loads[id] != ld {
			// 等待响应期间已被取消：丢弃这一页。不能再碰 listing，
			// 因为可能已有新的加载在用同一个 listing 接着往下读。
			s.mu.Unlock()
			return
		}
		l := ld.l
		var snap FolderSnapshot
		if err != nil {
			delete(s.loads, id)
			snap = snapshotOf(id, l, false, err)
		} else {
			l.items = append(l.items, items...)
			l.marker = next
			l.complete = next == ""
			l.capped = !l.complete && len(l.items) >= ld.limit
			finished := l.complete || l.capped
			if finished {
				delete(s.loads, id)
			}
			s.cache.Put(id, l, len(l.items)+1)
			snap = snapshotOf(id, l, !finished, nil)
		}
		subs := make([]*folderSub, 0, len(ld.subs))
		for sub := range ld.subs {
			subs = append(subs, sub)
		}
		s.mu.Unlock()

		s.post(func() {
			for _, sub := range subs {
				if sub.active { // 投递期间可能已取消订阅：过期结果直接丢弃
					sub.fn(snap)
				}
			}
		})
		if !snap.Loading {
			return
		}
	}
}

// Invalidate 使某个文件夹的缓存失效（上传/删除后调用）。
func (s *folderStore) Invalidate(id string) {
	s.cache.Delete(id)
}
