package ui

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/lxn/walk"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

// 本文件是标记界面中不依赖窗口的部分（有单元测试）：
//   - 编辑备注对话框（二期设计 §4.2）的初始内容、按钮的可用条件、计数和说明文字；
//   - 收藏动作的文字规则（§5.1）；
//   - “查看收藏夹”对话框（§5.4）的表格模型：三种显示、过滤、排序、汇总行，以及删除标记的确认文字；
//   - 定位收藏项失败时的提示（§5.5）。
// 对话框本身在 marksdlg.go。

// noteTarget 是编辑备注、收藏等操作的一个条目：主窗口列表里的选中项，或“查看收藏夹”对话框里的一行。
type noteTarget struct {
	item   boxapi.Item
	path   string // 完整路径（含自身），显示用
	folder string // 所在文件夹的路径，记作快照
	note   string // 现有备注
	fav    bool   // 是否已收藏
}

// entryTarget 把“查看收藏夹”对话框里的一条记录转换为操作对象。名称和路径取自快照。
func entryTarget(e *app.MarkEntry) noteTarget {
	return noteTarget{
		item:   boxapi.Item{ID: e.ID, Name: e.Mark.Name, Kind: e.Kind},
		path:   childPath(e.Mark.Path, e.Mark.Name),
		folder: e.Mark.Path,
		note:   e.Mark.Note,
		fav:    e.Mark.Fav,
	}
}

// childPath 把文件夹路径和名称拼成完整路径："/dev" + "a" → "/dev/a"，"/" + "a" → "/a"。
func childPath(folder, name string) string {
	if folder == "" {
		return name
	}
	return strings.TrimSuffix(folder, "/") + "/" + name
}

// toMarkTargets 转换为用例层的参数。
func toMarkTargets(targets []noteTarget) []app.MarkTarget {
	out := make([]app.MarkTarget, len(targets))
	for i, t := range targets {
		out[i] = app.MarkTarget{Kind: t.item.Kind, ID: t.item.ID, Name: t.item.Name, Folder: t.folder}
	}
	return out
}

// noteEdit 是一次编辑备注：选中的条目。
type noteEdit struct {
	targets []noteTarget
}

func (e *noteEdit) multi() bool { return len(e.targets) > 1 }

// initialText 返回输入框的初始内容：单项时是现有备注；多项时，
// 备注全部相同就填入它，否则留空。
func (e *noteEdit) initialText() string {
	if len(e.targets) == 0 {
		return ""
	}
	first := e.targets[0].note
	for _, t := range e.targets[1:] {
		if t.note != first {
			return ""
		}
	}
	return first
}

// canSave 报告“保存”是否可用：文本（规范化后）非空；单项时还要与原来的备注不同。
// 空文本不代表删除，删除用“清除备注”。
func (e *noteEdit) canSave(input string) bool {
	if len(e.targets) == 0 {
		return false
	}
	n := marks.NormalizeNote(input)
	if n == "" {
		return false
	}
	if !e.multi() {
		return n != e.targets[0].note
	}
	return true
}

// canClear 报告“清除备注”是否可用：选中项里至少有一个有备注。
func (e *noteEdit) canClear() bool {
	for _, t := range e.targets {
		if t.note != "" {
			return true
		}
	}
	return false
}

// noteCounter 返回输入框旁的计数，如 "15 / 200"。
func noteCounter(input string) string {
	return fmt.Sprintf(strNoteCounter, utf8.RuneCountInString(input), marks.MaxNoteLen)
}

// selectionText 返回多选时的标题行，如 "已选择 5 项（文件夹 3，文件 2）"。
func (e *noteEdit) selectionText() string {
	var folders, files, links int
	for _, t := range e.targets {
		switch t.item.Kind {
		case boxapi.KindFolder:
			folders++
		case boxapi.KindWebLink:
			links++
		default:
			files++
		}
	}
	var parts []string
	if folders > 0 {
		parts = append(parts, fmt.Sprintf(strKindNFolder, folders))
	}
	if files > 0 {
		parts = append(parts, fmt.Sprintf(strKindNFile, files))
	}
	if links > 0 {
		parts = append(parts, fmt.Sprintf(strKindNWebLink, links))
	}
	return fmt.Sprintf(strNoteSelected, len(e.targets), strings.Join(parts, "，"))
}

// namesText 返回多选时列出的名称：最多 max 个，每行一个，超出时最后一行是省略号。
func (e *noteEdit) namesText(max int) string {
	var b strings.Builder
	for i, t := range e.targets {
		if i > 0 {
			b.WriteString("\r\n")
		}
		if i == max {
			b.WriteString(strNoteMore)
			break
		}
		b.WriteString(t.item.Name)
	}
	return b.String()
}

// overwriteText 返回多选时输入框下方的说明：有多少项的现有备注会被覆盖。
func (e *noteEdit) overwriteText(input string) string {
	n := marks.NormalizeNote(input)
	over := 0
	for _, t := range e.targets {
		if t.note != "" && t.note != n {
			over++
		}
	}
	if over == 0 {
		return fmt.Sprintf(strNoteSame, len(e.targets))
	}
	return fmt.Sprintf(strNoteOverwrite, len(e.targets), over)
}

