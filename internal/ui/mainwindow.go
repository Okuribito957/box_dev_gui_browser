// Package ui 是界面层：主窗口、树模型、表模型、对话框。
// 它是唯一依赖 GUI 库（lxn/walk）的包，业务逻辑全部通过 internal/app 完成（设计文档 §3.1）。
//
// 本包的代码都运行在 UI 线程上，不做任何网络或磁盘 I/O。
package ui

import (
	"fmt"
	"os/exec"
	"strings"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/logx"
	"boxbrowser/internal/marks"
	"boxbrowser/internal/netx"
	"boxbrowser/internal/transfer"
)

// 控件名称：用于窗口状态持久化的键，改名会让已保存的列宽等状态失效。
const (
	nameMainWindow   = "main"
	nameMainSplitter = "splitter"
)

// Options 是启动界面所需的参数。
type Options struct {
	Settings     *config.Settings
	SettingsPath string
	SettingsErr  error            // 读取设置文件时的错误（已退回默认设置），启动后提示用户
	Marks        *marks.Store     // 本地标记（备注、收藏）；可为 nil
	MarksReport  marks.LoadReport // 读入标记文件时遇到的问题，启动后提示用户
	LogDir       string
	Log          *logx.Logger
	Audit        *logx.Logger // 审计日志（上传/删除）；可为 nil
}

type mainWindow struct {
	*walk.MainWindow
	app  *app.App
	opts Options

	shell  *shellCache
	tree   *folderTree
	list   *listModel
	detail *detailModel
	xfers  *transferModel

	// 控件
	profileCombo *walk.ComboBox
	refreshBtn   *walk.PushButton
	upBtn        *walk.PushButton
	downloadBtn  *walk.PushButton
	uploadBtn    *walk.PushButton
	deleteBtn    *walk.PushButton
	writeBtn     *walk.PushButton // 写操作开关
	rwBanner     *walk.Composite  // 读写模式下工具栏上的红色警示条
	rwLabel      *walk.Label
	crumbs       *walk.LinkLabel
	loadMoreBtn  *walk.PushButton
	searchEdit   *walk.LineEdit
	scopeCombo   *walk.ComboBox
	typeCombo    *walk.ComboBox
	extEdit      *walk.LineEdit
	contentCheck *walk.CheckBox
	searchBtn    *walk.PushButton
	splitter     *walk.Splitter
	treeView     *walk.TreeView
	listView     *walk.TableView
	detailPane   *walk.Composite
	detailView   *walk.TableView
	xferPane     *walk.Composite
	xferView     *walk.TableView
	boldFont     *walk.Font

	sbConn, sbProxy, sbItems, sbSpace, sbXfer, sbMode, sbMsg *walk.StatusBarItem

	actDownload, actDownloadTo, actRefresh, actUp *walk.Action
	actShowDetail, actShowXfer, actShowID         *walk.Action
	actUpload, actDelete, actCtxDelete, actWrite  *walk.Action

	// 状态
	profileNames    []string
	suppressProfile int // > 0 时忽略连接下拉框的变化（程序自己在改）

	curPath       []boxapi.PathEntry // 当前文件夹的完整路径（含自身）；未连接时为空
	searching     bool               // 列表显示的是 Box 搜索结果
	searchText    string             // 当前搜索结果对应的查询
	searchScope   string
	pendingSelect string // 列表加载到这个 ID 后选中它（定位、返回上级时使用）
	folderState   app.FolderSnapshot
	searchState   app.SearchSnapshot

	suppressFilter int // > 0 时忽略搜索框的文本变化
	suppressDetail int // > 0 时不刷新详情（列表重建期间）
	detailKey      string
	moreScheduled  bool
	xferShownOnce  bool

	// 写操作（见 writeops.go）
	dangerIcon   *walk.Icon
	writeUIReady bool
	writeShown   bool   // 界面当前显示的开关状态
	writeText    string // 界面当前显示的模式文字
	uploadDir    string // 上次选择上传文件的目录
	dirtyFolders map[string]bool
	dirtyGen     uint64

	lastErr      error
	normalBounds walk.Rectangle // 非最大化/最小化状态下的窗口位置

	// 本地标记（见 marks.go）
	actEditNote, actCtxEditNote, actShowNote              *walk.Action
	actFav, actCtxFav, actShowFav, actViewFavs, actFavCur *walk.Action
	detailCur                                             detailState
	favDlg                                                *favDialog // 打开中的“查看收藏夹”对话框
}

