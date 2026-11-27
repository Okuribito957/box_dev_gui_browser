package ui

import (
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

// newWidgetState 创建适配器，并顺手清掉 ui.state 里不归它管理的键。
func newWidgetState(ui *config.UI) *widgetState {
	s := &widgetState{ui: ui}
	for key := range ui.State {
		if !s.accepts(key) {
			delete(ui.State, key)
		}
	}
	return s
}

const (
	splitterKeySuffix = "/" + nameMainSplitter
	widgetKeyPrefix   = nameMainWindow + "/"
)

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
