package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"

	"boxbrowser/internal/app"
	"boxbrowser/internal/config"
	"boxbrowser/internal/netx"
)

// settingsDialog 是设置对话框：连接配置、网络（代理）、传输（设计文档 §6.10）。
// 它在设置的副本上工作，点“确定”并通过校验和连接检查后才把结果交还给主窗口。
type settingsDialog struct {
	dlg   *walk.Dialog
	tabs  *walk.TabWidget
	okBtn *walk.PushButton
	app   *app.App
	orig  *config.Settings // 打开对话框时的设置，只读
	work  *config.Settings

	// 连接页
	profileList  *walk.ListBox
	nameEdit     *walk.LineEdit
	jsonEdit     *walk.LineEdit
	browseBtn    *walk.PushButton
	subjectCombo *walk.ComboBox
	userIDEdit   *walk.LineEdit
	rootEdit     *walk.LineEdit
	deleteBtn    *walk.PushButton
	emptyHint    *walk.Label
	connTestBtn  *walk.PushButton
	connOut      *walk.TextEdit
	sel          int    // 正在编辑的连接下标；-1 表示没有
	loading      int    // > 0 时忽略控件变化事件（程序自己在填表单）
	isNew        []bool // 与 work.Profiles 一一对应：是否为本次打开对话框后新建的

	// 网络页
	modeCombo *walk.ComboBox
	hostEdit  *walk.LineEdit
	portEdit  *walk.NumberEdit
	userEdit  *walk.LineEdit
	passEdit  *walk.LineEdit
	testBtn   *walk.PushButton
	testOut   *walk.TextEdit

	// 传输页
	concEdit    *walk.NumberEdit
	dirEdit     *walk.LineEdit
	autoOffEdit *walk.NumberEdit

	// 连接检查。“连接”页和“网络”页的两个文本框显示同一份结果。
	origProxy    netx.ProxyConfig // 打开对话框时实际生效的代理
	log          *checkLog
	shownText    string
	checkCancel  func()       // 非 nil 表示检查正在进行
	checkTarget  checkTarget  // 正在进行（或最近一次）检查的对象
	checkForSave *pendingSave // 非 nil 表示这次检查由“确定”触发，通过后按它保存
	lastOK       *checkTarget // 最近一次通过的检查；之后的检查没通过或被中止则清空
}

// pendingSave 是点“确定”时从各页表单收集到的、要写回设置的内容。
type pendingSave struct {
	proxy       config.Proxy
	concurrency int
	downloadDir string
	autoOffMin  int
	active      string
}

const tabProfiles = 0 // “连接”页在标签页中的位置

var proxyModes = [...]string{config.ProxyNone, config.ProxyManual, config.ProxyEnv}