// markTargets 转换为用例层的参数。
func (e *noteEdit) markTargets() []app.MarkTarget { return toMarkTargets(e.targets) }

// ---- 收藏（二期设计 §5.1）----

// allFav 报告各条目是否全部已收藏。是则动作为“取消收藏”，否则为“添加到收藏”
// （只收藏其中还没收藏的）。没有条目时为 false。
func allFav(targets []noteTarget) bool {
	for _, t := range targets {
		if !t.fav {
			return false
		}
	}
	return len(targets) > 0
}

// favActionText 返回收藏动作的文字：remove（条目全部已收藏，见 allFav）时是“取消收藏”，
// 否则是“添加到收藏”。menu 为 true 时是主菜单里带访问键的写法。
func favActionText(remove, menu bool) string {
	switch {
	case menu && remove:
		return strMenuFavRemove
	case menu:
		return strMenuFavAdd
	case remove:
		return strFavRemove
	}
	return strFavAdd
}

// favResultText 返回收藏或取消收藏之后状态栏的文字。
func favResultText(fav bool, n int) string {
	if fav {
		return fmt.Sprintf(strFavAdded, n)
	}
	return fmt.Sprintf(strFavRemoved, n)
}

// removeMarksConfirm 返回删除标记前的确认文字；选中项里没有备注时不需要确认（ask 为 false）。
func removeMarksConfirm(targets []noteTarget) (text string, ask bool) {
	notes := 0
	for _, t := range targets {
		if t.note != "" {
			notes++
		}
	}
	if notes == 0 {
		return "", false
	}
	return fmt.Sprintf(strFavRemoveConfirm, len(targets), notes), true
}

// locateError 是定位收藏项时 Box 回答 404 或 403 的错误，提示文字带上 ID（二期设计 §5.5）。
type locateError struct {
	id  string
	err error
}

// newLocateError 在 err 是 404 或 403 时包装它，否则原样返回。
func newLocateError(id string, err error) error {
	if s := boxapi.StatusOf(err); s == http.StatusNotFound || s == http.StatusForbidden {
		return &locateError{id: id, err: err}
	}
	return err
}

func (e *locateError) Error() string { return e.err.Error() }
func (e *locateError) Unwrap() error { return e.err }

func (e *locateError) text() string {
	if boxapi.IsNotFound(e.err) {
		return fmt.Sprintf(strLocateNotFound, e.id)
	}
	return fmt.Sprintf(strLocateDenied, e.id)
}

// ---- “查看收藏夹”对话框的表格（二期设计 §5.4）----

// favView 是“查看收藏夹”对话框的显示范围。
type favView int

const (
	favShowFav  favView = iota // 已收藏的条目（默认）
	favShowNote                // 有备注的条目
	favShowAll                 // 有任何标记的条目
)

// “查看收藏夹”对话框表格的列号。
const (
	favColStar = iota
	favColName
	favColType
	favColPath
	favColNote
	favColID
	favColState
)

// favModel 是“查看收藏夹”对话框的表格模型。内容全部来自本地标记，不发请求；
// 名称和路径是快照（二期设计 §3.2）。
type favModel struct {
	walk.TableModelBase
	walk.SorterBase

	all       []app.MarkEntry // 当前作用域的全部记录
	view      []int           // 按显示范围、过滤和排序得到的 all 的下标
	show      favView
	filter    string // 小写
	sortCol   int
	sortOrder walk.SortOrder
}

// newFavModel 创建模型。默认只显示收藏；默认排序：文件夹在前、文件在后，各自按名称。
func newFavModel() *favModel {
	return &favModel{show: favShowFav, sortCol: favColName, sortOrder: walk.SortAscending}
}

func (m *favModel) RowCount() int { return len(m.view) }

// entryAt 返回第 row 行的记录。
func (m *favModel) entryAt(row int) *app.MarkEntry {
	if row < 0 || row >= len(m.view) {
		return nil
	}
	return &m.all[m.view[row]]
}

// rowOf 返回记录对应的行号，不在当前显示里时返回 -1。
func (m *favModel) rowOf(kind boxapi.Kind, id string) int {
	for row, i := range m.view {
		if e := &m.all[i]; e.Kind == kind && e.ID == id {
			return row
		}
	}
	return -1
}

func (m *favModel) Value(row, col int) interface{} {
	e := m.entryAt(row)
	if e == nil {
		return ""
	}
	return m.valueOf(e, col)
}

// valueOf 返回记录在某一列显示的内容。
func (m *favModel) valueOf(e *app.MarkEntry, col int) string {
	switch col {
	case favColStar:
		if e.Mark.Fav {
			return strFavStar
		}
	case favColName:
		return e.Mark.Name
	case favColType:
		return kindName(e.Kind)
	case favColPath:
		return e.Mark.Path
	case favColNote:
		return e.Mark.Note
	case favColID:
		return e.ID
	case favColState:
		if e.Mark.Missing {
			return strFavMissing
		}
	}
	return ""
}

