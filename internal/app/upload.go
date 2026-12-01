package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/netx"
	"boxbrowser/internal/transfer"
)

// 上传（设计文档 §6.7）：选择本地文件 → 预检 → 用户确认 → 进入传输队列。

const (
	uploadPlanTimeout = 2 * time.Minute // 一次上传规划（全部预检）的期限
	planConcurrency   = 4               // 同时进行的预检 / 子项计数请求数
)

// ErrDuplicateUploadName 表示同一批要上传的文件里有重名的（来自不同目录）。
var ErrDuplicateUploadName = errors.New("app: duplicate file name in this upload")

// PlannedUpload 是一个待上传的本地文件及其预检结果。
type PlannedUpload struct {
	LocalPath string
	Name      string // 上传后在 Box 上的名称（本地文件名）
	Size      int64
	// ConflictID 非空表示目标文件夹里已有同名文件：确认后将上传为它的新版本。
	ConflictID string
	// Err 非 nil 表示这个文件无法上传（本地读不了、预检被 Box 拒绝等），不会进入队列。
	Err error
	// Skip 由界面在确认对话框里设置：用户选择跳过这个文件。
	Skip bool
}

// Uploadable 报告这个文件确认后是否会上传。
func (p *PlannedUpload) Uploadable() bool { return p.Err == nil && !p.Skip }

// UploadPlan 是一次上传的规划：目标文件夹和各个文件的预检结果。
type UploadPlan struct {
	FolderID   string
	FolderPath string // 目标文件夹的完整路径，显示和审计用，如 "/dev/data/md"
	Items      []PlannedUpload
}

// PlanUploads 为选中的本地文件做上传前的检查：读取大小，并逐个向 Box 预检
// （能否上传、目标文件夹里是否已有同名文件）。检查在后台进行，结果在 UI 线程交给 fn。
//
// 写操作开关关闭时直接回调 ErrWriteDisabled，不发任何请求。
func (a *App) PlanUploads(folderID, folderPath string, paths []string, fn func(*UploadPlan, error)) {
	if a.sess == nil {
		fn(nil, ErrNotConnected)
		return
	}
	if !a.writeOn {
		fn(nil, ErrWriteDisabled)
		return
	}
	sess := a.sess
	client := sess.Client

	go func() {
		ctx, cancel := context.WithTimeout(sess.ctx, uploadPlanTimeout)
		defer cancel()
		plan := &UploadPlan{FolderID: folderID, FolderPath: folderPath, Items: make([]PlannedUpload, len(paths))}

		seen := make(map[string]bool, len(paths))
		for i, p := range paths {
			it := &plan.Items[i]
			it.LocalPath, it.Name = p, filepath.Base(p)
			st, err := os.Stat(p)
			switch {
			case err != nil:
				it.Err = &transfer.LocalError{Err: err}
			case !st.Mode().IsRegular():
				it.Err = &transfer.LocalError{Err: fmt.Errorf("%w: %s", transfer.ErrNotRegularFile, p)}
			default:
				it.Size = st.Size()
				// Box 上同一文件夹里的名称不区分大小写
				if key := strings.ToLower(it.Name); seen[key] {
					it.Err = ErrDuplicateUploadName
				} else {
					seen[key] = true
				}
			}
		}

		forEachLimited(len(plan.Items), planConcurrency, func(i int) {
			it := &plan.Items[i]
			if it.Err != nil {
				return
			}
			conflict, err := client.Preflight(ctx, folderID, it.Name, it.Size)
			switch {
			case err != nil:
				it.Err = err
			case conflict != nil:
				it.ConflictID = conflict.ID
			}
		})

		a.post(func() {
			if a.sess != sess {
				return // 期间已切换连接：结果作废
			}
			fn(plan, nil)
		})
	}()
}

// forEachLimited 并发执行 fn(0..n-1)，同时最多 limit 个，全部完成后返回。
func forEachLimited(n, limit int, fn func(i int)) {
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			fn(i)
		}()
	}
	wg.Wait()
}

