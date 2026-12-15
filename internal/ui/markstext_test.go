package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lxn/walk"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

// fakeMarks 是列表模型用的标记来源：键为 "类型:ID"。
type fakeMarks map[string]marks.Mark

func (f fakeMarks) markOf(kind boxapi.Kind, id string) (marks.Mark, bool) {
	m, ok := f[kind.APIName()+":"+id]
	return m, ok
}

func noteModel(notes fakeMarks) *listModel {
	m := newListModel(newShellCache())
	m.markOf = notes.markOf
	m.setItems(sampleItems())
	return m
}

func TestListModelNoteColumn(t *testing.T) {
	notes := fakeMarks{
		"file:100":  {Note: "基线数据"},
		"folder:7":  {Note: "回归用"},
		"file:9":    {Fav: true}, // 只有收藏，没有备注
		"folder:30": {Note: "类型不同，不应匹配到同 ID 的文件"},
	}
	m := noteModel(notes)
	for row := 0; row < m.RowCount(); row++ {
		it := m.itemAt(row)
		want := ""
		if mk, ok := notes.markOf(it.Kind, it.ID); ok {
			want = mk.Note
		}
		if got := m.Value(row, colNote); got != want {
			t.Errorf("%s 的备注列 = %q，应为 %q", it.Name, got, want)
		}
	}
	// 没有标记来源时为空
	plain := newListModel(newShellCache())
	plain.setItems(sampleItems())
	if plain.Value(0, colNote) != "" {
		t.Error("没有标记来源时备注列应为空")
	}
}

func TestListModelSortByNote(t *testing.T) {
	m := noteModel(fakeMarks{
		"file:100": {Note: "b 基线"},
		"file:9":   {Note: "A 先"},
		"folder:5": {Note: "z"},
	})
	// 升序：文件夹在前；有备注的在前；备注不区分大小写；没有备注的按名称
	m.Sort(colNote, walk.SortAscending)
	if got := names(m); got != "Zeta,alpha,C.csv,a.zip,b.xlsx" {
		t.Fatalf("备注升序不对: %s", got)
	}
	// 降序：有备注的仍在前，只是各自内部倒序
	m.Sort(colNote, walk.SortDescending)
	if got := names(m); got != "Zeta,alpha,a.zip,C.csv,b.xlsx" {
		t.Fatalf("备注降序不对: %s", got)
	}
	if !m.dependsOnMarks() {
		t.Error("按备注排序时，标记变化应重建列表")
	}
	m.Sort(colName, walk.SortAscending)
	if m.dependsOnMarks() {
		t.Error("按名称排序且没有过滤时，标记变化只需重绘")
	}
}

func TestListModelFilterMatchesNote(t *testing.T) {
	m := noteModel(fakeMarks{"file:30": {Note: "6 月回归用的输入数据"}})
	m.setFilter("回归")
	if got := names(m); got != "b.xlsx" {
		t.Fatalf("过滤应匹配备注: %s", got)
	}
	if !m.dependsOnMarks() {
		t.Error("有过滤条件时，标记变化应重建列表")
	}
	m.setFilter("ALPHA")
	if got := names(m); got != "alpha" {
		t.Fatalf("过滤仍应匹配名称（不区分大小写）: %s", got)
	}
}

func target(kind boxapi.Kind, id, name, note string) noteTarget {
	return noteTarget{item: boxapi.Item{ID: id, Name: name, Kind: kind}, path: "/x/" + name, folder: "/x", note: note}
}

func TestNoteEditSingle(t *testing.T) {
	e := &noteEdit{targets: []noteTarget{target(boxapi.KindFolder, "1", "20240614", "回归用")}}
	if e.initialText() != "回归用" {
		t.Errorf("单项时初始内容应是现有备注: %q", e.initialText())
	}
	if e.canSave("回归用") || e.canSave("  回归用 ") {
		t.Error("内容没变时“保存”不可用")
	}
	if e.canSave("") || e.canSave(" \r\n ") {
		t.Error("空文本时“保存”不可用（空文本不代表删除）")
	}
	if !e.canSave("新的") || !e.canClear() {
		t.Error("有变化时“保存”可用；有备注时“清除备注”可用")
	}
	none := &noteEdit{targets: []noteTarget{target(boxapi.KindFile, "2", "a", "")}}
	if none.canClear() || none.initialText() != "" {
		t.Error("没有备注时“清除备注”不可用")
	}
	if noteCounter("回归用 abc") != fmt.Sprintf("7 / %d", marks.MaxNoteLen) {
		t.Errorf("计数按字符: %s", noteCounter("回归用 abc"))
	}
}