// Run 创建主窗口并运行消息循环，直到窗口关闭。
func Run(opts Options) error {
	mw := &mainWindow{opts: opts, shell: newShellCache(), detail: &detailModel{}, xfers: &transferModel{}}
	mw.list = newListModel(mw.shell)

	walk.App().SetSettings(newWidgetState(&opts.Settings.UI))

	// App 的回调通过 Synchronize 回到 UI 线程；窗口创建前不会有回调产生
	a, proxyWarn := app.New(app.Options{
		Settings:          opts.Settings,
		SettingsPath:      opts.SettingsPath,
		Marks:             opts.Marks,
		OnMarksChanged:    mw.onMarksChanged,
		OnMarksSaveFailed: mw.onMarksSaveFailed,
		Log:               opts.Log,
		Audit:             opts.Audit,
		Post: func(f func()) {
			if mw.MainWindow != nil {
				mw.Synchronize(f)
			}
		},
		OnTransfersChanged: mw.onTransfersChanged,
		OnWriteChanged:     mw.onWriteChanged,
		OnRemoteChanged:    mw.onRemoteChanged,
	})
	mw.app = a
	mw.tree = newFolderTree(mw.shell, a, func(f func()) { mw.Synchronize(f) })
	mw.tree.onSelect = mw.onTreeSelect
	mw.tree.onLoadError = func(_ *treeNode, err error) { mw.showError(err) }
	mw.list.onLastRowShown = mw.onLastSearchRowShown
	mw.list.markOf = a.MarkOf

	if err := mw.build(); err != nil {
		a.Close()
		return err
	}
	mw.tree.attach(mw.treeView)
	mw.detail.clear(strDetailEmpty)
	mw.restoreWindowState()
	mw.refreshProfileCombo()
	mw.updateProxyStatus()
	mw.updateWriteUI()
	mw.setDisconnected(strStatusDisconnected)
	mw.updateActions()

	mw.Closing().Attach(mw.onClosing)

	// 窗口立即显示，连接在后台进行（设计文档 §4.4 “启动流程”）
	mw.Synchronize(func() {
		if opts.Settings.UI.Maximized {
			win.ShowWindow(mw.Handle(), win.SW_MAXIMIZE)
		}
		if opts.SettingsErr != nil {
			walk.MsgBox(mw, appTitle, fmt.Sprintf(strSettingsCorrupt, opts.SettingsPath, opts.SettingsErr), walk.MsgBoxIconWarning)
		}
		mw.showMarksReport()
		if proxyWarn != nil {
			walk.MsgBox(mw, appTitle, fmt.Sprintf(strProxyWarn, explainError(proxyWarn)), walk.MsgBoxIconWarning)
		}
		if len(opts.Settings.Profiles) == 0 {
			mw.openSettings() // 没有任何连接配置时自动打开设置对话框
			return
		}
		mw.connectActive()
	})

	mw.MainWindow.Run()

	err := a.SaveSettingsNow()
	saveMarksOnExit(a)
	a.Close()
	return err
}

