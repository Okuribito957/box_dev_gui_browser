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
