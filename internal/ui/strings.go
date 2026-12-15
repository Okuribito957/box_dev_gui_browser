package ui

// 界面文案集中在本文件（设计文档 §14.2 第 1 项：界面语言为中文）。
// 其他层只返回带类型的错误和状态，由这里翻译成给用户看的文字。

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/boxauth"
	"boxbrowser/internal/config"
	"boxbrowser/internal/netx"
	"boxbrowser/internal/transfer"
)

const (
	appTitle = "Box Browser"

	strRootName = "所有文件"

	// 工具栏
	strConnLabel     = "连接:"
	strRefresh       = "刷新"
	strUp            = "上级"
	strDownload      = "下载"
	strSettings      = "设置"
	strNoProfile     = "（未配置）"
	strRefreshTip    = "重新加载当前文件夹 (F5)"
	strUpTip         = "回到上级文件夹 (Backspace)"
	strDownloadTip   = "下载选中的文件"
	strLoadMore      = "继续加载"
	strLoadMoreTip   = "条目数超过自动加载上限，已暂停加载。单击以加载剩余条目"
	strExitSearch    = "返回文件夹"
	strPathLabel     = "路径:"
	strSearchCue     = "过滤当前文件夹；Enter: 在 Box 中搜索；数字 ID + Enter: 按 ID 定位"
	strSearchBtn     = "搜索"
	strScopeSubtree  = "当前文件夹及子文件夹"
	strScopeAll      = "全部"
	strTypeAll       = "全部类型"
	strTypeFile      = "仅文件"
	strTypeFolder    = "仅文件夹"
	strExtCue        = "扩展名，如 xlsx,csv"
	strWithContent   = "包含文件内容"
	strSearchLagHint = "注: Box 搜索索引存在延迟，新上传的文件可能数分钟内无法检索。可使用当前文件夹过滤或按 ID 定位。"

	// 菜单
	strMenuFile       = "文件(&F)"
	strMenuView       = "查看(&V)"
	strMenuHelp       = "帮助(&H)"
	strMenuDownload   = "下载(&D)"
	strMenuDownloadTo = "下载到(&T)…"
	strMenuSettings   = "设置(&S)…"
	strMenuExit       = "退出(&X)"
	strMenuRefresh    = "刷新(&R)"
	strMenuUp         = "上级文件夹(&U)"
	strMenuFocusFind  = "搜索 / 过滤(&F)"
	strMenuShowDetail = "详细信息面板(&D)"
	strMenuShowXfer   = "传输面板(&T)"
	strMenuShowID     = "显示 ID 列(&I)"
	strMenuOpenLogs   = "打开日志文件夹(&L)"
	strMenuAbout      = "关于(&A)"

	// 右键菜单
	strCtxOpen     = "打开"
	strCtxLocate   = "定位到所在文件夹"
	strCtxCopyName = "复制名称"
	strCtxCopyID   = "复制 ID"
	strCtxCopyPath = "复制路径"
	strCtxCopyVal  = "复制值"

	// 列表列
	strColName     = "名称"
	strColType     = "类型"
	strColSize     = "大小"
	strColModified = "修改时间"
	strColID       = "ID"
	strColLocation = "所在路径"

	strTypeFolderName  = "文件夹"
	strTypeWebLinkName = "Web 链接"
	strTypeFileName    = "文件"

	// 树
	strTreeLoading = "加载中…"
	strTreeFailed  = "加载失败（展开以重试）"

	// 详情
	strDetailTitle     = "详细信息"
	strDetailEmpty     = "未选择项目"
	strDetailMulti     = "已选择 %d 个项目，共 %s"
	strDetailLoading   = "…"
	strColProp         = "属性"
	strColValue        = "值"
	strCopyID          = "复制 ID"
	strCopyPath        = "复制路径"
	strCopyAll         = "复制全部"
	strGrpBasic        = "基本"
	strGrpLocation     = "位置"
	strGrpTime         = "时间"
	strGrpPeople       = "人员"
	strGrpVersion      = "校验 / 版本"
	strGrpStatus       = "状态"
	strPropName        = "名称"
	strPropID          = "ID"
	strPropType        = "类型"
	strPropExt         = "扩展名"
	strPropSize        = "大小"
	strPropDesc        = "描述"
	strPropURL         = "链接地址"
	strPropPath        = "完整路径"
	strPropParent      = "父文件夹 ID"
	strPropCreated     = "创建时间"
	strPropModified    = "修改时间"
	strPropCCreated    = "内容创建时间"
	strPropCModified   = "内容修改时间"
	strPropCreatedBy   = "创建者"
	strPropModifiedBy  = "修改者"
	strPropOwnedBy     = "所有者"
	strPropSHA1        = "SHA-1"
	strPropVersion     = "版本号"
	strPropETag        = "ETag"
	strPropLock        = "锁定"
	strPropShared      = "共享链接"
	strPropSharedAcc   = "共享访问级别"
	strPropSharedExp   = "共享失效时间"
	strValNone         = "无"
	strValNotLocked    = "未锁定"
	strValNeverExpire  = "不失效"
	strValLockedBy     = "由 %s 锁定"
	strValLockedAt     = "，锁定时间 %s"
	strValLockExpires  = "，到期时间 %s"
	strValNoDownload   = "，禁止下载"
	strValPwdProtected = "（有密码保护）"
	strBytes           = "%s 字节"

	// 传输面板
	strXferTitle      = "传输"
	strXferCancel     = "取消所选"
	strXferCancelAll  = "全部取消"
	strXferClear      = "清除已结束"
	strXferOpenDir    = "打开所在文件夹"
	strXferHide       = "隐藏"
	strColXferName    = "名称"
	strColXferState   = "状态"
	strColXferPct     = "进度"
	strColXferSize    = "大小"
	strColXferSpeed   = "速度"
	strColXferDest    = "目标位置"
	strStateQueued    = "排队中"
	strStateRunning   = "下载中"
	strStateRetrying  = "下载中（第 %d 次尝试）"
	strStateUploading = "上传中"
	strStateReupload  = "上传中（第 %d 次尝试）"
	strStateDone      = "已完成"
	strStateFailed    = "失败"
	strStateCanceled  = "已取消"
	strXferFolderSkip = "当前版本不支持文件夹递归下载，已跳过 %d 个文件夹或 Web 链接。"
	strXferNothing    = "所选项目中无可下载的文件。\n\n当前版本不支持文件夹递归下载。"
	strXferPickDir    = "选择下载保存目录"
	strXferStarted    = "已添加 %d 个下载任务，目标目录: %s"
	strXferNoneQueued = "未添加下载任务"

	// 同名冲突
	strConflictTitle     = "本地已存在同名文件"
	strConflictMsg       = "目标目录中已存在同名文件:\n\n%s"
	strConflictOverwrite = "覆盖"
	strConflictRename    = "自动改名"
	strConflictSkip      = "跳过"
	strConflictApplyAll  = "应用于本次全部冲突（剩余 %d 个）"
	strConflictCancel    = "取消下载"

	// 状态栏
	strStatusConnecting      = "正在连接 %s …"
	strStatusConnected       = "已连接: %s"
	strStatusDisconnected    = "未连接"
	strStatusConnFailed      = "连接失败"
	strStatusDirect          = "直连"
	strStatusProxy           = "代理 %s"
	strStatusProxyEnv        = "代理（环境变量）"
	strStatusItems           = "%d 项"
	strStatusItemsOf         = "%d / %d 项"
	strStatusLoading         = "已加载 %d 项，加载中…"
	strStatusCapped          = "已加载 %d 项（未完全加载）"
	strStatusSearching       = "正在搜索“%s”…"
	strStatusSearchDone      = "搜索“%s”：%d / %d 项"
	strStatusSelected        = "，已选 %d 项"
	strStatusSpace           = "已用 %s / %s"
	strStatusSpaceNoQuota    = "已用 %s"
	strStatusTransfers       = "%d 个传输进行中"
	strStatusTransfersFailed = "%d 个传输失败"
	strStatusLookup          = "正在按 ID %s 查找…"
	strStatusLocated         = "已定位到 %s（ID %s）"
	strStatusLookupMiss      = "未找到 ID 为 %s 的项目，已转为按名称搜索"
	strStatusCopied          = "已复制: %s"
	strStatusErrorPrefix     = "错误: "
	strStatusErrorTip        = "单击查看错误详情"

	// 路径栏
	strCrumbSearch    = "搜索“%s”（范围: %s）"
	strCrumbSeparator = "  ›  "

	// 对话框
	strErrorTitle        = "错误"
	strErrorDetailTitle  = "错误详情"
	strConfirmTitle      = "确认"
	strExitWithTransfers = "%d 个下载任务未完成。\n\n退出将取消这些任务并删除未完成的 .part 临时文件。是否退出？"

	// 写操作开关（设计文档 §6.6）
	strWriteOn           = "开启写操作"
	strWriteOff          = "关闭写操作"
	strWriteSwitchTip    = "写操作开关: 开启后允许上传和删除，每次操作均需确认；超过设定时间无写操作时自动关闭"
	strMenuWriteSwitch   = "允许上传和删除(&W)"
	strWriteEnableTitle  = "开启写操作"
	strWriteEnableMsg    = "将切换到读写模式。\n\n当前连接: %s\n\n%s\n\n是否继续？"
	strWriteEnableAuto   = "无写操作 %d 分钟后自动关闭。"
	strWriteEnableNoAuto = "自动关闭已禁用（自动关闭时间设置为 0）。切换连接或退出程序时关闭。"
	strModeReadOnly      = "只读模式"
	strModeReadOnlyBusy  = "只读模式（%d 个已确认的任务进行中）"
	strModeRW            = "读写模式"
	strModeRWCountdown   = "读写模式（%s 后自动关闭）"
	strModeRWBusy        = "读写模式（%d 个任务进行中，暂停计时）"
	strModeTipReadOnly   = "只读模式: 上传和删除不可用。通过工具栏中的“开启写操作”切换到读写模式。"
	strModeTipRW         = "读写模式: 上传和删除可用，每次操作均需确认。"
	strWriteBusyTitle    = "写任务未完成"
	strWriteBusyMsg      = "%d 个已确认的上传 / 删除任务未完成。\n\n%s前需选择处理方式:\n\n  • 等待任务完成: 保持当前状态，任务结束后再执行；\n  • 取消任务并继续: 中止未完成的任务（已完成的操作不会撤销）。"
	strWriteBusyWait     = "等待任务完成"
	strWriteBusyCancel   = "取消任务并继续"
	strActionSwitch      = "切换连接"
	strActionSettings    = "打开设置（保存后可能重新连接）"
	strActionExit        = "退出程序"

	// 上传（设计文档 §6.7）
	strUpload          = "上传"
	strUploadTip       = "将本地文件上传到当前文件夹（需开启写操作）"
	strMenuUpload      = "上传(&U)…"
	strUploadPick      = "选择要上传的文件"
	strUploadFilter    = "所有文件 (*.*)|*.*"
	strUploadTooMany   = "无法读取所选文件列表。所选文件过多时需分批选择。\n\n%v"
	strUploadChecking  = "正在检查 %d 个待上传的文件…"
	strUploadTitle     = "确认上传"
	strUploadConn      = "连接:"
	strUploadTarget    = "目标:"
	strUploadTargetFmt = "%s    (ID %s)"
	strUploadHint      = "未勾选的文件将跳过。同名文件将作为新版本上传。"
	strUploadConfirm   = "上传"
	strUploadCancel    = "取消"
	strUploadColName   = "名称"
	strUploadColSize   = "大小"
	strUploadColNote   = "说明"
	strUploadNoteNew   = "新文件"
	strUploadNoteVer   = "! 已存在同名文件 → 上传为新版本"
	strUploadNoteVerNo = "已存在同名文件 → 跳过"
	strUploadNoteSkip  = "跳过"
	strUploadNoteErr   = "无法上传: %s"
	strUploadSumNone   = "无待上传的文件"
	strUploadSum       = "将上传 %d 个文件，共 %s"
	strUploadSumVer    = "其中 %d 个作为新版本"
	strUploadSumSkip   = "跳过 %d 个"
	strUploadSumErr    = "%d 个无法上传"
	strUploadStarted   = "已添加 %d 个上传任务，目标: %s"
	strUploadNone      = "未添加上传任务"

	// 删除（设计文档 §6.8）
	strDelete            = "删除"
	strDeleteTip         = "将所选文件或文件夹移入 Box 回收站 (Delete)（需开启写操作）"
	strMenuDelete        = "删除(&E)"
	strDeleteTitle       = "确认删除"
	strDeleteIntro       = "将删除以下项目:"
	strDeleteConfirm     = "删除"
	strDeleteCancel      = "取消"
	strDeleteType        = "类型"
	strDeleteName        = "名称"
	strDeletePath        = "路径"
	strDeleteID          = "ID"
	strDeleteSize        = "大小"
	strDeleteContent     = "内容"
	strDeleteLocation    = "位置:"
	strDeleteColInfo     = "大小 / 内容"
	strDeleteChildren    = "%d 个直接子项，将递归删除其全部内容"
	strDeleteEmptyFolder = "空文件夹"
	strDeleteChildrenUnk = "子项数量未知，将递归删除其全部内容"
	strDeleteTotal       = "共 %d 个项目"
	strDeleteTotalMixed  = "共 %d 个项目（%d 个文件夹、%d 个文件）；文件夹将连同其全部内容一起删除"
	strDeleteTypeName    = "输入文件夹名称以确认:"
	strDeleteTypeCount   = "输入项目数量（%d）以确认:"
	strDeleteNothing     = "所选项目中无可删除的项目。\n\n仅支持删除文件和文件夹，不支持删除 Web 链接。"
	strDeleteSkipped     = "已跳过 %d 个不可删除的项目（Web 链接）。"
	strDeleteChecking    = "正在准备删除 %d 个项目…"
	strDeleteProgress    = "正在删除 %d / %d …"
	strDeleteDone        = "已删除 %d 个项目"
	strDeleteResultTitle = "删除结果"
	strDeleteResultHead  = "成功 %d 项，失败 %d 项，取消 %d 项。"
	strDeleteResultFail  = "失败:"
	strDeleteResultStop  = "已取消（未执行）:"
	strDeleteResultOK    = "已移入回收站:"
	strDeletePartial     = "删除完成: 成功 %d 项，失败 %d 项，取消 %d 项（单击查看详情）"
	strSwitchFailed      = "连接配置“%s”不可用:\n\n%s"
	strSettingsCorrupt   = "设置文件读取失败，已应用默认设置。\n\n%s\n\n原因: %v\n\n保存设置时将覆盖原文件。"
	strProxyWarn         = "代理设置错误:\n\n%s\n\n相关配置位于“设置 → 网络”。"
	strAboutText         = "Box Browser\n\nBox 文件浏览工具。\n\n设置文件: %s\n日志目录: %s\n\n版本: 0.1.1\nGitHub: "

	// 设置对话框
	strSetTitle          = "设置"
	strSetTabProfiles    = "连接"
	strSetTabNetwork     = "网络"
	strSetTabTransfer    = "传输"
	strSetOK             = "确定"
	strSetCancel         = "取消"
	strSetNew            = "新建"
	strSetDelete         = "删除"
	strSetProfileName    = "名称:"
	strSetJSONPath       = "技术用户 JSON:"
	strSetBrowse         = "浏览…"
	strSetSubject        = "身份类型:"
	strSetSubjectUser    = "App User"
	strSetSubjectEnt     = "服务账号"
	strSetUserID         = "用户 ID:"
	strSetRootID         = "起始文件夹 ID:"
	strSetRootHint       = "0 表示根目录（所有文件）"
	strSetJSONHint       = "仅保存文件路径，不复制或修改 JSON 文件。"
	strSetJSONFilter     = "JSON 文件 (*.json)|*.json|所有文件 (*.*)|*.*"
	strSetJSONPick       = "选择技术用户 JSON"
	strSetNewProfileName = "新连接"
	strSetNoProfileHint  = "未配置连接。单击左下角的“新建”，\n然后指定技术用户 JSON 和 App User ID。"
	strSetProxyMode      = "代理模式:"
	strSetProxyNone      = "不使用代理"
	strSetProxyManual    = "手动设置"
	strSetProxyEnv       = "使用环境变量（HTTPS_PROXY / HTTP_PROXY / NO_PROXY）"
	strSetProxyHost      = "主机 (proxyHost):"
	strSetProxyPort      = "端口 (proxyPort):"
	strSetProxyUser      = "用户名（可选）:"
	strSetProxyPass      = "密码（可选）:"
	strSetProxyPassKeep  = "已保存；留空则保持不变"
	strSetProxyPassHint  = "密码以 Windows DPAPI 加密存储，仅当前 Windows 用户可解密。清空用户名将同时清除已保存的密码。"
	strSetProxyDomains   = "代理需允许访问的域名: api.box.com、upload.box.com、dl.boxcloud.com（及 *.boxcloud.com）。\n仅支持无认证或 Basic 认证的代理，不支持 NTLM / Kerberos。"
	strSetTest           = "测试连接"
	strSetTestStop       = "停止测试"
	strSetTestNoProfile  = "未选择连接配置。在“连接”页中选择一个连接配置。"
	strSetTestHeader     = "测试连接“%s”，%s"
	strSetCheckHeader    = "保存前检查连接“%s”，%s"
	strSetConcurrency    = "同时传输的任务数:"
	strSetDownloadDir    = "下载保存目录:"
	strSetDownloadHint   = "留空时，首次下载时选择目录。"
	strSetAutoOff        = "写操作开关自动关闭（分钟）:"
	strSetAutoOffHint    = "开启写操作后，超过此时间无上传或删除操作时自动切换回只读模式；有任务执行时暂停计时。0 表示不自动关闭。"
	strSetInvalid        = "设置有误"
	strSetDupName        = "连接名称“%s”重复。"
	strSetProfileBad     = "连接“%s”: %s"
	strSetProxyBad       = "手动代理需指定有效的主机和端口（1–65535）。"
	strSetProtectFail    = "无法加密保存代理密码: %v"

	strTestStageProxy    = "1. 连接代理 (TCP)"
	strTestStageTLS      = "2. 与 api.box.com 建立 TLS"
	strTestStageToken    = "3. 获取访问令牌"
	strTestStageUser     = "4. 读取用户信息 (GET /users/me)"
	strTestStageRoot     = "5. 访问起始文件夹"
	strTestStageUpload   = "6. 探测 upload.box.com（上传用）"
	strTestStageDownload = "7. 探测 dl.boxcloud.com（下载用）"
	strTestOK            = "成功"
	strTestFailed        = "失败"
	strTestWarning       = "警告"
	strTestSkipped       = "跳过"
	strTestSkippedDirect = "跳过（直连，不经过代理）"
	strTestSkippedRoot   = "跳过（起始文件夹是根目录）"
	strTestHostBlocked   = "该域名可能未被代理允许访问。浏览不受影响，相应的上传或下载将失败。"

	// 连接检查的进行状态与结论（设计文档 §6.10）
	strCheckRunningTimed = "%s: 进行中…（%d / %d 秒）"
	strCheckRunning      = "%s: 进行中…"
	strCheckOK           = "结论：连接成功（用户 %s）"
	strCheckWarned       = "结论：连接成功，%d 项警告（见上）"
	strCheckFailed       = "结论：连接失败——%s"
	strCheckStopped      = "已停止。"
	strErrConnectTimeout = "连接 Box 超时（%d 秒），中止于“%s”"

	// 点“确定”时连接检查没通过
	strSaveAnywayTitle = "连接失败"
	strSaveAnywayMsg   = "无法连接到“%s”:\n%s\n\n各阶段结果见“连接”页下方的文本框。"
	strSaveAnywayBack  = "返回修改"
	strSaveAnywaySave  = "仍然保存"
)