func (mw *mainWindow) build() error {
	icon := appIcon()
	bounds, hasBounds := savedBounds(&mw.opts.Settings.UI)
	decl := MainWindow{
		AssignTo: &mw.MainWindow,
		Name:     nameMainWindow,
		Title:    appTitle,
		MinSize:  Size{Width: 820, Height: 520},
		Layout:   VBox{Margins: Margins{Left: 6, Top: 6, Right: 6, Bottom: 2}, Spacing: 5},
		MenuItems: []MenuItem{
			Menu{Text: strMenuFile, Items: []MenuItem{
				Action{AssignTo: &mw.actDownload, Text: strMenuDownload, OnTriggered: func() { mw.downloadSelected(false) }},
				Action{AssignTo: &mw.actDownloadTo, Text: strMenuDownloadTo, OnTriggered: func() { mw.downloadSelected(true) }},
				Separator{},
				Action{AssignTo: &mw.actUpload, Text: strMenuUpload, OnTriggered: mw.uploadFiles},
				Action{AssignTo: &mw.actDelete, Text: strMenuDelete, OnTriggered: mw.deleteSelected},
				Action{AssignTo: &mw.actWrite, Text: strMenuWriteSwitch, Checkable: true, OnTriggered: mw.toggleWrite},
				Separator{},
				Action{AssignTo: &mw.actEditNote, Text: strMenuEditNote, Shortcut: Shortcut{Key: walk.KeyF2}, OnTriggered: mw.editNotes},
				Action{AssignTo: &mw.actFav, Text: strMenuFavAdd, Shortcut: Shortcut{Modifiers: walk.ModControl, Key: walk.KeyD}, OnTriggered: mw.toggleFavorites},
				Separator{},
				Action{Text: strMenuSettings, OnTriggered: mw.openSettings},
				Separator{},
				Action{Text: strMenuExit, OnTriggered: func() { mw.Close() }},
			}},
			Menu{Text: strMenuView, Items: []MenuItem{
				Action{AssignTo: &mw.actRefresh, Text: strMenuRefresh, Shortcut: Shortcut{Key: walk.KeyF5}, OnTriggered: mw.refresh},
				Action{AssignTo: &mw.actUp, Text: strMenuUp, OnTriggered: mw.goUp},
				Action{Text: strMenuFocusFind, Shortcut: Shortcut{Modifiers: walk.ModControl, Key: walk.KeyF}, OnTriggered: mw.focusSearch},
				Separator{},
				Action{AssignTo: &mw.actShowID, Text: strMenuShowID, Checkable: true, Checked: true, OnTriggered: mw.toggleIDColumn},
				Action{AssignTo: &mw.actShowNote, Text: strMenuShowNote, Checkable: true, Checked: true, OnTriggered: mw.toggleNoteColumn},
				Action{AssignTo: &mw.actShowFav, Text: strMenuShowFav, Checkable: true, Checked: true, OnTriggered: mw.toggleFavColumn},
				Action{AssignTo: &mw.actShowDetail, Text: strMenuShowDetail, Checkable: true, Checked: true, OnTriggered: mw.toggleDetailPane},
				Action{AssignTo: &mw.actShowXfer, Text: strMenuShowXfer, Checkable: true, OnTriggered: mw.toggleXferPane},
			}},
			// 收藏夹（二期设计 §5.3）：只有两个固定的菜单项，不列出收藏项
			Menu{Text: strMenuFavorites, Items: []MenuItem{
				Action{AssignTo: &mw.actViewFavs, Text: strMenuViewFavs, Shortcut: Shortcut{Modifiers: walk.ModControl, Key: walk.KeyB}, OnTriggered: mw.openFavorites},
				Action{AssignTo: &mw.actFavCur, Text: strMenuFavCur, OnTriggered: mw.toggleCurrentFolderFav},
			}},
			Menu{Text: strMenuHelp, Items: []MenuItem{
				Action{Text: strMenuOpenLogs, OnTriggered: mw.openLogDir},
				Action{Text: strMenuAbout, OnTriggered: mw.showAbout},
			}},
		},
		StatusBarItems: []StatusBarItem{
			{AssignTo: &mw.sbConn, Width: 230},
			{AssignTo: &mw.sbProxy, Width: 150},
			{AssignTo: &mw.sbItems, Width: 230},
			{AssignTo: &mw.sbSpace, Width: 170},
			{AssignTo: &mw.sbXfer, Width: 130},
			{AssignTo: &mw.sbMode, Width: 250, Text: strModeReadOnly, ToolTipText: strModeTipReadOnly},
			{AssignTo: &mw.sbMsg, Width: 2000, OnClicked: mw.showLastError},
		},
		Children: []Widget{
			// 工具栏
			Composite{
				Name:   "toolbar",
				Layout: HBox{MarginsZero: true, Spacing: 5},
				Children: []Widget{
					Label{Text: strConnLabel},
					ComboBox{AssignTo: &mw.profileCombo, MinSize: Size{Width: 170}, MaxSize: Size{Width: 240}, OnCurrentIndexChanged: mw.onProfileChosen},
					PushButton{AssignTo: &mw.refreshBtn, Text: strRefresh, ToolTipText: strRefreshTip, OnClicked: mw.refresh},
					PushButton{AssignTo: &mw.upBtn, Text: strUp, ToolTipText: strUpTip, OnClicked: mw.goUp},
					PushButton{AssignTo: &mw.downloadBtn, Text: strDownload, ToolTipText: strDownloadTip, OnClicked: func() { mw.downloadSelected(false) }},
					PushButton{AssignTo: &mw.uploadBtn, Text: strUpload, ToolTipText: strUploadTip, OnClicked: mw.uploadFiles},
					PushButton{AssignTo: &mw.deleteBtn, Text: strDelete, ToolTipText: strDeleteTip, OnClicked: mw.deleteSelected},
					HSpacer{},
					// 读写模式的警示条：只在开关打开时显示
					Composite{
						AssignTo:   &mw.rwBanner,
						Visible:    false,
						Background: SolidColorBrush{Color: colorDanger},
						Layout:     HBox{Margins: Margins{Left: 8, Top: 2, Right: 8, Bottom: 2}},
						Children: []Widget{
							Label{AssignTo: &mw.rwLabel, Text: strModeRW, TextColor: walk.RGB(255, 255, 255), Background: SolidColorBrush{Color: colorDanger}},
						},
					},
					PushButton{AssignTo: &mw.writeBtn, Text: strWriteOn, ToolTipText: strWriteSwitchTip, OnClicked: mw.toggleWrite},
					PushButton{Text: strSettings, OnClicked: mw.openSettings},
				},
			},
			// 路径栏
			Composite{
				Name:   "pathbar",
				Layout: HBox{MarginsZero: true, Spacing: 5},
				Children: []Widget{
					Label{Text: strPathLabel},
					LinkLabel{AssignTo: &mw.crumbs, Text: " ", OnLinkActivated: mw.onCrumbClicked},
					HSpacer{},
					PushButton{AssignTo: &mw.loadMoreBtn, Text: strLoadMore, ToolTipText: strLoadMoreTip, Visible: false, OnClicked: mw.loadMore},
				},
			},
			// 搜索栏
			Composite{
				Name:   "searchbar",
				Layout: HBox{MarginsZero: true, Spacing: 5},
				Children: []Widget{
					LineEdit{AssignTo: &mw.searchEdit, CueBanner: strSearchCue, ToolTipText: strSearchLagHint, OnTextChanged: mw.onSearchTextChanged, OnKeyDown: mw.onSearchKey},
					ComboBox{AssignTo: &mw.scopeCombo, Model: []string{strScopeSubtree, strScopeAll}, CurrentIndex: 0, MaxSize: Size{Width: 170}},
					ComboBox{AssignTo: &mw.typeCombo, Model: []string{strTypeAll, strTypeFile, strTypeFolder}, CurrentIndex: 0, MaxSize: Size{Width: 100}},
					LineEdit{AssignTo: &mw.extEdit, CueBanner: strExtCue, MinSize: Size{Width: 130}, MaxSize: Size{Width: 130}, OnKeyDown: mw.onSearchKey},
					CheckBox{AssignTo: &mw.contentCheck, Text: strWithContent},
					PushButton{AssignTo: &mw.searchBtn, Text: strSearchBtn, ToolTipText: strSearchLagHint, OnClicked: mw.submitSearch},
				},
			},
			// 三栏：树 | 列表 | 详情
			HSplitter{
				AssignTo:    &mw.splitter,
				Name:        nameMainSplitter,
				HandleWidth: 5,
				Children: []Widget{
					TreeView{
						AssignTo:      &mw.treeView,
						Name:          "tree",
						Model:         mw.tree.model,
						StretchFactor: 2,
						MinSize:       Size{Width: 120},
						OnKeyDown:     mw.onTreeKey,
					},
					TableView{
						AssignTo:         &mw.listView,
						Name:             "list",
						Model:            mw.list,
						StretchFactor:    9, // 二期加了备注列和收藏列：首次运行时多出的宽度给列表（二期设计 §6.1）
						MultiSelection:   true,
						ColumnsOrderable: true,
						Columns: []TableViewColumn{
							{Name: "name", Title: strColName, Width: 230},
							{Name: "fav", Title: strColFav, Width: favColWidth, Alignment: AlignCenter},
							{Name: "type", Title: strColType, Width: 105},
							{Name: "size", Title: strColSize, Width: 75, Alignment: AlignFar},
							{Name: "modified", Title: strColModified, Width: 120},
							{Name: "id", Title: strColID, Width: 110},
							{Name: "note", Title: strColNote, Width: 160}, // 二期设计 §6.1：加了“★”列后首次运行时仍放得下
							{Name: "location", Title: strColLocation, Width: 280, Hidden: true},
						},
						OnItemActivated:          mw.activateCurrent,
						OnCurrentIndexChanged:    mw.onListSelectionChanged,
						OnSelectedIndexesChanged: mw.onListSelectionChanged,
						OnKeyDown:                mw.onListKey,
						ContextMenuItems: []MenuItem{
							Action{Text: strCtxOpen, OnTriggered: mw.activateCurrent},
							Action{Text: strCtxLocate, OnTriggered: mw.locateCurrent},
							Separator{},
							Action{Text: strMenuDownload, OnTriggered: func() { mw.downloadSelected(false) }},
							Action{Text: strMenuDownloadTo, OnTriggered: func() { mw.downloadSelected(true) }},
							Action{AssignTo: &mw.actCtxDelete, Text: strDelete, OnTriggered: mw.deleteSelected},
							Separator{},
							Action{AssignTo: &mw.actCtxEditNote, Text: strCtxEditNote, OnTriggered: mw.editNotes},
							Action{AssignTo: &mw.actCtxFav, Text: strFavAdd, OnTriggered: mw.toggleFavorites},
							Separator{},
							Action{Text: strCtxCopyName, OnTriggered: mw.copyNames},
							Action{Text: strCtxCopyID, OnTriggered: mw.copyIDs},
							Action{Text: strCtxCopyPath, OnTriggered: mw.copyPaths},
						},
					},
					Composite{
						AssignTo:      &mw.detailPane,
						Name:          "detailPane",
						StretchFactor: 3,
						MinSize:       Size{Width: 160},
						Layout:        VBox{MarginsZero: true, Spacing: 4},
						Children: []Widget{
							Label{Text: strDetailTitle},
							TableView{
								AssignTo:                 &mw.detailView,
								Name:                     "detail",
								Model:                    mw.detail,
								NotSortableByHeaderClick: true,
								LastColumnStretched:      true,
								Columns: []TableViewColumn{
									{Name: "prop", Title: strColProp, Width: 100},
									{Name: "value", Title: strColValue, Width: 220},
								},
								StyleCell: mw.styleDetailCell,
								ContextMenuItems: []MenuItem{
									Action{Text: strCtxCopyVal, OnTriggered: mw.copyDetailValue},
									Action{Text: strCopyAll, OnTriggered: mw.copyDetailAll},
								},
							},
							Composite{
								Layout: HBox{MarginsZero: true, Spacing: 4},
								Children: []Widget{
									PushButton{Text: strCopyID, OnClicked: mw.copyDetailID},
									PushButton{Text: strCopyPath, OnClicked: mw.copyDetailPath},
									PushButton{Text: strCopyAll, OnClicked: mw.copyDetailAll},
									HSpacer{},
								},
							},
						},
					},
				},
			},
			// 传输面板（可折叠）
			Composite{
				AssignTo: &mw.xferPane,
				Name:     "xferPane",
				Visible:  false,
				MinSize:  Size{Height: 150},
				MaxSize:  Size{Height: 190},
				Layout:   VBox{MarginsZero: true, Spacing: 4},
				Children: []Widget{
					Composite{
						Layout: HBox{MarginsZero: true, Spacing: 4},
						Children: []Widget{
							Label{Text: strXferTitle},
							HSpacer{},
							PushButton{Text: strXferCancel, OnClicked: mw.cancelSelectedTransfers},
							PushButton{Text: strXferCancelAll, OnClicked: func() { mw.app.Transfers.CancelAll() }},
							PushButton{Text: strXferClear, OnClicked: func() { mw.app.Transfers.ClearFinished() }},
							PushButton{Text: strXferOpenDir, OnClicked: mw.openTransferDir},
							PushButton{Text: strXferHide, OnClicked: func() { mw.setXferPaneVisible(false) }},
						},
					},
					TableView{
						AssignTo:                 &mw.xferView,
						Name:                     "transfers",
						Model:                    mw.xfers,
						MultiSelection:           true,
						NotSortableByHeaderClick: true,
						LastColumnStretched:      true,
						Columns: []TableViewColumn{
							{Name: "name", Title: strColXferName, Width: 260},
							{Name: "state", Title: strColXferState, Width: 220},
							{Name: "pct", Title: strColXferPct, Width: 60, Alignment: AlignFar},
							{Name: "size", Title: strColXferSize, Width: 150, Alignment: AlignFar},
							{Name: "speed", Title: strColXferSpeed, Width: 90, Alignment: AlignFar},
							{Name: "dest", Title: strColXferDest, Width: 300},
						},
						OnItemActivated: mw.openTransferDir,
						ContextMenuItems: []MenuItem{
							Action{Text: strXferCancel, OnTriggered: mw.cancelSelectedTransfers},
							Action{Text: strXferOpenDir, OnTriggered: mw.openTransferDir},
						},
					},
				},
			},
		},
	}
	if icon != nil {
		decl.Icon = icon
	}
	if hasBounds {
		decl.Bounds = Rectangle{X: bounds.X, Y: bounds.Y, Width: bounds.Width, Height: bounds.Height}
	} else {
		decl.Size = Size{Width: 1360, Height: 760}
	}
	if err := decl.Create(); err != nil {
		return err
	}
	// 窗口位置由本程序自己按 ui.window 保存和恢复（见 restoreWindowState / saveWindowState），
	// 关闭 walk 自带的窗体状态持久化，避免两套机制互相覆盖
	mw.MainWindow.SetPersistent(false)

	// walk 在模型重置时只更新行数（LVSICF_NOINVALIDATEALL），原来就在屏幕上的行不会重绘，
	// 会残留旧内容。这里在模型重置之后补一次整表重绘。
	// 注意要在 walk 自己的处理之后执行：事件按挂接顺序触发，而 walk 在创建控件时就已挂接。
	mw.list.RowsReset().Attach(func() { mw.listView.Invalidate() })
	mw.detail.RowsReset().Attach(func() { mw.detailView.Invalidate() })
	mw.xfers.RowsReset().Attach(func() { mw.xferView.Invalidate() })

	mw.boldFont, _ = walk.NewFont(mw.Font().Family(), mw.Font().PointSize(), walk.FontBold)
	if mw.boldFont != nil {
		mw.rwLabel.SetFont(mw.boldFont)
	}
	mw.dangerIcon = newDangerIcon()
	return nil
}

