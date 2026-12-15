package ui

import (
	"encoding/json"
	"strings"
	"testing"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
)

func TestWidgetStateSplitterUsesDesignFormat(t *testing.T) {
	ui := &config.UI{}
	s := &widgetState{ui: ui}
	key := "main/clientComposite/splitter"

	if _, ok := s.Get(key); ok {
		t.Fatal("没有保存过时应返回 ok=false")
	}
	s.PutExpiring(key, "240 660 300")
	if len(ui.Splitter) != 3 || ui.Splitter[0] != 240 || ui.Splitter[1] != 660 || ui.Splitter[2] != 300 {
		t.Fatalf("分栏宽度应存为整数数组 ui.splitter: %v", ui.Splitter)
	}
	if len(ui.State) != 0 {
		t.Fatalf("分栏宽度不应同时写进 ui.state: %v", ui.State)
	}
	if v, ok := s.Get(key); !ok || v != "240 660 300" {
		t.Fatalf("读回的值不对: %q %v", v, ok)
	}
	// 无法解析的值不应破坏已保存的宽度
	s.Put(key, "0.3 0.7")
	if len(ui.Splitter) != 3 {
		t.Fatalf("格式意外时应保持原值: %v", ui.Splitter)
	}
}

func TestWidgetStateOnlyAcceptsMainWindowChildren(t *testing.T) {
	ui := &config.UI{}
	s := &widgetState{ui: ui}

	s.Put("main/clientComposite/splitter/list", `{"cols":1}`)
	s.Put("", "0 1 -1 -1 -1 -1 579 430 1357 950")   // 没有名称的对话框
	s.Put("main", "0 1 -1 -1 -1 -1 60 40 1340 820") // 主窗口自身（由 ui.window 负责）
	s.Put("other/thing", "x")

	if len(ui.State) != 1 || ui.State["main/clientComposite/splitter/list"] != `{"cols":1}` {
		t.Fatalf("只应保存主窗口内控件的状态: %v", ui.State)
	}
	// 旧版本写入的空键即使还在文件里，也不应被读出来套用到对话框上
	ui.State[""] = "0 1 -1 -1 -1 -1 1 1 2 2"
	if _, ok := s.Get(""); ok {
		t.Fatal("空键不应被读取")
	}
	if v, ok := s.Get("main/clientComposite/splitter/list"); !ok || v != `{"cols":1}` {
		t.Fatalf("控件状态应能读回: %q %v", v, ok)
	}
	// 重新创建适配器（下次启动）时，这类无效键会被清掉
	newWidgetState(ui)
	if _, has := ui.State[""]; has || len(ui.State) != 1 {
		t.Fatalf("无效键应被清理: %v", ui.State)
	}
}

func TestSavedBoundsValidation(t *testing.T) {
	cases := []struct {
		window []int
		ok     bool
	}{
		{nil, false},
		{[]int{0, 0, 1200}, false},
		{[]int{100, 100, 200, 100}, false},        // 太小
		{[]int{100, 100, 50000, 800}, false},      // 大得离谱
		{[]int{-90000, -90000, 1200, 760}, false}, // 不在任何显示器上
		{[]int{100, 100, 1000, 700}, true},
	}
	for _, c := range cases {
		_, ok := savedBounds(&config.UI{Window: c.window})
		if ok != c.ok {
			t.Errorf("savedBounds(%v) ok=%v, want %v", c.window, ok, c.ok)
		}
	}
}

