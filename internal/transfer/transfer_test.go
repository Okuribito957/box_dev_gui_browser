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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeSource 是可注入故障的下载来源。
type fakeSource struct {
	mu       sync.Mutex
	files    map[string][]byte
	sums     map[string]string        // 覆盖返回的 SHA-1（模拟校验不一致）
	failures map[string][]error       // 每个文件依次返回的下载错误，用完后成功
	statErr  map[string]error         // FileChecksum 返回的错误
	gate     map[string]chan struct{} // 非空时，写出第一块后阻塞直到通道关闭或任务取消
	truncate map[string]int           // 只发送前 N 字节后“正常”结束（模拟连接被提前断开）

	downloads atomic.Int32
	cur, peak atomic.Int32
}

func newFakeSource() *fakeSource {
	return &fakeSource{
		files: map[string][]byte{}, sums: map[string]string{}, failures: map[string][]error{},
		statErr: map[string]error{}, gate: map[string]chan struct{}{}, truncate: map[string]int{},
	}
}

func (s *fakeSource) add(id string, content []byte) {
	s.files[id] = content
}

func (s *fakeSource) FileChecksum(ctx context.Context, id string) (int64, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.statErr[id]; err != nil {
		return 0, "", err
	}
	content := s.files[id]
	sum := sha1.Sum(content)
	want := hex.EncodeToString(sum[:])
	if o, ok := s.sums[id]; ok {
		want = o
	}
	return int64(len(content)), want, nil
}

func (s *fakeSource) Download(ctx context.Context, id string, w io.Writer, onProgress func(int64)) error {
	s.downloads.Add(1)
	n := s.cur.Add(1)
	defer s.cur.Add(-1)
	for {
		p := s.peak.Load()
		if n <= p || s.peak.CompareAndSwap(p, n) {
			break
		}
	}

	s.mu.Lock()
	content := s.files[id]
	var fail error
	if q := s.failures[id]; len(q) > 0 {
		fail, s.failures[id] = q[0], q[1:]
	}
	gate := s.gate[id]
	if n, ok := s.truncate[id]; ok {
		content = content[:n]
	}
	s.mu.Unlock()

	half := len(content) / 2
	if _, err := w.Write(content[:half]); err != nil {
		return err
	}
	onProgress(int64(half))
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
	if _, err := w.Write(content[half:]); err != nil {
		return err
	}
	onProgress(int64(len(content) - half))
	return nil
}

func newTestManager(src *fakeSource, opts Options) *Manager {
	if opts.BackoffBase == 0 {
		opts.BackoffBase = time.Millisecond
	}
	return NewManager(opts)
}

// waitFinished 等待全部任务结束并返回快照。
func waitFinished(t *testing.T, m *Manager) []Task {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m.Active() == 0 {
			return m.Snapshot()
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("任务未在限定时间内结束: %+v", m.Snapshot())
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestDownloadSuccess(t *testing.T) {
	src := newFakeSource()
	content := bytes.Repeat([]byte("box"), 5000)
	src.add("1", content)
	dest := filepath.Join(t.TempDir(), "sub", "dir", "a.bin") // 目录不存在，应自动创建
	m := newTestManager(src, Options{})
	ids := m.Enqueue(Request{Source: src, FileID: "1", Name: "a.bin", Size: 1, Dest: dest})

	tasks := waitFinished(t, m)
	if len(ids) != 1 || len(tasks) != 1 || tasks[0].State != StateDone {
		t.Fatalf("任务应成功: %+v", tasks)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("文件内容不对: %v", err)
	}
	if exists(dest + ".part") {
		t.Fatal(".part 应已改名")
	}
	if tasks[0].Size != int64(len(content)) || tasks[0].Done != tasks[0].Size || tasks[0].Attempt != 1 {
		t.Fatalf("大小应以服务端为准，进度应为 100%%: %+v", tasks[0])
	}
}

func TestEmptyFile(t *testing.T) {
	src := newFakeSource()
	src.add("1", nil)
	dest := filepath.Join(t.TempDir(), "empty.txt")
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "empty.txt", Dest: dest})
	if tasks := waitFinished(t, m); tasks[0].State != StateDone {
		t.Fatalf("空文件应能下载: %+v", tasks[0])
	}
	if st, err := os.Stat(dest); err != nil || st.Size() != 0 {
		t.Fatal("应生成 0 字节的文件")
	}
}