// appIcon 加载嵌入在 exe 里的图标（由 rsrc 写入资源）。
func appIcon() *walk.Icon {
	for _, id := range []int{2, 1, 3} {
		if ic, err := walk.NewIconFromResourceId(id); err == nil {
			return ic
		}
	}
	return nil
}

// ---- 窗口状态 ----

func (mw *mainWindow) restoreWindowState() {
	// Splitter.RestoreState 会连带恢复其中各表格的列宽和列顺序
	if err := mw.splitter.RestoreState(); err != nil {
		mw.app.Logf("恢复分栏状态失败: %v", err)
	}
	if err := mw.xferView.RestoreState(); err != nil {
		mw.app.Logf("恢复传输面板状态失败: %v", err)
	}
	// 搜索结果专用的列在启动时总是隐藏；“显示 ID 列”的勾选状态跟随恢复后的实际情况
	mw.listView.Columns().At(colLocation).SetVisible(false)
	mw.actShowID.SetChecked(mw.listView.Columns().At(colID).Visible())
	mw.actShowNote.SetChecked(mw.listView.Columns().At(colNote).Visible())
	mw.actShowFav.SetChecked(mw.listView.Columns().At(colFav).Visible())

	mw.normalBounds = mw.Bounds()
	mw.BoundsChanged().Attach(func() {
		if !win.IsZoomed(mw.Handle()) && !win.IsIconic(mw.Handle()) {
			mw.normalBounds = mw.Bounds()
		}
	})
}