func TestFormatHelpers(t *testing.T) {
	sizes := map[int64]string{
		0: "0 B", 1023: "1023 B", 1024: "1.00 KB", 1536: "1.50 KB", 30720: "30.0 KB",
		1258291: "1.20 MB", 857605749: "818 MB", 1 << 30: "1.00 GB", 5 << 40: "5.00 TB",
	}
	for n, want := range sizes {
		if got := formatSize(n); got != want {
			t.Errorf("formatSize(%d) = %q, want %q", n, got, want)
		}
	}
	if got := formatBytesExact(1258291); got != "1,258,291" {
		t.Errorf("formatBytesExact = %q", got)
	}
	if got := formatBytesExact(999); got != "999" {
		t.Errorf("formatBytesExact = %q", got)
	}
	if formatUnix(0) != "" {
		t.Error("未知时间应显示为空")
	}

	path := []boxapi.PathEntry{{ID: "0", Name: "All Files"}, {ID: "1", Name: "dev"}, {ID: "2", Name: "data"}}
	if got := joinPath(path, "a.zip"); got != "/dev/data/a.zip" {
		t.Errorf("joinPath = %q", got)
	}
	if got := joinPath(path[:1], ""); got != "/" {
		t.Errorf("根目录应显示为 /，实际 %q", got)
	}
	// 起始文件夹不是根目录时，路径从它的上级开始，不丢段
	if got := joinPath(path[1:], ""); got != "/dev/data" {
		t.Errorf("joinPath = %q", got)
	}
	if displayName(path[0]) != strRootName || displayName(path[1]) != "dev" {
		t.Error("根文件夹应统一显示为“所有文件”")
	}

	exts := map[string]string{
		"a.ZIP": ".zip", "报告.xlsx": ".xlsx", "noext": "", ".gitignore": "", "trailing.": "",
		"a.tar.gz": ".gz", "weird.name with space": "",
	}
	for name, want := range exts {
		if got := fileExt(name); got != want {
			t.Errorf("fileExt(%q) = %q, want %q", name, got, want)
		}
	}
	if got := crumbText("a<b>c"); got != "a＜b＞c" {
		t.Errorf("路径栏文本应转义尖括号: %q", got)
	}
}

func TestListColumnNamesMatchColumnNumbers(t *testing.T) {
	want := "name,fav,type,size,modified,id,note,location"
	if got := strings.Join(listColumnNames[:], ","); got != want {
		t.Fatalf("列名与列号不一致: %s", got)
	}
	if listColumnNames[colFav] != "fav" || listColumnNames[colNote] != "note" || listColumnNames[colLocation] != "location" {
		t.Fatal("列号常量与列名不一致")
	}
}

// listState 是测试里读回的列状态。
type listState struct {
	SortColumnName     string
	SortOrder          int
	ColumnDisplayOrder []string
	Columns            []struct {
		Name    string
		Width   int
		Visible bool
	}
}

func parseListState(t *testing.T, raw string) listState {
	t.Helper()
	var st listState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("迁移结果不是合法的 JSON: %v\n%s", err, raw)
	}
	return st
}

func (st listState) colNames() string {
	var out []string
	for _, c := range st.Columns {
		out = append(out, c.Name)
	}
	return strings.Join(out, ",")
}

