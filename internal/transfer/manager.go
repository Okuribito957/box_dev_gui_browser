// Package transfer 实现传输任务队列（设计文档 §6.5、§6.7）：
// 独立的工作池、取消、重试和节流的进度通知。下载和上传在同一个队列里排队：
//   - 下载：流式写盘、.part 临时文件、SHA-1 校验；
//   - 上传：先算出本地文件的 SHA-1，再流式发送（由服务端核对）。
package transfer

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// State 是任务状态。
type State uint8

const (
	StateQueued State = iota
	StateRunning
	StateDone
	StateFailed
	StateCanceled
)

// Finished 判断任务是否已结束（成功、失败或取消）。
func (s State) Finished() bool { return s >= StateDone }

// Source 是下载的数据来源，由 boxapi.Client 实现。
type Source interface {
	// FileChecksum 返回文件的准确大小和 SHA-1（sha1 为空表示服务端没有提供）。
	FileChecksum(ctx context.Context, fileID string) (size int64, sha1 string, err error)
	// Download 把文件内容流式写入 w，每写一块调用一次 onProgress。
	Download(ctx context.Context, fileID string, w io.Writer, onProgress func(n int64)) error
}

// Kind 是任务种类。
type Kind uint8

const (
	KindDownload Kind = iota
	KindUpload
)

// Target 是上传的目的地，由用例层用 boxapi.Client 适配（新文件或已有文件的新版本）。
type Target interface {
	// Upload 上传 r 的前 size 字节。sha1 是这些内容的十六进制 SHA-1，modTime 是本地文件的修改时间。
	// onProgress 每读出一块调用一次，参数是这一块的字节数；内容被重发时可以是负数（回退进度）。
	Upload(ctx context.Context, r io.Reader, size int64, sha1 string, modTime time.Time, onProgress func(n int64)) error
}

// Request 描述一个传输任务。
type Request struct {
	Kind Kind

	// 下载
	Source Source
	FileID string

	// 上传
	Target Target
	Src    string // 本地文件路径

	Name string // 显示用的名称（Box 上的名称）
	Size int64  // 任务开始前显示的大小；开始后以实际大小为准
	// Dest：下载时是本地最终路径（下载期间写入 Dest + ".part"）；
	// 上传时是显示用的 Box 目标位置。
	Dest string

	// Context 是任务的上级 context，nil 表示 context.Background()。
	// 上传任务用它携带写许可（设计文档 §6.6）；它被取消时任务也随之取消。
	Context context.Context
	// OnFinish 在任务结束（成功、失败或取消）时调用恰好一次，可能在任意协程。可为 nil。
	OnFinish func(Task)
}

// Task 是任务在某一时刻的快照，供界面显示。
type Task struct {
	ID      int
	Kind    Kind
	Name    string
	Src     string // 仅上传：本地文件路径
	Dest    string
	Size    int64
	Done    int64
	State   State
	Attempt int     // 第几次尝试，从 1 开始；大于 1 表示重试过
	Speed   float64 // 字节/秒，仅运行中有意义
	Err     error
}

// 传输层自身产生的错误。
var (
	// ErrChecksum 表示下载内容的 SHA-1 与 Box 记录的不一致。
	ErrChecksum = errors.New("transfer: sha1 mismatch")
	// ErrSizeMismatch 表示收到的字节数与文件大小不符（连接被提前断开）。
	ErrSizeMismatch = errors.New("transfer: size mismatch")
	// ErrNotRegularFile 表示要上传的路径不是普通文件（是目录、设备等）。
	ErrNotRegularFile = errors.New("transfer: not a regular file")
)

// LocalError 包装本地文件系统错误（磁盘满、无权限、路径无效等）。这类错误不会自动重试。
type LocalError struct{ Err error }

func (e *LocalError) Error() string { return e.Err.Error() }
func (e *LocalError) Unwrap() error { return e.Err }

// Options 是管理器的配置。
type Options struct {
	Concurrency int                              // 同时运行的任务数，默认 3
	MaxRetries  int                              // 失败后的自动重试次数，默认 3
	BackoffBase time.Duration                    // 首次重试前的等待，之后翻倍，默认 1 秒
	Retryable   func(err error) bool             // 判断来源错误是否值得重试；nil 表示都重试
	OnChange    func()                           // 任务有变化时调用（已节流，每秒最多 10 次；在任意协程）
	Logf        func(format string, args ...any) // 可为 nil
}

const notifyInterval = 100 * time.Millisecond // 进度通知节流：每秒最多 10 次

