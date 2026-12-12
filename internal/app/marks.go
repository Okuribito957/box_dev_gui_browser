package app

// 本地标记（备注、收藏）的用例（二期设计 §3、§4）。
//
// 标记只保存在本地的 marks.json，不向 Box 发任何请求（不属于写操作），读写版和只读版都提供。
// 标记按作用域分开：同一个 Box 企业的多个连接共用一份（二期设计 §3.3）。
// 本文件的方法与 App 的其他方法一样只在 UI 线程调用；写盘在后台协程进行。

import (
	"errors"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/marks"
)

var (
	// ErrMarksReadOnly 表示本次运行中标记只读（文件版本比程序新等，二期设计 §3.4）。
	ErrMarksReadOnly = errors.New("app: marks are read-only")
	// ErrMarksUnavailable 表示没有可用的标记作用域（未连接，或没有标记存储）。
	ErrMarksUnavailable = errors.New("app: marks unavailable")
)

// MarksSaveError 是标记写盘失败的错误。
type MarksSaveError struct{ Err error }

func (e *MarksSaveError) Error() string { return "app: save marks: " + e.Err.Error() }
func (e *MarksSaveError) Unwrap() error { return e.Err }

// MarkTarget 是要做标记的条目。
type MarkTarget struct {
	Kind   boxapi.Kind
	ID     string
	Name   string
	Folder string // 所在文件夹的路径，如 "/dev/data/ch"，记作快照
}

func markKey(kind boxapi.Kind, id string) marks.Key {
	return marks.Key{Type: kind.APIName(), ID: id}
}

// marksScopeID 返回会话对应的作用域：有 enterpriseID 时按企业，否则退回按 Box 用户。
func marksScopeID(sess *Session) string {
	if sess.EnterpriseID != "" {
		return "ent:" + sess.EnterpriseID
	}
	if sess.User != nil && sess.User.ID != "" {
		return "user:" + sess.User.ID
	}
	return ""
}

// scope 返回当前会话的标记作用域；未连接或没有标记存储时为 nil。
// 按会话缓存，切换连接后自动换成新会话的作用域。
func (a *App) scope() *marks.Scope {
	if a.marks == nil || a.sess == nil {
		a.markScope, a.markScopeSess = nil, nil
		return nil
	}
	if a.markScopeSess != a.sess {
		a.markScopeSess, a.markScope = a.sess, nil
		if id := marksScopeID(a.sess); id != "" {
			a.markScope = a.marks.Scope(id)
			a.logf("本地标记作用域 %s（%d 项）", id, a.markScope.Len())
		}
	}
	return a.markScope
}

// MarksAvailable 报告当前能否查看标记（已连接且有标记存储）。
func (a *App) MarksAvailable() bool { return a.scope() != nil }

// MarksEditable 报告当前能否修改标记：能查看，且标记不是只读。
func (a *App) MarksEditable() bool { return a.scope() != nil && !a.marks.ReadOnly() }

// MarksReadOnly 报告本次运行中标记是否只读。
func (a *App) MarksReadOnly() bool { return a.marks != nil && a.marks.ReadOnly() }

// MarkCount 返回当前作用域的记录数；没有作用域时为 0。
func (a *App) MarkCount() int {
	if sc := a.scope(); sc != nil {
		return sc.Len()
	}
	return 0
}

// MarkOf 返回条目在当前作用域里的标记。
func (a *App) MarkOf(kind boxapi.Kind, id string) (marks.Mark, bool) {
	sc := a.scope()
	if sc == nil {
		return marks.Mark{}, false
	}
	return sc.Get(markKey(kind, id))
}

func (a *App) editableScope() (*marks.Scope, error) {
	sc := a.scope()
	if sc == nil {
		return nil, ErrMarksUnavailable
	}
	if a.marks.ReadOnly() {
		return nil, ErrMarksReadOnly
	}
	return sc, nil
}

// SetNote 把各条目的备注设为 note（先经过 marks.NormalizeNote）；规范化后为空表示清除。
// 返回备注实际发生变化的条目数。改动立即生效，并在后台写盘。
func (a *App) SetNote(targets []MarkTarget, note string) (int, error) {
	sc, err := a.editableScope()
	if err != nil {
		return 0, err
	}
	note = marks.NormalizeNote(note)
	n := 0
	for _, t := range targets {
		if sc.SetNote(markKey(t.Kind, t.ID), t.Name, t.Folder, note) {
			n++
		}
	}
	if n > 0 {
		// 不记录备注的正文（二期设计 §9）
		if note == "" {
			a.logf("清除备注 %d 项", n)
		} else {
			a.logf("设置备注 %d 项", n)
		}
		a.saveMarks()
		a.notifyMarks()
	}
	return n, nil
}

