package transfer

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTarget 是可注入故障的上传目的地。
type fakeTarget struct {
	mu       sync.Mutex
	got      []byte
	sha1     string
	size     int64
	modTime  time.Time
	failures []error       // 依次返回的错误，用完后成功
	gate     chan struct{} // 非 nil 时，读出一半后阻塞直到通道关闭或任务取消
	ctxSeen  context.Context
	calls    atomic.Int32
}

func (f *fakeTarget) Upload(ctx context.Context, r io.Reader, size int64, sum string, modTime time.Time, onProgress func(n int64)) error {
	f.calls.Add(1)
	f.mu.Lock()
	var fail error
	if len(f.failures) > 0 {
		fail, f.failures = f.failures[0], f.failures[1:]
	}
	gate := f.gate
	f.ctxSeen = ctx
	f.mu.Unlock()

	half := make([]byte, size/2)
	if _, err := io.ReadFull(r, half); err != nil {
		return err
	}
	onProgress(int64(len(half)))
	if fail != nil {
		return fail
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	rest, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	onProgress(int64(len(rest)))

	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(half, rest...)
	f.sha1, f.size, f.modTime = sum, size, modTime
	return nil
}

func writeTemp(t *testing.T, name string, content []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// finishRecorder 记录 OnFinish 的调用。
type finishRecorder struct {
	mu    sync.Mutex
	tasks []Task
}

func (r *finishRecorder) hook(t Task) {
	r.mu.Lock()
	r.tasks = append(r.tasks, t)
	r.mu.Unlock()
}

func (r *finishRecorder) list() []Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Task(nil), r.tasks...)
}

func TestUploadSuccess(t *testing.T) {
	content := bytes.Repeat([]byte("upload"), 100000) // 600 KB，超过一个哈希缓冲区
	src := writeTemp(t, "a.bin", content)
	st, _ := os.Stat(src)
	target := &fakeTarget{}
	var fin finishRecorder
	m := newTestManager(nil, Options{})
	m.Enqueue(Request{Kind: KindUpload, Target: target, Src: src, Name: "a.bin", Size: 1, Dest: "Box: /dev", OnFinish: fin.hook})

	tasks := waitFinished(t, m)
	if len(tasks) != 1 || tasks[0].State != StateDone || tasks[0].Kind != KindUpload {
		t.Fatalf("上传任务应成功: %+v", tasks)
	}
	want := sha1.Sum(content)
	if !bytes.Equal(target.got, content) || target.size != int64(len(content)) || target.sha1 != hex.EncodeToString(want[:]) {
		t.Fatalf("目的地收到的内容、大小或 SHA-1 不对: len=%d size=%d sha1=%s", len(target.got), target.size, target.sha1)
	}
	if !target.modTime.Equal(st.ModTime()) {
		t.Errorf("应带上本地文件的修改时间: %v != %v", target.modTime, st.ModTime())
	}
	if tasks[0].Size != int64(len(content)) || tasks[0].Done != tasks[0].Size || tasks[0].Src != src || tasks[0].Dest != "Box: /dev" {
		t.Errorf("快照不对: %+v", tasks[0])
	}
	if got := fin.list(); len(got) != 1 || got[0].State != StateDone || got[0].Done != int64(len(content)) {
		t.Fatalf("OnFinish 应被调用恰好一次且状态为完成: %+v", got)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal("上传不应改动本地文件")
	}
}

func TestUploadEmptyFileTask(t *testing.T) {
	src := writeTemp(t, "empty.txt", nil)
	target := &fakeTarget{}
	m := newTestManager(nil, Options{})
	m.Enqueue(Request{Kind: KindUpload, Target: target, Src: src, Name: "empty.txt"})
	if tasks := waitFinished(t, m); tasks[0].State != StateDone || target.size != 0 {
		t.Fatalf("空文件应能上传: %+v", tasks[0])
	}
	if target.sha1 != "da39a3ee5e6b4b0d3255bfef95601890afd80709" {
		t.Errorf("空内容的 SHA-1 不对: %s", target.sha1)
	}
}