func (mw *mainWindow) saveWindowState() {
	ui := &mw.opts.Settings.UI
	if err := mw.splitter.SaveState(); err != nil {
		mw.app.Logf("保存分栏状态失败: %v", err)
	}
	if err := mw.xferView.SaveState(); err != nil {
		mw.app.Logf("保存传输面板状态失败: %v", err)
	}
	b := mw.normalBounds
	ui.Window = []int{b.X, b.Y, b.Width, b.Height}
	ui.Maximized = win.IsZoomed(mw.Handle())
}

func (mw *mainWindow) onClosing(canceled *bool, _ walk.CloseReason) {
	// 已确认的上传/删除还没结束：先问是等待还是取消，不会静默中断（设计文档 §6.6）
	if !mw.confirmLeaveWrites(strActionExit) {
		*canceled = true
		return
	}
	if n := mw.app.Transfers.ActiveOf(transfer.KindDownload); n > 0 {
		if walk.MsgBox(mw, strConfirmTitle, fmt.Sprintf(strExitWithTransfers, n),
			walk.MsgBoxYesNo|walk.MsgBoxIconWarning|walk.MsgBoxDefButton2) != win.IDYES {
			*canceled = true
			return
		}
	}
	mw.saveWindowState()
}

// ---- 连接 ----