// StartUploads 在用户确认之后调用：为这一批文件签发写许可并加入传输队列，返回入队的任务数。
// 计划里无法上传（Err）和被跳过（Skip）的文件不会入队。
//
// 写操作开关关闭时返回 ErrWriteDisabled。许可在这一批任务全部结束时失效；
// 每个文件上传成功后目标文件夹的缓存失效，并通过 OnRemoteChanged 通知界面。
func (a *App) StartUploads(plan *UploadPlan) (started int, err error) {
	if a.sess == nil {
		return 0, ErrNotConnected
	}
	if !a.writeOn {
		return 0, ErrWriteDisabled
	}
	var items []PlannedUpload
	var targets []string
	for _, it := range plan.Items {
		if !it.Uploadable() {
			continue
		}
		items = append(items, it)
		if it.ConflictID != "" {
			// 新版本只能上传到用户确认过的这些文件上
			targets = append(targets, netx.FileTarget(it.ConflictID))
		}
	}
	if len(items) == 0 {
		return 0, nil
	}

	b, err := a.beginWrite(netx.OpUpload, targets, len(items))
	if err != nil {
		return 0, err
	}
	client := b.sess.Client
	dest := "Box: " + plan.FolderPath
	reqs := make([]transfer.Request, len(items))
	for i, it := range items {
		target := &uploadTarget{client: client, folderID: plan.FolderID, versionOf: it.ConflictID, name: it.Name}
		reqs[i] = transfer.Request{
			Kind:    transfer.KindUpload,
			Target:  target,
			Src:     it.LocalPath,
			Name:    it.Name,
			Size:    it.Size,
			Dest:    dest,
			Context: b.ctx,
			OnFinish: func(t transfer.Task) {
				a.uploadFinished(b, plan, it, target, t)
			},
		}
	}
	ids := a.Transfers.Enqueue(reqs...)
	if len(ids) == 0 { // 传输队列已关闭（正在退出）
		b.end()
		return 0, nil
	}
	b.taskIDs = ids
	for _, it := range items {
		a.logf("上传入队 本地=%q 大小=%d 目标文件夹=%s 新版本=%q", it.LocalPath, it.Size, plan.FolderID, it.ConflictID)
	}
	return len(ids), nil
}

// uploadFinished 在一个上传任务结束时由传输队列调用（任意协程）。
func (a *App) uploadFinished(b *writeBatch, plan *UploadPlan, it PlannedUpload, target *uploadTarget, t transfer.Task) {
	var err error
	switch t.State {
	case transfer.StateDone:
	case transfer.StateCanceled:
		err = context.Canceled
	default:
		if err = t.Err; err == nil {
			err = errors.New("upload failed")
		}
	}
	e := auditEntry{Op: "upload", ID: target.resultID(), ParentID: plan.FolderID, Path: joinBoxPath(plan.FolderPath, it.Name), Size: t.Size, Local: it.LocalPath}
	if it.ConflictID != "" {
		e.Op, e.ID = "upload_version", it.ConflictID
	}
	b.record(e, err)

	a.post(func() {
		if err == nil && a.sess == b.sess {
			a.sess.folders.Invalidate(plan.FolderID)
			a.notifyRemoteChanged(plan.FolderID)
		}
		b.taskDone()
	})
}

func joinBoxPath(folderPath, name string) string {
	if strings.HasSuffix(folderPath, "/") {
		return folderPath + name
	}
	return folderPath + "/" + name
}

// uploadTarget 把传输队列的上传任务接到 Box 客户端上：新文件，或已有文件的新版本。
type uploadTarget struct {
	client    *boxapi.Client
	folderID  string
	versionOf string // 非空：上传为这个文件的新版本
	name      string

	mu sync.Mutex
	id string // 上传成功后的文件 ID
}

func (u *uploadTarget) resultID() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.id
}

func (u *uploadTarget) Upload(ctx context.Context, r io.Reader, size int64, sha1 string, modTime time.Time, onProgress func(n int64)) error {
	opt := boxapi.UploadOptions{SHA1: sha1, ContentModifiedAt: modTime}
	var (
		item *boxapi.Item
		err  error
	)
	if u.versionOf != "" {
		item, err = u.client.UploadVersion(ctx, u.versionOf, u.name, r, size, opt, onProgress)
	} else {
		item, err = u.client.Upload(ctx, u.folderID, u.name, r, size, opt, onProgress)
		// 409 且那个同名文件的内容与本地完全相同：多半是上一次尝试其实已经成功、只是没收到响应
		// （之后的自动重试撞上了自己刚上传的文件）。内容已经在 Box 上，按成功处理。
		if cf := boxapi.ConflictOf(err); cf != nil && cf.SHA1 != "" && strings.EqualFold(cf.SHA1, sha1) {
			item, err = &boxapi.Item{ID: cf.ID, Name: cf.Name, ETag: cf.ETag, Size: size, Kind: boxapi.KindFile}, nil
		}
	}
	if err != nil {
		return err
	}
	u.mu.Lock()
	u.id = item.ID
	u.mu.Unlock()
	return nil
}