// runSettingsDialog 显示设置对话框。用户点“确定”且校验通过时返回新的设置和 true。
func runSettingsDialog(owner walk.Form, a *app.App, current *config.Settings) (*config.Settings, bool) {
	d := &settingsDialog{app: a, orig: current, work: current.Clone(), sel: -1}
	d.isNew = make([]bool, len(d.work.Profiles))
	if p, err := app.ProxyConfigFrom(current.Proxy); err == nil {
		d.origProxy = effectiveProxy(p)
	} else {
		// 已保存的密码解不开：当作代理有改动处理，保存前会重新检查
		d.origProxy = netx.ProxyConfig{Mode: "?"}
	}
	var cancelBtn *walk.PushButton

	modeIndex := 0
	for i, m := range proxyModes {
		if m == d.work.Proxy.Mode {
			modeIndex = i
		}
	}
	passCue := ""
	if d.work.Proxy.PasswordEnc != "" {
		passCue = strSetProxyPassKeep
	}

	decl := Dialog{
		AssignTo:      &d.dlg,
		Icon:          owner.Icon(),
		Title:         strSetTitle,
		DefaultButton: &d.okBtn,
		CancelButton:  &cancelBtn,
		MinSize:       Size{Width: 720, Height: 620},
		Layout:        VBox{},
		Children: []Widget{
			TabWidget{
				AssignTo: &d.tabs,
				Pages: []TabPage{
					{
						Title:  strSetTabProfiles,
						Layout: VBox{},
						Children: []Widget{
							Composite{
								Layout: HBox{MarginsZero: true},
								Children: []Widget{
									Composite{
										Layout:  VBox{MarginsZero: true},
										MaxSize: Size{Width: 190},
										Children: []Widget{
											ListBox{AssignTo: &d.profileList, MinSize: Size{Width: 170}, OnCurrentIndexChanged: d.onProfileSelected},
											Composite{
												Layout: HBox{MarginsZero: true},
												Children: []Widget{
													PushButton{Text: strSetNew, OnClicked: d.newProfile},
													PushButton{AssignTo: &d.deleteBtn, Text: strSetDelete, OnClicked: d.deleteProfile},
												},
											},
										},
									},
									Composite{
										Layout: Grid{Columns: 3, MarginsZero: true},
										Children: []Widget{
											Label{Text: strSetProfileName},
											LineEdit{AssignTo: &d.nameEdit, ColumnSpan: 2, MaxLength: 60, OnEditingFinished: d.onNameEdited},

											Label{Text: strSetJSONPath},
											LineEdit{AssignTo: &d.jsonEdit},
											PushButton{AssignTo: &d.browseBtn, Text: strSetBrowse, OnClicked: d.browseJSON},

											Label{Text: ""},
											Label{Text: strSetJSONHint, ColumnSpan: 2, TextColor: walk.RGB(96, 96, 96)},

											Label{Text: strSetSubject},
											ComboBox{AssignTo: &d.subjectCombo, ColumnSpan: 2, Model: []string{strSetSubjectUser, strSetSubjectEnt}, CurrentIndex: 0, OnCurrentIndexChanged: d.onSubjectChanged},

											Label{Text: strSetUserID},
											LineEdit{AssignTo: &d.userIDEdit, ColumnSpan: 2, MaxLength: 20},

											Label{Text: strSetRootID},
											LineEdit{AssignTo: &d.rootEdit, ColumnSpan: 2, MaxLength: 20, CueBanner: strSetRootHint},

											Label{AssignTo: &d.emptyHint, Text: strSetNoProfileHint, ColumnSpan: 3, TextColor: walk.RGB(160, 80, 0)},
											VSpacer{ColumnSpan: 3},
										},
									},
								},
							},
							// 连接检查：按钮 + 结果文本框（点“确定”时触发的检查也写在这里）
							Composite{
								Layout: HBox{MarginsZero: true},
								Children: []Widget{
									HSpacer{},
									PushButton{AssignTo: &d.connTestBtn, Text: strSetTest, OnClicked: d.toggleTest},
								},
							},
							TextEdit{AssignTo: &d.connOut, ReadOnly: true, VScroll: true, MinSize: Size{Height: 170}},
						},
					},
					{
						Title:  strSetTabNetwork,
						Layout: Grid{Columns: 2},
						Children: []Widget{
							Label{Text: strSetProxyMode},
							ComboBox{AssignTo: &d.modeCombo, Model: []string{strSetProxyNone, strSetProxyManual, strSetProxyEnv}, CurrentIndex: modeIndex, OnCurrentIndexChanged: d.onModeChanged},

							Label{Text: strSetProxyHost},
							LineEdit{AssignTo: &d.hostEdit, Text: d.work.Proxy.Host, MaxLength: 255},

							Label{Text: strSetProxyPort},
							NumberEdit{AssignTo: &d.portEdit, Decimals: 0, MinValue: 0, MaxValue: 65535, Value: float64(d.work.Proxy.Port), MaxSize: Size{Width: 110}},

							Label{Text: strSetProxyUser},
							LineEdit{AssignTo: &d.userEdit, Text: d.work.Proxy.Username, MaxLength: 255},

							Label{Text: strSetProxyPass},
							LineEdit{AssignTo: &d.passEdit, PasswordMode: true, CueBanner: passCue, MaxLength: 255},

							Label{Text: strSetProxyPassHint, ColumnSpan: 2, TextColor: walk.RGB(96, 96, 96)},
							Label{Text: strSetProxyDomains, ColumnSpan: 2, TextColor: walk.RGB(96, 96, 96)},

							Composite{
								ColumnSpan: 2,
								Layout:     HBox{MarginsZero: true},
								Children: []Widget{
									PushButton{AssignTo: &d.testBtn, Text: strSetTest, OnClicked: d.toggleTest},
									HSpacer{},
								},
							},
							TextEdit{AssignTo: &d.testOut, ColumnSpan: 2, ReadOnly: true, VScroll: true, MinSize: Size{Height: 150}},
						},
					},
					{
						Title:  strSetTabTransfer,
						Layout: Grid{Columns: 3},
						Children: []Widget{
							Label{Text: strSetConcurrency},
							NumberEdit{AssignTo: &d.concEdit, ColumnSpan: 2, Decimals: 0, MinValue: 1, MaxValue: 8, Value: float64(d.work.Transfer.Concurrency), MaxSize: Size{Width: 80}},

							Label{Text: strSetDownloadDir},
							LineEdit{AssignTo: &d.dirEdit, Text: d.work.Transfer.DownloadDir},
							PushButton{Text: strSetBrowse, OnClicked: d.browseDir},

							Label{Text: ""},
							Label{Text: strSetDownloadHint, ColumnSpan: 2, TextColor: walk.RGB(96, 96, 96)},

							Label{Text: strSetAutoOff},
							NumberEdit{AssignTo: &d.autoOffEdit, ColumnSpan: 2, Decimals: 0, MinValue: 0, MaxValue: 600, Value: float64(d.work.Write.AutoOffMinutes), MaxSize: Size{Width: 80}},

							Label{Text: ""},
							TextLabel{Text: strSetAutoOffHint, ColumnSpan: 2, TextColor: walk.RGB(96, 96, 96)},
							VSpacer{ColumnSpan: 3},
						},
					},
				},
			},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					HSpacer{},
					PushButton{AssignTo: &d.okBtn, Text: strSetOK, OnClicked: d.accept},
					PushButton{AssignTo: &cancelBtn, Text: strSetCancel, OnClicked: func() { d.dlg.Cancel() }},
				},
			},
		},
	}
	if err := decl.Create(owner); err != nil {
		a.Logf("创建设置对话框失败: %v", err)
		return nil, false
	}

	// 默认选中当前使用的连接
	initial := -1
	for i := range d.work.Profiles {
		if initial < 0 || d.work.Profiles[i].Name == d.work.ActiveProfile {
			initial = i
		}
	}
	d.refreshProfileList(initial)
	d.onModeChanged()

	result := d.dlg.Run()
	if d.checkCancel != nil {
		d.checkCancel() // 对话框关闭时中止未完成的检查
		d.checkCancel = nil
	}
	if result != walk.DlgCmdOK {
		return nil, false
	}
	return d.work, true
}

