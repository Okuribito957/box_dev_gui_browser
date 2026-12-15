// Package marks 管理备注、收藏等本地标记（二期设计 §3）。
//
// 标记保存在 %APPDATA%\BoxBrowser\marks.json，不写到 Box 上。文件按作用域（Box 企业）分组，
// 每个条目以“类型:ID”为键记一条。本包是纯数据层：不依赖界面，不访问网络。
//
// 线程约定：
//   - Store、Scope 的方法只在 UI 线程调用（与 App 的其他状态相同，不加锁）；
//   - SaveJob.Write 在后台协程执行，写盘一侧的状态由 Store 内部的互斥锁保护；
//   - 调用方要保证各个 SaveJob 按创建的先后顺序写盘（app 层用互斥锁加“只写最新的一份”实现）。
package marks

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// CurrentVersion 是本程序写出的文件格式版本。
const CurrentVersion = 1

// MaxNoteLen 是备注的最大长度（字符数）。
const MaxNoteLen = 200

// 条目类型。与 Box API 的 type 字段一致。
const (
	TypeFolder  = "folder"
	TypeFile    = "file"
	TypeWebLink = "web_link"
)

// Key 标识一个 Box 条目。必须带类型：Box 的文件 ID 和文件夹 ID 不保证互不相同。
type Key struct {
	Type string
	ID   string
}

// String 返回文件里使用的键，如 "folder:987654"。
func (k Key) String() string { return k.Type + ":" + k.ID }

// Mark 是一个条目上的标记。Note 为空且 Fav 为 false 的记录不保存。
type Mark struct {
	Name      string    `json:"name,omitempty"` // 快照：做标记时或最近一次见到时的名称
	Path      string    `json:"path,omitempty"` // 快照：所在文件夹的路径，如 "/dev/data/ch"
	Note      string    `json:"note,omitempty"`
	Fav       bool      `json:"fav,omitempty"`
	FavAt     time.Time `json:"favAt,omitzero"`
	UpdatedAt time.Time `json:"updatedAt,omitzero"`
	Missing   bool      `json:"missing,omitempty"` // 最近一次按 ID 查找时 Box 回答“不存在”
}

func (m Mark) empty() bool { return m.Note == "" && !m.Fav }

// Entry 是 Scope.All 返回的一条记录。
type Entry struct {
	Key  Key
	Mark Mark
}

// NormalizeNote 规范化用户输入的备注：换行、制表符等控制字符换成空格，去掉首尾空白，
// 超过 MaxNoteLen 个字符的部分截掉。
func NormalizeNote(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > MaxNoteLen {
		s = strings.TrimSpace(string([]rune(s)[:MaxNoteLen]))
	}
	return s
}

// ---- 文件格式 ----

type fileData struct {
	Version int                  `json:"version"`
	Scopes  map[string]fileScope `json:"scopes"`
}

type fileScope struct {
	Items map[string]Mark `json:"items"`
}

// data 是内存中的全部标记：作用域 → 记录键（"类型:ID"）→ 标记。
// 记录键直接用文件里的字符串，这样文件里有程序不认识的键时也能原样写回。
type data map[string]map[string]Mark

func (d data) clone() data {
	c := make(data, len(d))
	for scope, items := range d {
		m := make(map[string]Mark, len(items))
		for k, v := range items {
			m[k] = v
		}
		c[scope] = m
	}
	return c
}

func (d data) count() int {
	n := 0
	for _, items := range d {
		n += len(items)
	}
	return n
}

func (d data) get(scope, key string) (Mark, bool) {
	m, ok := d[scope][key]
	return m, ok
}

func (d data) put(scope, key string, m Mark) {
	if m.empty() {
		d.del(scope, key)
		return
	}
	items := d[scope]
	if items == nil {
		items = make(map[string]Mark)
		d[scope] = items
	}
	items[key] = m
}

func (d data) del(scope, key string) {
	items := d[scope]
	if items == nil {
		return
	}
	delete(items, key)
	if len(items) == 0 {
		delete(d, scope)
	}
}