// refreshProfileCombo 让连接下拉框与设置保持一致。
func (mw *mainWindow) refreshProfileCombo() {
	s := mw.opts.Settings
	mw.suppressProfile++
	defer func() { mw.suppressProfile-- }()

	mw.profileNames = mw.profileNames[:0]
	for _, p := range s.Profiles {
		mw.profileNames = append(mw.profileNames, p.Name)
	}
	if len(mw.profileNames) == 0 {
		mw.profileCombo.SetModel([]string{strNoProfile})
		mw.profileCombo.SetCurrentIndex(0)
		mw.profileCombo.SetEnabled(false)
		return
	}
	mw.profileCombo.SetEnabled(true)
	mw.profileCombo.SetModel(append([]string(nil), mw.profileNames...))
	for i, name := range mw.profileNames {
		if name == s.ActiveProfile {
			mw.profileCombo.SetCurrentIndex(i)
			return
		}
	}
	mw.profileCombo.SetCurrentIndex(-1)
}

func (mw *mainWindow) onProfileChosen() {
	if mw.suppressProfile > 0 {
		return
	}
	i := mw.profileCombo.CurrentIndex()
	if i < 0 || i >= len(mw.profileNames) {
		return
	}
	name := mw.profileNames[i]
	if name == mw.opts.Settings.ActiveProfile && mw.app.Session() != nil {
		return
	}
	if !mw.confirmLeaveWrites(strActionSwitch) {
		mw.refreshProfileCombo() // 用户选择等待：下拉框回到当前连接
		return
	}
	mw.opts.Settings.ActiveProfile = name
	mw.app.SaveSettings()
	mw.connectActive()
}

// connectActive 用当前选中的连接配置建立连接。
func (mw *mainWindow) connectActive() {
	s := mw.opts.Settings
	p := s.FindProfile(s.ActiveProfile)
	mw.resetBrowser()
	if p == nil {
		mw.app.Disconnect()
		mw.setDisconnected(strStatusDisconnected)
		return
	}
	if err := p.Validate(); err != nil {
		mw.app.Disconnect()
		mw.setDisconnected(strStatusConnFailed)
		mw.showError(err)
		return
	}
	mw.sbConn.SetText(fmt.Sprintf(strStatusConnecting, p.Name))
	mw.sbSpace.SetText("")
	mw.setMsg("")
	name := p.Name
	mw.app.Connect(*p, func(sess *app.Session, err error) {
		if err != nil {
			mw.setDisconnected(strStatusConnFailed)
			mw.showError(err)
			return
		}
		mw.onConnected(name, sess)
	})
	mw.updateActions()
}

