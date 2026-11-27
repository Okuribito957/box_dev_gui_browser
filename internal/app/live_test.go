package app

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"boxbrowser/internal/boxapi"
	"boxbrowser/internal/config"
	"boxbrowser/internal/netx"
)

// TestLiveConnection 用真实的技术用户 JSON 走一遍连接测试和几个只读接口，
// 对应里程碑 M0 的“经代理完成 JWT 认证并调通 /users/me”。
//
// 默认跳过（单元测试全部离线运行）。需要时设置环境变量后运行：
//
//	BOXBROWSER_LIVE_CONFIG   技术用户 JSON 的路径（必填）
//	BOXBROWSER_LIVE_USER     App User ID；不设则用服务账号身份
//	BOXBROWSER_LIVE_PROXY    代理，形如 host:port；不设则直连
//
// 只发 GET / HEAD 和取令牌的 POST，且同样受请求白名单约束；不输出任何凭据。
func TestLiveConnection(t *testing.T) {
	path := os.Getenv("BOXBROWSER_LIVE_CONFIG")
	if path == "" {
		t.Skip("未设置 BOXBROWSER_LIVE_CONFIG，跳过在线测试")
	}
	p := config.Profile{Name: "live", JWTConfigPath: path, SubjectType: config.SubjectEnterprise, RootFolderID: "0"}
	if uid := os.Getenv("BOXBROWSER_LIVE_USER"); uid != "" {
		p.SubjectType, p.UserID = config.SubjectUser, uid
	}
	proxy := netx.ProxyConfig{Mode: netx.ProxyNone}
	if hp := os.Getenv("BOXBROWSER_LIVE_PROXY"); hp != "" {
		for i := len(hp) - 1; i >= 0; i-- {
			if hp[i] == ':' {
				port, _ := strconv.Atoi(hp[i+1:])
				proxy = netx.ProxyConfig{Mode: netx.ProxyManual, Host: hp[:i], Port: port}
				break
			}
		}
	}

	// 1. 分阶段连接检查（与设置对话框里的“测试连接”是同一段代码）
	names := map[TestStage]string{
		StageProxy: "连接代理", StageTLS: "TLS 到 api.box.com", StageToken: "获取访问令牌",
		StageUser: "GET /users/me", StageRootFolder: "起始文件夹",
		StageUploadHost: "upload.box.com", StageDownloadHost: "dl.boxcloud.com",
	}
	status := map[TestStatus]string{TestOK: "成功", TestFailed: "失败", TestWarning: "警告", TestSkipped: "跳过"}
	started := time.Now()
	res := checkWithProxy(context.Background(), proxy, ConnectTimeout, p, CheckOptions{ProbeHosts: true}, func(s TestStep) {
		if s.Status == TestRunning {
			return
		}
		t.Logf("%-22s %s  %s", names[s.Stage], status[s.Status], s.Info)
		if s.Err != nil {
			t.Logf("    错误: %v（分类 %d）", s.Err, netx.Classify(s.Err))
		}
	})
	t.Logf("连接检查耗时 %v，警告 %d 项", time.Since(started).Round(time.Millisecond), res.Warnings)
	if !res.OK() {
		t.Fatalf("连接检查未通过（第 %d 步）: %v", int(res.FailedStage)+1, res.Err)
	}

	// 2. 用正式的 App.Connect 流程建立会话，再调用 M1/M2 用到的只读接口，确认真实响应能正确解析
	ui := newUILoop(t)
	settings := config.Default()
	a, err := New(Options{Settings: settings, SettingsPath: t.TempDir() + `\settings.json`, Post: ui.post})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Net.SetProxy(proxy); err != nil {
		t.Fatal(err)
	}

	var sess *Session
	var connErr error
	done := false
	a.Connect(p, func(s *Session, err error) { sess, connErr, done = s, err, true })
	deadline := time.Now().Add(2 * time.Minute)
	for !done && time.Now().Before(deadline) {
		ui.drain(50 * time.Millisecond)
	}
	if !done || connErr != nil {
		t.Fatalf("Connect 失败: done=%v err=%v", done, connErr)
	}
	t.Logf("已连接: %s (%s)，已用 %d / %d 字节", sess.User.Name, sess.User.Login, sess.User.SpaceUsed, sess.User.SpaceAmount)

	var root FolderSnapshot
	a.OpenFolder("0", false, func(s FolderSnapshot) { root = s })
	for root.Loading && time.Now().Before(deadline) {
		ui.drain(50 * time.Millisecond)
	}
	if root.Err != nil {
		t.Fatalf("列出根文件夹失败: %v", root.Err)
	}
	counts := map[boxapi.Kind]int{}
	var firstFolder, firstFile *boxapi.Item
	for i := range root.Items {
		it := &root.Items[i]
		counts[it.Kind]++
		if it.ID == "" || it.Name == "" {
			t.Errorf("条目缺少 ID 或名称: %+v", it)
		}
		if it.Kind == boxapi.KindFolder && firstFolder == nil {
			firstFolder = it
		}
		if it.Kind == boxapi.KindFile && firstFile == nil {
			firstFile = it
		}
	}
	t.Logf("根文件夹: %d 项（文件夹 %d / 文件 %d / Web 链接 %d），complete=%v",
		len(root.Items), counts[boxapi.KindFolder], counts[boxapi.KindFile], counts[boxapi.KindWebLink], root.Complete)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	rootInfo, err := sess.Client.FolderInfo(ctx, "0")
	if err != nil {
		t.Fatalf("根文件夹详情失败: %v", err)
	}
	t.Logf("根文件夹详情: 类型=%d 路径深度=%d 有所有者=%v", rootInfo.Kind, len(rootInfo.Path), rootInfo.OwnedBy != nil)

	if firstFolder != nil {
		d, err := sess.Client.FolderInfo(ctx, firstFolder.ID)
		if err != nil {
			t.Errorf("子文件夹详情失败: %v", err)
		} else {
			t.Logf("子文件夹详情: 路径深度=%d 父=%s 创建时间有效=%v 修改时间有效=%v 有创建者=%v",
				len(d.Path), d.ParentID, !d.CreatedAt.IsZero(), !d.ModifiedAt.IsZero(), d.CreatedBy != nil)
			if len(d.Path) == 0 || d.Path[0].ID != "0" {
				t.Errorf("子文件夹的路径应从根（ID 0）开始: %+v", d.Path)
			}
		}
		sub, _, err := sess.Client.ListFolder(ctx, firstFolder.ID, "")
		if err != nil {
			t.Errorf("列出子文件夹失败: %v", err)
		} else {
			t.Logf("第一个子文件夹: %d 项", len(sub))
			for i := range sub {
				if sub[i].Kind == boxapi.KindFile && firstFile == nil {
					firstFile = &sub[i]
				}
			}
		}
	}
	if firstFile != nil {
		d, err := sess.Client.FileInfo(ctx, firstFile.ID)
		if err != nil {
			t.Errorf("文件详情失败: %v", err)
		} else {
			t.Logf("文件详情: 大小=%d SHA-1 长度=%d 版本号=%q 扩展名=%q 路径深度=%d etag 与列表一致=%v",
				d.Size, len(d.SHA1), d.VersionNumber, d.Extension, len(d.Path), d.ETag == firstFile.ETag)
			if len(d.SHA1) != 40 {
				t.Errorf("文件应有 40 位的 SHA-1")
			}
		}
		size, sum, err := sess.Client.FileChecksum(ctx, firstFile.ID)
		if err != nil || len(sum) != 40 {
			t.Errorf("FileChecksum 失败: size=%d len(sha1)=%d err=%v", size, len(sum), err)
		}
	} else {
		t.Log("根文件夹及第一个子文件夹下没有文件，跳过文件详情检查")
	}

	page, err := sess.Client.Search(ctx, boxapi.SearchQuery{Query: "test", Limit: 5})
	if err != nil {
		t.Errorf("搜索失败: %v", err)
	} else {
		withPath := 0
		for _, h := range page.Hits {
			if len(h.Path) > 0 {
				withPath++
			}
		}
		t.Logf("搜索 \"test\": 共 %d 条，本页 %d 条，其中 %d 条带路径", page.Total, len(page.Hits), withPath)
	}

	// 3. 白名单：真实客户端也发不出写请求
	if _, err := a.Net.Client().Post("https://api.box.com/2.0/folders", "application/json", nil); netx.Classify(err) != netx.KindBlocked {
		t.Errorf("写请求应被白名单拦截，实际 %v", err)
	}
}
