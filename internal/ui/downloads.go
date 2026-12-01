package ui

import (
	"fmt"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/transfer"
)

// downloadSelected 下载选中的文件（设计文档 §6.5）。
// 首次下载先选择保存目录，之后默认用上次的目录；chooseDir 为 true 时总是重新选择。
func (mw *mainWindow) downloadSelected(chooseDir bool) {
	if mw.app.Session() == nil {
		return
	}
	selected := mw.selectedItems()
	files := make([]boxapi.Item, 0, len(selected))
	for _, it := range selected {
		if it.Kind == boxapi.KindFile {
			files = append(files, it)
		}
	}
	skipped := len(selected) - len(files)
	if len(files) == 0 {
		if len(selected) > 0 {
			walk.MsgBox(mw, strDownload, strXferNothing, walk.MsgBoxIconInformation)
		}
		return
	}

	settings := mw.opts.Settings
	dir := settings.Transfer.DownloadDir
	if dir == "" || chooseDir {
		dlg := walk.FileDialog{Title: strXferPickDir, FilePath: dir}
		if ok, err := dlg.ShowBrowseFolder(mw); err != nil || !ok || dlg.FilePath == "" {
			return
		}
		dir = dlg.FilePath
		settings.Transfer.DownloadDir = dir
		mw.app.SaveSettings()
	}

	// 检查本地是否已有同名文件要读磁盘，放在后台做；结果回来后再询问冲突的处理方式
	mw.app.PlanDownloads(files, dir, func(plan []app.PlannedDownload, err error) {
		if err != nil {
			mw.showError(err)
			return
		}
		if !mw.resolveConflicts(plan) {
			return
		}
		mw.app.StartDownloads(plan, func(started int) {
			if started == 0 {
				mw.setMsg(strXferNoneQueued)
				return
			}
			msg := fmt.Sprintf(strXferStarted, started, dir)
			if skipped > 0 {
				msg += "  " + fmt.Sprintf(strXferFolderSkip, skipped)
			}
			mw.setMsg(msg)
			mw.setXferPaneVisible(true)
			mw.onTransfersChanged()
		})
	})
}

// resolveConflicts 逐个询问本地同名文件的处理方式：覆盖 / 自动改名 / 跳过，
// 可勾选“对本次全部应用”。返回 false 表示用户取消了整次下载。
func (mw *mainWindow) resolveConflicts(plan []app.PlannedDownload) bool {
	remaining := 0
	for _, pd := range plan {
		if pd.Exists {
			remaining++
		}
	}
	applyAll := app.ConflictAsk
	for i := range plan {
		if !plan[i].Exists {
			continue
		}
		remaining--
		if applyAll != app.ConflictAsk {
			plan[i].Action = applyAll
			continue
		}
		action, all, ok := askConflict(mw, plan[i].Dest, remaining)
		if !ok {
			return false
		}
		plan[i].Action = action
		if all {
			applyAll = action
		}
	}
	return true
}

// askConflict 显示同名冲突对话框。
func askConflict(owner walk.Form, dest string, remaining int) (action app.ConflictAction, applyAll, ok bool) {
	var dlg *walk.Dialog
	var all *walk.CheckBox
	var renameBtn, cancelBtn *walk.PushButton
	choose := func(a app.ConflictAction) func() {
		return func() {
			action = a
			applyAll = all.Checked()
			dlg.Accept()
		}
	}
	result, err := Dialog{
		AssignTo:      &dlg,
		Icon:          owner.Icon(),
		Title:         strConflictTitle,
		DefaultButton: &renameBtn, // 默认动作不破坏任何已有文件
		CancelButton:  &cancelBtn,
		MinSize:       Size{Width: 520, Height: 180},
		Layout:        VBox{},
		Children: []Widget{
			Label{Text: fmt.Sprintf(strConflictMsg, dest)},
			CheckBox{AssignTo: &all, Text: fmt.Sprintf(strConflictApplyAll, remaining), Visible: remaining > 0},
			VSpacer{},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					HSpacer{},
					PushButton{Text: strConflictOverwrite, OnClicked: choose(app.ConflictOverwrite)},
					PushButton{AssignTo: &renameBtn, Text: strConflictRename, OnClicked: choose(app.ConflictRename)},
					PushButton{Text: strConflictSkip, OnClicked: choose(app.ConflictSkip)},
					PushButton{AssignTo: &cancelBtn, Text: strConflictCancel, OnClicked: func() { dlg.Cancel() }},
				},
			},
		},
	}.Run(owner)
	if err != nil || result != walk.DlgCmdOK {
		return app.ConflictAsk, false, false
	}
	return action, applyAll, true
}

// ---- 传输面板 ----

// onTransfersChanged 在传输任务有变化时调用（用例层已节流到每秒最多 10 次）。
func (mw *mainWindow) onTransfersChanged() {
	tasks := mw.app.Transfers.Snapshot()
	mw.xfers.update(tasks)

	active, failed := 0, 0
	for i := range tasks {
		switch tasks[i].State {
		case transfer.StateQueued, transfer.StateRunning:
			active++
		case transfer.StateFailed:
			failed++
		}
	}
	if active > 0 && !mw.xferShownOnce {
		mw.xferShownOnce = true
		mw.setXferPaneVisible(true)
	}
	if active == 0 {
		mw.xferShownOnce = false
	}
	text := ""
	if active > 0 {
		text = fmt.Sprintf(strStatusTransfers, active)
	} else if failed > 0 {
		text = fmt.Sprintf(strStatusTransfersFailed, failed)
	}
	mw.sbXfer.SetText(text)
}

func (mw *mainWindow) cancelSelectedTransfers() {
	for _, row := range mw.xferView.SelectedIndexes() {
		if t := mw.xfers.taskAt(row); t != nil && !t.State.Finished() {
			mw.app.Transfers.Cancel(t.ID)
		}
	}
}

// openTransferDir 在资源管理器中显示选中任务的文件。
func (mw *mainWindow) openTransferDir() {
	row := mw.xferView.CurrentIndex()
	if rows := mw.xferView.SelectedIndexes(); len(rows) > 0 {
		row = rows[0]
	}
	t := mw.xfers.taskAt(row)
	if t == nil {
		if dir := mw.opts.Settings.Transfer.DownloadDir; dir != "" {
			openInExplorer(dir, false)
		}
		return
	}
	if t.Kind == transfer.KindUpload {
		openInExplorer(t.Src, true) // 上传任务：显示本地的源文件
		return
	}
	if t.State == transfer.StateDone {
		openInExplorer(t.Dest, true)
		return
	}
	openInExplorer(parentDir(t.Dest), false)
}

func parentDir(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '\\' || path[i] == '/' {
			return path[:i]
		}
	}
	return path
}
