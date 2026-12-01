// Package boxapi 用标准库 net/http 直接调用 Box REST API（设计文档 §2.2、§7）。
//
// 只读接口在 read.go，写接口（上传预检、上传、删除）在 write.go。
// 写请求还要过网络层的白名单：context 里没有有效写许可就发不出去（设计文档 §6.6）。
package boxapi

import (
	"bytes"
	"strconv"
	"time"
)

// Kind 是条目类型。用 uint8 而不是字符串，万级条目时省内存。
type Kind uint8

const (
	KindFolder Kind = iota
	KindFile
	KindWebLink
)

// APIName 返回 Box API 中的类型名。
func (k Kind) APIName() string {
	switch k {
	case KindFolder:
		return "folder"
	case KindWebLink:
		return "web_link"
	default:
		return "file"
	}
}

func kindOf(apiType string) Kind {
	switch apiType {
	case "folder":
		return KindFolder
	case "web_link":
		return KindWebLink
	default:
		return KindFile
	}
}

// Item 是树和列表共用的精简条目，只保留列表展示所需字段（设计文档 §3.4）。
type Item struct {
	ID         string
	Name       string
	ETag       string
	Size       int64
	ModifiedAt int64 // Unix 秒；0 表示未知。比 time.Time 省内存
	Kind       Kind
}

// PathEntry 是路径上的一级文件夹。
type PathEntry struct {
	ID   string
	Name string
}

// User 是当前身份的信息。
type User struct {
	ID            string
	Name          string
	Login         string
	SpaceAmount   int64
	SpaceUsed     int64
	MaxUploadSize int64
}

// Person 是创建者、修改者、所有者等人员信息。
type Person struct {
	ID    string
	Name  string
	Login string
}

// Lock 是文件锁定信息。
type Lock struct {
	By                  *Person
	CreatedAt           time.Time
	ExpiresAt           time.Time
	IsDownloadPrevented bool
}

// SharedLink 是已有的共享链接（只读显示，本应用不创建、不删除）。
type SharedLink struct {
	URL             string
	Access          string
	EffectiveAccess string
	UnsharedAt      time.Time
	IsPasswordSet   bool
	DownloadCount   int64
}

// Detail 是文件、文件夹或 Web 链接的详细信息（设计文档 §6.3）。
type Detail struct {
	Kind        Kind
	ID          string
	Name        string
	ETag        string
	Description string
	Extension   string
	Size        int64
	Path        []PathEntry // 从根到父文件夹，不含自身
	ParentID    string

	CreatedAt         time.Time
	ModifiedAt        time.Time
	ContentCreatedAt  time.Time
	ContentModifiedAt time.Time

	CreatedBy  *Person
	ModifiedBy *Person
	OwnedBy    *Person

	SHA1          string
	VersionNumber string
	FileVersionID string

	Lock       *Lock
	SharedLink *SharedLink
	URL        string // 仅 Web 链接
}

// Item 把详情压缩成列表条目。
func (d *Detail) Item() Item {
	it := Item{ID: d.ID, Name: d.Name, ETag: d.ETag, Size: d.Size, Kind: d.Kind}
	if !d.ModifiedAt.IsZero() {
		it.ModifiedAt = d.ModifiedAt.Unix()
	}
	return it
}

// SearchQuery 是 Box 搜索的参数（设计文档 §6.4）。
type SearchQuery struct {
	Query            string
	AncestorFolderID string   // 非空且不为 "0" 时限定在该文件夹及其子文件夹
	Type             string   // "" / "file" / "folder"
	IncludeContent   bool     // 默认只匹配名称
	Extensions       []string // 扩展名过滤，不含点
	Offset           int
	Limit            int // 0 表示用接口上限 200
}

// SearchHit 是一条搜索结果。
type SearchHit struct {
	Item
	Path []PathEntry // 所在路径：从根到父文件夹
}

// SearchPage 是一页搜索结果。
type SearchPage struct {
	Hits   []SearchHit
	Total  int
	Offset int
	Limit  int
}

// ---- JSON 解码用的内部类型 ----

// apiTime 解析 Box 的 RFC 3339 时间，容忍 null 和空串。
type apiTime struct{ time.Time }

func (t *apiTime) UnmarshalJSON(b []byte) error {
	if len(b) < 2 || b[0] != '"' {
		return nil // null 或其他非字符串：保持零值
	}
	s := string(b[1 : len(b)-1])
	if s == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil // 无法解析的时间按“未知”处理，不让整个响应失败
	}
	t.Time = parsed
	return nil
}

func (t apiTime) unix() int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// apiInt 解析整数，容忍 null、浮点和科学计数法（Box 对很大的文件夹大小可能返回 1.5E10 这种形式）。
type apiInt int64

func (n *apiInt) UnmarshalJSON(b []byte) error {
	b = bytes.Trim(b, `"`)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil
	}
	if v, err := strconv.ParseInt(string(b), 10, 64); err == nil {
		*n = apiInt(v)
		return nil
	}
	if f, err := strconv.ParseFloat(string(b), 64); err == nil {
		*n = apiInt(f)
	}
	return nil
}

