package ui

import (
	"strings"
	"testing"

	"github.com/lxn/walk"

	"boxbrowser/internal/boxapi"
)

func names(m *listModel) string {
	out := make([]string, m.RowCount())
	for i := range out {
		out[i] = m.itemAt(i).Name
	}
	return strings.Join(out, ",")
}

func sampleItems() []boxapi.Item {
	return []boxapi.Item{
		{ID: "30", Name: "b.xlsx", Size: 300, ModifiedAt: 3, Kind: boxapi.KindFile},
		{ID: "5", Name: "Zeta", Kind: boxapi.KindFolder, ModifiedAt: 9},
		{ID: "100", Name: "a.zip", Size: 100, ModifiedAt: 1, Kind: boxapi.KindFile},
		{ID: "7", Name: "alpha", Kind: boxapi.KindFolder, ModifiedAt: 2},
		{ID: "9", Name: "C.csv", Size: 200, ModifiedAt: 2, Kind: boxapi.KindFile},
	}
}

func TestListModelSortKeepsFoldersFirst(t *testing.T) {
	m := newListModel(newShellCache())
	m.setItems(sampleItems())

	// 默认按名称升序（不区分大小写），文件夹在前
	if got := names(m); got != "alpha,Zeta,a.zip,b.xlsx,C.csv" {
		t.Fatalf("默认排序不对: %s", got)
	}
	// 降序：文件夹仍然在前，只是各自内部倒序
	m.Sort(colName, walk.SortDescending)
	if got := names(m); got != "Zeta,alpha,C.csv,b.xlsx,a.zip" {
		t.Fatalf("名称降序不对: %s", got)
	}
	m.Sort(colSize, walk.SortDescending)
	if got := names(m); got != "Zeta,alpha,b.xlsx,C.csv,a.zip" {
		t.Fatalf("大小降序不对: %s", got)
	}
	m.Sort(colModified, walk.SortAscending)
	if got := names(m); got != "alpha,Zeta,a.zip,C.csv,b.xlsx" {
		t.Fatalf("修改时间升序不对: %s", got)
	}
	// ID 按数值比较："9" < "30" < "100"，而不是按字符串
	m.Sort(colID, walk.SortAscending)
	if got := names(m); got != "Zeta,alpha,C.csv,b.xlsx,a.zip" {
		t.Fatalf("ID 升序应按数值: %s", got)
	}
	if m.SortedColumn() != colID || m.SortOrder() != walk.SortAscending {
		t.Fatal("应记住当前的排序列和方向")
	}
}

func TestListModelFilter(t *testing.T) {
	m := newListModel(newShellCache())
	m.setItems(sampleItems())

	if !m.setFilter("  A ") { // 不区分大小写，忽略首尾空格
		t.Fatal("过滤条件变化应返回 true")
	}
	if got := names(m); got != "alpha,Zeta,a.zip" {
		t.Fatalf("过滤结果不对: %s", got)
	}
	if m.RowCount() != 3 || m.total() != 5 {
		t.Fatalf("显示 %d / 共 %d，应为 3 / 5", m.RowCount(), m.total())
	}
	if m.setFilter("a") {
		t.Fatal("条件没变时应返回 false（不重建列表）")
	}
	if m.rowOf("100") != 2 || m.rowOf("30") != -1 || m.rowOf("") != -1 {
		t.Fatal("rowOf 应只在过滤后的行里查找")
	}

	// 新一页数据到达后，过滤条件继续生效
	more := append(sampleItems(), boxapi.Item{ID: "200", Name: "Later.txt", Kind: boxapi.KindFile})
	m.setItems(more)
	if got := names(m); got != "alpha,Zeta,a.zip,Later.txt" {
		t.Fatalf("追加数据后过滤结果不对: %s", got)
	}
	m.setFilter("")
	if m.RowCount() != 6 {
		t.Fatalf("清空过滤后应显示全部: %d", m.RowCount())
	}
}

func TestListModelSearchMode(t *testing.T) {
	m := newListModel(newShellCache())
	shown := 0
	m.onLastRowShown = func() { shown++ }

	hits := []boxapi.SearchHit{
		{Item: boxapi.Item{ID: "1", Name: "b.txt", Kind: boxapi.KindFile}, Path: []boxapi.PathEntry{{ID: "0", Name: "All Files"}, {ID: "10", Name: "zzz"}}},
		{Item: boxapi.Item{ID: "2", Name: "a.txt", Kind: boxapi.KindFile}, Path: []boxapi.PathEntry{{ID: "0", Name: "All Files"}, {ID: "11", Name: "aaa"}}},
	}
	m.setHits(hits)
	if got := names(m); got != "a.txt,b.txt" {
		t.Fatalf("搜索结果默认按名称排序: %s", got)
	}
	if h := m.hitAt(0); h == nil || h.ID != "2" {
		t.Fatalf("hitAt 应返回排序后的那一行: %+v", h)
	}
	if got := m.Value(0, colLocation); got != "/aaa" {
		t.Fatalf("所在路径不对: %v", got)
	}
	if shown != 0 {
		t.Fatal("显示的不是最后一行时不应触发加载下一页")
	}
	m.Value(1, colName)
	if shown != 1 {
		t.Fatalf("显示最后一行时应触发加载下一页，实际 %d 次", shown)
	}
	m.Sort(colLocation, walk.SortDescending)
	if got := names(m); got != "b.txt,a.txt" {
		t.Fatalf("按所在路径降序不对: %s", got)
	}

	// 回到文件夹模式：没有搜索结果专用的数据，按“所在路径”排序也不应出错
	m.setItems(sampleItems())
	if m.hitAt(0) != nil || m.Value(0, colLocation) != "" {
		t.Fatal("文件夹模式下不应有所在路径")
	}
	shown = 0
	m.Value(m.RowCount()-1, colName)
	if shown != 0 {
		t.Fatal("文件夹模式下不应触发搜索翻页")
	}
}

func TestListModelLargeFolder(t *testing.T) {
	// 万级条目：排序 + 过滤应在一帧左右完成，Value 只按需计算可见行
	items := make([]boxapi.Item, 10000)
	for i := range items {
		items[i] = boxapi.Item{ID: strings.Repeat("9", 1+i%12), Name: "file " + strings.Repeat("x", i%40), Size: int64(i), Kind: boxapi.KindFile}
	}
	m := newListModel(newShellCache())
	m.setItems(items)
	if m.RowCount() != 10000 {
		t.Fatal("应显示全部 10000 行")
	}
	m.setFilter("xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx") // 39 个 x
	if m.RowCount() != 250 {
		t.Fatalf("过滤后应剩 250 行，实际 %d", m.RowCount())
	}
}
