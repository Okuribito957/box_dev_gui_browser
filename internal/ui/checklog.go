package ui

import (
	"fmt"
	"strings"
	"time"

	"boxbrowser/internal/app"
	"boxbrowser/internal/config"
	"boxbrowser/internal/netx"
)

// 本文件是设置对话框里“连接反馈”（设计文档 §6.10）中不依赖窗口的部分：
// 结果文本的生成，以及点“确定”时是否需要检查、检查哪个连接的判定。

// checkLog 记录一次连接检查的经过，并生成显示在文本框里的文字。
type checkLog struct {
	header  string
	limit   time.Duration // 第 1–5 步的总期限，用于显示“已用 / 期限”
	elapsed time.Duration
	steps   [stageSlots]app.TestStep
	seen    [stageSlots]bool
	result  *app.CheckResult
	stopped bool
	note    string // 没有发起检查时的说明（例如表单校验没通过）；非空时只显示它
}

// stageSlots 是阶段数的上限（app.StageDownloadHost 是最后一个阶段）。
const stageSlots = int(app.StageDownloadHost) + 1

func newCheckLog(header string, limit time.Duration) *checkLog {
	return &checkLog{header: header, limit: limit}
}

// newCheckNote 生成一份只有一句说明的记录（没有发起检查）。
func newCheckNote(note string) *checkLog { return &checkLog{note: note} }

func (l *checkLog) step(s app.TestStep) {
	i := int(s.Stage)
	if i < 0 || i >= stageSlots {
		return
	}
	l.steps[i], l.seen[i] = s, true
}

func (l *checkLog) tick(elapsed time.Duration) { l.elapsed = elapsed }

func (l *checkLog) finish(res app.CheckResult) { l.result = &res }

// stop 标记检查被用户中止：还在进行中的阶段不再显示。
func (l *checkLog) stop() { l.stopped = true }

// text 返回文本框的全部内容（CRLF 换行）。
func (l *checkLog) text() string {
	if l.note != "" {
		return l.note
	}
	var b strings.Builder
	line := func(s string) {
		b.WriteString(s)
		b.WriteString("\r\n")
	}
	line(l.header)

	failed := false // 前面是否已有阶段失败（之后的“跳过”是被它连带的）
	for i := 0; i < stageSlots; i++ {
		if !l.seen[i] {
			continue
		}
		s := l.steps[i]
		name := testStageName(s.Stage)
		if s.Status == app.TestRunning {
			if l.stopped || l.result != nil {
				continue
			}
			if s.Stage <= app.StageRootFolder {
				line(fmt.Sprintf(strCheckRunningTimed, name, int(l.elapsed/time.Second), int(l.limit/time.Second)))
			} else {
				line(fmt.Sprintf(strCheckRunning, name))
			}
			continue
		}

		var status string
		switch s.Status {
		case app.TestOK:
			status = strTestOK
		case app.TestFailed:
			status = strTestFailed
		case app.TestWarning:
			status = strTestWarning
		default:
			status = strTestSkipped
			if !failed {
				switch s.Stage {
				case app.StageProxy:
					status = strTestSkippedDirect
				case app.StageRootFolder:
					status = strTestSkippedRoot
				}
			}
		}
		text := name + ": " + status
		if s.Info != "" {
			text += "  (" + s.Info + ")"
		}
		line(text)
		if s.Err != nil {
			line("    " + explainError(s.Err))
			if s.Status == app.TestWarning {
				line("    " + strTestHostBlocked)
			}
			line("    " + s.Err.Error())
		}
		if s.Status == app.TestFailed {
			failed = true
		}
	}

	switch {
	case l.stopped:
		line(strCheckStopped)
	case l.result == nil:
		// 还在进行中，没有结论
	case !l.result.OK():
		line(fmt.Sprintf(strCheckFailed, explainError(l.result.Err)))
	case l.result.Warnings > 0:
		line(fmt.Sprintf(strCheckWarned, l.result.Warnings))
	default:
		who := l.result.User.Name
		if who == "" {
			who = l.result.User.Login
		}
		line(fmt.Sprintf(strCheckOK, who))
	}
	return b.String()
}

// checkTarget 是一次连接检查的对象：连接配置 + 实际生效的代理。
// 两个 checkTarget 相等，说明针对其中一个的检查结论对另一个同样成立。
type checkTarget struct {
	profile config.Profile
	proxy   netx.ProxyConfig
}

// effectiveProxy 去掉代理配置里当前模式下不起作用的字段，使“是否有改动”的比较只看真正生效的部分
// （非手动模式下，保存着的主机、端口、密码都不起作用）。
func effectiveProxy(c netx.ProxyConfig) netx.ProxyConfig {
	if c.Mode != netx.ProxyManual {
		return netx.ProxyConfig{Mode: c.Mode}
	}
	return c
}

// routeLabel 返回检查所走线路的显示文字：直连 / 代理地址 / 环境变量。
func routeLabel(proxy netx.ProxyConfig) string {
	switch proxy.Mode {
	case netx.ProxyManual:
		return fmt.Sprintf(strStatusProxy, proxy.Label())
	case netx.ProxyEnv:
		return strStatusProxyEnv
	default:
		return strStatusDirect
	}
}

// activeAfterSave 返回点“确定”保存后将成为当前连接的名称；没有任何连接时为空。
//
// 列表里选中的是本次打开对话框后新建的连接时，它成为当前连接（新建之后通常就是要用它）；
// 否则当前连接不变。当前连接已被删除或改名时，改用选中的那个。
func activeAfterSave(s *config.Settings, sel int, selIsNew bool) string {
	selected := ""
	if sel >= 0 && sel < len(s.Profiles) {
		selected = s.Profiles[sel].Name
	}
	switch {
	case selected != "" && selIsNew:
		return selected
	case s.FindProfile(s.ActiveProfile) != nil:
		return s.ActiveProfile
	case selected != "":
		return selected
	case len(s.Profiles) > 0:
		return s.Profiles[0].Name
	default:
		return ""
	}
}

// needsCheck 判断点“确定”时是否要先检查连接。
// prev 是打开对话框时的当前连接（没有则为 nil），target 是保存后的当前连接。
// 满足任意一条就要检查：当前连接是新的或内容有改动；代理有改动；主窗口目前没有连上。
func needsCheck(prev, target *config.Profile, proxyChanged, connected bool) bool {
	if target == nil {
		return false // 没有连接可检查
	}
	if prev == nil || *prev != *target {
		return true
	}
	return proxyChanged || !connected
}
