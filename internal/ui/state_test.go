package ui

import (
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
