package transfer

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// maxNameUnits 是清洗后文件名的最大长度（UTF-16 单元）。
// NTFS 单个路径分量上限是 255，这里给 ".part" 后缀和自动改名的 " (N)" 留出余量。
const maxNameUnits = 240

// SanitizeName 把 Box 文件名转换成合法的 Windows 文件名（设计文档 §6.5）：
// Box 允许而 Windows 不允许的字符替换为 "_"，保留名（CON、NUL 等）加 "_"，
// 结尾的点和空格替换为 "_"（Windows 会悄悄丢掉它们，导致名称对不上）。
func SanitizeName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			b.WriteByte('_')
		case strings.ContainsRune(`<>:"/\|?*`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	s := b.String()

	// 结尾的点和空格
	trimmed := strings.TrimRight(s, ". ")
	s = trimmed + strings.Repeat("_", len(s)-len(trimmed))
	if s == "" {
		return "_"
	}

	// 保留设备名：判断第一个点之前的部分，不区分大小写（"NUL.txt" 同样不合法）
	base, rest := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		base, rest = s[:i], s[i:]
	}
	if isReservedName(strings.TrimRight(base, " ")) {
		s = base + "_" + rest
	}

	return truncateName(s)
}

func isReservedName(base string) bool {
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// truncateName 把过长的文件名截短，尽量保留扩展名。
func truncateName(s string) string {
	if utf16Len(s) <= maxNameUnits {
		return s
	}
	ext := filepath.Ext(s)
	if utf16Len(ext) > 20 { // 太长的“扩展名”多半不是真正的扩展名
		ext = ""
	}
	stem := s[:len(s)-len(ext)]
	budget := maxNameUnits - utf16Len(ext)
	var b strings.Builder
	used := 0
	for _, r := range stem {
		n := utf16.RuneLen(r)
		if n < 0 {
			n = 1
		}
		if used+n > budget {
			break
		}
		b.WriteRune(r)
		used += n
	}
	out := strings.TrimRight(b.String(), ". ") + ext
	if out == "" {
		return "_"
	}
	return out
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if l := utf16.RuneLen(r); l > 0 {
			n += l
		} else {
			n++
		}
	}
	return n
}

// UniquePath 返回 dir 下不与已有文件冲突的路径：name 被占用时依次尝试
// "name (1).ext"、"name (2).ext"……taken 判断某个路径是否已被占用（磁盘上存在或已被其他任务预定）。
func UniquePath(dir, name string, taken func(path string) bool) string {
	p := filepath.Join(dir, name)
	if !taken(p) {
		return p
	}
	ext := filepath.Ext(name)
	stem := name[:len(name)-len(ext)]
	for i := 1; ; i++ {
		p = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if !taken(p) {
			return p
		}
	}
}

// PathKey 返回用于比较路径是否相同的键（Windows 文件名不区分大小写）。
func PathKey(path string) string {
	return strings.ToLower(filepath.Clean(path))
}
