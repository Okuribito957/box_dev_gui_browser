package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/transfer"
)

// ConflictAction 是本地已存在同名文件时的处理方式（设计文档 §6.5）。
type ConflictAction int

const (
	ConflictAsk       ConflictAction = iota // 尚未决定
	ConflictOverwrite                       // 覆盖
	ConflictRename                          // 自动改名为 name (1).ext
	ConflictSkip                            // 跳过
)

// PlannedDownload 是一个待下载的文件及其本地落点。
type PlannedDownload struct {
	FileID string
	Name   string // Box 上的名称
	Size   int64
	Dest   string         // 本地完整路径
	Exists bool           // 本地已有同名文件，需要用户决定
	Action ConflictAction // Exists 为 true 时由界面填入
}

// ErrDownloadDir 表示保存目录不可用。
var ErrDownloadDir = errors.New("app: download directory is not usable")

// PlanDownloads 为选中的文件计算本地保存路径，并找出与本地已有文件的冲突。
//
// 同一批里清洗后重名的文件（例如搜索结果中来自不同文件夹的同名文件）以及与进行中任务
// 撞名的文件会自动改名，不打扰用户；只有与磁盘上已有文件冲突的才标记 Exists，交给界面询问。
// 文件夹不在这里处理（递归下载属于第二阶段）。
func (a *App) PlanDownloads(items []boxapi.Item, dir string, fn func([]PlannedDownload, error)) {
	if a.sess == nil {
		fn(nil, ErrNotConnected)
		return
	}
	files := make([]boxapi.Item, 0, len(items))
	for _, it := range items {
		if it.Kind == boxapi.KindFile {
			files = append(files, it)
		}
	}
	reserved := a.Transfers.ActiveDests()

	go func() {
		plan, err := planDownloads(files, dir, reserved)
		a.post(func() { fn(plan, err) })
	}()
}

func planDownloads(files []boxapi.Item, dir string, reserved map[string]struct{}) ([]PlannedDownload, error) {
	if st, err := os.Stat(dir); err == nil && !st.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrDownloadDir, dir)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("%w: %v", ErrDownloadDir, err)
	}

	onDisk := func(p string) bool {
		_, err := os.Lstat(p)
		return err == nil
	}
	isReserved := func(p string) bool {
		_, ok := reserved[transfer.PathKey(p)]
		return ok
	}

	plan := make([]PlannedDownload, 0, len(files))
	for _, f := range files {
		name := transfer.SanitizeName(f.Name)
		pd := PlannedDownload{FileID: f.ID, Name: f.Name, Size: f.Size}
		direct := filepath.Join(dir, name)
		if isReserved(direct) {
			// 与本批或进行中的任务撞名：自动改名，并避开磁盘上已有的文件
			pd.Dest = transfer.UniquePath(dir, name, func(p string) bool { return isReserved(p) || onDisk(p) })
		} else {
			pd.Dest = direct
			pd.Exists = onDisk(direct)
		}
		reserved[transfer.PathKey(pd.Dest)] = struct{}{}
		plan = append(plan, pd)
	}
	return plan, nil
}

// StartDownloads 按计划把下载任务加入传输队列。Exists 的条目按其 Action 处理：
// 覆盖、自动改名或跳过（ConflictAsk 视为跳过）。fn 收到实际加入队列的任务数。
func (a *App) StartDownloads(plan []PlannedDownload, fn func(started int)) {
	if a.sess == nil {
		fn(0)
		return
	}
	client := a.sess.Client
	reserved := a.Transfers.ActiveDests()
	for _, pd := range plan {
		if !pd.Exists || pd.Action == ConflictOverwrite {
			reserved[transfer.PathKey(pd.Dest)] = struct{}{}
		}
	}

	go func() {
		reqs := make([]transfer.Request, 0, len(plan))
		for _, pd := range plan {
			dest := pd.Dest
			if pd.Exists {
				switch pd.Action {
				case ConflictOverwrite:
				case ConflictRename:
					dir, name := filepath.Dir(dest), filepath.Base(dest)
					dest = transfer.UniquePath(dir, name, func(p string) bool {
						if _, ok := reserved[transfer.PathKey(p)]; ok {
							return true
						}
						_, err := os.Lstat(p)
						return err == nil
					})
					reserved[transfer.PathKey(dest)] = struct{}{}
				default:
					continue
				}
			}
			reqs = append(reqs, transfer.Request{Source: client, FileID: pd.FileID, Name: pd.Name, Size: pd.Size, Dest: dest})
		}
		ids := a.Transfers.Enqueue(reqs...)
		for i, r := range reqs {
			if i < len(ids) {
				a.logf("下载入队 id=%s 名称=%q 大小=%d 目标=%q", r.FileID, r.Name, r.Size, r.Dest)
			}
		}
		a.post(func() { fn(len(ids)) })
	}()
}
