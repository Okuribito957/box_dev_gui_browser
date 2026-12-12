package ui

import (
	"fmt"
	"strings"

	"github.com/lxn/walk"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

// detailRow 是详情面板中的一行：分组标题或“属性 / 值”。
type detailRow struct {
	label  string
	value  string
	header bool
	hint   bool // 提示行（“选择一个项目…”），不是真正的属性
}

// detailModel 是详情面板（两列表格）的模型。
type detailModel struct {
	walk.TableModelBase
	rows []detailRow

	// 供“复制 ID / 复制路径”使用
	id   string
	path string
}

func (m *detailModel) RowCount() int { return len(m.rows) }

func (m *detailModel) Value(row, col int) interface{} {
	if row < 0 || row >= len(m.rows) {
		return ""
	}
	if col == 0 {
		return m.rows[row].label
	}
	return m.rows[row].value
}

func (m *detailModel) set(rows []detailRow, id, path string) {
	m.rows, m.id, m.path = rows, id, path
	m.PublishRowsReset()
}

// clear 清空面板，只显示一行提示。
func (m *detailModel) clear(hint string) {
	var rows []detailRow
	if hint != "" {
		// 提示放在较宽的“值”列，避免被窄的“属性”列截断
		rows = []detailRow{{value: hint, hint: true}}
	}
	m.set(rows, "", "")
}

// text 返回全部内容的纯文本形式（“复制全部”）。
func (m *detailModel) text() string {
	var b strings.Builder
	for _, r := range m.rows {
		if r.hint {
			continue
		}
		if r.header {
			if b.Len() > 0 {
				b.WriteString("\r\n")
			}
			fmt.Fprintf(&b, "[%s]\r\n", r.label)
			continue
		}
		fmt.Fprintf(&b, "%s: %s\r\n", r.label, r.value)
	}
	return b.String()
}

type detailBuilder struct{ rows []detailRow }

func (b *detailBuilder) group(name string) {
	b.rows = append(b.rows, detailRow{label: name, header: true})
}

func (b *detailBuilder) add(label, value string) {
	b.rows = append(b.rows, detailRow{label: label, value: value})
}

// addOpt 只在值非空时添加。
func (b *detailBuilder) addOpt(label, value string) {
	if value != "" {
		b.add(label, value)
	}
}

// localMarks 添加“本地标记”分组（二期设计 §4.4）：备注、收藏时间。
// 内容来自本地，不等详情请求；条目没有任何标记时不添加这个分组。
func (b *detailBuilder) localMarks(mk *marks.Mark) {
	if mk == nil || (mk.Note == "" && !mk.Fav) {
		return
	}
	b.group(strGrpLocal)
	if mk.Note != "" {
		b.add(strPropNote, mk.Note)
	}
	if mk.Fav {
		b.add(strPropFavAt, formatTime(mk.FavAt))
	}
}

// previewRows 用列表里已有的信息立即填充面板；其余字段显示为“…”，等详情请求返回后替换。
// 这样选中一行时面板立刻有内容，不必等网络。
// mk 是条目的本地标记，没有时为 nil。
func previewRows(it *boxapi.Item, typeName, fullPath string, mk *marks.Mark) []detailRow {
	var b detailBuilder
	b.group(strGrpBasic)
	b.add(strPropName, it.Name)
	b.add(strPropID, it.ID)
	b.add(strPropType, typeName)
	if it.Kind != boxapi.KindWebLink {
		b.add(strPropSize, formatSizeFull(it.Size))
	}
	b.localMarks(mk)
	b.group(strGrpLocation)
	if fullPath != "" {
		b.add(strPropPath, fullPath)
	} else {
		b.add(strPropPath, strDetailLoading)
	}
	b.group(strGrpTime)
	b.add(strPropModified, formatUnix(it.ModifiedAt))
	b.add(strPropCreated, strDetailLoading)
	b.group(strGrpPeople)
	b.add(strPropOwnedBy, strDetailLoading)
	return b.rows
}

// detailRows 按设计文档 §6.3 的分组生成详情内容；mk 是条目的本地标记，没有时为 nil。
func detailRows(d *boxapi.Detail, typeName string, mk *marks.Mark) (rows []detailRow, fullPath string) {
	fullPath = joinPath(d.Path, d.Name)
	isFile := d.Kind == boxapi.KindFile
	var b detailBuilder

	b.group(strGrpBasic)
	b.add(strPropName, d.Name)
	b.add(strPropID, d.ID)
	b.add(strPropType, typeName)
	if isFile {
		b.addOpt(strPropExt, d.Extension)
	}
	if d.Kind == boxapi.KindWebLink {
		b.add(strPropURL, d.URL)
	} else {
		b.add(strPropSize, formatSizeFull(d.Size))
	}
	b.add(strPropDesc, orNone(d.Description))
	b.localMarks(mk)

	b.group(strGrpLocation)
	b.add(strPropPath, fullPath)
	b.add(strPropParent, orNone(d.ParentID))

	b.group(strGrpTime)
	b.add(strPropCreated, formatTime(d.CreatedAt))
	b.add(strPropModified, formatTime(d.ModifiedAt))
	if d.Kind != boxapi.KindWebLink {
		b.addOpt(strPropCCreated, formatTime(d.ContentCreatedAt))
		b.addOpt(strPropCModified, formatTime(d.ContentModifiedAt))
	}

	b.group(strGrpPeople)
	b.add(strPropCreatedBy, orNone(formatPerson(d.CreatedBy)))
	b.add(strPropModifiedBy, orNone(formatPerson(d.ModifiedBy)))
	b.add(strPropOwnedBy, orNone(formatPerson(d.OwnedBy)))

	b.group(strGrpVersion)
	if isFile {
		b.add(strPropSHA1, orNone(d.SHA1))
		b.add(strPropVersion, orNone(d.VersionNumber))
	}
	b.add(strPropETag, orNone(d.ETag))

	b.group(strGrpStatus)
	if isFile {
		b.add(strPropLock, lockText(d.Lock))
	}
	if sl := d.SharedLink; sl != nil {
		url := sl.URL
		if sl.IsPasswordSet {
			url += strValPwdProtected
		}
		b.add(strPropShared, url)
		access := sl.EffectiveAccess
		if access == "" {
			access = sl.Access
		}
		b.add(strPropSharedAcc, orNone(access))
		if sl.UnsharedAt.IsZero() {
			b.add(strPropSharedExp, strValNeverExpire)
		} else {
			b.add(strPropSharedExp, formatTime(sl.UnsharedAt))
		}
	} else {
		b.add(strPropShared, strValNone)
	}
	return b.rows, fullPath
}

func orNone(s string) string {
	if s == "" {
		return strValNone
	}
	return s
}

func lockText(l *boxapi.Lock) string {
	if l == nil {
		return strValNotLocked
	}
	who := formatPerson(l.By)
	if who == "" {
		who = "?"
	}
	s := fmt.Sprintf(strValLockedBy, who)
	if !l.CreatedAt.IsZero() {
		s += fmt.Sprintf(strValLockedAt, formatTime(l.CreatedAt))
	}
	if !l.ExpiresAt.IsZero() {
		s += fmt.Sprintf(strValLockExpires, formatTime(l.ExpiresAt))
	}
	if l.IsDownloadPrevented {
		s += strValNoDownload
	}
	return s
}
