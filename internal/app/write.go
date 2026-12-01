package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"boxbrowser/internal/netx"
)

// 写操作保护（设计文档 §6.6）。
//
// 全局开关决定能否发起新的上传/删除；开关打开后，每一次上传/删除仍需用户单独确认。
// 用户确认时本层为这一批任务签发写许可（writeBatch），许可随请求的 context 传到网络层，
// 网络层只放行携带有效许可的写请求。这一批任务全部结束时许可失效。
//
// 本文件里的状态都只在 UI 线程读写。

// ErrWriteDisabled 表示写操作开关处于关闭状态（只读模式），不能发起上传或删除。
var ErrWriteDisabled = errors.New("app: write operations are disabled (read-only mode)")

// writeOffReason 是写操作开关被关闭的原因。
type writeOffReason int

const (
	writeOffManual     writeOffReason = iota // 用户手动关闭
	writeOffIdle                             // 空闲超时
	writeOffDisconnect                       // 切换连接或断开
)

func (r writeOffReason) String() string {
	switch r {
	case writeOffIdle:
		return "空闲超时自动关闭"
	case writeOffDisconnect:
		return "切换连接自动关闭"
	default:
		return "手动关闭"
	}
}

// WriteState 是写操作开关在某一时刻的状态，供界面显示。
type WriteState struct {
	Enabled bool
	// Tasks 是已确认、尚未结束的写任务数（待上传的文件数 + 待删除的项目数）。
	// 开关关闭后它仍可能大于 0：已确认的任务会继续执行到结束。
	Tasks int
	// AutoOff 是自动关闭的空闲时长；0 表示不自动关闭。
	AutoOff time.Duration
	// Remaining 是距自动关闭还有多久。只在 Enabled、Tasks 为 0 且 AutoOff > 0 时有意义：
	// 有任务进行时计时暂停。
	Remaining time.Duration
}

// writeBatch 是一次用户确认所对应的一批写任务及其写许可。
type writeBatch struct {
	app     *App
	sess    *Session
	permit  *netx.WritePermit
	ctx     context.Context // 携带写许可；被取消时这一批里未完成的任务随之取消
	cancel  context.CancelFunc
	pending int   // 尚未结束的任务数
	taskIDs []int // 这一批在传输队列里的任务（仅上传）
	ended   bool

	// 审计日志用，签发时取定
	profile string
	user    string
}

// WriteEnabled 报告写操作开关是否打开。
func (a *App) WriteEnabled() bool { return a.writeOn }

// WriteState 返回写操作开关的当前状态。
func (a *App) WriteState() WriteState {
	s := WriteState{Enabled: a.writeOn, AutoOff: a.autoOff()}
	for b := range a.writeBatches {
		s.Tasks += b.pending
	}
	if s.Enabled && s.Tasks == 0 && s.AutoOff > 0 {
		if s.Remaining = a.writeDeadline.Sub(a.now()); s.Remaining < 0 {
			s.Remaining = 0
		}
	}
	return s
}

// EnableWrite 打开写操作开关（进入读写模式）。调用前界面应已向用户确认。
// 开关状态不持久化：每次启动、每次切换连接后都是关闭的。
func (a *App) EnableWrite() error {
	if a.sess == nil {
		return ErrNotConnected
	}
	if a.writeOn {
		return nil
	}
	a.writeOn = true
	a.resetWriteDeadline()
	a.startWriteTicker()
	a.logf("写操作开关: 打开（连接 %q，自动关闭 %v）", a.sess.Profile.Name, a.autoOff())
	a.audit.Printf("连接=%q 用户=%q 操作=write_on", a.sess.Profile.Name, userLabel(a.sess))
	a.notifyWrite()
	return nil
}

// DisableWrite 关闭写操作开关。只阻止发起新的写操作：已确认的任务继续执行到结束。
func (a *App) DisableWrite() { a.setWriteOff(writeOffManual) }

func (a *App) setWriteOff(reason writeOffReason) {
	if !a.writeOn {
		return
	}
	a.writeOn = false
	if a.writeTickStop != nil {
		close(a.writeTickStop)
		a.writeTickStop = nil
	}
	a.logf("写操作开关: 关闭（%s）", reason)
	a.audit.Printf("操作=write_off 原因=%q", reason.String())
	a.notifyWrite()
}

func (a *App) notifyWrite() {
	if a.onWriteChanged != nil && !a.closed.Load() {
		a.onWriteChanged()
	}
}

func (a *App) notifyRemoteChanged(folderID string) {
	if a.onRemoteChanged != nil && !a.closed.Load() {
		a.onRemoteChanged(folderID)
	}
}

// autoOff 返回设置里的自动关闭时长；0 表示不自动关闭。
func (a *App) autoOff() time.Duration {
	return time.Duration(a.Settings.Write.AutoOffMinutes) * time.Minute
}

