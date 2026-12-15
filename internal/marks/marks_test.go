package marks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	kFolder = Key{Type: TypeFolder, ID: "987654"}
	kFile   = Key{Type: TypeFile, ID: "23523"}
	kOther  = Key{Type: TypeFile, ID: "555"}
)

func tempPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "marks.json")
}

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, rep := Open(path)
	if rep.ReadErr != nil || rep.Corrupt != nil || rep.TooNew != 0 {
		t.Fatalf("意外的读入报告: %+v", rep)
	}
	return s
}

// save 执行一次完整的保存（Pending → Write → Finish），返回 Finish 的结果。
func save(t *testing.T, s *Store) (*SaveResult, bool) {
	t.Helper()
	j := s.Pending()
	if j == nil {
		t.Fatal("应有待保存的改动")
	}
	res, err := j.Write()
	if err != nil {
		t.Fatalf("写盘失败: %v", err)
	}
	return res, s.Finish(j, res)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, path string) fileData {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f fileData
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("文件不是合法的 JSON: %v\n%s", err, raw)
	}
	return f
}

func note(sc *Scope, k Key) string {
	m, _ := sc.Get(k)
	return m.Note
}

func TestNormalizeNote(t *testing.T) {
	cases := map[string]string{
		"  abc  ":                "abc",
		"a\r\nb":                 "a b",
		"a\nb\tc":                "a b c",
		"\t\r\n":                 "",
		"回归　数据":                  "回归　数据", // 全角空格不是控制字符，保留
		strings.Repeat("あ", 250): strings.Repeat("あ", MaxNoteLen),
	}
	for in, want := range cases {
		if got := NormalizeNote(in); got != want {
			t.Errorf("NormalizeNote(%q) = %q，应为 %q", in, got, want)
		}
	}
	// 截断后尾部的空白也要去掉
	in := strings.Repeat("a", MaxNoteLen-1) + "  b"
	if got := NormalizeNote(in); got != strings.Repeat("a", MaxNoteLen-1) {
		t.Errorf("截断后应去掉尾部空白: %q", got)
	}
}

func TestOpenMissingFileIsEmpty(t *testing.T) {
	s := open(t, tempPath(t))
	if s.Len() != 0 || s.ReadOnly() || s.Pending() != nil {
		t.Fatal("文件不存在时应得到空的、可写的 Store")
	}
}

func TestRoundTrip(t *testing.T) {
	path := tempPath(t)
	s := open(t, path)
	s.now = func() time.Time { return time.Date(2026, 12, 3, 10, 15, 2, 123456789, time.UTC) }
	sc := s.Scope("ent:1")
	if !sc.SetNote(kFolder, "20240614", "/dev/data/ch", "回归用") {
		t.Fatal("设置备注应返回 true")
	}
	if sc.SetNote(kFolder, "20240614", "/dev/data/ch", "回归用") {
		t.Error("备注相同时不应算作变化")
	}
	sc.SetFav(kFile, "a.zip", "/dev/data/md", true)
	if res, changed := save(t, s); res.Merged() || changed {
		t.Error("没有别的进程时不应发生合并")
	}
	if s.HasUnsaved() || s.Pending() != nil {
		t.Error("保存成功后不应再有待保存的改动")
	}

	r := open(t, path)
	m, ok := r.Scope("ent:1").Get(kFolder)
	if !ok || m.Note != "回归用" || m.Name != "20240614" || m.Path != "/dev/data/ch" {
		t.Fatalf("重新读入后的记录不对: %+v", m)
	}
	if !m.UpdatedAt.Equal(time.Date(2026, 12, 3, 10, 15, 2, 0, time.UTC)) {
		t.Errorf("更新时间应截到秒: %v", m.UpdatedAt)
	}
	if f, _ := r.Scope("ent:1").Get(kFile); !f.Fav || f.FavAt.IsZero() || f.Note != "" {
		t.Errorf("收藏记录不对: %+v", f)
	}

	// 文件格式：版本号、作用域、"类型:ID" 键
	fd := readJSON(t, path)
	if fd.Version != CurrentVersion {
		t.Errorf("版本号 = %d", fd.Version)
	}
	if _, ok := fd.Scopes["ent:1"].Items["folder:987654"]; !ok {
		t.Errorf("记录键应为 folder:987654: %+v", fd.Scopes)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), `"missing"`) || strings.Contains(string(raw), `"favAt": "0001`) {
		t.Errorf("零值字段不应写入文件:\n%s", raw)
	}
	// 不应残留临时文件
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("残留临时文件 %s", e.Name())
		}
	}
}