// decode 解析文件内容。空记录被丢弃。
func decode(raw []byte) (data, int, error) {
	var f fileData
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, 0, err
	}
	if f.Version == 0 {
		f.Version = CurrentVersion // 手工编辑时漏写了版本号
	}
	d := make(data, len(f.Scopes))
	for scope, s := range f.Scopes {
		for k, m := range s.Items {
			d.put(scope, k, m)
		}
	}
	return d, f.Version, nil
}

// peekVersion 只读出文件的版本号；读不出时返回 0。
func peekVersion(raw []byte) int {
	var v struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return 0
	}
	return v.Version
}

func encode(d data) ([]byte, error) {
	f := fileData{Version: CurrentVersion, Scopes: make(map[string]fileScope, len(d))}
	for scope, items := range d {
		if len(items) > 0 {
			f.Scopes[scope] = fileScope{Items: items}
		}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ---- Store ----

type recKey struct{ scope, key string }

// fileStat 记录文件的状态，用来判断它有没有被别的进程改过（二期设计 §3.5）。
type fileStat struct {
	exists bool
	mod    int64
	size   int64
}

func statFile(path string) (fileStat, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fileStat{}, nil
	}
	if err != nil {
		return fileStat{}, err
	}
	return fileStat{exists: true, mod: fi.ModTime().UnixNano(), size: fi.Size()}, nil
}

// Store 是全部标记及其所在的文件。
type Store struct {
	path     string
	data     data              // 内存中的标记（UI 线程）
	dirty    map[recKey]uint64 // 自上次成功保存以来改过的记录 → 改动序号
	seq      uint64
	readOnly bool
	tooNew   int    // 文件的版本号比程序新时为该版本号
	raw      []byte // 启动时成功读入的文件内容，用于生成 .bak；只读不改
	now      func() time.Time

	// 写盘一侧（后台协程，持有 wmu 时访问）
	wmu   sync.Mutex
	wdata data     // 本进程所知的磁盘内容：最近一次读入或写出的
	wstat fileStat // 当时文件的状态
}

// LoadReport 描述 Open 时遇到的异常，由界面提示用户。没有异常时各字段为零值。
type LoadReport struct {
	// ReadErr 是读取文件本身的错误（文件不存在不算）。此时标记只读，以免覆盖读不了的文件。
	ReadErr error
	// Corrupt 是文件内容解析失败的原因。
	Corrupt error
	// RenamedTo 是损坏的文件被改成的名字（不含目录）。改名失败时为空，标记只读。
	RenamedTo string
	RenameErr error
	// Restored 是从 .bak 恢复的记录数；-1 表示没有可用的备份。只在 Corrupt 非 nil 时有意义。
	Restored int
	// TooNew 是文件的版本号（比程序认识的新时），否则为 0。此时标记只读。
	TooNew int
}

// Open 读入标记文件。文件不存在时得到空的 Store。返回的 Store 总是可用的；
// 遇到的问题写在 LoadReport 里（二期设计 §3.4）。
func Open(path string) (*Store, LoadReport) {
	s := &Store{path: path, data: data{}, dirty: map[recKey]uint64{}, now: time.Now}
	var rep LoadReport

	raw, st, err := readWithStat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.wdata = data{}
		return s, rep
	case err != nil:
		rep.ReadErr = err
		s.readOnly = true
		s.wdata = data{}
		return s, rep
	}

	d, ver, derr := decode(raw)
	if derr == nil {
		s.data, s.wdata, s.wstat = d, d.clone(), st
		if ver > CurrentVersion {
			s.readOnly, s.tooNew, rep.TooNew = true, ver, ver
		} else {
			s.raw = raw
		}
		return s, rep
	}
	if v := peekVersion(raw); v > CurrentVersion {
		// 新版程序写的、本程序解析不了的格式：不是损坏，原样保留，标记只读
		s.readOnly, s.tooNew, rep.TooNew = true, v, v
		s.wdata, s.wstat = data{}, st
		return s, rep
	}

	// 文件损坏：改名保留现场，再尝试从备份恢复。绝不用空内容覆盖原文件。
	rep.Corrupt = derr
	rep.Restored = -1
	corrupt, rerr := renameCorrupt(path, time.Now())
	if rerr != nil {
		rep.RenameErr = rerr
		s.readOnly = true
		s.wdata, s.wstat = data{}, st
		return s, rep
	}
	rep.RenamedTo = filepath.Base(corrupt)
	s.wdata = data{}
	if bak, err := os.ReadFile(path + ".bak"); err == nil {
		if bd, bver, err := decode(bak); err == nil && bver <= CurrentVersion {
			s.data = bd
			rep.Restored = bd.count()
		}
	}
	// 把恢复的内容写回 marks.json；写不进去就把全部记录标为待保存，之后再试
	if s.data.count() > 0 {
		if b, err := encode(s.data); err == nil && writeAtomic(path, b) == nil {
			s.wdata = s.data.clone()
		} else {
			for scope, items := range s.data {
				for k := range items {
					s.markDirty(scope, k)
				}
			}
		}
	}
	s.wstat, _ = statFile(path)
	return s, rep
}

