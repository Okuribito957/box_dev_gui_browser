package ui

import (
	"fmt"
	"image"
	"image/color"
	"path/filepath"
	"time"

	"github.com/lxn/walk"
	"github.com/lxn/win"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
)

// 写操作在主窗口上的入口（设计文档 §6.6–§6.8）：开关、上传、删除，以及写操作之后的刷新。
//
// 界面这一层只负责把按钮置灰和弹出确认；真正的拦截在用例层（开关关闭时拒绝签发写许可）
// 和网络层（没有有效许可的写请求发不出去）。

// colorDanger 是读写模式的警示色。
var colorDanger = walk.RGB(200, 30, 30)

// remoteRefreshDelay 是写操作之后到自动刷新之间的等待：一批任务接连完成时只刷新一次。
const remoteRefreshDelay = 700 * time.Millisecond

// connLabel 返回确认对话框里的“连接”一行：连接名（用户名）。
func (mw *mainWindow) connLabel() string {
	sess := mw.app.Session()
	if sess == nil {
		return ""
	}
	who := sess.User.Name
	if who == "" {
		who = sess.User.Login
	}
	return fmt.Sprintf("%s（%s）", sess.Profile.Name, who)
}

// canWrite 报告当前能否发起上传或删除：已连接、开关打开、列表显示的是文件夹而不是搜索结果。
// 搜索结果里不提供写操作：先定位到所在文件夹，看清上下文再操作。
func (mw *mainWindow) canWrite() bool {
	return mw.app.Session() != nil && len(mw.curPath) > 0 && !mw.searching && mw.app.WriteEnabled()
}

// ---- 开关 ----

// toggleWrite 是写操作开关的动作：打开前先确认，关闭不需要确认。
func (mw *mainWindow) toggleWrite() {
	if mw.app.WriteEnabled() {
		mw.app.DisableWrite()
		return
	}
	if mw.app.Session() == nil {
		mw.updateWriteUI()
		return
	}
	auto := strWriteEnableNoAuto
	if m := mw.opts.Settings.Write.AutoOffMinutes; m > 0 {
		auto = fmt.Sprintf(strWriteEnableAuto, m)
	}
	if walk.MsgBox(mw, strWriteEnableTitle, fmt.Sprintf(strWriteEnableMsg, mw.connLabel(), auto),
		walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2) != win.IDYES {
		mw.updateWriteUI() // 菜单项的勾选状态可能已被点击改掉，恢复
		return
	}
	if err := mw.app.EnableWrite(); err != nil {
		mw.showError(err)
	}
	mw.updateWriteUI()
}

// onWriteChanged 在写操作开关的状态变化时由用例层调用；开关打开期间每秒一次（刷新倒计时）。
func (mw *mainWindow) onWriteChanged() {
	mw.updateWriteUI()
	mw.updateActions()
}

// updateWriteUI 让工具栏开关、警示条、菜单勾选和状态栏与开关状态保持一致。
func (mw *mainWindow) updateWriteUI() {
	state := mw.app.WriteState()
	text := writeModeText(state)

	mw.actWrite.SetChecked(state.Enabled)
	if state.Enabled != mw.writeShown || !mw.writeUIReady {
		mw.writeShown, mw.writeUIReady = state.Enabled, true
		btnText, tip := strWriteOn, strModeTipReadOnly
		var icon *walk.Icon
		if state.Enabled {
			btnText, tip, icon = strWriteOff, strModeTipRW, mw.dangerIcon
		}
		mw.writeBtn.SetText(btnText)
		mw.rwBanner.SetVisible(state.Enabled)
		mw.sbMode.SetIcon(icon)
		mw.sbMode.SetToolTipText(tip)
	}
	if text != mw.writeText {
		mw.writeText = text
		mw.sbMode.SetText(text)
		mw.rwLabel.SetText(text)
	}
}

// newDangerIcon 生成状态栏上读写模式用的红色方块图标（状态栏的文字本身不能着色）。
func newDangerIcon() *walk.Icon {
	const size = 16
	im := image.NewRGBA(image.Rect(0, 0, size, size))
	red := color.RGBA{R: 200, G: 30, B: 30, A: 255}
	for y := 2; y < size-2; y++ {
		for x := 2; x < size-2; x++ {
			im.SetRGBA(x, y, red)
		}
	}
	ic, err := walk.NewIconFromImageForDPI(im, 96)
	if err != nil {
		return nil
	}
	return ic
}

// confirmLeaveWrites 在切换连接、打开设置或退出程序之前调用：还有已确认的写任务没结束时，
// 询问是等待还是取消。返回 false 表示用户选择等待（调用方不应继续）。
func (mw *mainWindow) confirmLeaveWrites(action string) bool {
	n := mw.app.WriteState().Tasks
	if n == 0 {
		return true
	}
	if !askWaitOrCancel(mw, fmt.Sprintf(strWriteBusyMsg, n, action)) {
		return false
	}
	mw.app.CancelWrites()
	return true
}

// ---- 上传 ----