func TestChecksumMismatchFailsWithoutRetry(t *testing.T) {
	src := newFakeSource()
	src.add("1", []byte("hello world"))
	src.sums["1"] = "0000000000000000000000000000000000000000"
	dest := filepath.Join(t.TempDir(), "a.txt")
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: dest})

	tasks := waitFinished(t, m)
	if tasks[0].State != StateFailed || !errors.Is(tasks[0].Err, ErrChecksum) {
		t.Fatalf("校验不一致应标记失败: %+v", tasks[0])
	}
	if src.downloads.Load() != 1 {
		t.Fatalf("校验失败不应重试，实际下载 %d 次", src.downloads.Load())
	}
	if exists(dest) || exists(dest+".part") {
		t.Fatal("校验失败不应留下任何文件")
	}
}

func TestChecksumIsCaseInsensitive(t *testing.T) {
	src := newFakeSource()
	content := []byte("hello")
	src.add("1", content)
	sum := sha1.Sum(content)
	src.sums["1"] = strings.ToUpper(hex.EncodeToString(sum[:]))
	dest := filepath.Join(t.TempDir(), "a.txt")
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: dest})
	if tasks := waitFinished(t, m); tasks[0].State != StateDone {
		t.Fatalf("SHA-1 比较应不区分大小写: %+v", tasks[0])
	}
}

func TestRetryThenSuccess(t *testing.T) {
	src := newFakeSource()
	content := []byte("0123456789")
	src.add("1", content)
	src.failures["1"] = []error{errors.New("connection reset"), errors.New("unexpected EOF")}
	dest := filepath.Join(t.TempDir(), "a.txt")
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: dest})

	tasks := waitFinished(t, m)
	if tasks[0].State != StateDone || tasks[0].Attempt != 3 {
		t.Fatalf("应在第 3 次尝试成功: %+v", tasks[0])
	}
	// 重试是从头重新下载，文件不应包含前两次的残留
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, content) {
		t.Fatalf("重试后的内容不对: %q", got)
	}
}

func TestGivesUpAfterMaxRetries(t *testing.T) {
	src := newFakeSource()
	src.add("1", []byte("0123456789"))
	boom := errors.New("connection reset")
	src.failures["1"] = []error{boom, boom, boom, boom, boom, boom}
	dest := filepath.Join(t.TempDir(), "a.txt")
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: dest})

	tasks := waitFinished(t, m)
	if tasks[0].State != StateFailed || !errors.Is(tasks[0].Err, boom) {
		t.Fatalf("应失败: %+v", tasks[0])
	}
	if src.downloads.Load() != 4 {
		t.Fatalf("应尝试 1 + 3 次，实际 %d", src.downloads.Load())
	}
	if exists(dest) || exists(dest+".part") {
		t.Fatal("失败后不应留下文件")
	}
}

func TestNonRetryableSourceError(t *testing.T) {
	src := newFakeSource()
	src.add("1", []byte("0123456789"))
	forbidden := errors.New("HTTP 403")
	src.statErr["1"] = forbidden
	m := newTestManager(src, Options{Retryable: func(err error) bool { return !errors.Is(err, forbidden) }})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: filepath.Join(t.TempDir(), "a.txt")})

	tasks := waitFinished(t, m)
	if tasks[0].State != StateFailed || tasks[0].Attempt != 1 {
		t.Fatalf("不可重试的错误应立即失败: %+v", tasks[0])
	}
}

func TestTruncatedDownloadIsRetried(t *testing.T) {
	src := newFakeSource()
	src.add("1", []byte("0123456789"))
	src.truncate["1"] = 4 // 始终只收到 4 字节
	dest := filepath.Join(t.TempDir(), "a.txt")
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: dest})
	tasks := waitFinished(t, m)
	if tasks[0].State != StateFailed || !errors.Is(tasks[0].Err, ErrSizeMismatch) || src.downloads.Load() != 4 {
		t.Fatalf("字节数不足应重试后失败: %+v downloads=%d", tasks[0], src.downloads.Load())
	}
	if exists(dest) {
		t.Fatal("不完整的文件不应出现在目标位置")
	}
}

func TestLocalErrorIsNotRetried(t *testing.T) {
	src := newFakeSource()
	src.add("1", []byte("data"))
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	os.WriteFile(blocker, []byte("x"), 0o644)
	// 目标的父“目录”实际上是一个文件：MkdirAll 必然失败
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: filepath.Join(blocker, "a.txt")})
	tasks := waitFinished(t, m)
	var le *LocalError
	if tasks[0].State != StateFailed || !errors.As(tasks[0].Err, &le) || tasks[0].Attempt != 1 {
		t.Fatalf("本地错误应立即失败且不重试: %+v", tasks[0])
	}
	if src.downloads.Load() != 0 {
		t.Fatal("本地准备失败时不应开始下载")
	}
}

