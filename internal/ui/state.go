package ui

import (
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"boxbrowser/internal/config"
)

// widgetState 把 walk 的控件状态持久化机制（walk.Settings 接口）接到 settings.json 的 ui 节：
// 三栏分隔条的宽度存为 ui.splitter（整数数组，与设计文档 §6.9 的格式一致），
// 其余控件状态（各表格的列宽、列顺序、排序列）存进 ui.state。
// 它只读写内存中的设置对象，真正写盘由 app.SaveSettings 完成。
type widgetState struct {
	ui *config.UI
}

// newWidgetState 创建适配器，并顺手清掉 ui.state 里不归它管理的键、迁移列表的列状态。
func newWidgetState(ui *config.UI) *widgetState {
	s := &widgetState{ui: ui}
	for key, value := range ui.State {
		if !s.accepts(key) {
			delete(ui.State, key)
			continue
		}
		if strings.HasSuffix(key, listKeySuffix) {
			if v, ok := migrateListState(value); ok {
				ui.State[key] = v
			}
		}
	}
	return s
}

const (
	splitterKeySuffix = "/" + nameMainSplitter
	widgetKeyPrefix   = nameMainWindow + "/"
	listKeySuffix     = "/list" // 主窗口列表的 Name（mainwindow.go）
)

// migrateListState 整理旧版本保存的列表列状态（walk 的 TableView 状态 JSON，二期设计 §6.3）：
//
//  1. 显示顺序里没有“★”列（fav）、而它应当显示时，把它插到 name 之后。否则 walk 会把它追加到最右边。
//     “应当显示”指没有它的列状态（第一阶段、S2-M1 保存的），或者列状态是显示的
//     （S2-M2 迁移之后又被 S2-M1 的程序保存过：旧程序不认识 fav，会把它从显示顺序里去掉，
//     列状态原样留着）。使用者自己隐藏了这一列时，列状态是不显示的，不改动。
//  2. 各列状态的排列整理成列的声明顺序。walk 恢复排序列时用的是它在这个数组里的下标，
//     而不是列号；新列插在中间、或旧版本把新列追加在末尾，都会让排序列错位。
//
// 只改这两个字段，其余内容原样保留。返回值 ok 为 false 表示不需要改动，或内容不是预期的格式
// （交给 walk 自己处理）。重复执行不会再产生改动。
func migrateListState(raw string) (string, bool) {
	var st map[string]json.RawMessage
	var order []string
	var rawCols []json.RawMessage
	if json.Unmarshal([]byte(raw), &st) != nil ||
		json.Unmarshal(st["ColumnDisplayOrder"], &order) != nil ||
		json.Unmarshal(st["Columns"], &rawCols) != nil || len(rawCols) == 0 {
		return "", false
	}
	cols := make([]listColState, len(rawCols))
	for i, c := range rawCols {
		if json.Unmarshal(c, &cols[i]) != nil {
			return "", false
		}
		cols[i].raw = c
	}

	favName := listColumnNames[colFav]
	fi := slices.IndexFunc(cols, func(c listColState) bool { return c.Name == favName })
	if fi < 0 {
		fav, _ := json.Marshal(map[string]any{
			"Name": favName, "Title": "", "Width": favColWidth, "Visible": true, "Frozen": false, "LastSeenDate": "",
		})
		cols = append(cols, listColState{Name: favName, Visible: true, raw: fav})
		fi = len(cols) - 1
	}
	if cols[fi].Visible && !slices.Contains(order, favName) {
		at := slices.Index(order, listColumnNames[colName]) + 1 // 没有 name 时为 0：放在最前面
		order = slices.Insert(order, at, favName)
	}

	// 按声明顺序排列：认识的列依声明顺序在前；不认识的（已经去掉的旧列）在后，保持原来的相对顺序
	rank := func(name string) int {
		if i := slices.Index(listColumnNames[:], name); i >= 0 {
			return i
		}
		return len(listColumnNames)
	}
	sort.SliceStable(cols, func(i, j int) bool { return rank(cols[i].Name) < rank(cols[j].Name) })
	sorted := make([]json.RawMessage, len(cols))
	for i, c := range cols {
		sorted[i] = c.raw
	}

	newOrder, err1 := json.Marshal(order)
	newCols, err2 := json.Marshal(sorted)
	if err1 != nil || err2 != nil ||
		(string(newOrder) == string(st["ColumnDisplayOrder"]) && string(newCols) == string(st["Columns"])) {
		return "", false
	}
	st["ColumnDisplayOrder"], st["Columns"] = newOrder, newCols
	out, err := json.Marshal(st)
	if err != nil {
		return "", false
	}
	return string(out), true
}