func TestMigrateListState(t *testing.T) {
	// S2-M1 保存的状态：note 被 walk 追加在 location 之后，没有 fav
	const s2m1 = `{"SortColumnName":"type","SortOrder":1,"ColumnDisplayOrder":["name","type","size","modified","id","note"],"Columns":[` +
		`{"Name":"name","Title":"","Width":323,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"type","Title":"","Width":105,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"size","Title":"","Width":75,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"modified","Title":"","Width":120,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"id","Title":"","Width":110,"Visible":false,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"location","Title":"","Width":280,"Visible":false,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"note","Title":"","Width":190,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"}]}`

	out, ok := migrateListState(s2m1)
	if !ok {
		t.Fatal("没有 fav 的状态应被迁移")
	}
	st := parseListState(t, out)
	if got := strings.Join(st.ColumnDisplayOrder, ","); got != "name,fav,type,size,modified,id,note" {
		t.Errorf("fav 应插在显示顺序的 name 之后: %s", got)
	}
	if got := st.colNames(); got != "name,fav,type,size,modified,id,note,location" {
		t.Errorf("列状态应按声明顺序排列（walk 按这里的下标恢复排序列）: %s", got)
	}
	if st.Columns[1].Width != favColWidth || !st.Columns[1].Visible {
		t.Errorf("新增的 fav 列: %+v", st.Columns[1])
	}
	if st.Columns[0].Width != 323 || st.Columns[5].Visible || st.SortColumnName != "type" || st.SortOrder != 1 {
		t.Errorf("其余内容应原样保留: %+v", st)
	}
	// 重复执行不再改动
	if _, again := migrateListState(out); again {
		t.Error("迁移过的状态不应再改动")
	}

	// 第一阶段保存的状态（没有 note、没有 fav）：note 留给 walk 追加到末尾
	const stage1 = `{"SortColumnName":"name","SortOrder":0,"ColumnDisplayOrder":["name","id","type"],"Columns":[` +
		`{"Name":"name","Width":200,"Visible":true},{"Name":"type","Width":100,"Visible":true},{"Name":"id","Width":90,"Visible":true},{"Name":"gone","Width":5,"Visible":true}]}`
	out, ok = migrateListState(stage1)
	st = parseListState(t, out)
	if !ok || strings.Join(st.ColumnDisplayOrder, ",") != "name,fav,id,type" {
		t.Errorf("调整过的显示顺序只插入 fav: %v", st.ColumnDisplayOrder)
	}
	if got := st.colNames(); got != "name,fav,type,id,gone" {
		t.Errorf("不认识的列排在最后: %s", got)
	}

	// 已经有 fav（用户自己调过位置）：显示顺序不动，只整理列状态的排列
	const hasFav = `{"ColumnDisplayOrder":["fav","name"],"Columns":[{"Name":"fav","Width":40,"Visible":true},{"Name":"name","Width":1,"Visible":true}]}`
	out, ok = migrateListState(hasFav)
	st = parseListState(t, out)
	if !ok || strings.Join(st.ColumnDisplayOrder, ",") != "fav,name" || st.colNames() != "name,fav" || st.Columns[1].Width != 40 {
		t.Errorf("已有 fav 时只整理列状态的排列: %s", out)
	}
	if _, again := migrateListState(out); again {
		t.Error("已经整理好的状态不应改动")
	}

	// S2-M2 迁移之后又被 S2-M1 的程序保存过：fav 的列状态还在（显示），但显示顺序里没有了
	const oldBuildSaved = `{"SortColumnName":"name","SortOrder":0,"ColumnDisplayOrder":["name","type","size","modified","id","note"],"Columns":[` +
		`{"Name":"name","Title":"","Width":323,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"fav","Title":"","Width":32,"Visible":true,"Frozen":false,"LastSeenDate":""},` +
		`{"Name":"type","Title":"","Width":105,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"size","Title":"","Width":75,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"modified","Title":"","Width":120,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"id","Title":"","Width":110,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"note","Title":"","Width":190,"Visible":true,"Frozen":false,"LastSeenDate":"2026-12-14"},` +
		`{"Name":"location","Title":"","Width":280,"Visible":false,"Frozen":false,"LastSeenDate":"2026-12-14"}]}`
	out, ok = migrateListState(oldBuildSaved)
	st = parseListState(t, out)
	if !ok || strings.Join(st.ColumnDisplayOrder, ",") != "name,fav,type,size,modified,id,note" {
		t.Errorf("旧程序去掉的 fav 应重新插到 name 之后: %v", st.ColumnDisplayOrder)
	}
	if st.colNames() != "name,fav,type,size,modified,id,note,location" || len(st.Columns) != 8 {
		t.Errorf("已有的 fav 列状态不应重复添加: %s", st.colNames())
	}

	// 使用者自己隐藏了“★”列：显示顺序里没有它，列状态是不显示的，不改动
	const hidden = `{"ColumnDisplayOrder":["name","type"],"Columns":[{"Name":"name","Width":1,"Visible":true},{"Name":"fav","Width":32,"Visible":false},{"Name":"type","Width":1,"Visible":true}]}`
	if out, ok := migrateListState(hidden); ok {
		t.Errorf("隐藏的“★”列不应被重新显示: %s", out)
	}

	// 不是预期的格式：交给 walk
	for _, bad := range []string{"", "x", `{"cols":1}`, `{"ColumnDisplayOrder":[],"Columns":[]}`, `{"ColumnDisplayOrder":[],"Columns":[1]}`} {
		if _, ok := migrateListState(bad); ok {
			t.Errorf("无法解析的状态不应改动: %q", bad)
		}
	}
}

func TestNewWidgetStateMigratesListState(t *testing.T) {
	const old = `{"ColumnDisplayOrder":["name","type"],"Columns":[{"Name":"name","Width":200,"Visible":true},{"Name":"type","Width":100,"Visible":true}]}`
	ui := &config.UI{State: map[string]string{
		"main/clientComposite/splitter/list":              old,
		"main/clientComposite/splitter/detailPane/detail": old, // 别的表格不动
	}}
	newWidgetState(ui)
	st := parseListState(t, ui.State["main/clientComposite/splitter/list"])
	if strings.Join(st.ColumnDisplayOrder, ",") != "name,fav,type" {
		t.Errorf("启动时应迁移列表的列状态: %v", st.ColumnDisplayOrder)
	}
	if ui.State["main/clientComposite/splitter/detailPane/detail"] != old {
		t.Error("其他表格的状态不应改动")
	}
}