// ---- 连接页 ----

func (d *settingsDialog) profileNames() []string {
	names := make([]string, len(d.work.Profiles))
	for i, p := range d.work.Profiles {
		names[i] = p.Name
	}
	return names
}

// refreshProfileList 重建列表框并选中第 sel 项，同时把该项载入右侧表单。
func (d *settingsDialog) refreshProfileList(sel int) {
	d.loading++
	d.profileList.SetModel(d.profileNames())
	if sel >= len(d.work.Profiles) {
		sel = len(d.work.Profiles) - 1
	}
	d.sel = sel
	d.profileList.SetCurrentIndex(sel)
	d.loadForm()
	d.loading--
}

// loadForm 把正在编辑的连接显示到表单上。
func (d *settingsDialog) loadForm() {
	d.loading++
	defer func() { d.loading-- }()

	has := d.hasSelection()
	var p config.Profile
	if has {
		p = d.work.Profiles[d.sel]
	}
	d.nameEdit.SetText(p.Name)
	d.jsonEdit.SetText(p.JWTConfigPath)
	d.userIDEdit.SetText(p.UserID)
	d.rootEdit.SetText(p.RootFolderID)
	if p.SubjectType == config.SubjectEnterprise {
		d.subjectCombo.SetCurrentIndex(1)
	} else {
		d.subjectCombo.SetCurrentIndex(0)
	}
	for _, w := range []interface{ SetEnabled(bool) }{d.nameEdit, d.jsonEdit, d.browseBtn, d.subjectCombo, d.rootEdit, d.deleteBtn} {
		w.SetEnabled(has)
	}
	d.userIDEdit.SetEnabled(has && p.SubjectType != config.SubjectEnterprise)
	d.emptyHint.SetVisible(len(d.work.Profiles) == 0)
}

func (d *settingsDialog) hasSelection() bool {
	return d.sel >= 0 && d.sel < len(d.work.Profiles)
}

