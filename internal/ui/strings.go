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
	strLoadMoreTip   = "该文件夹条目很多，已暂停自动加载。点击继续加载后面的条目"
	strExitSearch    = "返回文件夹"
	strPathLabel     = "路径:"
	strSearchCue     = "输入即过滤当前文件夹；按 Enter 在 Box 中搜索；输入数字 ID 后按 Enter 直达"
	strSearchBtn     = "搜索"
	strScopeSubtree  = "当前文件夹及子文件夹"
	strScopeAll      = "全部"
	strTypeAll       = "全部类型"
	strTypeFile      = "仅文件"
	strTypeFolder    = "仅文件夹"
	strExtCue        = "扩展名，如 xlsx,csv"
	strWithContent   = "包含文件内容"
	strSearchLagHint = "提示：Box 搜索索引有延迟，刚上传的文件可能几分钟内搜不到，此时请用当前文件夹过滤或 ID 直达。"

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
	strDetailEmpty     = "选择一个项目以查看详细信息"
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
	strValLockedBy     = "已被 %s 锁定"
	strValLockedAt     = "，锁定于 %s"
	strValLockExpires  = "，%s 到期"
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
	strColXferDest    = "保存位置"
	strStateQueued    = "排队中"
	strStateRunning   = "下载中"
	strStateRetrying  = "下载中（第 %d 次尝试）"
	strStateDone      = "已完成"
	strStateFailed    = "失败"
	strStateCanceled  = "已取消"
	strXferFolderSkip = "文件夹的递归下载将在第二阶段提供，本次已跳过 %d 个文件夹（或 Web 链接）。"
	strXferNothing    = "没有可下载的文件。\n\n文件夹的递归下载将在第二阶段提供。"
	strXferPickDir    = "选择下载保存目录"
	strXferStarted    = "已加入 %d 个下载任务，保存到 %s"
	strXferNoneQueued = "没有加入任何下载任务"

	// 同名冲突
	strConflictTitle     = "本地已存在同名文件"
	strConflictMsg       = "保存目录中已存在同名文件，请选择处理方式：\n\n%s"
	strConflictOverwrite = "覆盖"
	strConflictRename    = "自动改名"
	strConflictSkip      = "跳过"
	strConflictApplyAll  = "对本次全部应用（还有 %d 个冲突）"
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
	strStatusCapped          = "已加载 %d 项（还有更多，点“继续加载”）"
	strStatusSearching       = "正在搜索“%s”…"
	strStatusSearchDone      = "搜索“%s”：%d / %d 项"
	strStatusSelected        = "，已选 %d 项"
	strStatusSpace           = "已用 %s / %s"
	strStatusSpaceNoQuota    = "已用 %s"
	strStatusReadOnly        = "只读模式"
	strStatusReadOnlyTip     = "当前版本只包含浏览、搜索和下载功能，无法上传或删除（网络层白名单会拦截一切写请求）"
	strStatusTransfers       = "%d 个传输进行中"
	strStatusTransfersFailed = "%d 个传输失败"
	strStatusLookup          = "正在按 ID %s 查找…"
	strStatusLocated         = "已定位到 %s（ID %s）"
	strStatusLookupMiss      = "没有 ID 为 %s 的文件或文件夹，改为按名称搜索"
	strStatusCopied          = "已复制: %s"
	strStatusErrorPrefix     = "错误: "
	strStatusErrorTip        = "点击查看错误详情"

	// 路径栏
	strCrumbSearch    = "搜索“%s”（范围: %s）"
	strCrumbSeparator = "  ›  "

	// 对话框
	strErrorTitle        = "错误"
	strErrorDetailTitle  = "错误详情"
	strConfirmTitle      = "确认"
	strExitWithTransfers = "还有 %d 个下载任务未完成。\n\n退出将取消这些任务（未完成的 .part 临时文件会被删除）。确定退出吗？"
	strSwitchFailed      = "无法使用连接配置“%s”：\n\n%s"
	strSettingsCorrupt   = "设置文件无法读取，已使用默认设置。\n\n%s\n\n原因: %v\n\n保存设置时原文件会被覆盖。"
	strProxyWarn         = "代理设置有问题，本次先按直连运行：\n\n%s\n\n请到“设置 → 网络”检查。"
	strAboutText         = "Box Browser\n\n图形化浏览 Box 上的文件：层级浏览、详细信息、搜索、下载。\n当前版本为只读版本（里程碑 M2），不包含上传和删除。\n\n设置文件: %s\n日志目录: %s"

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
	strSetJSONHint       = "只保存路径；JSON 文件本身不会被复制或修改。"
	strSetJSONFilter     = "JSON 文件 (*.json)|*.json|所有文件 (*.*)|*.*"
	strSetJSONPick       = "选择技术用户 JSON"
	strSetNewProfileName = "新连接"
	strSetNoProfileHint  = "还没有连接配置：点击左下角的“新建”，\n然后选择技术用户 JSON 并填写 App User ID。"
	strSetProxyMode      = "代理模式:"
	strSetProxyNone      = "不使用代理"
	strSetProxyManual    = "手动设置"
	strSetProxyEnv       = "使用环境变量（HTTPS_PROXY / HTTP_PROXY / NO_PROXY）"
	strSetProxyHost      = "主机 (proxyHost):"
	strSetProxyPort      = "端口 (proxyPort):"
	strSetProxyUser      = "用户名（可选）:"
	strSetProxyPass      = "密码（可选）:"
	strSetProxyPassKeep  = "已保存；留空表示不修改"
	strSetProxyPassHint  = "密码用 Windows DPAPI 加密保存，仅当前 Windows 用户可解密。清空用户名即清除已保存的密码。"
	strSetProxyDomains   = "代理需放行的域名: api.box.com、upload.box.com、dl.boxcloud.com（及 *.boxcloud.com）。\n仅支持无认证或 Basic 认证的代理，不支持 NTLM / Kerberos。"
	strSetTest           = "测试连接"
	strSetTestStop       = "停止测试"
	strSetTestNoProfile  = "请先在“连接”页选中一个连接配置。"
	strSetTestHeader     = "测试连接“%s”，%s"
	strSetCheckHeader    = "保存前检查连接“%s”，%s"
	strSetConcurrency    = "同时下载的任务数:"
	strSetDownloadDir    = "下载保存目录:"
	strSetDownloadHint   = "留空则在第一次下载时询问。"
	strSetInvalid        = "设置有误"
	strSetDupName        = "连接名称“%s”重复，请改用不同的名称。"
	strSetProfileBad     = "连接“%s”: %s"
	strSetProxyBad       = "手动代理需要填写有效的主机和端口（1–65535）。"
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
	strTestHostBlocked   = "该域名可能未被代理放行：浏览不受影响，但对应的上传或下载会失败，需申请放行。"

	// 连接检查的进行状态与结论（设计文档 §6.10）
	strCheckRunningTimed = "%s: 进行中…（%d / %d 秒）"
	strCheckRunning      = "%s: 进行中…"
	strCheckOK           = "结论：连接成功（用户 %s）"
	strCheckWarned       = "结论：连接成功，但有 %d 项警告（见上）"
	strCheckFailed       = "结论：连接失败——%s"
	strCheckStopped      = "已停止。"
	strErrConnectTimeout = "%d 秒内未能连接到 Box（停在“%s”）"

	// 点“确定”时连接检查没通过
	strSaveAnywayTitle = "连接失败"
	strSaveAnywayMsg   = "未能连接到“%s”：\n%s\n\n各阶段的结果见“连接”页下方的文本框。"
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
		if t.Attempt > 1 {
			return fmt.Sprintf(strStateRetrying, t.Attempt)
		}
		return strStateRunning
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

