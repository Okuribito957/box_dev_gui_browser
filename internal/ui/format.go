package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"boxbrowser/internal/boxapi"
)

// formatSize 把字节数格式化为 B / KB / MB / GB / TB（1024 进制，与资源管理器一致）。
func formatSize(n int64) string {
	if n < 0 {
		return ""
	}
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	units := [...]string{"KB", "MB", "GB", "TB", "PB"}
	v := float64(n)
	i := -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	switch {
	case v >= 100:
		return fmt.Sprintf("%.0f %s", v, units[i])
	case v >= 10:
		return fmt.Sprintf("%.1f %s", v, units[i])
	default:
		return fmt.Sprintf("%.2f %s", v, units[i])
	}
}

// formatBytesExact 返回带千位分隔符的字节数，如 "1,258,291"。
func formatBytesExact(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// formatSizeFull 返回“可读值 + 字节数”，如 "1.20 MB（1,258,291 字节）"。
func formatSizeFull(n int64) string {
	if n < 1024 {
		return fmt.Sprintf(strBytes, formatBytesExact(n))
	}
	return formatSize(n) + "（" + fmt.Sprintf(strBytes, formatBytesExact(n)) + "）"
}

// formatSpeed 格式化传输速度。
func formatSpeed(bytesPerSec float64) string {
	if bytesPerSec <= 0 {
		return ""
	}
	return formatSize(int64(bytesPerSec)) + "/s"
}

// formatUnix 把 Unix 秒格式化为本地时区的时间；0 表示未知，返回空串。
func formatUnix(sec int64) string {
	if sec == 0 {
		return ""
	}
	return time.Unix(sec, 0).Format("2006-01-02 15:04")
}

// formatTime 格式化为本地时区的完整时间；零值返回空串。
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func formatPerson(p *boxapi.Person) string {
	if p == nil {
		return ""
	}
	switch {
	case p.Name != "" && p.Login != "":
		return p.Name + " (" + p.Login + ")"
	case p.Name != "":
		return p.Name
	default:
		return p.Login
	}
}

// displayName 返回路径项的显示名：根文件夹（ID 0）统一显示为“所有文件”，
// 而不是 Box 按账号语言返回的 "All Files" / "すべてのファイル"。
func displayName(e boxapi.PathEntry) string {
	if e.ID == "0" {
		return strRootName
	}
	return e.Name
}

// joinPath 把路径拼成 "/dev/data/md" 的形式：根文件夹（ID 0）省略，只保留开头的斜杠。
// leaf 非空时追加为最后一段。
func joinPath(path []boxapi.PathEntry, leaf string) string {
	var b strings.Builder
	for _, e := range path {
		if e.ID == "0" {
			continue
		}
		b.WriteByte('/')
		b.WriteString(e.Name)
	}
	if leaf != "" {
		b.WriteByte('/')
		b.WriteString(leaf)
	}
	if b.Len() == 0 {
		return "/"
	}
	return b.String()
}

// fileExt 返回小写的扩展名（含点）；没有扩展名返回空串。以点开头的名字（.gitignore）视为没有扩展名。
func fileExt(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 || i == len(name)-1 {
		return ""
	}
	ext := name[i:]
	if len(ext) > 16 || strings.ContainsAny(ext, " /\\") {
		return ""
	}
	return strings.ToLower(ext)
}