// kindName 返回条目类型的显示名（文件的类型名由系统按扩展名给出，见 shell.go）。
func kindName(k boxapi.Kind) string {
	switch k {
	case boxapi.KindFolder:
		return strTypeFolderName
	case boxapi.KindWebLink:
		return strTypeWebLinkName
	default:
		return strTypeFileName
	}
}

func transferStateText(t transfer.Task) string {
	switch t.State {
	case transfer.StateQueued:
		return strStateQueued
	case transfer.StateRunning:
		running, retrying := strStateRunning, strStateRetrying
		if t.Kind == transfer.KindUpload {
			running, retrying = strStateUploading, strStateReupload
		}
		if t.Attempt > 1 {
			return fmt.Sprintf(retrying, t.Attempt)
		}
		return running
	case transfer.StateDone:
		return strStateDone
	case transfer.StateFailed:
		if t.Err != nil {
			return strStateFailed + ": " + explainError(t.Err)
		}
		return strStateFailed
	default:
		return strStateCanceled
	}
}

func testStageName(s app.TestStage) string {
	switch s {
	case app.StageProxy:
		return strTestStageProxy
	case app.StageTLS:
		return strTestStageTLS
	case app.StageToken:
		return strTestStageToken
	case app.StageUser:
		return strTestStageUser
	case app.StageRootFolder:
		return strTestStageRoot
	case app.StageUploadHost:
		return strTestStageUpload
	default:
		return strTestStageDownload
	}
}