func readWithStat(path string) ([]byte, fileStat, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fileStat{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fileStat{}, err
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, fileStat{}, err
	}
	return raw, fileStat{exists: true, mod: fi.ModTime().UnixNano(), size: fi.Size()}, nil
}

// renameCorrupt 把损坏的文件改名为 marks.corrupt-<时间>.json，返回新的路径。
func renameCorrupt(path string, now time.Time) (string, error) {
	dir := filepath.Dir(path)
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	stamp := now.Format("20060102-150405")
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("%s.corrupt-%s.json", base, stamp)
		if i > 0 {
			name = fmt.Sprintf("%s.corrupt-%s-%d.json", base, stamp, i)
		}
		target := filepath.Join(dir, name)
		if _, err := os.Lstat(target); err == nil {
			continue
		}
		if err := os.Rename(path, target); err != nil {
			return "", err
		}
		return target, nil
	}
	return "", errors.New("marks: no free name for corrupt file")
}

// writeAtomic 先写同目录下的临时文件再改名，避免中途失败留下半个文件。
// 别的进程正好在读这个文件时改名可能失败，所以短暂重试几次。
func writeAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	for i := 0; ; i++ {
		err = os.Rename(tmp, path)
		if err == nil || i >= 4 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// Path 返回标记文件的位置。
func (s *Store) Path() string { return s.path }

// ReadOnly 报告本次运行中标记是否只读（文件版本比程序新、文件读不了或损坏后改名失败）。
func (s *Store) ReadOnly() bool { return s.readOnly }

// TooNew 返回文件的版本号（比程序认识的新时），否则为 0。
func (s *Store) TooNew() int { return s.tooNew }

// Len 返回全部作用域的记录总数。
func (s *Store) Len() int { return s.data.count() }

// HasUnsaved 报告是否有尚未成功写盘的改动。
func (s *Store) HasUnsaved() bool { return len(s.dirty) > 0 }

// WriteBackup 把启动时读到的内容另存为 marks.json.bak（二期设计 §3.4）。
// 可以在后台协程调用；启动时没有成功读入文件则什么也不做。
func (s *Store) WriteBackup() error {
	if s.raw == nil {
		return nil
	}
	return writeAtomic(s.path+".bak", s.raw)
}

func (s *Store) markDirty(scope, key string) {
	s.seq++
	s.dirty[recKey{scope, key}] = s.seq
}

// Scope 返回某个作用域的视图。作用域不存在时也可以使用：第一次写入时创建。
func (s *Store) Scope(id string) *Scope { return &Scope{s: s, id: id} }

// ---- Scope ----

// Scope 是一个作用域（一个 Box 企业）里的标记。它只是 Store 上的视图，
// Store 合并了磁盘内容之后依然有效。
type Scope struct {
	s  *Store
	id string
}

// ID 返回作用域的键，如 "ent:123456"。
func (sc *Scope) ID() string { return sc.id }

// Len 返回本作用域的记录数。
func (sc *Scope) Len() int { return len(sc.s.data[sc.id]) }

// Get 返回条目的标记。
func (sc *Scope) Get(k Key) (Mark, bool) {
	items := sc.s.data[sc.id]
	if items == nil {
		return Mark{}, false
	}
	m, ok := items[k.String()]
	return m, ok
}

// update 对一条记录应用修改；有变化时记为待保存并返回 true。只读时什么也不做。
func (sc *Scope) update(k Key, fn func(m *Mark)) bool {
	if sc.s.readOnly {
		return false
	}
	key := k.String()
	old, _ := sc.s.data.get(sc.id, key)
	m := old
	fn(&m)
	if m == old {
		return false
	}
	sc.s.data.put(sc.id, key, m)
	sc.s.markDirty(sc.id, key)
	return true
}

// snapshot 更新名称和路径的快照（空值不覆盖）。
func snapshot(m *Mark, name, path string) {
	if name != "" {
		m.Name = name
	}
	if path != "" {
		m.Path = path
	}
}

// SetNote 设置备注；note 为空表示清除。note 应已经过 NormalizeNote。
// 同时更新名称和路径的快照。返回是否有变化。
// 不清除“不存在”标志：编辑可能来自“查看收藏夹”对话框，那里的条目此刻未必存在；
// 这个标志只在再次见到条目时由 Touch 清除（二期设计 §3.2）。
func (sc *Scope) SetNote(k Key, name, path, note string) bool {
	now := sc.s.now().Truncate(time.Second)
	return sc.update(k, func(m *Mark) {
		if m.Note == note {
			return // 备注没有变化：什么也不改（快照由 Touch 负责更新）
		}
		m.Note = note
		snapshot(m, name, path)
		m.UpdatedAt = now
	})
}

// SetFav 收藏或取消收藏，同时更新名称和路径的快照。返回是否有变化。
// 与 SetNote 一样不清除“不存在”标志。
func (sc *Scope) SetFav(k Key, name, path string, fav bool) bool {
	now := sc.s.now().Truncate(time.Second)
	return sc.update(k, func(m *Mark) {
		if m.Fav == fav {
			return
		}
		m.Fav = fav
		if fav {
			m.FavAt = now
		} else {
			m.FavAt = time.Time{}
		}
		snapshot(m, name, path)
		m.UpdatedAt = now
	})
}

// Touch 在见到条目时更新名称和路径的快照、清除“不存在”标志（二期设计 §3.6）。
// 只对已有的记录生效；不改变更新时间。返回是否有变化。
func (sc *Scope) Touch(k Key, name, path string) bool {
	if _, ok := sc.Get(k); !ok {
		return false
	}
	return sc.update(k, func(m *Mark) {
		snapshot(m, name, path)
		m.Missing = false
	})
}

// SetMissing 记下“最近一次按 ID 查找时 Box 回答不存在”。只对已有的记录生效。
func (sc *Scope) SetMissing(k Key) bool {
	if _, ok := sc.Get(k); !ok {
		return false
	}
	return sc.update(k, func(m *Mark) { m.Missing = true })
}

// Remove 删除一条记录（收藏和备注一起）。返回是否有变化。
func (sc *Scope) Remove(k Key) bool {
	if sc.s.readOnly {
		return false
	}
	key := k.String()
	if _, ok := sc.s.data.get(sc.id, key); !ok {
		return false
	}
	sc.s.data.del(sc.id, key)
	sc.s.markDirty(sc.id, key)
	return true
}

// All 返回本作用域的全部记录，按键排序。键的格式不认识的记录不返回。
func (sc *Scope) All() []Entry {
	items := sc.s.data[sc.id]
	out := make([]Entry, 0, len(items))
	for k, m := range items {
		typ, id, ok := strings.Cut(k, ":")
		if !ok || typ == "" || id == "" {
			continue
		}
		out = append(out, Entry{Key: Key{Type: typ, ID: id}, Mark: m})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key.String() < out[j].Key.String() })
	return out
}

