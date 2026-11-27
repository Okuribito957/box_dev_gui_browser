// Package boxauth 实现 Box JWT 认证：解析技术用户 JSON、解密私钥、签发断言并换取访问令牌。
//
// 私钥和 client secret 只存在于进程内存，不落盘、不写日志。
package boxauth

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/youmark/pkcs8"
)

// 配置相关的错误类别，界面层用 errors.Is 区分并显示对应文案。
var (
	ErrConfigRead   = errors.New("boxauth: cannot read jwt config file")
	ErrConfigFormat = errors.New("boxauth: jwt config file is malformed or incomplete")
	ErrKeyDecrypt   = errors.New("boxauth: cannot decrypt private key")
	ErrSubject      = errors.New("boxauth: invalid subject")
)

// Config 是技术用户 JSON 解析并解密后的结果。
type Config struct {
	ClientID     string
	ClientSecret string
	PublicKeyID  string
	EnterpriseID string
	key          *rsa.PrivateKey
}

// String 只输出不敏感的字段，防止 Config 被误打进日志时泄露密钥。
func (c *Config) String() string {
	return fmt.Sprintf("boxauth.Config{ClientID:%q, PublicKeyID:%q, EnterpriseID:%q}", c.ClientID, c.PublicKeyID, c.EnterpriseID)
}

// jwtConfigFile 对应 Box 开发者控制台导出的 JSON 格式。
type jwtConfigFile struct {
	BoxAppSettings struct {
		ClientID     string `json:"clientID"`
		ClientSecret string `json:"clientSecret"`
		AppAuth      struct {
			PublicKeyID string `json:"publicKeyID"`
			PrivateKey  string `json:"privateKey"`
			Passphrase  string `json:"passphrase"`
		} `json:"appAuth"`
	} `json:"boxAppSettings"`
	EnterpriseID string `json:"enterpriseID"`
}

// LoadConfig 读取并解析技术用户 JSON。文件只读取，不修改、不复制。
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConfigRead, err)
	}
	return ParseConfig(data)
}

// ParseConfig 解析技术用户 JSON 的内容。
func ParseConfig(data []byte) (*Config, error) {
	// 去掉可能存在的 UTF-8 BOM
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var f jwtConfigFile
	if err := json.Unmarshal(data, &f); err != nil {
		// 不把 json 包的错误原文带出去：它可能引用文件内容片段
		return nil, fmt.Errorf("%w: not valid JSON", ErrConfigFormat)
	}
	app := f.BoxAppSettings
	var missing []string
	if app.ClientID == "" {
		missing = append(missing, "boxAppSettings.clientID")
	}
	if app.ClientSecret == "" {
		missing = append(missing, "boxAppSettings.clientSecret")
	}
	if app.AppAuth.PublicKeyID == "" {
		missing = append(missing, "boxAppSettings.appAuth.publicKeyID")
	}
	if app.AppAuth.PrivateKey == "" {
		missing = append(missing, "boxAppSettings.appAuth.privateKey")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: missing %s", ErrConfigFormat, strings.Join(missing, ", "))
	}
	key, err := parsePrivateKey(app.AppAuth.PrivateKey, app.AppAuth.Passphrase)
	if err != nil {
		return nil, err
	}
	return &Config{
		ClientID:     app.ClientID,
		ClientSecret: app.ClientSecret,
		PublicKeyID:  app.AppAuth.PublicKeyID,
		EnterpriseID: f.EnterpriseID,
		key:          key,
	}, nil
}

// parsePrivateKey 解析 PEM 私钥。Box 导出的是带口令的 PKCS#8（PBES2 / PBKDF2-HMAC-SHA256 / AES-256-CBC），
// 标准库 x509 不支持，这里用 youmark/pkcs8；同时兼容未加密的 PKCS#8 和 PKCS#1。
func parsePrivateKey(pemText, passphrase string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, fmt.Errorf("%w: privateKey is not PEM", ErrConfigFormat)
	}
	var (
		key any
		err error
	)
	switch block.Type {
	case "ENCRYPTED PRIVATE KEY":
		key, err = pkcs8.ParsePKCS8PrivateKey(block.Bytes, []byte(passphrase))
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	default:
		return nil, fmt.Errorf("%w: unsupported PEM type %q", ErrConfigFormat, block.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeyDecrypt, err)
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%w: private key is not RSA", ErrConfigFormat)
	}
	return rsaKey, nil
}