func TestEmptyRecordsAreDropped(t *testing.T) {
	path := tempPath(t)
	s := open(t, path)
	sc := s.Scope("ent:1")
	sc.SetNote(kFolder, "f", "/", "x")
	sc.SetFav(kFolder, "f", "/", true)
	save(t, s)

	sc.SetNote(kFolder, "", "", "")
	if _, ok := sc.Get(kFolder); !ok {
		t.Fatal("还有收藏，记录应保留")
	}
	sc.SetFav(kFolder, "", "", false)
	if _, ok := sc.Get(kFolder); ok {
		t.Fatal("既没有备注也没有收藏，记录应删除")
	}
	save(t, s)
	if fd := readJSON(t, path); len(fd.Scopes) != 0 {
		t.Errorf("空的作用域不应留在文件里: %+v", fd.Scopes)
	}
	// 文件里本来就有的空记录在读入时丢弃
	writeFile(t, path, `{"version":1,"scopes":{"ent:1":{"items":{"file:1":{"name":"x"}}}}}`)
	if open(t, path).Len() != 0 {
		t.Error("空记录应在读入时丢弃")
	}
}

func TestScopesAreIsolated(t *testing.T) {
	s := open(t, tempPath(t))
	s.Scope("ent:1").SetNote(kFile, "a", "/", "企业 1")
	s.Scope("ent:2").SetNote(kFile, "a", "/", "企业 2")
	if note(s.Scope("ent:1"), kFile) != "企业 1" || note(s.Scope("ent:2"), kFile) != "企业 2" {
		t.Error("不同作用域的标记应互不影响")
	}
	if _, ok := s.Scope("ent:3").Get(kFile); ok {
		t.Error("没有写过的作用域应为空")
	}
	// 同一 ID 的文件和文件夹是两条记录
	s.Scope("ent:1").SetNote(Key{Type: TypeFolder, ID: kFile.ID}, "d", "/", "文件夹")
	if note(s.Scope("ent:1"), kFile) != "企业 1" {
		t.Error("类型不同的同 ID 条目应是两条记录")
	}
}

func TestToleratesMissingFields(t *testing.T) {
	path := tempPath(t)
	writeFile(t, path, `{"scopes":{"ent:1":{"items":{"file:1":{"note":"n"},"odd-key":{"note":"keep"}}}}}`)
	s := open(t, path)
	if note(s.Scope("ent:1"), Key{Type: TypeFile, ID: "1"}) != "n" {
		t.Fatal("缺少版本号和其他字段时应照常读入")
	}
	if all := s.Scope("ent:1").All(); len(all) != 1 {
		t.Errorf("All 只返回能解析的键: %+v", all)
	}
	// 不认识的键原样写回
	s.Scope("ent:1").SetNote(kOther, "o", "/", "x")
	save(t, s)
	if _, ok := readJSON(t, path).Scopes["ent:1"].Items["odd-key"]; !ok {
		t.Error("不认识的键应原样写回")
	}
}

func TestTouchAndMissing(t *testing.T) {
	s := open(t, tempPath(t))
	sc := s.Scope("ent:1")
	if sc.Touch(kFile, "a", "/x") || sc.SetMissing(kFile) {
		t.Fatal("没有记录时 Touch / SetMissing 不应创建记录")
	}
	sc.SetNote(kFile, "a", "/x", "n")
	save(t, s)
	before, _ := sc.Get(kFile)

	if sc.Touch(kFile, "a", "/x") {
		t.Error("名称和路径都没变时不应产生改动")
	}
	if !sc.SetMissing(kFile) || !sc.Touch(kFile, "a", "/x") {
		t.Error("清除“不存在”标志应算作变化")
	}
	if !sc.Touch(kFile, "b", "/y") {
		t.Fatal("名称变化应算作变化")
	}
	m, _ := sc.Get(kFile)
	if m.Name != "b" || m.Path != "/y" || m.Missing || !m.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("Touch 只更新快照，不改更新时间: %+v", m)
	}

	// 编辑备注、收藏不清除“不存在”：它们可能来自“查看收藏夹”对话框，条目此刻未必存在
	sc.SetMissing(kFile)
	if !sc.SetNote(kFile, "b", "/y", "改") || !sc.SetFav(kFile, "b", "/y", true) {
		t.Fatal("备注和收藏的变化应算作变化")
	}
	if m, _ := sc.Get(kFile); !m.Missing || m.Note != "改" || !m.Fav {
		t.Errorf("“不存在”标志应保留到再次见到条目时: %+v", m)
	}
}