func TestNoteEditMulti(t *testing.T) {
	e := &noteEdit{targets: []noteTarget{
		target(boxapi.KindFolder, "1", "f1", "旧 1"),
		target(boxapi.KindFolder, "2", "f2", "旧 2"),
		target(boxapi.KindFolder, "3", "f3", ""),
		target(boxapi.KindFile, "4", "a.zip", ""),
		target(boxapi.KindFile, "5", "b.zip", "旧 1"),
		target(boxapi.KindWebLink, "6", "link", ""),
	}}
	if e.initialText() != "" {
		t.Error("备注不全相同时输入框应为空")
	}
	if got := e.selectionText(); got != "已选择 6 项（文件夹 3，文件 2，Web 链接 1）" {
		t.Errorf("标题行: %s", got)
	}
	if got := e.overwriteText(""); got != "6 项将设为相同备注，其中 3 项的现有备注将被覆盖。" {
		t.Errorf("覆盖说明: %s", got)
	}
	if got := e.overwriteText("旧 1"); got != "6 项将设为相同备注，其中 1 项的现有备注将被覆盖。" {
		t.Errorf("与新内容相同的备注不算被覆盖: %s", got)
	}
	if !e.canSave("旧 1") || e.canSave("  ") {
		t.Error("多选时文本非空即可保存（不比较是否有变化）")
	}
	if !e.canClear() {
		t.Error("有任何一项有备注时“清除备注”可用")
	}
	names := e.namesText(5)
	if lines := strings.Split(names, "\r\n"); len(lines) != 6 || lines[5] != strNoteMore || lines[0] != "f1" {
		t.Errorf("最多列出 5 个名称，之后是省略号: %q", names)
	}
	if got := e.markTargets(); len(got) != 6 || got[3].Kind != boxapi.KindFile || got[3].Folder != "/x" || got[3].Name != "a.zip" {
		t.Errorf("转换为用例层参数: %+v", got[3])
	}

	same := &noteEdit{targets: []noteTarget{target(boxapi.KindFile, "1", "a", "同"), target(boxapi.KindFile, "2", "b", "同")}}
	if same.initialText() != "同" {
		t.Error("备注全部相同时应填入它")
	}
	if got := same.overwriteText("同"); got != "2 项将设为相同备注。" {
		t.Errorf("没有被覆盖的备注时只写前半句: %s", got)
	}
	if got := same.selectionText(); got != "已选择 2 项（文件 2）" {
		t.Errorf("只列出有的类型: %s", got)
	}
}

func TestDetailRowsLocalMarks(t *testing.T) {
	it := &boxapi.Item{ID: "1", Name: "a.zip", Kind: boxapi.KindFile, Size: 10}
	labels := func(rows []detailRow) string {
		var out []string
		for _, r := range rows {
			out = append(out, r.label)
		}
		return strings.Join(out, ",")
	}
	if got := labels(previewRows(it, "ZIP", "/a.zip", nil)); strings.Contains(got, strGrpLocal) {
		t.Errorf("没有标记时不显示“本地标记”分组: %s", got)
	}
	if got := labels(previewRows(it, "ZIP", "/a.zip", &marks.Mark{Name: "a.zip"})); strings.Contains(got, strGrpLocal) {
		t.Errorf("既没有备注也没有收藏时不显示该分组: %s", got)
	}

	mk := &marks.Mark{Note: "基线数据"}
	got := labels(previewRows(it, "ZIP", "/a.zip", mk))
	if !strings.Contains(got, strPropSize+","+strGrpLocal+","+strPropNote+","+strGrpLocation) {
		t.Errorf("“本地标记”应紧跟在“基本”分组之后，只有备注时没有收藏时间: %s", got)
	}

	favAt := time.Date(2026, 12, 3, 10, 15, 0, 0, time.Local)
	d := &boxapi.Detail{ID: "1", Name: "a.zip", Kind: boxapi.KindFile}
	rows, _ := detailRows(d, "ZIP", &marks.Mark{Fav: true, FavAt: favAt})
	got = labels(rows)
	if !strings.Contains(got, strPropDesc+","+strGrpLocal+","+strPropFavAt+","+strGrpLocation) {
		t.Errorf("详情返回后同样显示，只有收藏时没有备注行: %s", got)
	}
	for _, r := range rows {
		if r.label == strPropFavAt && r.value != "2026-12-03 10:15:00" {
			t.Errorf("收藏时间: %s", r.value)
		}
	}
}