const networkHint = "。请到“设置 → 网络 → 测试连接”排查"

// explainError 把错误翻译成给用户看的一句话摘要（设计文档 §9.1）。
func explainError(err error) string {
	if err == nil {
		return ""
	}

	// 本应用自身的状态和配置问题
	var rootErr *app.RootFolderError
	var timeoutErr *app.ConnectTimeoutError
	switch {
	case errors.Is(err, app.ErrNotConnected):
		return "尚未连接到 Box"
	case errors.As(err, &timeoutErr):
		return fmt.Sprintf(strErrConnectTimeout, int(timeoutErr.Limit/time.Second), testStageName(timeoutErr.Stage))
	case errors.As(err, &rootErr):
		return fmt.Sprintf("连接成功，但无法打开起始文件夹（ID %s）：%s", rootErr.ID, explainError(rootErr.Err))
	case errors.Is(err, app.ErrDownloadDir):
		return "下载保存目录不可用，请换一个目录"
	case errors.Is(err, config.ErrProfileNameEmpty):
		return "连接名称不能为空"
	case errors.Is(err, config.ErrProfileJSONEmpty):
		return "请选择技术用户 JSON 文件"
	case errors.Is(err, config.ErrProfileUserIDEmpty):
		return "身份类型为 App User 时必须填写用户 ID"
	case errors.Is(err, config.ErrProfileIDNotNumber):
		return "用户 ID 和起始文件夹 ID 必须是纯数字"
	case errors.Is(err, netx.ErrProxyConfig):
		return "代理主机或端口无效"
	}

	// 认证
	var tokenErr *boxauth.TokenError
	switch {
	case errors.Is(err, boxauth.ErrConfigRead):
		return "无法读取技术用户 JSON，请检查文件路径"
	case errors.Is(err, boxauth.ErrConfigFormat):
		return "技术用户 JSON 格式不正确或缺少必要字段"
	case errors.Is(err, boxauth.ErrKeyDecrypt):
		return "无法解密私钥：JSON 中的口令与私钥不匹配"
	case errors.Is(err, boxauth.ErrSubject):
		return "身份设置无效：缺少用户 ID，或 JSON 中没有 enterpriseID"
	case errors.As(err, &tokenErr):
		return fmt.Sprintf("获取访问令牌失败，JSON 或用户 ID 可能无效（Box: %s %s）", tokenErr.Code, tokenErr.Description)
	}

	// 传输
	var localErr *transfer.LocalError
	switch {
	case errors.Is(err, transfer.ErrChecksum):
		return "下载内容的 SHA-1 与 Box 记录不一致，文件已丢弃"
	case errors.Is(err, transfer.ErrSizeMismatch):
		return "下载不完整（连接被提前断开）"
	case errors.As(err, &localErr):
		return "写入本地文件失败: " + localErr.Err.Error()
	case errors.Is(err, boxapi.ErrNotReady):
		return "文件内容尚未就绪，请稍后再试"
	}

	// Box API
	var apiErr *boxapi.APIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Status == 401:
			return "身份验证失败（HTTP 401）"
		case apiErr.Status == 403:
			return "当前身份无权限执行此操作"
		case apiErr.Status == 404:
			return "项目已不存在"
		case apiErr.Status == 412:
			return "内容已变化，请刷新后重试"
		case apiErr.Status == 429:
			return "请求过于频繁，Box 暂时限制了访问，请稍后再试"
		case apiErr.Status >= 500:
			return fmt.Sprintf("Box 服务暂时不可用（HTTP %d），请稍后再试", apiErr.Status)
		default:
			return fmt.Sprintf("Box 返回错误（HTTP %d %s）: %s", apiErr.Status, apiErr.Code, apiErr.Message)
		}
	}

	// 网络
	switch netx.Classify(err) {
	case netx.KindCanceled:
		return "操作已取消"
	case netx.KindBlocked:
		return "请求被应用内置的白名单拦截（不在设计允许的范围内）"
	case netx.KindProxyUnreachable:
		return "无法连接代理服务器" + networkHint
	case netx.KindProxyAuth:
		return "代理要求身份认证（407）：请填写代理用户名和密码" + networkHint
	case netx.KindCert:
		return "服务器证书不受信任：如果公司代理做 SSL 解密，需要把它的根证书安装到 Windows" + networkHint
	case netx.KindDNS:
		return "域名解析失败：请检查网络或代理设置" + networkHint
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