// commitForm 把表单内容写回正在编辑的连接。
func (d *settingsDialog) commitForm() {
	if !d.hasSelection() {
		return
	}
	p := &d.work.Profiles[d.sel]
	p.Name = d.nameEdit.Text()
	p.JWTConfigPath = d.jsonEdit.Text()
	p.UserID = d.userIDEdit.Text()
	p.RootFolderID = d.rootEdit.Text()
	p.SubjectType = config.SubjectUser
	if d.subjectCombo.CurrentIndex() == 1 {
		p.SubjectType = config.SubjectEnterprise
	}
	p.Normalize()
}

func (d *settingsDialog) onProfileSelected() {
	if d.loading > 0 {
		return
	}
	d.commitForm()
	d.sel = d.profileList.CurrentIndex()
	d.loadForm()
}

func (d *settingsDialog) onNameEdited() {
	if d.loading > 0 || d.sel < 0 {
		return
	}
	d.commitForm()
	d.refreshProfileList(d.sel) // 让左侧列表显示新名称
}

func (d *settingsDialog) onSubjectChanged() {
	if d.loading > 0 {
		return
	}
	d.userIDEdit.SetEnabled(d.sel >= 0 && d.subjectCombo.CurrentIndex() == 0)
}

func (d *settingsDialog) newProfile() {
	d.commitForm()
	// 取一个不重复的默认名称
	name := strSetNewProfileName
	for n := 2; d.work.FindProfile(name) != nil; n++ {
		name = fmt.Sprintf("%s %d", strSetNewProfileName, n)
	}
	d.work.Profiles = append(d.work.Profiles, config.Profile{Name: name, SubjectType: config.SubjectUser, RootFolderID: "0"})
	d.isNew = append(d.isNew, true)
	d.refreshProfileList(len(d.work.Profiles) - 1)
	d.nameEdit.SetFocus()
	d.nameEdit.SetTextSelection(0, -1)
}

func (d *settingsDialog) deleteProfile() {
	if !d.hasSelection() {
		return
	}
	d.work.Profiles = append(d.work.Profiles[:d.sel], d.work.Profiles[d.sel+1:]...)
	d.isNew = append(d.isNew[:d.sel], d.isNew[d.sel+1:]...)
	d.refreshProfileList(d.sel)
}

func (d *settingsDialog) browseJSON() {
	dlg := walk.FileDialog{Title: strSetJSONPick, Filter: strSetJSONFilter, FilePath: d.jsonEdit.Text()}
	if ok, err := dlg.ShowOpen(d.dlg); err == nil && ok {
		d.jsonEdit.SetText(dlg.FilePath)
	}
}

// ---- 网络页 ----

func (d *settingsDialog) onModeChanged() {
	manual := proxyModes[d.currentMode()] == config.ProxyManual
	d.hostEdit.SetEnabled(manual)
	d.portEdit.SetEnabled(manual)
	d.userEdit.SetEnabled(manual)
	d.passEdit.SetEnabled(manual)
}

func (d *settingsDialog) currentMode() int {
	i := d.modeCombo.CurrentIndex()
	if i < 0 || i >= len(proxyModes) {
		return 0
	}
	return i
}

// proxyFromForm 读取表单上的代理配置，不改动 d.work。password 是本次要使用的明文密码：
// 新输入的，或（输入框留空且用户名未清空时）之前保存的。
func (d *settingsDialog) proxyFromForm() (p config.Proxy, password string, err error) {
	p = d.work.Proxy
	p.Mode = proxyModes[d.currentMode()]
	if p.Mode != config.ProxyManual {
		return p, "", nil // 其他模式下保留已保存的手动配置，方便以后切换回来
	}
	p.Host = strings.TrimSpace(d.hostEdit.Text())
	p.Port = int(d.portEdit.Value())
	p.Username = strings.TrimSpace(d.userEdit.Text())
	typed := d.passEdit.Text()
	switch {
	case p.Username == "":
		p.PasswordEnc = "" // 清空用户名即清除已保存的密码
	case typed != "":
		enc, perr := config.Protect(typed)
		if perr != nil {
			return p, "", perr
		}
		p.PasswordEnc, password = enc, typed
	case p.PasswordEnc != "":
		password, err = config.Unprotect(p.PasswordEnc)
	}
	return p, password, err
}