func TestCorruptFileIsRenamedAndRestoredFromBackup(t *testing.T) {
	path := tempPath(t)
	s := open(t, path)
	s.Scope("ent:1").SetNote(kFile, "a", "/", "备份里的")
	save(t, s)
	s = open(t, path)
	if err := s.WriteBackup(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, `{"version":1,"scopes":{`) // 改坏

	r, rep := Open(path)
	if rep.Corrupt == nil || rep.Restored != 1 || rep.RenamedTo == "" || r.ReadOnly() {
		t.Fatalf("应改名并从备份恢复: %+v", rep)
	}
	if !strings.HasPrefix(rep.RenamedTo, "marks.corrupt-") || !strings.HasSuffix(rep.RenamedTo, ".json") {
		t.Errorf("改名后的文件名: %s", rep.RenamedTo)
	}
	if raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), rep.RenamedTo)); err != nil || string(raw) != `{"version":1,"scopes":{` {
		t.Error("损坏的文件应原样保留")
	}
	if note(r.Scope("ent:1"), kFile) != "备份里的" {
		t.Error("应从 .bak 恢复内容")
	}
	// 恢复的内容立即写回 marks.json，下次启动不会是空的
	if open(t, path).Len() != 1 {
		t.Error("恢复的内容应写回 marks.json")
	}
}

func TestCorruptFileWithoutBackup(t *testing.T) {
	path := tempPath(t)
	writeFile(t, path, "not json")
	s, rep := Open(path)
	if rep.Corrupt == nil || rep.Restored != -1 || s.Len() != 0 || s.ReadOnly() {
		t.Fatalf("没有备份时应从空白开始: %+v", rep)
	}
	if raw, _ := os.ReadFile(filepath.Join(filepath.Dir(path), rep.RenamedTo)); string(raw) != "not json" {
		t.Error("损坏的文件应原样保留，不被覆盖")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("没有可恢复的内容时不应写出空的 marks.json")
	}
	// 之后照常保存
	s.Scope("ent:1").SetNote(kFile, "a", "/", "新的")
	save(t, s)
	if open(t, path).Len() != 1 {
		t.Error("之后的保存应正常写盘")
	}
}

func TestNewerVersionIsReadOnly(t *testing.T) {
	path := tempPath(t)
	content := `{"version":2,"scopes":{"ent:1":{"items":{"file:23523":{"note":"新版写的","tags":["x"]}}}}}`
	writeFile(t, path, content)
	s, rep := Open(path)
	if rep.TooNew != 2 || !s.ReadOnly() || s.TooNew() != 2 {
		t.Fatalf("版本过新时应只读: %+v", rep)
	}
	if note(s.Scope("ent:1"), kFile) != "新版写的" {
		t.Error("版本过新时仍应能显示")
	}
	if s.Scope("ent:1").SetNote(kFile, "a", "/", "改") || s.Scope("ent:1").Remove(kFile) || s.Pending() != nil {
		t.Error("只读时不应接受修改")
	}
	if err := s.WriteBackup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Error("版本过新的文件不应写成本程序的备份")
	}
	if raw, _ := os.ReadFile(path); string(raw) != content {
		t.Error("版本过新的文件不应被改动")
	}

	// 新版格式本程序解析不了：同样只读，不当成损坏
	writeFile(t, path, `{"version":3,"scopes":["new","format"]}`)
	s, rep = Open(path)
	if rep.TooNew != 3 || rep.Corrupt != nil || !s.ReadOnly() {
		t.Fatalf("解析不了的新版文件不应当成损坏: %+v", rep)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("解析不了的新版文件不应被改名")
	}
}

func TestWriteBackup(t *testing.T) {
	path := tempPath(t)
	writeFile(t, path, `{"version":1,"scopes":{"ent:1":{"items":{"file:1":{"note":"n"}}}}}`)
	s := open(t, path)
	if err := s.WriteBackup(); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path + ".bak")
	if !strings.Contains(string(raw), `"note":"n"`) {
		t.Errorf(".bak 应是启动时读到的原始内容: %s", raw)
	}
	// 文件不存在时不生成 .bak
	empty := open(t, tempPath(t))
	if err := empty.WriteBackup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(empty.Path() + ".bak"); !os.IsNotExist(err) {
		t.Error("没有读到文件时不应生成 .bak")
	}
}