// uploadFiles 把本地文件上传到当前文件夹：选择文件 → 预检 → 确认 → 进入传输队列。
func (mw *mainWindow) uploadFiles() {
	if !mw.canWrite() {
		return
	}
	// 目标文件夹在选择文件的那一刻就定下来：预检期间用户即使去了别的文件夹，目标也不会变，
	// 确认对话框里会写明
	folderID := mw.currentFolderID()
	folderPath := joinPath(mw.curPath, "")

	dlg := walk.FileDialog{Title: strUploadPick, Filter: strUploadFilter, InitialDirPath: mw.uploadDir}
	ok, err := dlg.ShowOpenMultiple(mw)
	if err != nil {
		walk.MsgBox(mw, strUpload, fmt.Sprintf(strUploadTooMany, err), walk.MsgBoxIconWarning)
		return
	}
	if !ok || len(dlg.FilePaths) == 0 {
		return
	}
	paths := dlg.FilePaths
	mw.uploadDir = filepath.Dir(paths[0])

	mw.setMsg(fmt.Sprintf(strUploadChecking, len(paths)))
	mw.app.PlanUploads(folderID, folderPath, paths, func(plan *app.UploadPlan, err error) {
		if err != nil {
			mw.showError(err)
			return
		}
		mw.setMsg("")
		if !confirmUpload(mw, mw.connLabel(), plan) {
			return
		}
		// 对话框开着的时候开关可能已经自动关闭：用例层会拒绝，这里把原因告诉用户
		started, err := mw.app.StartUploads(plan)
		if err != nil {
			mw.showError(err)
			return
		}
		if started == 0 {
			mw.setMsg(strUploadNone)
			return
		}
		mw.setMsg(fmt.Sprintf(strUploadStarted, started, folderPath))
		mw.setXferPaneVisible(true)
		mw.onTransfersChanged()
	})
}

// ---- 删除 ----

// deleteSelected 把选中的文件和文件夹移入 Box 回收站：取子项数量 → 确认 → 逐个删除 → 汇总。
func (mw *mainWindow) deleteSelected() {
	if !mw.canWrite() {
		return
	}
	parentID := mw.currentFolderID()
	location := joinPath(mw.curPath, "")
	rows := mw.selectedRows()
	items := make([]app.DeleteItem, 0, len(rows))
	skipped := 0
	for _, row := range rows {
		it := mw.list.itemAt(row)
		if it == nil {
			continue
		}
		if it.Kind != boxapi.KindFile && it.Kind != boxapi.KindFolder {
			skipped++ // Web 链接：删除它的接口不在白名单里
			continue
		}
		items = append(items, app.DeleteItem{Item: *it, Path: mw.pathOfRow(row), ParentID: parentID})
	}
	if len(items) == 0 {
		if skipped > 0 {
			walk.MsgBox(mw, strDelete, strDeleteNothing, walk.MsgBoxIconInformation)
		}
		return
	}

	mw.setMsg(fmt.Sprintf(strDeleteChecking, len(items)))
	mw.app.PrepareDelete(items, func(prepared []app.DeleteItem, err error) {
		if err != nil {
			mw.showError(err)
			return
		}
		mw.setMsg("")
		if !confirmDelete(mw, mw.connLabel(), location, prepared) {
			return
		}
		total := len(prepared)
		mw.setMsg(fmt.Sprintf(strDeleteProgress, 0, total))
		err = mw.app.Delete(prepared,
			func(done, total int) { mw.setMsg(fmt.Sprintf(strDeleteProgress, done, total)) },
			func(results []app.DeleteResult) { mw.onDeleteDone(results, skipped) })
		if err != nil {
			mw.showError(err)
		}
	})
}

func (mw *mainWindow) onDeleteDone(results []app.DeleteResult, skipped int) {
	ok, failed, canceled, detail := deleteSummary(results)
	if failed == 0 && canceled == 0 {
		msg := fmt.Sprintf(strDeleteDone, ok)
		if skipped > 0 {
			msg += "  " + fmt.Sprintf(strDeleteSkipped, skipped)
		}
		mw.setMsg(msg)
		return
	}
	mw.setMsg(fmt.Sprintf(strDeletePartial, ok, failed, canceled))
	showTextDialog(mw, strDeleteResultTitle, detail)
}

// ---- 写操作之后的刷新 ----

// onRemoteChanged 在某个文件夹的内容因上传或删除而变化后由用例层调用（它的缓存已失效）。
// 一批任务接连完成时会连续调用多次，这里攒一小段时间后统一刷新。
func (mw *mainWindow) onRemoteChanged(folderID string) {
	if mw.dirtyFolders == nil {
		mw.dirtyFolders = make(map[string]bool)
	}
	mw.dirtyFolders[folderID] = true
	mw.dirtyGen++
	gen := mw.dirtyGen
	time.AfterFunc(remoteRefreshDelay, func() {
		mw.Synchronize(func() {
			if gen == mw.dirtyGen {
				mw.flushDirtyFolders()
			}
		})
	})
}

func (mw *mainWindow) flushDirtyFolders() {
	dirty := mw.dirtyFolders
	mw.dirtyFolders = nil
	if mw.app.Session() == nil {
		return
	}
	for id := range dirty {
		if !mw.searching && id == mw.currentFolderID() {
			mw.reloadCurrentFolder() // 列表加载完会顺带更新树上对应的节点
		} else {
			mw.tree.reload(id)
		}
	}
}

// reloadCurrentFolder 重新加载当前文件夹，保留搜索框里的过滤条件和当前选中项。
func (mw *mainWindow) reloadCurrentFolder() {
	if mw.app.Session() == nil || len(mw.curPath) == 0 || mw.searching {
		return
	}
	if it := mw.list.itemAt(mw.listView.CurrentIndex()); it != nil && mw.pendingSelect == "" {
		mw.pendingSelect = it.ID
	}
	mw.app.OpenFolder(mw.currentFolderID(), true, mw.onFolderSnapshot)
}