func TestMarksTexts(t *testing.T) {
	if s := marksReportText(marks.LoadReport{}, "p"); s != "" {
		t.Errorf("没有问题时不提示: %q", s)
	}
	cases := []struct {
		rep  marks.LoadReport
		want string
	}{
		{marks.LoadReport{Corrupt: errors.New("x"), RenamedTo: "marks.corrupt-1.json", Restored: 3}, "标记文件已损坏，已改名为 marks.corrupt-1.json。已从备份恢复 3 项。"},
		{marks.LoadReport{Corrupt: errors.New("x"), RenamedTo: "marks.corrupt-1.json", Restored: -1}, "标记文件已损坏，已改名为 marks.corrupt-1.json。无可用备份，标记为空。"},
		{marks.LoadReport{TooNew: 2}, strMarksReadOnly},
	}
	for _, c := range cases {
		if got := marksReportText(c.rep, "p"); got != c.want {
			t.Errorf("提示文字 = %q，应为 %q", got, c.want)
		}
	}
	if got := marksReportText(marks.LoadReport{Corrupt: errors.New("x"), RenameErr: errors.New("denied")}, `C:\m.json`); !strings.Contains(got, "改名失败") || !strings.Contains(got, `C:\m.json`) {
		t.Errorf("改名失败: %q", got)
	}

	saveErr := &app.MarksSaveError{Err: errors.New("disk full")}
	if got := explainError(saveErr); got != "标记保存失败: disk full" {
		t.Errorf("写盘失败的提示: %q", got)
	}
	if got := explainError(&app.MarksSaveError{Err: app.ErrMarksReadOnly}); got != "标记保存失败: "+strMarksReadOnly {
		t.Errorf("转为只读的提示: %q", got)
	}
	if got := fmt.Sprintf(strMarksExitFailed, marksErrText(saveErr)); got != "标记保存失败: disk full。未保存的改动将丢失。" {
		t.Errorf("退出时的提示: %q", got)
	}
}

// ---- 收藏（二期设计 §5）----

func TestListModelFavColumnAndSort(t *testing.T) {
	m := noteModel(fakeMarks{
		"file:30":  {Fav: true},
		"folder:5": {Fav: true, Note: "z"},
		"file:9":   {Note: "只有备注"},
	})
	for row := 0; row < m.RowCount(); row++ {
		it := m.itemAt(row)
		want := ""
		if it.ID == "30" || it.ID == "5" {
			want = "★"
		}
		if got := m.Value(row, colFav); got != want {
			t.Errorf("%s 的收藏列 = %q，应为 %q", it.Name, got, want)
		}
	}
	// 升序：文件夹在前；已收藏的在前；其余按名称
	m.Sort(colFav, walk.SortAscending)
	if got := names(m); got != "Zeta,alpha,b.xlsx,a.zip,C.csv" {
		t.Fatalf("收藏列升序不对: %s", got)
	}
	// 降序：已收藏的仍在前，只是各自内部按名称倒序
	m.Sort(colFav, walk.SortDescending)
	if got := names(m); got != "Zeta,alpha,b.xlsx,C.csv,a.zip" {
		t.Fatalf("收藏列降序不对: %s", got)
	}
	if !m.dependsOnMarks() {
		t.Error("按收藏列排序时，标记变化应重建列表")
	}
	plain := newListModel(newShellCache())
	plain.setItems(sampleItems())
	if plain.Value(0, colFav) != "" {
		t.Error("没有标记来源时收藏列应为空")
	}
}