// ---- 多进程（二期设计 §3.5）----

// touchLater 确保下一次写盘后文件的修改时间与之前不同（有的文件系统时间精度较粗）。
func touchLater(t *testing.T, path string) {
	t.Helper()
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
}

func TestMergeKeepsOtherProcessChanges(t *testing.T) {
	path := tempPath(t)
	a := open(t, path)
	b := open(t, path)

	a.Scope("ent:1").SetNote(kFile, "a", "/", "A 写的")
	save(t, a)

	b.Scope("ent:1").SetNote(kFolder, "f", "/", "B 写的")
	res, changed := save(t, b)
	if !res.Merged() || !changed {
		t.Fatal("文件被别的进程改过，应发生合并")
	}
	if note(b.Scope("ent:1"), kFile) != "A 写的" {
		t.Error("合并后 B 的内存里应有 A 的改动")
	}
	r := open(t, path)
	if note(r.Scope("ent:1"), kFile) != "A 写的" || note(r.Scope("ent:1"), kFolder) != "B 写的" {
		t.Error("两个进程改的不同记录都应保留")
	}

	// A 再保存一次：同样合并进 B 的改动
	touchLater(t, path)
	a.Scope("ent:1").SetNote(kOther, "o", "/", "A 又写的")
	if res, _ := save(t, a); !res.Merged() {
		t.Fatal("A 应发现文件被改过")
	}
	if note(a.Scope("ent:1"), kFolder) != "B 写的" {
		t.Error("A 合并后应看到 B 的改动")
	}
}

func TestMergeLastWriterWinsOnSameRecord(t *testing.T) {
	path := tempPath(t)
	a := open(t, path)
	b := open(t, path)
	a.Scope("ent:1").SetNote(kFile, "a", "/", "A")
	save(t, a)
	b.Scope("ent:1").SetNote(kFile, "a", "/", "B")
	save(t, b)
	if note(open(t, path).Scope("ent:1"), kFile) != "B" {
		t.Error("同一条记录应以后保存的为准")
	}
}

func TestMergeDoesNotResurrectLocalDeletion(t *testing.T) {
	path := tempPath(t)
	s := open(t, path)
	s.Scope("ent:1").SetNote(kFile, "a", "/", "要删的")
	s.Scope("ent:1").SetNote(kOther, "o", "/", "留着")
	save(t, s)

	a := open(t, path)
	b := open(t, path)
	b.Scope("ent:1").SetNote(kFolder, "f", "/", "B 新加的")
	save(t, b) // 文件里仍有 kFile

	a.Scope("ent:1").Remove(kFile)
	if res, _ := save(t, a); !res.Merged() {
		t.Fatal("应发生合并")
	}
	r := open(t, path)
	if _, ok := r.Scope("ent:1").Get(kFile); ok {
		t.Error("本进程删除的记录不应被合并回来")
	}
	if note(r.Scope("ent:1"), kFolder) != "B 新加的" || note(r.Scope("ent:1"), kOther) != "留着" {
		t.Error("其余记录应保留")
	}
}

func TestChangesAfterSnapshotSurviveMerge(t *testing.T) {
	path := tempPath(t)
	a := open(t, path)
	b := open(t, path)
	b.Scope("ent:1").SetNote(kOther, "o", "/", "B")
	save(t, b)

	a.Scope("ent:1").SetNote(kFile, "a", "/", "第一次")
	j := a.Pending()
	// 快照之后、写盘结果回来之前，用户又改了
	a.Scope("ent:1").SetNote(kFile, "a", "/", "第二次")
	a.Scope("ent:1").SetNote(kFolder, "f", "/", "新的")
	res, err := j.Write()
	if err != nil {
		t.Fatal(err)
	}
	a.Finish(j, res)

	sc := a.Scope("ent:1")
	if note(sc, kFile) != "第二次" || note(sc, kFolder) != "新的" || note(sc, kOther) != "B" {
		t.Errorf("合并后应保留快照之后的改动并带上别的进程的改动: file=%q folder=%q other=%q",
			note(sc, kFile), note(sc, kFolder), note(sc, kOther))
	}
	if !a.HasUnsaved() {
		t.Fatal("快照之后的改动仍应待保存")
	}
	save(t, a)
	r := open(t, path).Scope("ent:1")
	if note(r, kFile) != "第二次" || note(r, kFolder) != "新的" || note(r, kOther) != "B" {
		t.Error("最终写盘的内容不对")
	}
}