// Manager 是传输任务队列。并发安全。
type Manager struct {
	opts Options

	mu          sync.Mutex
	tasks       []*task // 按创建顺序
	queue       []*task
	running     int
	concurrency int
	nextID      int
	closed      bool
	wg          sync.WaitGroup

	notifyPending atomic.Bool
}

type task struct {
	id     int
	req    Request
	ctx    context.Context
	cancel context.CancelFunc

	done atomic.Int64 // 本次尝试已传输的字节数

	// 以下字段由 Manager.mu 保护
	state   State
	size    int64
	attempt int
	err     error

	sampleAt   time.Time // 上次测速的时间和字节数
	sampleDone int64
	speed      float64
}

// NewManager 创建传输队列。
func NewManager(opts Options) *Manager {
	if opts.Concurrency < 1 {
		opts.Concurrency = 3
	}
	if opts.MaxRetries < 0 {
		opts.MaxRetries = 0
	} else if opts.MaxRetries == 0 {
		opts.MaxRetries = 3
	}
	if opts.BackoffBase <= 0 {
		opts.BackoffBase = time.Second
	}
	return &Manager{opts: opts, concurrency: opts.Concurrency}
}

// SetConcurrency 调整并发数，立即生效（已在运行的任务不受影响）。
func (m *Manager) SetConcurrency(n int) {
	if n < 1 {
		n = 1
	}
	m.mu.Lock()
	m.concurrency = n
	m.pump()
	m.mu.Unlock()
}

// Enqueue 把任务加入队列，返回各任务的 ID。管理器已关闭时返回 nil，任务不会执行，
// OnFinish 也不会被调用。
func (m *Manager) Enqueue(reqs ...Request) []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	ids := make([]int, 0, len(reqs))
	for _, r := range reqs {
		m.nextID++
		base := r.Context
		if base == nil {
			base = context.Background()
		}
		ctx, cancel := context.WithCancel(base)
		t := &task{id: m.nextID, req: r, ctx: ctx, cancel: cancel, size: r.Size}
		m.tasks = append(m.tasks, t)
		m.queue = append(m.queue, t)
		ids = append(ids, t.id)
	}
	m.pump()
	m.notify()
	return ids
}

// pump 在有空位时启动排队中的任务。调用方必须持有 m.mu。
func (m *Manager) pump() {
	for m.running < m.concurrency && len(m.queue) > 0 {
		t := m.queue[0]
		m.queue[0] = nil
		m.queue = m.queue[1:]
		if t.state != StateQueued { // 排队期间已被取消
			continue
		}
		t.state = StateRunning
		m.running++
		m.wg.Add(1)
		go m.run(t)
	}
}

func (m *Manager) run(t *task) {
	defer m.wg.Done()
	err := m.execute(t)

	m.mu.Lock()
	switch {
	case err == nil:
		t.state = StateDone
	case t.ctx.Err() != nil:
		t.state = StateCanceled
	default:
		t.state = StateFailed
		t.err = err
	}
	t.speed = 0
	t.cancel() // 释放 context
	m.running--
	m.pump()
	snap := m.snapshotLocked(t)
	m.mu.Unlock()

	if snap.State == StateFailed {
		m.logf("%s失败 %s 名称=%q 目标=%q: %v", t.kindName(), t.origin(), t.req.Name, t.req.Dest, err)
	}
	if t.req.OnFinish != nil {
		t.req.OnFinish(snap)
	}
	m.notify()
}

func (t *task) kindName() string {
	if t.req.Kind == KindUpload {
		return "上传"
	}
	return "下载"
}

// origin 返回日志里标识任务来源的字段：下载是文件 ID，上传是本地路径。
func (t *task) origin() string {
	if t.req.Kind == KindUpload {
		return fmt.Sprintf("本地=%q", t.req.Src)
	}
	return "id=" + t.req.FileID
}

// execute 执行任务，失败时按指数退避自动重试。
func (m *Manager) execute(t *task) error {
	for attempt := 1; ; attempt++ {
		m.mu.Lock()
		t.attempt = attempt
		t.done.Store(0)
		t.sampleAt, t.sampleDone, t.speed = time.Now(), 0, 0
		m.mu.Unlock()
		m.notify()

		var err error
		if t.req.Kind == KindUpload {
			err = m.attemptUpload(t)
		} else {
			err = m.attempt(t)
		}
		if err == nil {
			return nil
		}
		if t.ctx.Err() != nil {
			return t.ctx.Err()
		}
		if attempt > m.opts.MaxRetries || !m.retryable(err) {
			return err
		}
		wait := m.opts.BackoffBase << (attempt - 1)
		m.logf("%s重试 %d/%d %s 名称=%q（%v 后）: %v", t.kindName(), attempt, m.opts.MaxRetries, t.origin(), t.req.Name, wait, err)
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-t.ctx.Done():
			timer.Stop()
			return t.ctx.Err()
		}
	}
}