type rawPerson struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Login string `json:"login"`
}

func (p *rawPerson) person() *Person {
	if p == nil || (p.ID == "" && p.Name == "" && p.Login == "") {
		return nil
	}
	return &Person{ID: p.ID, Name: p.Name, Login: p.Login}
}

type rawPath struct {
	Entries []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"entries"`
}

func (p *rawPath) entries() []PathEntry {
	if p == nil || len(p.Entries) == 0 {
		return nil
	}
	out := make([]PathEntry, len(p.Entries))
	for i, e := range p.Entries {
		out[i] = PathEntry{ID: e.ID, Name: e.Name}
	}
	return out
}

// rawItem 是列目录和搜索共用的条目结构，只声明请求过的字段。
type rawItem struct {
	Type       string   `json:"type"`
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	ETag       string   `json:"etag"`
	Size       apiInt   `json:"size"`
	ModifiedAt apiTime  `json:"modified_at"`
	Path       *rawPath `json:"path_collection"`
}

func (r *rawItem) item() Item {
	return Item{
		ID:         r.ID,
		Name:       r.Name,
		ETag:       r.ETag,
		Size:       int64(r.Size),
		ModifiedAt: r.ModifiedAt.unix(),
		Kind:       kindOf(r.Type),
	}
}

type rawDetail struct {
	Type              string     `json:"type"`
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	ETag              string     `json:"etag"`
	Description       string     `json:"description"`
	Extension         string     `json:"extension"`
	Size              apiInt     `json:"size"`
	Path              *rawPath   `json:"path_collection"`
	Parent            *rawPerson `json:"parent"` // 只用到 id，结构与人员相同
	CreatedAt         apiTime    `json:"created_at"`
	ModifiedAt        apiTime    `json:"modified_at"`
	ContentCreatedAt  apiTime    `json:"content_created_at"`
	ContentModifiedAt apiTime    `json:"content_modified_at"`
	CreatedBy         *rawPerson `json:"created_by"`
	ModifiedBy        *rawPerson `json:"modified_by"`
	OwnedBy           *rawPerson `json:"owned_by"`
	SHA1              string     `json:"sha1"`
	VersionNumber     string     `json:"version_number"`
	FileVersion       *struct {
		ID string `json:"id"`
	} `json:"file_version"`
	Lock *struct {
		CreatedBy           *rawPerson `json:"created_by"`
		CreatedAt           apiTime    `json:"created_at"`
		ExpiresAt           apiTime    `json:"expires_at"`
		IsDownloadPrevented bool       `json:"is_download_prevented"`
	} `json:"lock"`
	SharedLink *struct {
		URL             string  `json:"url"`
		Access          string  `json:"access"`
		EffectiveAccess string  `json:"effective_access"`
		UnsharedAt      apiTime `json:"unshared_at"`
		IsPasswordSet   bool    `json:"is_password_enabled"`
		DownloadCount   apiInt  `json:"download_count"`
	} `json:"shared_link"`
	URL string `json:"url"`
}

func (r *rawDetail) detail() *Detail {
	d := &Detail{
		Kind:              kindOf(r.Type),
		ID:                r.ID,
		Name:              r.Name,
		ETag:              r.ETag,
		Description:       r.Description,
		Extension:         r.Extension,
		Size:              int64(r.Size),
		Path:              r.Path.entries(),
		CreatedAt:         r.CreatedAt.Time,
		ModifiedAt:        r.ModifiedAt.Time,
		ContentCreatedAt:  r.ContentCreatedAt.Time,
		ContentModifiedAt: r.ContentModifiedAt.Time,
		CreatedBy:         r.CreatedBy.person(),
		ModifiedBy:        r.ModifiedBy.person(),
		OwnedBy:           r.OwnedBy.person(),
		SHA1:              r.SHA1,
		VersionNumber:     r.VersionNumber,
		URL:               r.URL,
	}
	if r.Parent != nil {
		d.ParentID = r.Parent.ID
	}
	// 位于根目录下的条目，Box 返回的 parent 可能是 null：用路径的最后一级补上
	if d.ParentID == "" && len(d.Path) > 0 {
		d.ParentID = d.Path[len(d.Path)-1].ID
	}
	if r.FileVersion != nil {
		d.FileVersionID = r.FileVersion.ID
	}
	if r.Lock != nil {
		d.Lock = &Lock{
			By:                  r.Lock.CreatedBy.person(),
			CreatedAt:           r.Lock.CreatedAt.Time,
			ExpiresAt:           r.Lock.ExpiresAt.Time,
			IsDownloadPrevented: r.Lock.IsDownloadPrevented,
		}
	}
	if r.SharedLink != nil && r.SharedLink.URL != "" {
		d.SharedLink = &SharedLink{
			URL:             r.SharedLink.URL,
			Access:          r.SharedLink.Access,
			EffectiveAccess: r.SharedLink.EffectiveAccess,
			UnsharedAt:      r.SharedLink.UnsharedAt.Time,
			IsPasswordSet:   r.SharedLink.IsPasswordSet,
			DownloadCount:   int64(r.SharedLink.DownloadCount),
		}
	}
	return d
}
