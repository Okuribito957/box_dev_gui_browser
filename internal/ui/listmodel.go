package ui

import (
	"sort"
	"strings"

	"github.com/lxn/walk"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

// 列表的列号，与 mainwindow.go 里列的声明顺序一致。
const (
	colName = iota
	colFav  // 收藏（二期设计 §5.2）
	colType
	colSize
	colModified
	colID
	colNote     // 本地备注（二期设计 §4.1）
	colLocation // 仅搜索结果显示
)

// listColumnNames 是各列的内部名称（按列号排列，与 mainwindow.go 的声明一致）。
// walk 按这些名称保存列宽、顺序和显隐；state.go 的列状态迁移也要用到。
var listColumnNames = [...]string{
	colName:     "name",
	colFav:      "fav",
	colType:     "type",
	colSize:     "size",
	colModified: "modified",
	colID:       "id",
	colNote:     "note",
	colLocation: "location",
}

// favColWidth 是“★”列的默认宽度。
const favColWidth = 32

// listModel 是右侧列表的模型：文件夹内容或搜索结果。
//
// TableView 是虚拟列表，只向模型索取可见行的内容，所以万级条目的滚动成本与条目数无关。
// 模型不复制条目：items / hits 直接引用用例层给出的只读切片，view 保存过滤和排序后的下标。
type listModel struct {
	walk.TableModelBase
	walk.SorterBase

	shell *shellCache

	searchMode bool
	items      []boxapi.Item      // 文件夹模式的数据
	hits       []boxapi.SearchHit // 搜索模式的数据
	view       []int32            // 过滤 + 排序后的下标

	filter    string // 小写
	sortCol   int
	sortOrder walk.SortOrder

	// onLastRowShown 在搜索模式下最后一行被显示时调用，用于“滚动到底自动加载下一页”。
	onLastRowShown func()

	// markOf 取条目的本地标记（备注等）；为 nil 时视为没有标记。
	markOf func(kind boxapi.Kind, id string) (marks.Mark, bool)
}

func newListModel(shell *shellCache) *listModel {
	return &listModel{shell: shell, sortCol: colName, sortOrder: walk.SortAscending}
}

func (m *listModel) RowCount() int { return len(m.view) }

// itemAt 返回第 row 行的条目。
func (m *listModel) itemAt(row int) *boxapi.Item {
	if row < 0 || row >= len(m.view) {
		return nil
	}
	return m.source(int(m.view[row]))
}

func (m *listModel) source(i int) *boxapi.Item {
	if m.searchMode {
		return &m.hits[i].Item
	}
	return &m.items[i]
}

// hitAt 返回第 row 行的搜索结果（仅搜索模式）。
func (m *listModel) hitAt(row int) *boxapi.SearchHit {
	if !m.searchMode || row < 0 || row >= len(m.view) {
		return nil
	}
	return &m.hits[m.view[row]]
}

func (m *listModel) total() int {
	if m.searchMode {
		return len(m.hits)
	}
	return len(m.items)
}

// rowOf 返回 ID 对应的行号，找不到返回 -1。
func (m *listModel) rowOf(id string) int {
	if id == "" {
		return -1
	}
	for row, idx := range m.view {
		if m.source(int(idx)).ID == id {
			return row
		}
	}
	return -1
}

func (m *listModel) Value(row, col int) interface{} {
	it := m.itemAt(row)
	if it == nil {
		return ""
	}
	if m.searchMode && row == len(m.view)-1 && m.onLastRowShown != nil {
		m.onLastRowShown()
	}
	switch col {
	case colName:
		return it.Name
	case colFav:
		if m.favOf(it) {
			return strFavStar
		}
		return ""
	case colType:
		return m.shell.forItem(it.Kind, it.Name).typeName
	case colSize:
		if it.Kind != boxapi.KindFile {
			return "" // 与资源管理器一致：文件夹不显示大小（详情面板里有）
		}
		return formatSize(it.Size)
	case colModified:
		return formatUnix(it.ModifiedAt)
	case colID:
		return it.ID
	case colNote:
		return m.noteOf(it)
	case colLocation:
		if h := m.hitAt(row); h != nil {
			return joinPath(h.Path, "")
		}
	}
	return ""
}

// Image 返回第一列的图标（walk.ImageProvider）。
func (m *listModel) Image(row int) interface{} {
	it := m.itemAt(row)
	if it == nil {
		return nil
	}
	if ic := m.shell.forItem(it.Kind, it.Name).icon; ic != nil {
		return ic
	}
	return nil
}

// ---- 数据更新 ----

// setItems 切换到文件夹模式并显示 items。
func (m *listModel) setItems(items []boxapi.Item) {
	m.searchMode, m.items, m.hits = false, items, nil
	m.rebuild()
}

// setHits 切换到搜索模式并显示 hits。
func (m *listModel) setHits(hits []boxapi.SearchHit) {
	m.searchMode, m.hits, m.items = true, hits, nil
	m.rebuild()
}

// setFilter 设置本地过滤文本（不区分大小写的子串匹配），返回是否有变化。
func (m *listModel) setFilter(text string) bool {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == m.filter {
		return false
	}
	m.filter = text
	m.rebuild()
	return true
}

// rebuild 重新计算 view（过滤 + 排序）并通知列表。
func (m *listModel) rebuild() {
	n := m.total()
	if cap(m.view) < n {
		m.view = make([]int32, 0, n)
	}
	m.view = m.view[:0]
	for i := 0; i < n; i++ {
		if m.filter == "" || m.matches(m.source(i)) {
			m.view = append(m.view, int32(i))
		}
	}
	m.sortView()
	m.PublishRowsReset()
}

// matches 判断条目是否符合本地过滤：名称或备注包含过滤文本（二期设计 §4.3）。
func (m *listModel) matches(it *boxapi.Item) bool {
	if strings.Contains(strings.ToLower(it.Name), m.filter) {
		return true
	}
	note := m.noteOf(it)
	return note != "" && strings.Contains(strings.ToLower(note), m.filter)
}

// noteOf 返回条目的备注；没有时为空串。
func (m *listModel) noteOf(it *boxapi.Item) string {
	if m.markOf == nil {
		return ""
	}
	mk, ok := m.markOf(it.Kind, it.ID)
	if !ok {
		return ""
	}
	return mk.Note
}

// favOf 报告条目是否已收藏。
func (m *listModel) favOf(it *boxapi.Item) bool {
	if m.markOf == nil {
		return false
	}
	mk, ok := m.markOf(it.Kind, it.ID)
	return ok && mk.Fav
}

// dependsOnMarks 报告当前的行顺序或去留是否取决于标记：按备注列或收藏列排序，或有过滤条件。
// 标记变化时，只有这种情况才需要重建列表，否则重绘即可（保持多选和滚动位置）。
func (m *listModel) dependsOnMarks() bool {
	return m.sortCol == colNote || m.sortCol == colFav || m.filter != ""
}

// ---- 排序（walk.Sorter）----

func (m *listModel) ColumnSortable(col int) bool { return true }
func (m *listModel) SortedColumn() int           { return m.sortCol }
func (m *listModel) SortOrder() walk.SortOrder   { return m.sortOrder }

// Sort 在点击列头时由 TableView 调用：在本地排序，不发请求。
func (m *listModel) Sort(col int, order walk.SortOrder) error {
	m.sortCol, m.sortOrder = col, order
	m.sortView()
	m.PublishRowsReset()
	return m.SorterBase.Sort(col, order)
}

func (m *listModel) sortView() {
	if len(m.view) < 2 {
		return
	}
	// 排序键只算一次，避免在比较函数里反复转换。按源下标存放在切片里（比 map 快得多）
	total := m.total()
	lower := make([]string, total)
	for _, idx := range m.view {
		lower[idx] = strings.ToLower(m.source(int(idx)).Name)
	}
	var typeNames []string
	if m.sortCol == colType {
		typeNames = make([]string, total)
		for _, idx := range m.view {
			it := m.source(int(idx))
			typeNames[idx] = m.shell.forItem(it.Kind, it.Name).typeName
		}
	}
	var notes []string
	if m.sortCol == colNote {
		notes = make([]string, total)
		for _, idx := range m.view {
			notes[idx] = strings.ToLower(m.noteOf(m.source(int(idx))))
		}
	}
	var favs []bool
	if m.sortCol == colFav {
		favs = make([]bool, total)
		for _, idx := range m.view {
			favs[idx] = m.favOf(m.source(int(idx)))
		}
	}
	locations := make([]string, 0)
	if m.sortCol == colLocation && m.searchMode {
		locations = make([]string, total)
		for _, idx := range m.view {
			locations[idx] = strings.ToLower(joinPath(m.hits[idx].Path, ""))
		}
	}
	desc := m.sortOrder == walk.SortDescending

	sort.SliceStable(m.view, func(i, j int) bool {
		ia, ib := m.view[i], m.view[j]
		a, b := m.source(int(ia)), m.source(int(ib))
		// 文件夹始终排在文件之前，不受排序方向影响
		if fa, fb := a.Kind == boxapi.KindFolder, b.Kind == boxapi.KindFolder; fa != fb {
			return fa
		}
		// 按备注排序时，有备注的排在没有备注的前面，也不受排序方向影响
		if notes != nil {
			if ha, hb := notes[ia] != "", notes[ib] != ""; ha != hb {
				return ha
			}
		}
		// 按收藏排序时，已收藏的排在前面（同样不受排序方向影响），其余按名称
		if favs != nil && favs[ia] != favs[ib] {
			return favs[ia]
		}
		c := 0
		switch m.sortCol {
		case colType:
			c = strings.Compare(typeNames[ia], typeNames[ib])
		case colSize:
			c = compareInt(a.Size, b.Size)
		case colModified:
			c = compareInt(a.ModifiedAt, b.ModifiedAt)
		case colID:
			c = compareID(a.ID, b.ID)
		case colNote:
			c = strings.Compare(notes[ia], notes[ib])
		case colLocation:
			if len(locations) > 0 {
				c = strings.Compare(locations[ia], locations[ib])
			}
		}
		if c == 0 { // 主键相同（或按名称排序）时按名称，再按 ID，保证顺序稳定
			c = strings.Compare(lower[ia], lower[ib])
		}
		if c == 0 {
			c = compareID(a.ID, b.ID)
		}
		if desc {
			return c > 0
		}
		return c < 0
	})
}

func compareInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// compareID 按数值比较数字 ID（先比长度再比字典序，不需要转成整数）。
func compareID(a, b string) int {
	if len(a) != len(b) {
		return compareInt(int64(len(a)), int64(len(b)))
	}
	return strings.Compare(a, b)
}
