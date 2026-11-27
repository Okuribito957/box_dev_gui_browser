package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"boxbrowser/internal/app"
	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/netx"
)

// lines 把文本框内容拆成行（去掉末尾的空行）。
func lines(text string) []string {
	return strings.Split(strings.TrimSuffix(text, "\r\n"), "\r\n")
}

func TestCheckLogWhileRunning(t *testing.T) {
	l := newCheckLog("测试连接“qas”，直连", 30*time.Second)
	l.step(app.TestStep{Stage: app.StageProxy, Status: app.TestRunning})
	l.step(app.TestStep{Stage: app.StageProxy, Status: app.TestSkipped})
	l.step(app.TestStep{Stage: app.StageTLS, Status: app.TestRunning})
	l.step(app.TestStep{Stage: app.StageTLS, Status: app.TestOK, Info: "HTTP 401"})
	l.step(app.TestStep{Stage: app.StageToken, Status: app.TestRunning})
	l.tick(8 * time.Second)

	got := lines(l.text())
	want := []string{
		"测试连接“qas”，直连",
		"1. 连接代理 (TCP): 跳过（直连，不经过代理）",
		"2. 与 api.box.com 建立 TLS: 成功  (HTTP 401)",
		"3. 获取访问令牌: 进行中…（8 / 30 秒）",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("进行中的文本不对:\n%s", strings.Join(got, "\n"))
	}

	// 阶段结束后，“进行中”那一行换成它的结果
	l.step(app.TestStep{Stage: app.StageToken, Status: app.TestOK})
	got = lines(l.text())
	if got[3] != "3. 获取访问令牌: 成功" {
		t.Errorf("阶段结束后应显示结果: %q", got[3])
	}
}

func TestCheckLogSuccessAndWarnings(t *testing.T) {
	l := newCheckLog("h", 30*time.Second)
	for s := app.StageProxy; s <= app.StageRootFolder; s++ {
		l.step(app.TestStep{Stage: s, Status: app.TestOK})
	}
	l.step(app.TestStep{Stage: app.StageRootFolder, Status: app.TestSkipped})
	// 探测阶段进行中不显示秒数（它们不计入 30 秒）
	l.step(app.TestStep{Stage: app.StageUploadHost, Status: app.TestRunning})
	l.tick(3 * time.Second)
	got := lines(l.text())
	if last := got[len(got)-1]; last != "6. 探测 upload.box.com（上传用）: 进行中…" {
		t.Errorf("探测阶段不应显示秒数: %q", last)
	}
	if got[5] != "5. 访问起始文件夹: 跳过（起始文件夹是根目录）" {
		t.Errorf("起始文件夹为根目录时应说明跳过的原因: %q", got[5])
	}

	l.step(app.TestStep{Stage: app.StageUploadHost, Status: app.TestOK, Info: "HTTP 404"})
	l.step(app.TestStep{Stage: app.StageDownloadHost, Status: app.TestOK, Info: "HTTP 404"})
	l.finish(app.CheckResult{User: &boxapi.User{Name: "AppUserXxx", Login: "x@example.com"}})
	got = lines(l.text())
	if last := got[len(got)-1]; last != "结论：连接成功（用户 AppUserXxx）" {
		t.Errorf("成功的结论行不对: %q", last)
	}

	// 有警告：结论行改为带警告数，警告的阶段下面附说明和原始错误
	probeErr := errors.New("dial tcp: connection refused")
	l.step(app.TestStep{Stage: app.StageUploadHost, Status: app.TestWarning, Err: probeErr})
	l.finish(app.CheckResult{User: &boxapi.User{Login: "x@example.com"}, Warnings: 1})
	text := l.text()
	got = lines(text)
	if last := got[len(got)-1]; last != "结论：连接成功，但有 1 项警告（见上）" {
		t.Errorf("带警告的结论行不对: %q", last)
	}
	if !strings.Contains(text, "6. 探测 upload.box.com（上传用）: 警告\r\n") ||
		!strings.Contains(text, "    "+strTestHostBlocked+"\r\n") ||
		!strings.Contains(text, "    dial tcp: connection refused\r\n") {
		t.Errorf("警告阶段应附上说明和原始错误:\n%s", text)
	}
}

func TestCheckLogFailureAndTimeout(t *testing.T) {
	l := newCheckLog("h", 30*time.Second)
	l.step(app.TestStep{Stage: app.StageProxy, Status: app.TestOK, Info: "proxy.example.local:8080"})
	l.step(app.TestStep{Stage: app.StageTLS, Status: app.TestOK})
	timeout := &app.ConnectTimeoutError{Stage: app.StageToken, Limit: 30 * time.Second}
	l.step(app.TestStep{Stage: app.StageToken, Status: app.TestRunning})
	l.step(app.TestStep{Stage: app.StageToken, Status: app.TestFailed, Err: timeout})
	l.step(app.TestStep{Stage: app.StageUser, Status: app.TestSkipped})
	l.step(app.TestStep{Stage: app.StageRootFolder, Status: app.TestSkipped})
	l.finish(app.CheckResult{Err: timeout, FailedStage: app.StageToken})

	text := l.text()
	got := lines(text)
	if last := got[len(got)-1]; last != "结论：连接失败——30 秒内未能连接到 Box（停在“3. 获取访问令牌”）" {
		t.Errorf("超时的结论行不对: %q", last)
	}
	if !strings.Contains(text, "3. 获取访问令牌: 失败\r\n    30 秒内未能连接到 Box") {
		t.Errorf("失败的阶段下面应有说明:\n%s", text)
	}
	// 被前面的失败连带跳过的阶段只写“跳过”，不写“起始文件夹是根目录”这类原因
	if !strings.Contains(text, "5. 访问起始文件夹: 跳过\r\n") {
		t.Errorf("连带跳过的阶段不应带原因:\n%s", text)
	}
	if strings.Contains(text, "进行中") {
		t.Errorf("结束后不应再有“进行中”:\n%s", text)
	}
}