func TestUploadRetriesFromStart(t *testing.T) {
	content := []byte("retry me please, from the very beginning")
	src := writeTemp(t, "a.txt", content)
	target := &fakeTarget{failures: []error{errors.New("boom"), errors.New("boom again")}}
	var fin finishRecorder
	m := newTestManager(nil, Options{})
	m.Enqueue(Request{Kind: KindUpload, Target: target, Src: src, Name: "a.txt", OnFinish: fin.hook})

	tasks := waitFinished(t, m)
	if tasks[0].State != StateDone || tasks[0].Attempt != 3 || target.calls.Load() != 3 {
		t.Fatalf("应重试到成功: %+v calls=%d", tasks[0], target.calls.Load())
	}
	if !bytes.Equal(target.got, content) {
		t.Fatalf("每次重试都应从头发送完整内容: %q", target.got)
	}
	if tasks[0].Done != int64(len(content)) {
		t.Errorf("重试后进度应重新计: %d", tasks[0].Done)
	}
	if len(fin.list()) != 1 {
		t.Fatalf("重试期间不应调用 OnFinish: %+v", fin.list())
	}
}

func TestUploadGivesUpAndRespectsRetryable(t *testing.T) {
	src := writeTemp(t, "a.txt", []byte("0123456789"))
	fatal := errors.New("409 conflict")
	target := &fakeTarget{failures: []error{fatal}}
	var fin finishRecorder
	m := newTestManager(nil, Options{Retryable: func(err error) bool { return !errors.Is(err, fatal) }})
	m.Enqueue(Request{Kind: KindUpload, Target: target, Src: src, Name: "a.txt", OnFinish: fin.hook})
	tasks := waitFinished(t, m)
	if tasks[0].State != StateFailed || !errors.Is(tasks[0].Err, fatal) || target.calls.Load() != 1 {
		t.Fatalf("不可重试的错误应立即失败: %+v calls=%d", tasks[0], target.calls.Load())
	}
	if got := fin.list(); len(got) != 1 || got[0].State != StateFailed || !errors.Is(got[0].Err, fatal) {
		t.Fatalf("OnFinish 应带上失败原因: %+v", got)
	}
}

func TestUploadMissingLocalFileIsLocalError(t *testing.T) {
	target := &fakeTarget{}
	m := newTestManager(nil, Options{})
	m.Enqueue(
		Request{Kind: KindUpload, Target: target, Src: filepath.Join(t.TempDir(), "nope.txt"), Name: "nope.txt"},
		Request{Kind: KindUpload, Target: target, Src: t.TempDir(), Name: "a-directory"},
	)
	tasks := waitFinished(t, m)
	var le *LocalError
	if tasks[0].State != StateFailed || !errors.As(tasks[0].Err, &le) || tasks[0].Attempt != 1 {
		t.Fatalf("本地文件不存在应立即失败且不重试: %+v", tasks[0])
	}
	if tasks[1].State != StateFailed || !errors.Is(tasks[1].Err, ErrNotRegularFile) || tasks[1].Attempt != 1 {
		t.Fatalf("目录不能上传: %+v", tasks[1])
	}
	if target.calls.Load() != 0 {
		t.Fatal("本地出错时不应发起上传")
	}
}