const networkHint = "。可通过“设置 → 网络 → 测试连接”诊断"

// explainError 把错误翻译成给用户看的一句话摘要（设计文档 §9.1）。
func explainError(err error) string {
	if err == nil {
		return ""
	}

	// 本应用自身的状态和配置问题
	var rootErr *app.RootFolderError
	var timeoutErr *app.ConnectTimeoutError
	var locErr *locateError
	switch {
	case errors.Is(err, app.ErrNotConnected):
		return "未连接到 Box"
	case errors.As(err, new(*app.MarksSaveError)):
		return fmt.Sprintf(strMarksSaveFailed, marksErrText(err))
	case errors.As(err, &locErr):
		return locErr.text()
	case errors.Is(err, app.ErrMarksReadOnly):
		return strMarksReadOnly
	case errors.Is(err, app.ErrMarksUnavailable):
		return strMarksUnavailable
	case errors.As(err, &timeoutErr):
		return fmt.Sprintf(strErrConnectTimeout, int(timeoutErr.Limit/time.Second), testStageName(timeoutErr.Stage))
	case errors.As(err, &rootErr):
		return fmt.Sprintf("已连接，但无法访问起始文件夹（ID %s）: %s", rootErr.ID, explainError(rootErr.Err))
	case errors.Is(err, app.ErrDownloadDir):
		return "下载保存目录不可用"
	case errors.Is(err, app.ErrWriteDisabled):
		return "写操作开关已关闭（只读模式）。通过工具栏中的“开启写操作”切换到读写模式"
	case errors.Is(err, app.ErrNotDeletable):
		return "所选项目包含不可删除的项目（Web 链接、根文件夹或起始文件夹）"
	case errors.Is(err, app.ErrDuplicateUploadName):
		return "所选文件中存在重名文件"
	case errors.Is(err, config.ErrProfileNameEmpty):
		return "连接名称不能为空"
	case errors.Is(err, config.ErrProfileJSONEmpty):
		return "未指定技术用户 JSON 文件"
	case errors.Is(err, config.ErrProfileUserIDEmpty):
		return "身份类型为 App User 时，用户 ID 为必填项"
	case errors.Is(err, config.ErrProfileIDNotNumber):
		return "用户 ID 和起始文件夹 ID 只能包含数字"
	case errors.Is(err, netx.ErrProxyConfig):
		return "代理主机或端口无效"
	}

	// 认证
	var tokenErr *boxauth.TokenError
	switch {
	case errors.Is(err, boxauth.ErrConfigRead):
		return "无法读取技术用户 JSON 文件: 路径无效或无访问权限"
	case errors.Is(err, boxauth.ErrConfigFormat):
		return "技术用户 JSON 格式无效或缺少必需字段"
	case errors.Is(err, boxauth.ErrKeyDecrypt):
		return "无法解密私钥：JSON 中的口令与私钥不匹配"
	case errors.Is(err, boxauth.ErrSubject):
		return "身份设置无效: 缺少用户 ID，或 JSON 中缺少 enterpriseID"
	case errors.As(err, &tokenErr):
		return fmt.Sprintf("获取访问令牌失败: JSON 或用户 ID 可能无效（Box: %s %s）", tokenErr.Code, tokenErr.Description)
	}

	// 传输
	var localErr *transfer.LocalError
	switch {
	case errors.Is(err, transfer.ErrChecksum):
		return "SHA-1 校验失败: 下载内容与 Box 记录不一致，文件已丢弃"
	case errors.Is(err, transfer.ErrSizeMismatch):
		return "下载不完整: 连接提前断开"
	case errors.Is(err, transfer.ErrNotRegularFile):
		return "不是普通文件（不支持上传文件夹等）"
	case errors.As(err, &localErr):
		return "读写本地文件失败: " + localErr.Err.Error()
	case errors.Is(err, boxapi.ErrNotReady):
		return "文件内容尚未就绪，稍后重试"
	case errors.Is(err, boxapi.ErrUploadSource):
		return "上传重试失败: 无法重新读取本地文件"
	}

	// Box API
	var apiErr *boxapi.APIError
	if errors.As(err, &apiErr) {
		// 上传相关的几种拒绝原因按 Box 的 code 区分
		switch apiErr.Code {
		case "item_name_in_use":
			return "目标文件夹中已存在同名项目"
		case "file_size_limit_exceeded":
			return "文件大小超出账户的单文件上限"
		case "storage_limit_exceeded":
			return "Box 存储空间不足"
		case "item_name_invalid":
			return "文件名不符合 Box 命名规则"
		case "item_name_too_long":
			return "文件名过长"
		case "bad_digest":
			return "校验值不一致: 上传内容在传输中损坏，Box 已拒绝"
		}
		switch {
		case apiErr.Status == 401:
			return "身份验证失败（HTTP 401）"
		case apiErr.Status == 403:
			return "无权限执行此操作（HTTP 403）"
		case apiErr.Status == 404:
			return "项目不存在（HTTP 404）"
		case apiErr.Status == 412:
			return "内容已变更（HTTP 412），刷新后重试"
		case apiErr.Status == 429:
			return "请求频率超出 Box 限制（HTTP 429），稍后重试"
		case apiErr.Status >= 500:
			return fmt.Sprintf("Box 服务暂时不可用（HTTP %d）", apiErr.Status)
		default:
			return fmt.Sprintf("Box 返回错误（HTTP %d %s）: %s", apiErr.Status, apiErr.Code, apiErr.Message)
		}
	}

	// 网络
	switch netx.Classify(err) {
	case netx.KindCanceled:
		return "操作已取消"
	case netx.KindBlocked:
		return "请求被内置白名单拦截（目标不在允许范围内）"
	case netx.KindProxyUnreachable:
		return "无法连接代理服务器" + networkHint
	case netx.KindProxyAuth:
		return "代理需要身份验证（HTTP 407）: 未配置代理用户名和密码，或凭据无效" + networkHint
	case netx.KindCert:
		return "服务器证书不受信任: 代理执行 SSL 解密时，需将其根证书安装到 Windows 证书存储" + networkHint
	case netx.KindDNS:
		return "域名解析失败" + networkHint
	case netx.KindTimeout:
		return "请求超时" + networkHint
	case netx.KindConnect:
		return "网络连接失败" + networkHint
	}
	return err.Error()
}