func (m *Manager) retryable(err error) bool {
	var le *LocalError
	if errors.As(err, &le) || errors.Is(err, ErrChecksum) {
		return false
	}
	if errors.Is(err, ErrSizeMismatch) {
		return true
	}
	if m.opts.Retryable != nil {
		return m.opts.Retryable(err)
	}
	return true
}

// attempt 完整地下载一次：写入 .part → 校验大小和 SHA-1 → 改名。
// 任何失败都会删除 .part，不会留下看似完整的坏文件。
func (m *Manager) attempt(t *task) (err error) {
	size, wantSum, err := t.req.Source.FileChecksum(t.ctx, t.req.FileID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	t.size = size
	m.mu.Unlock()

	// Go 的 os 包在 Windows 上会自动给超长的绝对路径加 \\?\ 前缀，这里不需要手工处理
	if err := os.MkdirAll(filepath.Dir(t.req.Dest), 0o755); err != nil {
		return &LocalError{err}
	}
	part := t.req.Dest + ".part"
	f, err := os.Create(part)
	if err != nil {
		return &LocalError{err}
	}
	defer func() {
		if err != nil {
			os.Remove(part)
		}
	}()

	hash := sha1.New()
	w := io.MultiWriter(&localWriter{f}, hash)
	err = t.req.Source.Download(t.ctx, t.req.FileID, w, func(n int64) {
		t.done.Add(n)
		m.notify()
	})
	if cerr := f.Close(); err == nil && cerr != nil {
		err = &LocalError{cerr}
	}
	if err != nil {
		return err
	}

	if got := t.done.Load(); got != size {
		return fmt.Errorf("%w: got %d bytes, want %d", ErrSizeMismatch, got, size)
	}
	if wantSum != "" {
		if got := hex.EncodeToString(hash.Sum(nil)); !strings.EqualFold(got, wantSum) {
			return fmt.Errorf("%w: got %s, want %s", ErrChecksum, got, wantSum)
		}
	}
	// os.Rename 在 Windows 上会替换已存在的目标文件，这正是“覆盖”所需的行为
	if err := os.Rename(part, t.req.Dest); err != nil {
		return &LocalError{err}
	}
	return nil
}

// attemptUpload 完整地上传一次：打开本地文件 → 算 SHA-1 → 流式发送。
// 每次尝试都重新打开文件并重新取大小，所以重试总是从头开始。
func (m *Manager) attemptUpload(t *task) error {
	f, err := os.Open(t.req.Src)
	if err != nil {
		return &LocalError{err}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return &LocalError{err}
	}
	if !st.Mode().IsRegular() {
		return &LocalError{fmt.Errorf("%w: %s", ErrNotRegularFile, t.req.Src)}
	}
	size := st.Size()
	m.mu.Lock()
	t.size = size
	m.mu.Unlock()

	// 先算出校验值随请求一起发送，由 Box 核对：内容在传输中损坏时上传被拒绝，不会留下坏文件。
	// 代价是本地文件要读两遍，相对于网络传输可以忽略。
	sum, err := hashFile(t.ctx, f)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return &LocalError{err}
	}
	return t.req.Target.Upload(t.ctx, f, size, sum, st.ModTime(), func(n int64) {
		t.done.Add(n)
		m.notify()
	})
}

var hashBufPool = sync.Pool{New: func() any { b := make([]byte, 256<<10); return &b }}

// hashFile 计算文件的 SHA-1（十六进制）。读盘错误返回 *LocalError；ctx 被取消时尽快返回。
func hashFile(ctx context.Context, r io.Reader) (string, error) {
	bufp := hashBufPool.Get().(*[]byte)
	defer hashBufPool.Put(bufp)
	buf := *bufp
	h := sha1.New()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := r.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", &LocalError{err}
		}
	}
}

// localWriter 把写盘错误标记为 LocalError，使其不被当作网络错误重试。
type localWriter struct{ w io.Writer }

func (l *localWriter) Write(p []byte) (int, error) {
	n, err := l.w.Write(p)
	if err != nil {
		err = &LocalError{err}
	}
	return n, err
}