// listColState 是列表列状态里的一列：只取出名称和是否显示，其余内容原样保留。
type listColState struct {
	Name    string
	Visible bool
	raw     json.RawMessage
}

// accepts 判断某个键是否归本适配器管理：只有主窗口内部的控件。
// walk 的对话框默认也会保存自己的位置，而它们没有名称，键是空串——
// 不拦住的话，各个对话框会共用同一份位置和尺寸，设置文件里还会出现空键。
// 主窗口自身的位置由 ui.window 负责，同样不走这里。
func (s *widgetState) accepts(key string) bool {
	return strings.HasPrefix(key, widgetKeyPrefix)
}

func (s *widgetState) Get(key string) (string, bool) {
	if !s.accepts(key) {
		return "", false
	}
	if strings.HasSuffix(key, splitterKeySuffix) {
		if len(s.ui.Splitter) == 0 {
			return "", false
		}
		parts := make([]string, len(s.ui.Splitter))
		for i, v := range s.ui.Splitter {
			parts[i] = strconv.Itoa(v)
		}
		return strings.Join(parts, " "), true
	}
	v, ok := s.ui.State[key]
	return v, ok
}

func (s *widgetState) Put(key, value string) error {
	if !s.accepts(key) {
		return nil
	}
	if strings.HasSuffix(key, splitterKeySuffix) {
		fields := strings.Fields(value)
		sizes := make([]int, 0, len(fields))
		for _, f := range fields {
			n, err := strconv.Atoi(f)
			if err != nil {
				return nil // 格式意外：不保存，下次用默认宽度
			}
			sizes = append(sizes, n)
		}
		s.ui.Splitter = sizes
		return nil
	}
	if s.ui.State == nil {
		s.ui.State = make(map[string]string)
	}
	s.ui.State[key] = value
	return nil
}

func (s *widgetState) PutExpiring(key, value string) error { return s.Put(key, value) }
func (s *widgetState) Remove(key string) error {
	delete(s.ui.State, key)
	return nil
}
func (s *widgetState) Timestamp(string) (time.Time, bool) { return time.Time{}, false }
func (s *widgetState) ExpireDuration() time.Duration      { return 0 }
func (s *widgetState) SetExpireDuration(time.Duration)    {}
func (s *widgetState) Load() error                        { return nil }
func (s *widgetState) Save() error                        { return nil }

var _ walk.Settings = (*widgetState)(nil)

// savedBounds 返回设置里保存的窗口位置（96 DPI 单位）。没有保存过、尺寸不合理
// 或保存的位置已不在任何显示器上（例如外接屏拔掉了）时，返回 ok=false，由系统决定位置。
func savedBounds(ui *config.UI) (walk.Rectangle, bool) {
	if len(ui.Window) != 4 {
		return walk.Rectangle{}, false
	}
	r := walk.Rectangle{X: ui.Window[0], Y: ui.Window[1], Width: ui.Window[2], Height: ui.Window[3]}
	if r.Width < 400 || r.Height < 300 || r.Width > 20000 || r.Height > 20000 {
		return walk.Rectangle{}, false
	}
	rc := win.RECT{Left: int32(r.X), Top: int32(r.Y), Right: int32(r.X + r.Width), Bottom: int32(r.Y + r.Height)}
	const monitorDefaultToNull = 0
	if h, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&rc)), monitorDefaultToNull); h == 0 {
		return walk.Rectangle{}, false
	}
	return r, true
}

// lxn/win 没有封装 MonitorFromRect，这里直接调用 user32。
var procMonitorFromRect = windows.NewLazySystemDLL("user32.dll").NewProc("MonitorFromRect")