// errorDetail 返回用于“错误详情”对话框的完整信息：摘要 + HTTP 状态、Box 的 code / message / request_id + 原始错误。
func errorDetail(err error) string {
	if err == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(explainError(err))
	b.WriteString("\r\n")
	var apiErr *boxapi.APIError
	if errors.As(err, &apiErr) {
		fmt.Fprintf(&b, "\r\nHTTP 状态: %d", apiErr.Status)
		if apiErr.Code != "" {
			fmt.Fprintf(&b, "\r\nBox code: %s", apiErr.Code)
		}
		if apiErr.Message != "" {
			fmt.Fprintf(&b, "\r\nBox message: %s", apiErr.Message)
		}
		if apiErr.RequestID != "" {
			fmt.Fprintf(&b, "\r\nrequest_id: %s", apiErr.RequestID)
		}
		b.WriteString("\r\n")
	}
	var tokenErr *boxauth.TokenError
	if errors.As(err, &tokenErr) {
		fmt.Fprintf(&b, "\r\nHTTP 状态: %d\r\nerror: %s\r\nerror_description: %s\r\n", tokenErr.Status, tokenErr.Code, tokenErr.Description)
	}
	fmt.Fprintf(&b, "\r\n原始错误:\r\n%s", err.Error())
	return b.String()
}