func (mw *mainWindow) onConnected(profileName string, sess *app.Session) {
	u := sess.User
	who := u.Name
	if who == "" {
		who = u.Login
	}
	mw.sbConn.SetText(fmt.Sprintf(strStatusConnected, who))
	mw.sbConn.SetToolTipText(fmt.Sprintf("%s\n%s\nID %s\n%s", profileName, u.Login, u.ID, sess.Profile.JWTConfigPath))
	if u.SpaceAmount > 0 {
		mw.sbSpace.SetText(fmt.Sprintf(strStatusSpace, formatSize(u.SpaceUsed), formatSize(u.SpaceAmount)))
	} else {
		mw.sbSpace.SetText(fmt.Sprintf(strStatusSpaceNoQuota, formatSize(u.SpaceUsed)))
	}

	rootName := sess.RootName
	if sess.RootID == "0" || rootName == "" {
		rootName = strRootName
	}
	mw.tree.reset(sess.RootID, rootName)
	mw.navigate(mw.rootPath(), "", false)
}

// rootPath 返回起始文件夹的完整路径。
func (mw *mainWindow) rootPath() []boxapi.PathEntry {
	sess := mw.app.Session()
	if sess == nil {
		return nil
	}
	path := append([]boxapi.PathEntry(nil), sess.RootPath...)
	return append(path, boxapi.PathEntry{ID: sess.RootID, Name: sess.RootName})
}

func (mw *mainWindow) setDisconnected(text string) {
	mw.sbConn.SetText(text)
	mw.sbConn.SetToolTipText("")
	mw.sbSpace.SetText("")
	mw.updateActions()
}

// resetBrowser 清空树、列表、详情和路径栏（切换连接前调用）。
func (mw *mainWindow) resetBrowser() {
	mw.curPath = nil
	mw.searching = false
	mw.pendingSelect = ""
	mw.folderState = app.FolderSnapshot{}
	mw.searchState = app.SearchSnapshot{}
	mw.dirtyFolders = nil
	mw.tree.reset("", "")
	mw.fillList(func() { mw.list.setItems(nil) })
	mw.setSearchText("")
	mw.setLocationColumn(false)
	mw.loadMoreBtn.SetVisible(false)
	mw.crumbs.SetText(" ")
	mw.sbItems.SetText("")
}

func (mw *mainWindow) updateProxyStatus() {
	p := mw.app.Net.Proxy()
	switch p.Mode {
	case netx.ProxyManual:
		mw.sbProxy.SetText(fmt.Sprintf(strStatusProxy, p.Label()))
	case netx.ProxyEnv:
		mw.sbProxy.SetText(strStatusProxyEnv)
	default:
		mw.sbProxy.SetText(strStatusDirect)
	}
}

// updateActions 按当前状态启用或禁用按钮和菜单项。
func (mw *mainWindow) updateActions() {
	mw.updateMarkActions()
	connected := mw.app.Session() != nil && len(mw.curPath) > 0
	canUp := connected && (mw.searching || len(mw.curPath) > 1)
	hasFile, hasDeletable := false, false
	if connected {
		for _, row := range mw.selectedRows() {
			it := mw.list.itemAt(row)
			if it == nil {
				continue
			}
			if it.Kind == boxapi.KindFile {
				hasFile = true
			}
			if it.Kind == boxapi.KindFile || it.Kind == boxapi.KindFolder {
				hasDeletable = true
			}
			if hasFile && hasDeletable {
				break
			}
		}
	}
	mw.refreshBtn.SetEnabled(connected)
	mw.actRefresh.SetEnabled(connected)
	mw.upBtn.SetEnabled(canUp)
	mw.actUp.SetEnabled(canUp)
	mw.downloadBtn.SetEnabled(hasFile)
	mw.actDownload.SetEnabled(hasFile)
	mw.actDownloadTo.SetEnabled(hasFile)
	mw.searchEdit.SetEnabled(connected)
	mw.searchBtn.SetEnabled(connected)

	// 写操作：开关关闭时上传、删除一律置灰（界面层的拦截，设计文档 §6.6）
	canWrite := mw.canWrite()
	canDelete := canWrite && hasDeletable
	writeOn := mw.app.WriteEnabled()
	mw.uploadBtn.SetEnabled(canWrite)
	mw.actUpload.SetEnabled(canWrite)
	mw.deleteBtn.SetEnabled(canDelete)
	mw.actDelete.SetEnabled(canDelete)
	mw.actCtxDelete.SetEnabled(canDelete)
	// 开关本身：已连接才能打开；已经打开时总是可以关
	mw.writeBtn.SetEnabled(writeOn || mw.app.Session() != nil)
	mw.actWrite.SetEnabled(writeOn || mw.app.Session() != nil)
}

// ---- 状态栏消息与错误 ----