// ---- 传输页 ----

func (d *settingsDialog) browseDir() {
	dlg := walk.FileDialog{Title: strXferPickDir, FilePath: d.dirEdit.Text()}
	if ok, err := dlg.ShowBrowseFolder(d.dlg); err == nil && ok {
		d.dirEdit.SetText(dlg.FilePath)
	}
}

// ---- 连接检查（设计文档 §5.2、§6.10） ----

// toggleTest 是两个“测试连接”按钮共用的动作：没有检查在进行时开始测试选中的连接，否则中止。
func (d *settingsDialog) toggleTest() {
	if d.checkCancel != nil {
		d.stopCheck()
		return
	}
	d.commitForm()
	if !d.hasSelection() {
		d.showNote(strSetTestNoProfile)
		return
	}
	profile := d.work.Profiles[d.sel]
	if err := profile.Validate(); err != nil {
		d.showNote(explainError(err))
		return
	}
	p, password, err := d.proxyFromForm()
	if err != nil {
		d.showNote(explainError(err))
		return
	}
	proxy := netx.ProxyConfig{Mode: p.Mode, Host: p.Host, Port: p.Port, Username: p.Username, Password: password}
	if _, err := proxy.URL(); err != nil {
		d.showNote(strSetProxyBad)
		return
	}
	d.startCheck(profile, proxy, nil)
}

// startCheck 开始一次连接检查。forSave 非 nil 表示由“确定”触发：
// 只检查到“连上”为止（不探测上传/下载域名），通过后按 forSave 保存并关闭对话框。
func (d *settingsDialog) startCheck(profile config.Profile, proxy netx.ProxyConfig, forSave *pendingSave) {
	header := strSetTestHeader
	if forSave != nil {
		header = strSetCheckHeader
		d.tabs.SetCurrentIndex(tabProfiles) // 让用户看到“连接”页的文本框
	}
	d.log = newCheckLog(fmt.Sprintf(header, profile.Name, routeLabel(proxy)), app.ConnectTimeout)
	d.checkTarget = checkTarget{profile: profile, proxy: effectiveProxy(proxy)}
	d.checkForSave = forSave
	d.lastOK = nil
	d.setChecking(true)
	d.renderLog()

	d.checkCancel = d.app.CheckConnection(profile, proxy, app.CheckOptions{ProbeHosts: forSave == nil}, app.CheckCallbacks{
		OnStep: func(s app.TestStep) {
			d.log.step(s)
			d.renderLog()
		},
		OnTick: func(elapsed time.Duration) {
			d.log.tick(elapsed)
			d.renderLog()
		},
		Done: d.onCheckDone,
	})
}

// stopCheck 中止正在进行的检查（用户点了“停止测试”）。
func (d *settingsDialog) stopCheck() {
	if d.checkCancel == nil {
		return
	}
	d.checkCancel()
	d.checkCancel = nil
	d.checkForSave = nil
	d.log.stop()
	d.renderLog()
	d.setChecking(false)
}

func (d *settingsDialog) onCheckDone(res app.CheckResult) {
	d.checkCancel = nil
	d.log.finish(res)
	d.renderLog()
	d.setChecking(false)
	if res.OK() {
		target := d.checkTarget
		d.lastOK = &target
	}

	save := d.checkForSave
	d.checkForSave = nil
	if save == nil {
		return // “测试连接”：结果留在文本框里
	}
	if res.OK() || askSaveAnyway(d.dlg, d.checkTarget.profile.Name, explainError(res.Err)) {
		d.finish(*save)
	}
}

// setChecking 按“检查是否在进行”切换按钮状态。
func (d *settingsDialog) setChecking(on bool) {
	text := strSetTest
	if on {
		text = strSetTestStop
	}
	d.connTestBtn.SetText(text)
	d.testBtn.SetText(text)
	d.okBtn.SetEnabled(!on)
}

// showNote 在文本框里显示一句说明（没有发起检查）。
func (d *settingsDialog) showNote(note string) {
	d.log = newCheckNote(note)
	d.renderLog()
}

// renderLog 把检查记录显示到两个文本框，并滚动到末尾（结论在最后一行）。
func (d *settingsDialog) renderLog() {
	text := d.log.text()
	if text == d.shownText {
		return
	}
	d.shownText = text
	for _, out := range []*walk.TextEdit{d.connOut, d.testOut} {
		out.SetText(text)
		out.SetTextSelection(len(text), len(text))
		out.ScrollToCaret()
	}
}