// ClearNotes 清除各条目的备注，返回实际清除的条目数。
func (a *App) ClearNotes(targets []MarkTarget) (int, error) { return a.SetNote(targets, "") }

// TouchMarks 在文件夹加载完成时调用：其中带标记的条目，名称或所在路径与快照不同就更新快照
// （二期设计 §3.6）。folder 是该文件夹的路径文本。不发请求；只有快照确实变化时才写盘。
func (a *App) TouchMarks(folder string, items []boxapi.Item) {
	sc := a.scope()
	if sc == nil || sc.Len() == 0 || a.marks.ReadOnly() {
		return
	}
	changed := false
	for i := range items {
		it := &items[i]
		if sc.Touch(markKey(it.Kind, it.ID), it.Name, folder) {
			changed = true
		}
	}
	if changed {
		a.saveMarks()
	}
}

// ---- 保存 ----

// saveMarks 安排一次后台写盘。连续多次调用时只有最新的一份真正写盘
// （与 SaveSettings 相同）；各次写盘按先后顺序进行。
func (a *App) saveMarks() {
	if a.marks == nil {
		return
	}
	job := a.marks.Pending()
	if job == nil {
		return
	}
	a.marksPending.Store(job)
	go func() {
		job, res, err := a.flushMarks()
		if job == nil {
			return // 已被另一次写盘带走
		}
		a.post(func() { a.finishMarksSave(job, res, err, true) })
	}()
}

// flushMarks 写出最新的一份待保存内容。互斥锁保证写盘按创建的先后顺序进行。
func (a *App) flushMarks() (*marks.SaveJob, *marks.SaveResult, error) {
	a.marksMu.Lock()
	defer a.marksMu.Unlock()
	job := a.marksPending.Swap(nil)
	if job == nil {
		return nil, nil, nil
	}
	res, err := job.Write()
	return job, res, err
}

// finishMarksSave 在 UI 线程处理写盘结果。notify 为 false 时不回调界面（退出时窗口已销毁）。
func (a *App) finishMarksSave(job *marks.SaveJob, res *marks.SaveResult, err error, notify bool) error {
	if err != nil {
		a.logf("标记保存失败: %v", err)
		err = &MarksSaveError{Err: err}
		if notify && a.onMarksSaveFailed != nil && !a.closed.Load() {
			a.onMarksSaveFailed(err)
		}
		return err
	}
	if res.CorruptRenamed != "" {
		a.logf("标记文件已损坏，已改名为 %s，并写入本程序所知的内容", res.CorruptRenamed)
	}
	if res.Merged() {
		a.logf("标记文件已被其他进程修改，已合并后保存")
	}
	changed := a.marks.Finish(job, res)
	if res.TooNew > 0 {
		a.logf("标记文件已被版本 %d 的程序改写，本次运行中标记转为只读", res.TooNew)
		err = &MarksSaveError{Err: ErrMarksReadOnly}
		if notify && a.onMarksSaveFailed != nil && !a.closed.Load() {
			a.onMarksSaveFailed(err)
		}
	}
	if changed && notify {
		a.notifyMarks()
	}
	return err
}

// SaveMarksNow 同步保存标记（退出程序时调用，不回调界面）。
// 返回未能保存的原因；nil 表示没有未保存的改动。
func (a *App) SaveMarksNow() error {
	if a.marks == nil {
		return nil
	}
	for i := 0; i < 3; i++ {
		job := a.marks.Pending()
		if job == nil {
			break
		}
		a.marksPending.Store(job)
		j, res, err := a.flushMarks()
		if j == nil {
			// 刚被之前发起的后台写盘带走了，它的结果已无法送回：再写一次，拿到确定的结果
			continue
		}
		return a.finishMarksSave(j, res, err, false)
	}
	if a.marks.ReadOnly() && a.marks.HasUnsaved() { // 改动发生在标记转为只读之前
		return &MarksSaveError{Err: ErrMarksReadOnly}
	}
	return nil
}

// backupMarks 在后台把启动时读到的 marks.json 另存为 marks.json.bak（二期设计 §3.4）。
func (a *App) backupMarks() {
	st := a.marks
	if st == nil {
		return
	}
	go func() {
		if err := st.WriteBackup(); err != nil {
			a.logf("标记备份失败: %v", err)
		}
	}()
}

func (a *App) notifyMarks() {
	if a.onMarksChanged != nil && !a.closed.Load() {
		a.onMarksChanged()
	}
}