// ---- 本地标记：备注（二期设计 §4）----
//
// 文案遵循二期设计 §6.4 的规范：用名词或“动词 + 对象”，只陈述对象和结果，
// 不写操作指引，不用第二人称和语气词。
const (
	strColNote      = "备注"
	strMenuEditNote = "编辑备注(&N)…"
	strCtxEditNote  = "编辑备注…"
	strMenuShowNote = "显示备注列(&N)"

	strGrpLocal  = "本地标记"
	strPropNote  = "备注"
	strPropFavAt = "收藏时间"

	strNoteTitle     = "编辑备注"
	strNoteType      = "类型"
	strNoteName      = "名称"
	strNotePath      = "路径"
	strNoteID        = "ID"
	strNoteLabel     = "备注:"
	strNoteCounter   = "%d / %d"
	strNoteHint      = "备注保存在本地，不上传到 Box。"
	strNoteSave      = "保存"
	strNoteClear     = "清除备注"
	strNoteCancel    = "取消"
	strNoteSelected  = "已选择 %d 项（%s）"
	strNoteMore      = "…"
	strNoteSame      = "%d 项将设为相同备注。"
	strNoteOverwrite = "%d 项将设为相同备注，其中 %d 项的现有备注将被覆盖。"
	strKindNFolder   = "文件夹 %d"
	strKindNFile     = "文件 %d"
	strKindNWebLink  = "Web 链接 %d"

	strNoteSaved   = "备注已保存"
	strNoteCleared = "已清除 %d 项备注"

	strMarksSaveFailed  = "标记保存失败: %s"
	strMarksExitFailed  = "标记保存失败: %s。未保存的改动将丢失。"
	strMarksReadOnly    = "标记文件版本高于当前程序，标记为只读"
	strMarksUnavailable = "标记不可用"
	strMarksCorruptBak  = "标记文件已损坏，已改名为 %s。已从备份恢复 %d 项。"
	strMarksCorruptNone = "标记文件已损坏，已改名为 %s。无可用备份，标记为空。"
	strMarksCorruptKept = "标记文件已损坏，改名失败，标记为只读。\n\n%s\n\n%v"
	strMarksReadFailed  = "标记文件读取失败，标记为只读。\n\n%s\n\n%v"
)