func TestCancelRunningRemovesPart(t *testing.T) {
	src := newFakeSource()
	src.add("1", bytes.Repeat([]byte("x"), 1000))
	src.gate["1"] = make(chan struct{})
	dest := filepath.Join(t.TempDir(), "a.bin")
	m := newTestManager(src, Options{})
	ids := m.Enqueue(Request{Source: src, FileID: "1", Name: "a.bin", Dest: dest})

	// 等到下载进行到一半（.part 已存在）
	deadline := time.Now().Add(5 * time.Second)
	for !exists(dest+".part") || m.Snapshot()[0].Done == 0 {
		if time.Now().After(deadline) {
			t.Fatal("下载未开始")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if s := m.Snapshot()[0]; s.State != StateRunning || s.Done != 500 {
		t.Fatalf("应处于运行中、进度 500: %+v", s)
	}

	m.Cancel(ids[0])
	tasks := waitFinished(t, m)
	if tasks[0].State != StateCanceled {
		t.Fatalf("应为已取消: %+v", tasks[0])
	}
	if exists(dest) || exists(dest+".part") {
		t.Fatal("取消后不应留下文件")
	}
	if src.downloads.Load() != 1 {
		t.Fatal("取消后不应重试")
	}
}

func TestCancelQueuedAndConcurrencyLimit(t *testing.T) {
	src := newFakeSource()
	dir := t.TempDir()
	var reqs []Request
	for i := 0; i < 6; i++ {
		id := string(rune('a' + i))
		src.add(id, []byte("content-"+id))
		src.gate[id] = make(chan struct{})
		reqs = append(reqs, Request{Source: src, FileID: id, Name: id, Dest: filepath.Join(dir, id+".txt")})
	}
	m := newTestManager(src, Options{Concurrency: 2})
	ids := m.Enqueue(reqs...)

	time.Sleep(100 * time.Millisecond)
	var running, queued int
	for _, s := range m.Snapshot() {
		switch s.State {
		case StateRunning:
			running++
		case StateQueued:
			queued++
		}
	}
	if running != 2 || queued != 4 {
		t.Fatalf("并发 2 时应有 2 个运行、4 个排队，实际 %d / %d", running, queued)
	}

	m.Cancel(ids[5]) // 取消一个排队中的
	if s := m.Snapshot()[5]; s.State != StateCanceled {
		t.Fatalf("排队中的任务应立即变为已取消: %+v", s)
	}
	if got := len(m.ActiveDests()); got != 5 {
		t.Fatalf("未结束的任务应有 5 个，实际 %d", got)
	}

	for _, g := range src.gate {
		close(g)
	}
	tasks := waitFinished(t, m)
	done := 0
	for _, s := range tasks {
		if s.State == StateDone {
			done++
		}
	}
	if done != 5 || src.peak.Load() > 2 {
		t.Fatalf("应完成 5 个且并发不超过 2：done=%d peak=%d", done, src.peak.Load())
	}
	if src.downloads.Load() != 5 {
		t.Fatalf("被取消的排队任务不应开始下载，实际下载 %d 次", src.downloads.Load())
	}

	m.ClearFinished()
	if len(m.Snapshot()) != 0 {
		t.Fatal("ClearFinished 后列表应为空")
	}
}

func TestOverwriteExistingDest(t *testing.T) {
	src := newFakeSource()
	src.add("1", []byte("new content"))
	dest := filepath.Join(t.TempDir(), "a.txt")
	os.WriteFile(dest, []byte("old"), 0o644)
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: dest})
	if tasks := waitFinished(t, m); tasks[0].State != StateDone {
		t.Fatalf("覆盖应成功: %+v", tasks[0])
	}
	if got, _ := os.ReadFile(dest); string(got) != "new content" {
		t.Fatalf("目标文件应被替换: %q", got)
	}
}

func TestFailedDownloadKeepsExistingDest(t *testing.T) {
	// 覆盖下载失败时，原有的本地文件不应被破坏
	src := newFakeSource()
	src.add("1", []byte("new content"))
	src.sums["1"] = "bad"
	dest := filepath.Join(t.TempDir(), "a.txt")
	os.WriteFile(dest, []byte("old"), 0o644)
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.txt", Dest: dest})
	waitFinished(t, m)
	if got, _ := os.ReadFile(dest); string(got) != "old" {
		t.Fatalf("失败时原文件应保持不变: %q", got)
	}
}

func TestOnChangeIsThrottled(t *testing.T) {
	src := newFakeSource()
	dir := t.TempDir()
	var changes atomic.Int32
	m := newTestManager(src, Options{Concurrency: 4, OnChange: func() { changes.Add(1) }})
	var reqs []Request
	for i := 0; i < 40; i++ {
		id := string(rune('A' + i))
		src.add(id, []byte("x"))
		reqs = append(reqs, Request{Source: src, FileID: id, Name: id, Dest: filepath.Join(dir, id)})
	}
	start := time.Now()
	m.Enqueue(reqs...)
	waitFinished(t, m)
	elapsed := time.Since(start)
	time.Sleep(2 * notifyInterval) // 等最后一次通知发出

	n := int(changes.Load())
	limit := int(elapsed/notifyInterval) + 3
	if n < 1 || n > limit {
		t.Fatalf("40 个任务产生上百次变化，通知应被节流到每 100ms 一次以内：实际 %d 次，上限 %d", n, limit)
	}
}