func TestFavActionTexts(t *testing.T) {
	a := target(boxapi.KindFile, "1", "a", "")
	b := target(boxapi.KindFile, "2", "b", "")
	b.fav = true
	if allFav(nil) || allFav([]noteTarget{a, b}) || !allFav([]noteTarget{b}) {
		t.Error("全部已收藏时才是“取消收藏”")
	}
	cases := []struct {
		remove, menu bool
		want         string
	}{
		{false, false, "添加到收藏"},
		{true, false, "取消收藏"},
		{false, true, "添加到收藏(&A)"},
		{true, true, "取消收藏(&A)"},
	}
	for _, c := range cases {
		if got := favActionText(c.remove, c.menu); got != c.want {
			t.Errorf("favActionText(%v, %v) = %q，应为 %q", c.remove, c.menu, got, c.want)
		}
	}
	if favResultText(true, 3) != "已收藏 3 项" || favResultText(false, 1) != "已取消收藏 1 项" {
		t.Error("状态栏文字")
	}

	// 删除标记：含备注时确认
	if _, ask := removeMarksConfirm([]noteTarget{a, b}); ask {
		t.Error("没有备注时不需要确认")
	}
	c := target(boxapi.KindFolder, "3", "c", "回归用")
	d := target(boxapi.KindFile, "4", "d", "基线")
	if text, ask := removeMarksConfirm([]noteTarget{a, c, d}); !ask || text != "删除 3 项标记（其中 2 项含备注）？" {
		t.Errorf("确认文字: %q %v", text, ask)
	}
}

func TestLocateErrorText(t *testing.T) {
	notFound := &boxapi.APIError{Status: 404, Code: "not_found"}
	denied := &boxapi.APIError{Status: 403, Code: "access_denied_insufficient_permissions"}
	if got := explainError(newLocateError("555", notFound)); got != "项目不存在或已删除（ID 555）" {
		t.Errorf("404: %q", got)
	}
	if got := explainError(newLocateError("403", denied)); got != "无访问权限（ID 403）" {
		t.Errorf("403: %q", got)
	}
	if err := newLocateError("1", notFound); !boxapi.IsNotFound(err) {
		t.Error("包装后仍应能判断出 404")
	}
	other := &boxapi.APIError{Status: 500}
	if err := newLocateError("1", other); err != error(other) {
		t.Error("其他错误应原样返回，按通常的错误处理")
	}
}

func TestEntryTarget(t *testing.T) {
	e := &app.MarkEntry{Kind: boxapi.KindFile, ID: "23523", Mark: marks.Mark{Name: "a.zip", Path: "/dev/data/md", Note: "基线", Fav: true}}
	tg := entryTarget(e)
	if tg.item.ID != "23523" || tg.item.Kind != boxapi.KindFile || tg.item.Name != "a.zip" ||
		tg.path != "/dev/data/md/a.zip" || tg.folder != "/dev/data/md" || tg.note != "基线" || !tg.fav {
		t.Errorf("转换结果: %+v", tg)
	}
	if got := toMarkTargets([]noteTarget{tg}); got[0].Folder != "/dev/data/md" || got[0].Name != "a.zip" {
		t.Errorf("用例层参数应带上快照，保存时不改变快照: %+v", got[0])
	}
	if childPath("/", "a") != "/a" || childPath("/x", "a") != "/x/a" || childPath("", "a") != "a" {
		t.Error("childPath")
	}
}

func favEntries() []app.MarkEntry {
	mk := func(kind boxapi.Kind, id, name, path, note string, fav, missing bool) app.MarkEntry {
		return app.MarkEntry{Kind: kind, ID: id, Mark: marks.Mark{Name: name, Path: path, Note: note, Fav: fav, Missing: missing}}
	}
	return []app.MarkEntry{
		mk(boxapi.KindFile, "23523", "a.zip", "/dev/data/md", "基线数据", true, false),
		mk(boxapi.KindFolder, "987654", "20240614", "/dev/data/ch", "6 月回归用的输入数据", true, false),
		mk(boxapi.KindFile, "555", "old.csv", "/dev/tmp", "", true, true),
		mk(boxapi.KindFolder, "123456", "md", "/dev/data", "", true, false),
		mk(boxapi.KindFile, "777", "notes.txt", "/dev", "只有备注", false, false),
		mk(boxapi.KindWebLink, "9", "Link", "/", "", true, false),
	}
}

func favNames(m *favModel) string {
	out := make([]string, m.RowCount())
	for i := range out {
		out[i] = m.entryAt(i).Mark.Name
	}
	return strings.Join(out, ",")
}