func (mw *mainWindow) setMsg(text string) {
	mw.lastErr = nil
	mw.sbMsg.SetText(text)
	mw.sbMsg.SetToolTipText("")
}

// showError 在状态栏显示错误摘要；点击可查看详情（HTTP 状态、Box 的 code / message / request_id）。
func (mw *mainWindow) showError(err error) {
	if err == nil || netx.Classify(err) == netx.KindCanceled {
		return
	}
	mw.lastErr = err
	mw.sbMsg.SetText(strStatusErrorPrefix + explainError(err))
	mw.sbMsg.SetToolTipText(strStatusErrorTip)
	mw.app.Logf("错误: %v", err)
}

func (mw *mainWindow) showLastError() {
	if mw.lastErr != nil {
		showTextDialog(mw, strErrorDetailTitle, errorDetail(mw.lastErr))
	}
}

// ---- 菜单动作 ----

func (mw *mainWindow) focusSearch() {
	mw.searchEdit.SetFocus()
	mw.searchEdit.SetTextSelection(0, -1)
}

func (mw *mainWindow) toggleIDColumn() {
	mw.listView.Columns().At(colID).SetVisible(mw.actShowID.Checked())
}

func (mw *mainWindow) toggleDetailPane() {
	mw.detailPane.SetVisible(mw.actShowDetail.Checked())
}

func (mw *mainWindow) toggleXferPane() {
	mw.setXferPaneVisible(mw.actShowXfer.Checked())
}

func (mw *mainWindow) setXferPaneVisible(visible bool) {
	mw.xferPane.SetVisible(visible)
	mw.actShowXfer.SetChecked(visible)
}

func (mw *mainWindow) openLogDir() {
	openInExplorer(mw.opts.LogDir, false)
}

func (mw *mainWindow) showAbout() {
	walk.MsgBox(mw, appTitle, fmt.Sprintf(strAboutText, mw.opts.SettingsPath, mw.opts.LogDir), walk.MsgBoxIconInformation)
}

func (mw *mainWindow) openSettings() {
	// 保存设置可能触发重新连接，所以有写任务时先询问
	if !mw.confirmLeaveWrites(strActionSettings) {
		return
	}
	result, ok := runSettingsDialog(mw, mw.app, mw.opts.Settings)
	if !ok {
		return
	}
	prevActive := mw.opts.Settings.FindProfile(mw.opts.Settings.ActiveProfile)
	var prev config.Profile
	if prevActive != nil {
		prev = *prevActive
	}

	*mw.opts.Settings = *result
	mw.app.Settings = mw.opts.Settings
	walk.App().SetSettings(newWidgetState(&mw.opts.Settings.UI))
	mw.app.SaveSettings()
	if err := mw.app.ApplyNetworkSettings(); err != nil {
		mw.showError(err)
	}
	mw.app.ApplyWriteSettings()
	mw.updateProxyStatus()
	mw.refreshProfileCombo()

	// 当前连接的配置被改动、被删除，或之前没连上：重新连接
	cur := mw.opts.Settings.FindProfile(mw.opts.Settings.ActiveProfile)
	if cur == nil || *cur != prev || mw.app.Session() == nil {
		mw.connectActive()
	}
}

// copyText 把文本放到剪贴板，并在状态栏给出反馈。
func (mw *mainWindow) copyText(text string) {
	if text == "" {
		return
	}
	if err := walk.Clipboard().SetText(text); err != nil {
		mw.showError(err)
		return
	}
	summary := strings.ReplaceAll(text, "\r\n", "  ")
	if r := []rune(summary); len(r) > 80 {
		summary = string(r[:80]) + "…"
	}
	mw.setMsg(fmt.Sprintf(strStatusCopied, summary))
}

// openInExplorer 在资源管理器中打开目录；selectFile 为 true 时 path 是文件，打开其所在目录并选中它。
func openInExplorer(path string, selectFile bool) {
	if path == "" {
		return
	}
	if selectFile {
		exec.Command("explorer.exe", "/select,", path).Start()
		return
	}
	exec.Command("explorer.exe", path).Start()
}

// showTextDialog 显示一个带只读多行文本框的对话框（内容可选中复制）。
func showTextDialog(owner walk.Form, title, text string) {
	var dlg *walk.Dialog
	var ok *walk.PushButton
	Dialog{
		AssignTo:      &dlg,
		Icon:          owner.Icon(),
		Title:         title,
		DefaultButton: &ok,
		CancelButton:  &ok,
		MinSize:       Size{Width: 560, Height: 300},
		Layout:        VBox{},
		Children: []Widget{
			TextEdit{Text: text, ReadOnly: true, VScroll: true},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					HSpacer{},
					PushButton{AssignTo: &ok, Text: strSetOK, OnClicked: func() { dlg.Accept() }},
				},
			},
		},
	}.Run(owner)
}