// ---- 保存 ----

type jobRec struct {
	seq  uint64
	mark Mark
	ok   bool // false 表示这条记录已被删除
}

// SaveJob 是一次保存：自上次成功保存以来改过的那些记录在某一刻的内容。
type SaveJob struct {
	s    *Store
	recs map[recKey]jobRec
}

// SaveResult 是 SaveJob.Write 的结果。
type SaveResult struct {
	// Data 非 nil 表示磁盘上的文件被别的进程改过，这是合并之后写盘的全部内容，
	// 由 Finish 换进内存（二期设计 §3.5）。
	Data data
	// TooNew 非 0 表示磁盘上的文件已被新版程序改写：没有写盘，标记应转为只读。
	TooNew int
	// CorruptRenamed 非空表示磁盘上的文件损坏，已改成这个名字保留，再写入本进程所知的内容。
	CorruptRenamed string
}

// Merged 报告这次保存是否合并了别的进程的改动。
func (r *SaveResult) Merged() bool { return r != nil && r.Data != nil }

// Pending 取出待保存的改动（UI 线程）。没有改动或标记只读时返回 nil。
// 改动在 Finish 确认写盘成功之后才从“待保存”里去掉，所以被更新的任务取代、
// 或者写盘失败的改动会留到下一次保存。
func (s *Store) Pending() *SaveJob {
	if len(s.dirty) == 0 || s.readOnly {
		return nil
	}
	j := &SaveJob{s: s, recs: make(map[recKey]jobRec, len(s.dirty))}
	for k, seq := range s.dirty {
		m, ok := s.data.get(k.scope, k.key)
		j.recs[k] = jobRec{seq: seq, mark: m, ok: ok}
	}
	return j
}

