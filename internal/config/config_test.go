package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMissingFileReturnsDefault(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "nope", "settings.json"))
	if err != nil {
		t.Fatalf("文件不存在不应报错: %v", err)
	}
	if s.Transfer.Concurrency != 3 || s.Proxy.Mode != ProxyNone || s.Write.AutoOffMinutes != 10 {
		t.Fatalf("默认值不对: %+v", s)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "settings.json")
	s := Default()
	s.Profiles = []Profile{{Name: "qas", JWTConfigPath: `D:\x\c.json`, SubjectType: SubjectUser, UserID: "123", RootFolderID: "0"}}
	s.ActiveProfile = "qas"
	s.Proxy = Proxy{Mode: ProxyManual, Host: "proxy.example.local", Port: 8080}
	s.UI.Splitter = []int{240, 660, 300}
	s.UI.State = map[string]string{"k": "v"}
	if err := Save(path, s); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Fatal("临时文件应已改名")
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ActiveProfile != "qas" || len(got.Profiles) != 1 || got.Profiles[0].UserID != "123" {
		t.Fatalf("连接配置未还原: %+v", got)
	}
	if got.Proxy.Host != "proxy.example.local" || got.Proxy.Port != 8080 {
		t.Fatalf("代理未还原: %+v", got.Proxy)
	}
	if len(got.UI.Splitter) != 3 || got.UI.State["k"] != "v" {
		t.Fatalf("界面状态未还原: %+v", got.UI)
	}
}

func TestLoadKeepsDefaultsForMissingFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"profiles":[{"name":"a","jwtConfigPath":"x.json","subjectType":"enterprise"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Write.AutoOffMinutes != 10 || s.Transfer.Concurrency != 3 {
		t.Fatalf("缺失字段应保持默认值: %+v", s)
	}
	if s.ActiveProfile != "a" {
		t.Fatalf("应自动选中第一个连接，实际 %q", s.ActiveProfile)
	}
	if s.Profiles[0].RootFolderID != "0" {
		t.Fatalf("起始文件夹应默认为 0，实际 %q", s.Profiles[0].RootFolderID)
	}
}

func TestLoadCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(path, []byte(`{not json`), 0o600)
	s, err := Load(path)
	if err == nil {
		t.Fatal("损坏的文件应报错")
	}
	if s == nil || s.Transfer.Concurrency != 3 {
		t.Fatal("损坏时仍应返回可用的默认设置")
	}
}

func TestNormalizeClamps(t *testing.T) {
	s := Default()
	s.Transfer.Concurrency = 99
	s.Proxy.Mode = "bogus"
	s.Proxy.Port = 70000
	s.ActiveProfile = "ghost"
	s.Normalize()
	if s.Transfer.Concurrency != 8 || s.Proxy.Mode != ProxyNone || s.Proxy.Port != 0 || s.ActiveProfile != "" {
		t.Fatalf("修正结果不对: %+v", s)
	}
}

func TestProfileValidate(t *testing.T) {
	cases := []struct {
		p    Profile
		want error
	}{
		{Profile{Name: "", JWTConfigPath: "a", SubjectType: SubjectUser, UserID: "1", RootFolderID: "0"}, ErrProfileNameEmpty},
		{Profile{Name: "n", JWTConfigPath: "", SubjectType: SubjectUser, UserID: "1", RootFolderID: "0"}, ErrProfileJSONEmpty},
		{Profile{Name: "n", JWTConfigPath: "a", SubjectType: SubjectUser, UserID: "", RootFolderID: "0"}, ErrProfileUserIDEmpty},
		{Profile{Name: "n", JWTConfigPath: "a", SubjectType: SubjectUser, UserID: "12x", RootFolderID: "0"}, ErrProfileIDNotNumber},
		{Profile{Name: "n", JWTConfigPath: "a", SubjectType: SubjectUser, UserID: "12", RootFolderID: "abc"}, ErrProfileIDNotNumber},
		{Profile{Name: "n", JWTConfigPath: "a", SubjectType: SubjectEnterprise, UserID: "", RootFolderID: "0"}, nil},
		{Profile{Name: "n", JWTConfigPath: "a", SubjectType: SubjectUser, UserID: "45536769001", RootFolderID: "0"}, nil},
	}
	for i, c := range cases {
		if got := c.p.Validate(); got != c.want {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}

func TestDPAPIRoundTrip(t *testing.T) {
	enc, err := Protect("p@ss 密码")
	if err != nil {
		t.Fatal(err)
	}
	if enc == "" || enc == "p@ss 密码" {
		t.Fatal("密文不应为空或等于明文")
	}
	plain, err := Unprotect(enc)
	if err != nil {
		t.Fatal(err)
	}
	if plain != "p@ss 密码" {
		t.Fatalf("解密结果不一致: %q", plain)
	}
	if s, _ := Protect(""); s != "" {
		t.Fatal("空串应保持为空")
	}
	if _, err := Unprotect("not-base64!!"); err == nil {
		t.Fatal("非法密文应报错")
	}
}

func TestCloneIsDeep(t *testing.T) {
	s := Default()
	s.Profiles = []Profile{{Name: "a"}}
	s.UI.State = map[string]string{"k": "v"}
	c := s.Clone()
	c.Profiles[0].Name = "b"
	c.UI.State["k"] = "x"
	if s.Profiles[0].Name != "a" || s.UI.State["k"] != "v" {
		t.Fatal("Clone 不是深拷贝")
	}
}