// Cancel 取消一个任务。排队中的直接标记为已取消；运行中的会尽快停止（下载会删除 .part）。
func (m *Manager) Cancel(ids ...int) {
	want := make(map[int]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	m.cancelWhere(func(t *task) bool {
		_, ok := want[t.id]
		return ok
	})
}

// CancelAll 取消全部未结束的任务。
func (m *Manager) CancelAll() {
	m.cancelWhere(func(*task) bool { return true })
}

func (m *Manager) cancelWhere(match func(*task) bool) {
	var finished []*task // 排队中被直接取消的任务：它们不会再经过 run，这里负责通知
	var snaps []Task
	m.mu.Lock()
	for _, t := range m.tasks {
		if !match(t) {
			continue
		}
		switch t.state {
		case StateQueued:
			t.state = StateCanceled
			t.cancel()
			finished = append(finished, t)
			snaps = append(snaps, m.snapshotLocked(t))
		case StateRunning:
			t.cancel() // 状态由 run 在退出时更新
		}
	}
	m.mu.Unlock()
	for i, t := range finished {
		if t.req.OnFinish != nil {
			t.req.OnFinish(snaps[i])
		}
	}
	m.notify()
}

// ClearFinished 从列表中移除已结束的任务。
func (m *Manager) ClearFinished() {
	m.mu.Lock()
	kept := m.tasks[:0]
	for _, t := range m.tasks {
		if !t.state.Finished() {
			kept = append(kept, t)
		}
	}
	for i := len(kept); i < len(m.tasks); i++ {
		m.tasks[i] = nil
	}
	m.tasks = kept
	m.mu.Unlock()
	m.notify()
}

// Snapshot 返回全部任务的当前状态，并顺带更新运行中任务的速度。
func (m *Manager) Snapshot() []Task {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Task, len(m.tasks))
	for i, t := range m.tasks {
		done := t.done.Load()
		if t.state == StateRunning {
			if dt := now.Sub(t.sampleAt); dt >= 500*time.Millisecond {
				inst := float64(done-t.sampleDone) / dt.Seconds()
				if inst < 0 {
					inst = 0 // 上传被重发时进度会回退
				}
				if t.speed == 0 {
					t.speed = inst
				} else {
					t.speed = 0.6*t.speed + 0.4*inst // 平滑，避免数字乱跳
				}
				t.sampleAt, t.sampleDone = now, done
			}
		}
		out[i] = m.snapshotLocked(t)
	}
	return out
}

// snapshotLocked 返回任务的快照。调用方必须持有 m.mu。
func (m *Manager) snapshotLocked(t *task) Task {
	done := t.done.Load()
	if t.state == StateDone {
		done = t.size
	}
	return Task{
		ID: t.id, Kind: t.req.Kind, Name: t.req.Name, Src: t.req.Src, Dest: t.req.Dest,
		Size: t.size, Done: done, State: t.state,
		Attempt: t.attempt, Speed: t.speed, Err: t.err,
	}
}

// Active 返回未结束（排队中 + 运行中）的任务数。
func (m *Manager) Active() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.tasks {
		if !t.state.Finished() {
			n++
		}
	}
	return n
}

// ActiveOf 返回某一种未结束任务的个数。
func (m *Manager) ActiveOf(kind Kind) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.tasks {
		if t.req.Kind == kind && !t.state.Finished() {
			n++
		}
	}
	return n
}

// ActiveDests 返回未结束的下载任务占用的本地路径（PathKey 形式），用于避免两个任务写同一个文件。
func (m *Manager) ActiveDests() map[string]struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]struct{})
	for _, t := range m.tasks {
		if t.req.Kind == KindDownload && !t.state.Finished() {
			out[PathKey(t.req.Dest)] = struct{}{}
		}
	}
	return out
}

// Close 取消全部任务并等待它们退出（退出程序时调用）。之后不再接受新任务。
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.CancelAll()
	m.wg.Wait()
}

// notify 触发一次节流的变更通知：窗口期内的多次变化合并为一次回调，
// 回调时界面读取最新快照，所以不会丢失最终状态。
func (m *Manager) notify() {
	if m.opts.OnChange == nil {
		return
	}
	if m.notifyPending.Swap(true) {
		return // 已有一次通知在等待发出
	}
	time.AfterFunc(notifyInterval, func() {
		m.notifyPending.Store(false)
		m.opts.OnChange()
	})
}

func (m *Manager) logf(format string, args ...any) {
	if m.opts.Logf != nil {
		m.opts.Logf(format, args...)
	}
}