// askSaveAnyway 在“确定”触发的连接检查没通过时询问。返回 true 表示仍然保存。
// 默认按钮是“返回修改”。
func askSaveAnyway(owner walk.Form, profileName, reason string) bool {
	var dlg *walk.Dialog
	var backBtn *walk.PushButton
	result, err := Dialog{
		AssignTo:      &dlg,
		Icon:          owner.Icon(),
		Title:         strSaveAnywayTitle,
		DefaultButton: &backBtn,
		CancelButton:  &backBtn,
		MinSize:       Size{Width: 520, Height: 200},
		Layout:        VBox{},
		Children: []Widget{
			TextLabel{Text: fmt.Sprintf(strSaveAnywayMsg, profileName, reason)},
			VSpacer{},
			Composite{
				Layout: HBox{MarginsZero: true},
				Children: []Widget{
					HSpacer{},
					PushButton{AssignTo: &backBtn, Text: strSaveAnywayBack, OnClicked: func() { dlg.Cancel() }},
					PushButton{Text: strSaveAnywaySave, OnClicked: func() { dlg.Accept() }},
				},
			},
		},
	}.Run(owner)
	return err == nil && result == walk.DlgCmdOK
}

// ---- 确定 ----

// accept 处理“确定”：校验各页表单；需要时先检查连接（通过后才保存并关闭），否则直接保存并关闭。
func (d *settingsDialog) accept() {
	if d.checkCancel != nil {
		return // 检查进行中（此时按钮本应不可用）
	}
	d.commitForm()
	fail := func(msg string) {
		walk.MsgBox(d.dlg, strSetInvalid, msg, walk.MsgBoxIconWarning)
	}

	seen := make(map[string]bool, len(d.work.Profiles))
	for i := range d.work.Profiles {
		p := &d.work.Profiles[i]
		if err := p.Validate(); err != nil {
			name := p.Name
			if name == "" {
				name = fmt.Sprintf("#%d", i+1)
			}
			fail(fmt.Sprintf(strSetProfileBad, name, explainError(err)))
			return
		}
		if seen[p.Name] {
			fail(fmt.Sprintf(strSetDupName, p.Name))
			return
		}
		seen[p.Name] = true
	}

	proxy, password, err := d.proxyFromForm()
	if err != nil {
		fail(fmt.Sprintf(strSetProtectFail, err))
		return
	}
	proxyCfg := netx.ProxyConfig{Mode: proxy.Mode, Host: proxy.Host, Port: proxy.Port, Username: proxy.Username, Password: password}
	if _, err := proxyCfg.URL(); err != nil {
		fail(strSetProxyBad)
		return
	}

	save := pendingSave{
		proxy:       proxy,
		concurrency: int(d.concEdit.Value()),
		downloadDir: strings.TrimSpace(d.dirEdit.Text()),
		autoOffMin:  int(d.autoOffEdit.Value()),
		active:      activeAfterSave(d.work, d.sel, d.hasSelection() && d.isNew[d.sel]),
	}

	// 当前连接或代理有改动、或主窗口还没连上时，先检查能否连上；
	// 同一份配置刚刚检查通过的话不必重复。
	target := d.work.FindProfile(save.active)
	prev := d.orig.FindProfile(d.orig.ActiveProfile)
	proxyChanged := effectiveProxy(proxyCfg) != d.origProxy
	if needsCheck(prev, target, proxyChanged, d.app.Session() != nil) {
		want := checkTarget{profile: *target, proxy: effectiveProxy(proxyCfg)}
		if d.lastOK == nil || *d.lastOK != want {
			d.startCheck(*target, proxyCfg, &save)
			return
		}
	}
	d.finish(save)
}

// finish 把收集到的内容写回设置并关闭对话框。
func (d *settingsDialog) finish(save pendingSave) {
	d.work.Proxy = save.proxy
	d.work.Transfer.Concurrency = save.concurrency
	d.work.Transfer.DownloadDir = save.downloadDir
	d.work.Write.AutoOffMinutes = save.autoOffMin
	d.work.ActiveProfile = save.active
	d.work.Normalize()
	d.dlg.Accept()
}
