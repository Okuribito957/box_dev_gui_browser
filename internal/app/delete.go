package app

import (
	"context"
	"errors"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/netx"
)

// 删除（设计文档 §6.8）：移入 Box 回收站。本应用不提供永久删除。

const deletePrepareTimeout = time.Minute

// ErrNotDeletable 表示选中的项目里有本应用不能删除的：Web 链接、根文件夹、当前连接的起始文件夹。
var ErrNotDeletable = errors.New("app: item cannot be deleted by this application")

// DeleteItem 是一个待删除的项目。
type DeleteItem struct {
	Item     boxapi.Item
	Path     string // 完整路径（含自身名称），显示和审计用
	ParentID string // 所在文件夹，删除后使它的缓存失效
	// ChildCount 仅对文件夹有意义：直接子项的数量，由 PrepareDelete 填入；-1 表示没能取得。
	ChildCount int
}

// DeleteResult 是一个项目的删除结果。
type DeleteResult struct {
	Item DeleteItem
	Err  error // nil 表示已移入回收站；任务被取消时为 context.Canceled
}

// deletable 检查项目是否属于本应用允许删除的范围。
func (a *App) deletable(items []DeleteItem) error {
	for _, it := range items {
		switch {
		case it.Item.Kind != boxapi.KindFile && it.Item.Kind != boxapi.KindFolder:
			return ErrNotDeletable
		case !config.IsNumericID(it.Item.ID) || it.Item.ID == rootFolderID:
			return ErrNotDeletable
		case it.Item.Kind == boxapi.KindFolder && a.sess != nil && it.Item.ID == a.sess.RootID:
			return ErrNotDeletable
		}
	}
	return nil
}

// PrepareDelete 为确认对话框准备信息：取得每个文件夹的直接子项数量。
// 在后台进行，结果在 UI 线程交给 fn。写操作开关关闭时直接回调 ErrWriteDisabled。
func (a *App) PrepareDelete(items []DeleteItem, fn func([]DeleteItem, error)) {
	if a.sess == nil {
		fn(nil, ErrNotConnected)
		return
	}
	if !a.writeOn {
		fn(nil, ErrWriteDisabled)
		return
	}
	if err := a.deletable(items); err != nil {
		fn(nil, err)
		return
	}
	sess := a.sess
	client := sess.Client
	out := append([]DeleteItem(nil), items...)

	go func() {
		ctx, cancel := context.WithTimeout(sess.ctx, deletePrepareTimeout)
		defer cancel()
		forEachLimited(len(out), planConcurrency, func(i int) {
			if out[i].Item.Kind != boxapi.KindFolder {
				return
			}
			n, err := client.FolderItemCount(ctx, out[i].Item.ID)
			if err != nil {
				n = -1 // 数量只是给用户参考的信息，取不到不妨碍删除
			}
			out[i].ChildCount = n
		})
		a.post(func() {
			if a.sess != sess {
				return // 期间已切换连接：结果作废
			}
			fn(out, nil)
		})
	}()
}

// Delete 在用户确认之后调用：为这些项目签发写许可，然后逐个移入回收站。
// 单项失败不中断其余项。progress 在每个项目处理完后调用，done 在全部结束后调用并给出每一项的结果；
// 两者都在 UI 线程。
//
// 写操作开关关闭时返回 ErrWriteDisabled，不会有任何回调。许可只覆盖这里给出的项目，
// 全部结束时失效。请求带 If-Match：项目在列表加载之后被别人改过时该项失败（412）。
func (a *App) Delete(items []DeleteItem, progress func(done, total int), done func([]DeleteResult)) error {
	if a.sess == nil {
		return ErrNotConnected
	}
	if !a.writeOn {
		return ErrWriteDisabled
	}
	if err := a.deletable(items); err != nil {
		return err
	}
	if len(items) == 0 {
		done(nil)
		return nil
	}
	targets := make([]string, len(items))
	for i, it := range items {
		if it.Item.Kind == boxapi.KindFolder {
			targets[i] = netx.FolderTarget(it.Item.ID)
		} else {
			targets[i] = netx.FileTarget(it.Item.ID)
		}
	}
	b, err := a.beginWrite(netx.OpDelete, targets, len(items))
	if err != nil {
		return err
	}
	client := b.sess.Client
	a.logf("删除已确认: %d 个项目", len(items))

	go func() {
		results := make([]DeleteResult, len(items))
		for i, it := range items {
			var err error
			op := "delete_file"
			switch {
			case b.ctx.Err() != nil:
				err = context.Canceled // 这一批已被取消：剩下的不再执行
			case it.Item.Kind == boxapi.KindFolder:
				err = client.DeleteFolder(b.ctx, it.Item.ID, it.Item.ETag)
			default:
				err = client.DeleteFile(b.ctx, it.Item.ID, it.Item.ETag)
			}
			if it.Item.Kind == boxapi.KindFolder {
				op = "delete_folder"
			}
			if err != nil && b.ctx.Err() != nil {
				err = context.Canceled
			}
			results[i] = DeleteResult{Item: it, Err: err}
			b.record(auditEntry{Op: op, ID: it.Item.ID, ParentID: it.ParentID, Path: it.Path, Size: it.Item.Size}, err)
			if err != nil && !errors.Is(err, context.Canceled) {
				a.logf("删除失败 id=%s 路径=%q: %v", it.Item.ID, it.Path, err)
			}

			canceled := errors.Is(err, context.Canceled)
			a.post(func() {
				// 无论成功还是失败（已不存在、内容已变化），列表都可能已经过时：让它重新加载
				if !canceled && a.sess == b.sess {
					a.sess.folders.Invalidate(it.ParentID)
					if it.Item.Kind == boxapi.KindFolder {
						a.sess.folders.Invalidate(it.Item.ID)
					}
					a.notifyRemoteChanged(it.ParentID)
				}
				if progress != nil {
					progress(i+1, len(items))
				}
				b.taskDone()
			})
		}
		a.post(func() { done(results) })
	}()
	return nil
}