func TestUploadCancelRunningAndQueued(t *testing.T) {
	src := writeTemp(t, "a.txt", bytes.Repeat([]byte("x"), 1000))
	running := &fakeTarget{gate: make(chan struct{})}
	queued := &fakeTarget{}
	var fin finishRecorder
	m := newTestManager(nil, Options{Concurrency: 1})
	ids := m.Enqueue(
		Request{Kind: KindUpload, Target: running, Src: src, Name: "running", OnFinish: fin.hook},
		Request{Kind: KindUpload, Target: queued, Src: src, Name: "queued", OnFinish: fin.hook},
	)
	deadline := time.Now().Add(5 * time.Second)
	for running.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if m.ActiveOf(KindUpload) != 2 || m.ActiveOf(KindDownload) != 0 || len(m.ActiveDests()) != 0 {
		t.Fatalf("两个上传任务都应算作进行中，且不占用本地下载路径: up=%d dests=%d", m.ActiveOf(KindUpload), len(m.ActiveDests()))
	}

	m.Cancel(ids...)
	tasks := waitFinished(t, m)
	if tasks[0].State != StateCanceled || tasks[1].State != StateCanceled {
		t.Fatalf("两个任务都应被取消: %+v", tasks)
	}
	if queued.calls.Load() != 0 {
		t.Fatal("排队中被取消的任务不应开始上传")
	}
	got := fin.list()
	if len(got) != 2 || got[0].State != StateCanceled || got[1].State != StateCanceled {
		t.Fatalf("运行中和排队中被取消的任务都应各通知一次: %+v", got)
	}
}

func TestUploadUsesRequestContext(t *testing.T) {
	type key struct{}
	src := writeTemp(t, "a.txt", bytes.Repeat([]byte("x"), 1000))
	base, cancelBase := context.WithCancel(context.WithValue(context.Background(), key{}, "permit"))
	target := &fakeTarget{gate: make(chan struct{})}
	var fin finishRecorder
	m := newTestManager(nil, Options{})
	m.Enqueue(Request{Kind: KindUpload, Target: target, Src: src, Name: "a.txt", Context: base, OnFinish: fin.hook})

	deadline := time.Now().Add(5 * time.Second)
	for target.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	target.mu.Lock()
	seen := target.ctxSeen
	target.mu.Unlock()
	if seen == nil || seen.Value(key{}) != "permit" {
		t.Fatal("任务的 context 应继承 Request.Context 里的值（写许可靠它传到网络层）")
	}

	cancelBase() // 上级 context 被取消：任务随之取消
	tasks := waitFinished(t, m)
	if tasks[0].State != StateCanceled {
		t.Fatalf("上级 context 取消后任务应为已取消: %+v", tasks[0])
	}
	if got := fin.list(); len(got) != 1 || got[0].State != StateCanceled {
		t.Fatalf("应通知一次: %+v", got)
	}
}

func TestCloseNotifiesQueuedTasks(t *testing.T) {
	src := writeTemp(t, "a.txt", bytes.Repeat([]byte("x"), 1000))
	running := &fakeTarget{gate: make(chan struct{})}
	var fin finishRecorder
	m := newTestManager(nil, Options{Concurrency: 1})
	m.Enqueue(
		Request{Kind: KindUpload, Target: running, Src: src, Name: "1", OnFinish: fin.hook},
		Request{Kind: KindUpload, Target: &fakeTarget{}, Src: src, Name: "2", OnFinish: fin.hook},
	)
	m.Close()
	if got := fin.list(); len(got) != 2 {
		t.Fatalf("关闭时每个未结束的任务都应通知一次: %+v", got)
	}
	if ids := m.Enqueue(Request{Kind: KindUpload, Target: &fakeTarget{}, Src: src, OnFinish: fin.hook}); ids != nil {
		t.Fatal("关闭后不应再接受任务")
	}
	if len(fin.list()) != 2 {
		t.Fatal("被拒绝的任务不应触发 OnFinish")
	}
}

func TestDownloadOnFinish(t *testing.T) {
	src := newFakeSource()
	src.add("1", []byte("hello"))
	var fin finishRecorder
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: filepath.Join(t.TempDir(), "a.txt"), OnFinish: fin.hook})
	waitFinished(t, m)
	if got := fin.list(); len(got) != 1 || got[0].State != StateDone || got[0].Kind != KindDownload {
		t.Fatalf("下载任务同样应通知: %+v", got)
	}
}

func TestHashFileStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hashFile(ctx, bytes.NewReader(make([]byte, 10))); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消时应立即返回: %v", err)
	}
}