func TestCloseCancelsEverything(t *testing.T) {
	src := newFakeSource()
	src.add("1", bytes.Repeat([]byte("x"), 100))
	src.gate["1"] = make(chan struct{})
	dest := filepath.Join(t.TempDir(), "a.bin")
	m := newTestManager(src, Options{})
	m.Enqueue(Request{Source: src, FileID: "1", Name: "a.bin", Dest: dest})
	time.Sleep(50 * time.Millisecond)
	m.Close() // 应等待任务退出后返回
	if s := m.Snapshot()[0]; s.State != StateCanceled {
		t.Fatalf("Close 后任务应为已取消: %+v", s)
	}
	if exists(dest + ".part") {
		t.Fatal("Close 后不应留下 .part")
	}
	if ids := m.Enqueue(Request{Source: src, FileID: "1", Dest: dest}); ids != nil {
		t.Fatal("Close 后不应再接受任务")
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"a.zip":               "a.zip",
		"报告 2026.xlsx":        "报告 2026.xlsx",
		"フォルダ名.txt":           "フォルダ名.txt",
		`a:b*c?d"e<f>g|h.txt`: "a_b_c_d_e_f_g_h.txt",
		`dir/sub\file.txt`:    "dir_sub_file.txt",
		"tab\there.txt":       "tab_here.txt",
		"trailing.":           "trailing_",
		"trailing space ":     "trailing space_",
		"dots...":             "dots___",
		"":                    "_",
		"...":                 "___",
		"CON":                 "CON_",
		"nul.txt":             "nul_.txt",
		"COM1.tar.gz":         "COM1_.tar.gz",
		"LPT9":                "LPT9_",
		"CONSOLE.txt":         "CONSOLE.txt", // 只是以 CON 开头，不是保留名
		"COM10.txt":           "COM10.txt",
		".gitignore":          ".gitignore",
		"a.b.c":               "a.b.c",
	}
	for in, want := range cases {
		if got := SanitizeName(in); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeNameTruncatesLongNames(t *testing.T) {
	long := strings.Repeat("あ", 300) + ".xlsx"
	got := SanitizeName(long)
	if utf16Len(got) > maxNameUnits {
		t.Fatalf("应截短到 %d 以内，实际 %d", maxNameUnits, utf16Len(got))
	}
	if !strings.HasSuffix(got, ".xlsx") {
		t.Fatalf("截短时应保留扩展名: …%s", got[len(got)-10:])
	}
	// 截短后的名字加上 .part 仍是合法的路径分量，可以真的创建出来
	p := filepath.Join(t.TempDir(), got+".part")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatalf("截短后的文件名应可创建: %v", err)
	}
}

func TestSanitizedNamesAreCreatable(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{`a:b*c?.txt`, "CON", "nul.txt", "trailing.", "x ", "aux.tar.gz"} {
		p := filepath.Join(dir, SanitizeName(name))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Errorf("%q 清洗后仍无法创建: %v", name, err)
			continue
		}
		// 确认磁盘上的名字与预期一致（没有被 Windows 悄悄改掉）
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%q 创建后找不到: %v", name, err)
		}
	}
}

func TestUniquePath(t *testing.T) {
	taken := map[string]bool{}
	isTaken := func(p string) bool { return taken[PathKey(p)] }
	dir := `C:\dl`

	p := UniquePath(dir, "a.txt", isTaken)
	if p != `C:\dl\a.txt` {
		t.Fatalf("未占用时应返回原名: %s", p)
	}
	taken[PathKey(p)] = true
	taken[PathKey(`C:\dl\A (1).TXT`)] = true // 大小写不同也算占用
	if p := UniquePath(dir, "a.txt", isTaken); p != `C:\dl\a (2).txt` {
		t.Fatalf("应跳过已占用的名字: %s", p)
	}
	taken[PathKey(`C:\dl\noext`)] = true
	if p := UniquePath(dir, "noext", isTaken); p != `C:\dl\noext (1)` {
		t.Fatalf("无扩展名时的改名不对: %s", p)
	}
	taken[PathKey(`C:\dl\x.tar.gz`)] = true
	if p := UniquePath(dir, "x.tar.gz", isTaken); p != `C:\dl\x.tar (1).gz` {
		t.Fatalf("多段扩展名时的改名不对: %s", p)
	}
}
