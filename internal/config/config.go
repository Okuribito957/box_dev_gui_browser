// Package config 负责 settings.json 的读写。
//
// 设置中不保存：访问令牌、私钥、口令、client secret、写操作开关状态（设计文档 §6.9）。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// 当前设置文件格式版本。
const CurrentVersion = 1

// 身份类型。
const (
	SubjectUser       = "user"       // App User
	SubjectEnterprise = "enterprise" // 服务账号
)

// 代理模式。
const (
	ProxyNone   = "none"
	ProxyManual = "manual"
	ProxyEnv    = "env"
)

// Profile 是一个命名的连接配置。
type Profile struct {
	Name          string `json:"name"`
	JWTConfigPath string `json:"jwtConfigPath"` // 只保存路径，不复制 JSON 内容
	SubjectType   string `json:"subjectType"`   // user / enterprise
	UserID        string `json:"userId"`        // subjectType 为 user 时必填
	RootFolderID  string `json:"rootFolderId"`  // 起始文件夹，默认 "0"
}

// Proxy 是代理设置。PasswordEnc 为 DPAPI 加密后的 Base64。
type Proxy struct {
	Mode        string `json:"mode"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Username    string `json:"username"`
	PasswordEnc string `json:"passwordEnc"`
}

// Transfer 是传输设置。
type Transfer struct {
	Concurrency int    `json:"concurrency"`
	DownloadDir string `json:"downloadDir"`
}

// Write 是写操作保护设置。只读版不使用，保留字段是为了与读写版共用同一份设置文件时
// 不丢失读写版保存的值。
type Write struct {
	// AutoOffMinutes 是（读写版中）写操作开关空闲多少分钟后自动关闭；0 表示不自动关闭。
	AutoOffMinutes int `json:"autoOffMinutes"`
}

// UI 是界面状态。
type UI struct {
	Window    []int             `json:"window"`              // 正常状态下的 [x, y, 宽, 高]
	Maximized bool              `json:"maximized,omitempty"` // 退出时是否最大化
	Splitter  []int             `json:"splitter"`            // 三栏宽度
	State     map[string]string `json:"state,omitempty"`     // 其他控件状态（列宽、列顺序等）
}

// Settings 对应整个 settings.json。
type Settings struct {
	Version       int       `json:"version"`
	ActiveProfile string    `json:"activeProfile"`
	Profiles      []Profile `json:"profiles"`
	Proxy         Proxy     `json:"proxy"`
	Transfer      Transfer  `json:"transfer"`
	Write         Write     `json:"write"`
	UI            UI        `json:"ui"`
}

// Default 返回首次运行时的默认设置。
func Default() *Settings {
	return &Settings{
		Version:  CurrentVersion,
		Profiles: []Profile{},
		Proxy:    Proxy{Mode: ProxyNone, Port: 8080},
		Transfer: Transfer{Concurrency: 3},
		Write:    Write{AutoOffMinutes: 10},
		UI:       UI{Window: []int{}, Splitter: []int{}},
	}
}

// Dir 返回应用数据目录 %APPDATA%\BoxBrowser。
func Dir() (string, error) {
	base := os.Getenv("APPDATA")
	if base == "" {
		d, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("无法确定应用数据目录: %w", err)
		}
		base = d
	}
	return filepath.Join(base, "BoxBrowser"), nil
}

// DefaultPath 返回 settings.json 的默认位置。
func DefaultPath() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "settings.json"), nil
}

// Load 读取设置。文件不存在时返回默认设置且不报错；
// 文件损坏时返回默认设置和错误，由调用方决定如何提示。
func Load(path string) (*Settings, error) {
	s := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return s, nil
		}
		return s, err
	}
	// 在默认值之上解码：文件里缺失的字段保持默认值
	if err := json.Unmarshal(data, s); err != nil {
		return Default(), fmt.Errorf("设置文件格式错误: %w", err)
	}
	s.Normalize()
	return s, nil
}

// Save 原子地写入设置：先写临时文件再改名，避免中途失败留下半个文件。
func Save(path string, s *Settings) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Normalize 把各字段修正到合法范围。
func (s *Settings) Normalize() {
	s.Version = CurrentVersion
	if s.Profiles == nil {
		s.Profiles = []Profile{}
	}
	for i := range s.Profiles {
		s.Profiles[i].Normalize()
	}
	switch s.Proxy.Mode {
	case ProxyNone, ProxyManual, ProxyEnv:
	default:
		s.Proxy.Mode = ProxyNone
	}
	s.Proxy.Host = strings.TrimSpace(s.Proxy.Host)
	if s.Proxy.Port < 0 || s.Proxy.Port > 65535 {
		s.Proxy.Port = 0
	}
	if s.Transfer.Concurrency < 1 {
		s.Transfer.Concurrency = 3
	}
	if s.Transfer.Concurrency > 8 {
		s.Transfer.Concurrency = 8
	}
	if s.Write.AutoOffMinutes < 0 {
		s.Write.AutoOffMinutes = 0
	}
	if s.UI.Window == nil {
		s.UI.Window = []int{}
	}
	if s.UI.Splitter == nil {
		s.UI.Splitter = []int{}
	}
	if s.FindProfile(s.ActiveProfile) == nil {
		s.ActiveProfile = ""
		if len(s.Profiles) > 0 {
			s.ActiveProfile = s.Profiles[0].Name
		}
	}
}

// Normalize 修正单个连接配置。
func (p *Profile) Normalize() {
	p.Name = strings.TrimSpace(p.Name)
	p.JWTConfigPath = strings.TrimSpace(p.JWTConfigPath)
	p.UserID = strings.TrimSpace(p.UserID)
	p.RootFolderID = strings.TrimSpace(p.RootFolderID)
	if p.SubjectType != SubjectEnterprise {
		p.SubjectType = SubjectUser
	}
	if p.RootFolderID == "" {
		p.RootFolderID = "0"
	}
}

// 连接配置的校验错误。界面层据此显示对应文案。
var (
	ErrProfileNameEmpty   = errors.New("profile: name is empty")
	ErrProfileJSONEmpty   = errors.New("profile: jwt config path is empty")
	ErrProfileUserIDEmpty = errors.New("profile: user id is empty")
	ErrProfileIDNotNumber = errors.New("profile: id is not numeric")
)

// Validate 检查连接配置是否填写完整。
func (p *Profile) Validate() error {
	if p.Name == "" {
		return ErrProfileNameEmpty
	}
	if p.JWTConfigPath == "" {
		return ErrProfileJSONEmpty
	}
	if p.SubjectType == SubjectUser {
		if p.UserID == "" {
			return ErrProfileUserIDEmpty
		}
		if !IsNumericID(p.UserID) {
			return ErrProfileIDNotNumber
		}
	}
	if !IsNumericID(p.RootFolderID) {
		return ErrProfileIDNotNumber
	}
	return nil
}

// IsNumericID 判断字符串是否为 Box 的数字 ID。
func IsNumericID(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// FindProfile 按名称查找连接配置，找不到返回 nil。
func (s *Settings) FindProfile(name string) *Profile {
	if name == "" {
		return nil
	}
	for i := range s.Profiles {
		if s.Profiles[i].Name == name {
			return &s.Profiles[i]
		}
	}
	return nil
}

// Clone 返回深拷贝，用于把设置交给后台协程保存。
func (s *Settings) Clone() *Settings {
	c := *s
	c.Profiles = append([]Profile{}, s.Profiles...)
	c.UI.Window = append([]int{}, s.UI.Window...)
	c.UI.Splitter = append([]int{}, s.UI.Splitter...)
	if s.UI.State != nil {
		c.UI.State = make(map[string]string, len(s.UI.State))
		for k, v := range s.UI.State {
			c.UI.State[k] = v
		}
	}
	return &c
}
