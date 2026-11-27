package ui

import (
	"strings"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"boxbrowser/internal/boxapi"
)

const (
	fileAttributeDirectory = 0x10
	fileAttributeNormal    = 0x80
	shgfiTypeName          = 0x400
)

// shellInfo 是某种扩展名在系统里注册的图标和类型名。
type shellInfo struct {
	icon     *walk.Icon
	typeName string
}

// shellCache 通过 SHGetFileInfo 按扩展名向系统查询图标和类型名（设计文档 §6.2）。
// 使用 SHGFI_USEFILEATTRIBUTES，所以不需要文件真实存在、也不访问磁盘；
// 结果按扩展名缓存，每种扩展名只查一次。只在 UI 线程使用。
type shellCache struct {
	byExt  map[string]*shellInfo
	folder *shellInfo
}

func newShellCache() *shellCache {
	return &shellCache{byExt: make(map[string]*shellInfo)}
}

func (c *shellCache) query(name string, attrs uint32) *shellInfo {
	var fi win.SHFILEINFO
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return &shellInfo{}
	}
	flags := uint32(win.SHGFI_ICON | win.SHGFI_SMALLICON | win.SHGFI_USEFILEATTRIBUTES | shgfiTypeName)
	if win.SHGetFileInfo(p, attrs, &fi, uint32(unsafe.Sizeof(fi)), flags) == 0 {
		return &shellInfo{}
	}
	info := &shellInfo{typeName: syscall.UTF16ToString(fi.SzTypeName[:])}
	if fi.HIcon != 0 {
		// NewIconFromHICON 接管 HICON 的所有权；图标在程序运行期间一直使用，不单独释放
		if ic, err := walk.NewIconFromHICON(fi.HIcon); err == nil {
			info.icon = ic
		} else {
			win.DestroyIcon(fi.HIcon)
		}
	}
	return info
}

// forFolder 返回文件夹的图标和类型名。
func (c *shellCache) forFolder() *shellInfo {
	if c.folder == nil {
		c.folder = c.query("folder", fileAttributeDirectory)
		c.folder.typeName = strTypeFolderName
	}
	return c.folder
}

// forFile 返回文件名对应的图标和类型名。
func (c *shellCache) forFile(name string) *shellInfo {
	ext := fileExt(name)
	if info, ok := c.byExt[ext]; ok {
		return info
	}
	query := "file" + ext
	info := c.query(query, fileAttributeNormal)
	if info.typeName == "" {
		// 系统没给出类型名：显示“XXX 文件”
		if ext == "" {
			info.typeName = strTypeFileName
		} else {
			info.typeName = strings.ToUpper(ext[1:]) + " " + strTypeFileName
		}
	}
	c.byExt[ext] = info
	return info
}

// forItem 按条目类型返回图标和类型名。
func (c *shellCache) forItem(kind boxapi.Kind, name string) *shellInfo {
	switch kind {
	case boxapi.KindFolder:
		return c.forFolder()
	case boxapi.KindWebLink:
		info := c.forFile("link.url")
		return &shellInfo{icon: info.icon, typeName: strTypeWebLinkName}
	default:
		return c.forFile(name)
	}
}