func TestFavModelViewsAndFilter(t *testing.T) {
	m := newFavModel()
	m.setEntries(favEntries())
	// 默认只显示收藏；文件夹在前、文件在后，各自按名称
	if got := favNames(m); got != "20240614,md,a.zip,Link,old.csv" {
		t.Fatalf("默认显示: %s", got)
	}
	if got := m.summary(); got != "显示 5 项，共 6 项（收藏 5，备注 3）。名称和路径为本地记录，可能与 Box 不一致。" {
		t.Errorf("汇总行: %s", got)
	}
	m.setShow(favShowNote)
	if got := favNames(m); got != "20240614,a.zip,notes.txt" {
		t.Fatalf("备注: %s", got)
	}
	m.setShow(favShowAll)
	if m.RowCount() != 6 {
		t.Fatalf("全部: %s", favNames(m))
	}
	if m.setShow(favShowAll) {
		t.Error("没有变化时应返回 false")
	}

	// 过滤：名称、路径、备注、ID，不区分大小写
	for filter, want := range map[string]string{
		"LINK":      "Link",
		"/tmp":      "old.csv",
		"回归":        "20240614",
		"23523":     "a.zip",
		"/dev/data": "20240614,md,a.zip",
	} {
		m.setFilter(filter)
		if got := favNames(m); got != want {
			t.Errorf("过滤 %q: %s，应为 %s", filter, got, want)
		}
	}
	m.setFilter("")
	if m.rowOf(boxapi.KindFile, "555") < 0 || m.rowOf(boxapi.KindFolder, "555") >= 0 {
		t.Error("rowOf 按类型和 ID 查找")
	}

	// 状态列与各列的取值
	row := m.rowOf(boxapi.KindFile, "555")
	if m.Value(row, favColState) != "不存在" || m.Value(row, favColStar) != "★" || m.Value(row, favColType) != "文件" ||
		m.Value(row, favColPath) != "/dev/tmp" || m.Value(row, favColID) != "555" {
		t.Errorf("各列的值不对: %v %v %v", m.Value(row, favColState), m.Value(row, favColType), m.Value(row, favColPath))
	}
	row = m.rowOf(boxapi.KindFile, "777")
	if m.Value(row, favColStar) != "" || m.Value(row, favColState) != "" || m.Value(row, favColNote) != "只有备注" {
		t.Error("没有收藏、状态正常的行")
	}

	// 空：表格为空，数量为 0
	empty := newFavModel()
	empty.setEntries(nil)
	if empty.RowCount() != 0 || !strings.HasPrefix(empty.summary(), "显示 0 项，共 0 项（收藏 0，备注 0）") {
		t.Errorf("空状态: %s", empty.summary())
	}
}

func TestFavModelSort(t *testing.T) {
	m := newFavModel()
	m.setEntries(favEntries())
	m.setShow(favShowAll)

	m.Sort(favColName, walk.SortDescending)
	if got := favNames(m); got != "md,20240614,old.csv,notes.txt,Link,a.zip" {
		t.Fatalf("名称降序（文件夹仍在前）: %s", got)
	}
	// 有内容的排在前面，不受方向影响
	m.Sort(favColState, walk.SortAscending)
	if got := favNames(m); got != "20240614,md,old.csv,a.zip,Link,notes.txt" {
		t.Fatalf("状态升序: %s", got)
	}
	m.Sort(favColNote, walk.SortDescending)
	if got := favNames(m); got != "20240614,md,a.zip,notes.txt,old.csv,Link" {
		t.Fatalf("备注降序: %s", got)
	}
	m.Sort(favColStar, walk.SortAscending)
	if got := favNames(m); got != "20240614,md,a.zip,Link,old.csv,notes.txt" {
		t.Fatalf("收藏升序: %s", got)
	}
	m.Sort(favColPath, walk.SortAscending)
	if got := favNames(m); got != "md,20240614,Link,notes.txt,a.zip,old.csv" {
		t.Fatalf("所在路径升序: %s", got)
	}
	// ID 按数值比较
	m.Sort(favColID, walk.SortAscending)
	if got := favNames(m); got != "md,20240614,Link,old.csv,notes.txt,a.zip" {
		t.Fatalf("ID 升序: %s", got)
	}
	m.Sort(favColType, walk.SortAscending)
	if got := favNames(m); got != "20240614,md,Link,a.zip,notes.txt,old.csv" {
		t.Fatalf("类型升序: %s", got)
	}
	if m.SortedColumn() != favColType || m.SortOrder() != walk.SortAscending {
		t.Error("应记住当前的排序列和方向")
	}
	// 换显示范围、换记录之后排序仍然有效
	m.setEntries(favEntries())
	if got := favNames(m); got != "20240614,md,Link,a.zip,notes.txt,old.csv" {
		t.Fatalf("换记录之后: %s", got)
	}
}