func TestLaterJobKeepsMergedChanges(t *testing.T) {
	// job1 合并了别的进程的改动；job2 在 job1 的结果换进内存之前就已创建。
	// job2 写盘时不能把别的进程的改动冲掉。
	path := tempPath(t)
	a := open(t, path)
	b := open(t, path)
	b.Scope("ent:1").SetNote(kOther, "o", "/", "B")
	save(t, b)

	a.Scope("ent:1").SetNote(kFile, "a", "/", "1")
	j1 := a.Pending()
	a.Scope("ent:1").SetNote(kFolder, "f", "/", "2")
	j2 := a.Pending()
	r1, err := j1.Write()
	if err != nil {
		t.Fatal(err)
	}
	r2, err := j2.Write()
	if err != nil {
		t.Fatal(err)
	}
	a.Finish(j1, r1)
	a.Finish(j2, r2)
	r := open(t, path).Scope("ent:1")
	if note(r, kOther) != "B" || note(r, kFile) != "1" || note(r, kFolder) != "2" {
		t.Errorf("后一次写盘冲掉了合并进来的改动: other=%q file=%q folder=%q", note(r, kOther), note(r, kFile), note(r, kFolder))
	}
	if a.HasUnsaved() {
		t.Error("两次保存之后不应再有待保存的改动")
	}
}

func TestWriteFailureKeepsChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "marks.json")
	s := open(t, path)
	s.Scope("ent:1").SetNote(kFile, "a", "/", "n")
	// 让目标路径变成一个目录：写盘必然失败
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	j := s.Pending()
	if _, err := j.Write(); err == nil {
		t.Fatal("应写盘失败")
	}
	if !s.HasUnsaved() || s.Pending() == nil {
		t.Fatal("写盘失败后改动应保留，留待下次保存")
	}
	os.Remove(path)
	save(t, s)
	if open(t, path).Len() != 1 {
		t.Error("下次保存应写入")
	}
}

func TestDeletedFileIsRewrittenWithKnownContent(t *testing.T) {
	path := tempPath(t)
	s := open(t, path)
	s.Scope("ent:1").SetNote(kFile, "a", "/", "旧的")
	save(t, s)
	os.Remove(path)
	s.Scope("ent:1").SetNote(kOther, "o", "/", "新的")
	save(t, s)
	r := open(t, path).Scope("ent:1")
	if note(r, kFile) != "旧的" || note(r, kOther) != "新的" {
		t.Error("文件被删掉后应写回本进程所知的全部内容")
	}
}

func TestNewerVersionAppearsWhileRunning(t *testing.T) {
	path := tempPath(t)
	s := open(t, path)
	s.Scope("ent:1").SetNote(kFile, "a", "/", "n")
	save(t, s)
	newer := `{"version":2,"scopes":{}}`
	writeFile(t, path, newer)
	touchLater(t, path)

	s.Scope("ent:1").SetNote(kOther, "o", "/", "x")
	j := s.Pending()
	res, err := j.Write()
	if err != nil {
		t.Fatal(err)
	}
	if res.TooNew != 2 || !s.Finish(j, res) || !s.ReadOnly() {
		t.Fatal("磁盘上出现新版文件时应转为只读")
	}
	if raw, _ := os.ReadFile(path); string(raw) != newer {
		t.Error("新版程序写的文件不应被覆盖")
	}
}

func TestCorruptFileOnDiskDuringSave(t *testing.T) {
	path := tempPath(t)
	s := open(t, path)
	s.Scope("ent:1").SetNote(kFile, "a", "/", "n")
	save(t, s)
	writeFile(t, path, "garbage")
	touchLater(t, path)

	s.Scope("ent:1").SetNote(kOther, "o", "/", "x")
	res, _ := save(t, s)
	if res.CorruptRenamed == "" {
		t.Fatal("磁盘上的文件损坏时应改名保留")
	}
	r := open(t, path).Scope("ent:1")
	if note(r, kFile) != "n" || note(r, kOther) != "x" {
		t.Error("应写入本进程所知的全部内容")
	}
}