// ---- 本地标记：收藏（二期设计 §5）----
const (
	strFavStar       = "★"
	strColFav        = "★"
	strMenuFavorites = "收藏夹(&A)"
	strMenuViewFavs  = "查看收藏夹(&V)…"
	strMenuFavCur    = "收藏当前文件夹(&C)"
	strMenuUnfavCur  = "取消收藏当前文件夹(&C)"
	strMenuFavAdd    = "添加到收藏(&A)"
	strMenuFavRemove = "取消收藏(&A)"
	strMenuShowFav   = "显示收藏列(&A)"
	strFavAdd        = "添加到收藏" // 右键菜单、对话框按钮
	strFavRemove     = "取消收藏"

	// “查看收藏夹”对话框
	strFavTitle         = "查看收藏夹 — %s"
	strFavShow          = "显示:"
	strFavShowFav       = "收藏"
	strFavShowNote      = "备注"
	strFavShowAll       = "全部"
	strFavFilter        = "过滤:"
	strFavColState      = "状态" // 其余列头与主窗口列表相同（strColName 等）
	strFavMissing       = "不存在"
	strFavSummary       = "显示 %d 项，共 %d 项（收藏 %d，备注 %d）。名称和路径为本地记录，可能与 Box 不一致。"
	strFavLocate        = "定位"
	strFavRemoveMarks   = "删除标记"
	strFavClose         = "关闭"
	strFavRemoveConfirm = "删除 %d 项标记（其中 %d 项含备注）？"

	// 状态栏
	strFavAdded       = "已收藏 %d 项"
	strFavRemoved     = "已取消收藏 %d 项"
	strMarksRemoved   = "已删除 %d 项标记"
	strFavLocating    = "定位中: %s"
	strLocateNotFound = "项目不存在或已删除（ID %s）"
	strLocateDenied   = "无访问权限（ID %s）"
)