// resetWriteDeadline 从现在起重新计算自动关闭的时刻。
func (a *App) resetWriteDeadline() {
	a.writeDeadline = a.now().Add(a.autoOff())
}

// startWriteTicker 在开关打开期间每秒回到 UI 线程一次：检查是否该自动关闭，并让界面刷新倒计时。
func (a *App) startWriteTicker() {
	stop := make(chan struct{})
	a.writeTickStop = stop
	every := a.writeTickEvery
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				a.post(func() {
					if a.writeTickStop == stop {
						a.onWriteTick()
					}
				})
			case <-stop:
				return
			}
		}
	}()
}

func (a *App) onWriteTick() {
	if !a.writeOn {
		return
	}
	// 只要还有未结束的写许可，计时就暂停
	if len(a.writeBatches) == 0 && a.autoOff() > 0 && !a.now().Before(a.writeDeadline) {
		a.setWriteOff(writeOffIdle)
		return
	}
	a.notifyWrite()
}

// beginWrite 为一批已由用户确认的写任务签发写许可。开关关闭时返回 ErrWriteDisabled。
// tasks 是这一批的任务数；每个任务结束时必须调用一次 taskDone。
func (a *App) beginWrite(op netx.WriteOp, targets []string, tasks int) (*writeBatch, error) {
	if a.sess == nil {
		return nil, ErrNotConnected
	}
	if !a.writeOn {
		return nil, ErrWriteDisabled
	}
	permit := netx.NewWritePermit(op, targets...)
	ctx, cancel := context.WithCancel(netx.WithWritePermit(context.Background(), permit))
	b := &writeBatch{
		app: a, sess: a.sess, permit: permit, ctx: ctx, cancel: cancel, pending: tasks,
		profile: a.sess.Profile.Name, user: userLabel(a.sess),
	}
	a.writeBatches[b] = struct{}{}
	a.resetWriteDeadline() // 每次确认写操作都重置计时；有任务期间计时暂停
	a.notifyWrite()
	return b, nil
}

// taskDone 记一个任务结束（成功、失败或被取消）。最后一个任务结束时许可失效。
func (b *writeBatch) taskDone() {
	if b.ended {
		return
	}
	if b.pending--; b.pending <= 0 {
		b.end()
		return
	}
	b.app.notifyWrite()
}

// end 结束这一批：许可失效；如果这是最后一批，从完整的时长重新开始计时。
func (b *writeBatch) end() {
	if b.ended {
		return
	}
	b.ended = true
	b.pending = 0
	b.permit.Revoke()
	b.cancel()
	a := b.app
	delete(a.writeBatches, b)
	if len(a.writeBatches) == 0 {
		a.resetWriteDeadline()
	}
	a.notifyWrite()
}

// CancelWrites 取消全部已确认、尚未结束的写任务（切换连接或退出前用户选择“取消任务并继续”时调用）。
// 正在进行的请求会被中断；任务结束后各自的许可照常失效。
func (a *App) CancelWrites() {
	var ids []int
	for b := range a.writeBatches {
		b.cancel()
		ids = append(ids, b.taskIDs...)
	}
	if len(ids) > 0 {
		a.Transfers.Cancel(ids...)
		a.logf("已取消 %d 个进行中的上传任务", len(ids))
	}
}

// revokeAllWrites 在退出程序时调用：之后不会再有回调把许可逐个收回，这里一次收回。
func (a *App) revokeAllWrites() {
	for b := range a.writeBatches {
		b.permit.Revoke()
		b.cancel()
	}
}

func userLabel(s *Session) string {
	if s == nil || s.User == nil {
		return ""
	}
	if s.User.Login == "" {
		return s.User.Name
	}
	return fmt.Sprintf("%s (%s)", s.User.Name, s.User.Login)
}

// ---- 审计日志（设计文档 §9.2）----

// auditEntry 是 audit.log 里的一行：一次上传或删除及其结果。
type auditEntry struct {
	Op       string // upload / upload_version / delete_file / delete_folder
	ID       string // 目标 ID：删除的对象、被更新的文件，或上传成功后新文件的 ID
	ParentID string
	Path     string
	Size     int64
	Local    string // 仅上传：本地文件路径
}

// record 写一行审计日志。可在任意协程调用。
func (b *writeBatch) record(e auditEntry, err error) {
	result := "成功"
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		result = "已取消"
	default:
		result = "失败: " + err.Error()
	}
	id := e.ID
	if id == "" {
		id = "-"
	}
	line := fmt.Sprintf("连接=%q 用户=%q 操作=%s ID=%s 父文件夹=%s 路径=%q 大小=%d", b.profile, b.user, e.Op, id, e.ParentID, e.Path, e.Size)
	if e.Local != "" {
		line += fmt.Sprintf(" 本地=%q", e.Local)
	}
	b.app.audit.Printf("%s 结果=%s", line, result)
}