// setEntries 换上新的记录（打开对话框时，或标记有变化之后）。
func (m *favModel) setEntries(all []app.MarkEntry) {
	m.all = all
	m.rebuild()
}

// setShow 切换显示范围，返回是否有变化。
func (m *favModel) setShow(v favView) bool {
	if v == m.show {
		return false
	}
	m.show = v
	m.rebuild()
	return true
}

// setFilter 设置过滤文本（对名称、路径、备注、ID 做不区分大小写的子串匹配），返回是否有变化。
func (m *favModel) setFilter(text string) bool {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == m.filter {
		return false
	}
	m.filter = text
	m.rebuild()
	return true
}

func (m *favModel) shown(e *app.MarkEntry) bool {
	switch m.show {
	case favShowFav:
		if !e.Mark.Fav {
			return false
		}
	case favShowNote:
		if e.Mark.Note == "" {
			return false
		}
	}
	if m.filter == "" {
		return true
	}
	for _, s := range [...]string{e.Mark.Name, e.Mark.Path, e.Mark.Note, e.ID} {
		if strings.Contains(strings.ToLower(s), m.filter) {
			return true
		}
	}
	return false
}

// rebuild 重新计算显示的行（范围 + 过滤 + 排序）并通知表格。
func (m *favModel) rebuild() {
	m.view = m.view[:0]
	for i := range m.all {
		if m.shown(&m.all[i]) {
			m.view = append(m.view, i)
		}
	}
	m.sortView()
	m.PublishRowsReset()
}

func (m *favModel) ColumnSortable(col int) bool { return true }
func (m *favModel) SortedColumn() int           { return m.sortCol }
func (m *favModel) SortOrder() walk.SortOrder   { return m.sortOrder }

// Sort 在点击列头时由 TableView 调用。
func (m *favModel) Sort(col int, order walk.SortOrder) error {
	m.sortCol, m.sortOrder = col, order
	m.sortView()
	m.PublishRowsReset()
	return m.SorterBase.Sort(col, order)
}

// sortView 排序：文件夹始终在前；按“★”“备注”“状态”列排序时，有内容的排在前面（不受方向影响）；
// 主键相同时按名称，再按 ID。
func (m *favModel) sortView() {
	col := m.sortCol
	keys := make([]string, len(m.all)) // 排序键只算一次，按 all 的下标存放
	if col != favColName && col != favColID {
		for _, i := range m.view {
			keys[i] = strings.ToLower(m.valueOf(&m.all[i], col))
		}
	}
	nonEmptyFirst := col == favColStar || col == favColNote || col == favColState
	desc := m.sortOrder == walk.SortDescending
	sort.SliceStable(m.view, func(i, j int) bool {
		ia, ib := m.view[i], m.view[j]
		a, b := &m.all[ia], &m.all[ib]
		if fa, fb := a.Kind == boxapi.KindFolder, b.Kind == boxapi.KindFolder; fa != fb {
			return fa
		}
		if nonEmptyFirst {
			if ha, hb := keys[ia] != "", keys[ib] != ""; ha != hb {
				return ha
			}
		}
		c := strings.Compare(keys[ia], keys[ib])
		if col == favColID {
			c = compareID(a.ID, b.ID)
		}
		if c == 0 {
			c = strings.Compare(strings.ToLower(a.Mark.Name), strings.ToLower(b.Mark.Name))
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

// summary 返回表格下方的汇总行，如“显示 4 项，共 5 项（收藏 4，备注 3）。…”。
func (m *favModel) summary() string {
	favs, notes := 0, 0
	for i := range m.all {
		if m.all[i].Mark.Fav {
			favs++
		}
		if m.all[i].Mark.Note != "" {
			notes++
		}
	}
	return fmt.Sprintf(strFavSummary, len(m.view), len(m.all), favs, notes)
}

// marksErrText 返回标记写盘失败的原因文字。
func marksErrText(err error) string {
	var se *app.MarksSaveError
	if errors.As(err, &se) {
		err = se.Err
	}
	if errors.Is(err, app.ErrMarksReadOnly) {
		return strMarksReadOnly
	}
	return err.Error()
}

// marksReportText 返回启动时读入标记文件遇到问题的提示（二期设计 §3.4）；没有问题时返回空串。
func marksReportText(rep marks.LoadReport, path string) string {
	switch {
	case rep.ReadErr != nil:
		return fmt.Sprintf(strMarksReadFailed, path, rep.ReadErr)
	case rep.Corrupt != nil && rep.RenamedTo == "":
		return fmt.Sprintf(strMarksCorruptKept, path, rep.RenameErr)
	case rep.Corrupt != nil && rep.Restored >= 0:
		return fmt.Sprintf(strMarksCorruptBak, rep.RenamedTo, rep.Restored)
	case rep.Corrupt != nil:
		return fmt.Sprintf(strMarksCorruptNone, rep.RenamedTo)
	case rep.TooNew > 0:
		return strMarksReadOnly
	}
	return ""
}