func TestCheckLogStoppedAndNote(t *testing.T) {
	l := newCheckLog("h", 30*time.Second)
	l.step(app.TestStep{Stage: app.StageProxy, Status: app.TestSkipped})
	l.step(app.TestStep{Stage: app.StageTLS, Status: app.TestRunning})
	l.stop()
	got := lines(l.text())
	if len(got) != 3 || got[2] != "已停止。" {
		t.Errorf("中止后应去掉进行中的阶段并写明已停止: %v", got)
	}

	if text := newCheckNote("请先在“连接”页选中一个连接配置。").text(); text != "请先在“连接”页选中一个连接配置。" {
		t.Errorf("说明应原样显示: %q", text)
	}
}

func TestExplainConnectTimeout(t *testing.T) {
	err := &app.ConnectTimeoutError{Stage: app.StageUser, Limit: 30 * time.Second}
	if got := explainError(err); got != "30 秒内未能连接到 Box（停在“4. 读取用户信息 (GET /users/me)”）" {
		t.Errorf("超时提示不对: %q", got)
	}
}

func TestActiveAfterSave(t *testing.T) {
	s := &config.Settings{
		ActiveProfile: "qas",
		Profiles:      []config.Profile{{Name: "dev"}, {Name: "qas"}, {Name: "新连接"}},
	}
	cases := []struct {
		name     string
		active   string
		sel      int
		selIsNew bool
		want     string
	}{
		{"选中的是新建的连接：它成为当前连接", "qas", 2, true, "新连接"},
		{"选中的是已有的其他连接：当前连接不变", "qas", 0, false, "qas"},
		{"当前连接被删除或改名：改用选中的", "gone", 0, false, "dev"},
		{"当前连接不存在且没有选中项：用第一个", "gone", -1, false, "dev"},
	}
	for _, c := range cases {
		s.ActiveProfile = c.active
		if got := activeAfterSave(s, c.sel, c.selIsNew); got != c.want {
			t.Errorf("%s: 得到 %q，应为 %q", c.name, got, c.want)
		}
	}
	if got := activeAfterSave(&config.Settings{ActiveProfile: "x"}, -1, false); got != "" {
		t.Errorf("没有任何连接时应返回空: %q", got)
	}
}

func TestNeedsCheck(t *testing.T) {
	prev := &config.Profile{Name: "qas", JWTConfigPath: `D:\a.json`, UserID: "1", RootFolderID: "0"}
	same := *prev
	changed := *prev
	changed.UserID = "2"
	other := config.Profile{Name: "新连接", JWTConfigPath: `D:\b.json`, UserID: "3", RootFolderID: "0"}

	cases := []struct {
		name         string
		prev, target *config.Profile
		proxyChanged bool
		connected    bool
		want         bool
	}{
		{"什么都没变且已连上：不检查", prev, &same, false, true, false},
		{"当前连接的内容有改动", prev, &changed, false, true, true},
		{"换成了另一个（新建的）连接", prev, &other, false, true, true},
		{"之前没有当前连接", nil, &other, false, false, true},
		{"代理有改动", prev, &same, true, true, true},
		{"主窗口目前没有连上", prev, &same, false, false, true},
		{"没有任何连接：无从检查", prev, nil, true, false, false},
	}
	for _, c := range cases {
		if got := needsCheck(c.prev, c.target, c.proxyChanged, c.connected); got != c.want {
			t.Errorf("%s: 得到 %v，应为 %v", c.name, got, c.want)
		}
	}
}

func TestEffectiveProxyAndRoute(t *testing.T) {
	manual := netx.ProxyConfig{Mode: netx.ProxyManual, Host: "proxy.example.local", Port: 8080, Username: "u", Password: "p"}
	if effectiveProxy(manual) != manual {
		t.Error("手动模式下所有字段都生效，应原样保留")
	}
	// 非手动模式下，保存着的主机、端口不起作用：只改这些字段不算代理有改动
	a := effectiveProxy(netx.ProxyConfig{Mode: netx.ProxyNone, Host: "old", Port: 1})
	b := effectiveProxy(netx.ProxyConfig{Mode: netx.ProxyNone, Host: "new", Port: 2})
	if a != b {
		t.Error("非手动模式下应忽略主机和端口")
	}
	if effectiveProxy(netx.ProxyConfig{Mode: netx.ProxyEnv}) == a {
		t.Error("模式不同应视为有改动")
	}

	if got := routeLabel(netx.ProxyConfig{Mode: netx.ProxyNone}); got != "直连" {
		t.Errorf("routeLabel = %q", got)
	}
	if got := routeLabel(manual); got != "代理 proxy.example.local:8080" {
		t.Errorf("routeLabel = %q", got)
	}
}