// Write 写盘（可在后台协程执行）。以本进程所知的磁盘内容为基础，套上这次的改动；
// 文件被别的进程改过时先重新读入它作为基础（二期设计 §3.5）。
func (j *SaveJob) Write() (*SaveResult, error) {
	s := j.s
	s.wmu.Lock()
	defer s.wmu.Unlock()

	res := &SaveResult{}
	cur, err := statFile(s.path)
	if err != nil {
		return nil, err
	}
	base := s.wdata
	if cur != s.wstat && cur.exists {
		raw, err := os.ReadFile(s.path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if err == nil {
			d, ver, derr := decode(raw)
			switch {
			case derr == nil && ver > CurrentVersion:
				return &SaveResult{TooNew: ver}, nil
			case derr == nil:
				base = d
				res.Data = data{} // 标记“发生了合并”，内容在下面填
			default:
				if v := peekVersion(raw); v > CurrentVersion {
					return &SaveResult{TooNew: v}, nil
				}
				corrupt, rerr := renameCorrupt(s.path, time.Now())
				if rerr != nil {
					return nil, rerr
				}
				res.CorruptRenamed = filepath.Base(corrupt)
			}
		}
	}
	// 文件被删掉了（cur.exists 为 false）：仍以本进程所知的内容为基础写回，不丢记录

	out := base.clone()
	for k, r := range j.recs {
		if r.ok {
			out.put(k.scope, k.key, r.mark)
		} else {
			out.del(k.scope, k.key)
		}
	}
	b, err := encode(out)
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(s.path, b); err != nil {
		return nil, err
	}
	s.wdata = out
	s.wstat, _ = statFile(s.path)
	if res.Data != nil {
		res.Data = out.clone()
	}
	return res, nil
}

// Finish 在写盘成功后于 UI 线程调用：去掉已经写盘、之后没有再改过的待保存记录；
// 发生了合并时把合并结果换进内存，并重新套上快照之后本进程新做的改动。
// 返回内存中的标记（或只读状态）是否因此变化。
func (s *Store) Finish(j *SaveJob, res *SaveResult) bool {
	if res == nil {
		return false
	}
	if res.TooNew > 0 {
		s.readOnly, s.tooNew = true, res.TooNew
		return true
	}
	for k, r := range j.recs {
		if s.dirty[k] == r.seq {
			delete(s.dirty, k)
		}
	}
	if res.Data == nil {
		return false
	}
	merged := res.Data
	for k := range s.dirty {
		if m, ok := s.data.get(k.scope, k.key); ok {
			merged.put(k.scope, k.key, m)
		} else {
			merged.del(k.scope, k.key)
		}
	}
	s.data = merged
	return true
}
