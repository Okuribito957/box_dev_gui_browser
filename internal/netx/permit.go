package netx

import (
	"context"
	"sync/atomic"
)

// WriteOp 是写许可覆盖的操作种类。
type WriteOp uint8

const (
	// OpUpload 允许上传：POST upload.box.com/api/2.0/files/content（新文件）
	// 以及 POST upload.box.com/api/2.0/files/{id}/content（新版本，id 必须在许可的对象里）。
	OpUpload WriteOp = 1 << iota
	// OpDelete 允许删除：DELETE /2.0/files/{id}、DELETE /2.0/folders/{id}（id 必须在许可的对象里）。
	OpDelete
)

// WritePermit 是一次用户确认所对应的写许可（设计文档 §6.6 “写许可”）。
//
// 用例层在用户点了确认对话框的“上传”/“删除”之后签发，随请求的 context 一路带到网络层；
// Guard 只放行携带有效许可的写请求。许可绑定了操作种类和具体对象：
// 删除许可只对用户确认过的那些文件/文件夹有效，上传许可里的“新版本”只对确认过的那些文件有效。
// 这一批任务全部结束后由用例层调用 Revoke，之后许可失效。
type WritePermit struct {
	ops     WriteOp
	targets map[string]struct{}
	revoked atomic.Bool
}

// FileTarget 返回文件在写许可里的标识。
func FileTarget(id string) string { return "file:" + id }

// FolderTarget 返回文件夹在写许可里的标识。
func FolderTarget(id string) string { return "folder:" + id }

// NewWritePermit 创建写许可。targets 是许可覆盖的对象（FileTarget / FolderTarget 的返回值）；
// 上传新文件不需要对象。
func NewWritePermit(ops WriteOp, targets ...string) *WritePermit {
	p := &WritePermit{ops: ops, targets: make(map[string]struct{}, len(targets))}
	for _, t := range targets {
		p.targets[t] = struct{}{}
	}
	return p
}

// Revoke 使许可失效。可重复调用，并发安全。
func (p *WritePermit) Revoke() {
	if p != nil {
		p.revoked.Store(true)
	}
}

// Valid 判断许可是否仍然有效。
func (p *WritePermit) Valid() bool { return p != nil && !p.revoked.Load() }

// Allows 判断许可是否覆盖对 target 的 op 操作。target 为空表示该操作没有具体对象（上传新文件）。
func (p *WritePermit) Allows(op WriteOp, target string) bool {
	if !p.Valid() || p.ops&op == 0 {
		return false
	}
	if target == "" {
		return true
	}
	_, ok := p.targets[target]
	return ok
}

type permitKey struct{}

// WithWritePermit 返回携带写许可的 context。
func WithWritePermit(ctx context.Context, p *WritePermit) context.Context {
	return context.WithValue(ctx, permitKey{}, p)
}

// PermitFrom 取出 context 携带的写许可；没有则返回 nil。
func PermitFrom(ctx context.Context) *WritePermit {
	p, _ := ctx.Value(permitKey{}).(*WritePermit)
	return p
}
