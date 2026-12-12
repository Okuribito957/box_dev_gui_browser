# Box Browser

Box 的 Windows 图形化浏览工具。使用 Box JWT 应用的配置 JSON（技术用户 JSON），以 App User 或服务账号身份浏览、搜索、下载 Box 上的文件，并在写操作开关的保护下上传和删除。

纯 Go 实现（不使用 CGO），界面基于 [lxn/walk](https://github.com/lxn/walk) 原生 Win32 控件，产物是单个 exe，复制到其他电脑即可运行。

## 功能

- 树形 + 列表浏览文件夹，按 ID 直达
- 文件详细信息（ID、完整路径、共享链接等），一键复制
- 搜索（范围、类型、扩展名、是否包含文件内容）
- 下载（多选、并发、取消、同名冲突处理）
- 上传（多选；与已有文件同名时生成新版本或跳过）
- 删除（移入 Box 回收站；删除文件夹或多选时需手动输入确认）
- 多个连接配置，工具栏下拉切换
- 网络代理：直连 / 手动设置（可选 Basic 认证）/ 读取环境变量
- 设置对话框中“测试连接”，分阶段显示连接经过和失败原因
- 备注：列表的“备注”列，`F2` 编辑，可多选批量设置；搜索框的过滤同时匹配备注。备注只保存在本地，不上传到 Box

### 写操作保护

程序默认是只读的。上传和删除需要先点工具栏的“开启写操作”进入读写模式，之后每一次上传或删除仍会单独确认；10 分钟没有写操作会自动回到只读模式（时长可在“设置 → 传输”里修改），切换连接或退出程序时也会关闭。

程序内置请求白名单：没有经过用户确认的写请求在发出前就会被拦截，并且只能作用于确认过的那些文件和文件夹。每次上传和删除都记入 `audit.log`。

## 运行环境

- Windows 10 / 11 x64
- 不需要额外安装运行时（无 gcc、Node、WebView2 依赖）

## 构建

需要 Go 1.26 及以上。依赖已全部 vendor，正常构建不需要联网（仅首次会安装资源嵌入工具 `rsrc`）。

```powershell
.\build.ps1          # 构建 dist\BoxBrowser.exe
.\build.ps1 -Test    # 先运行 go vet 和单元测试，再构建
```

`build.ps1` 会在 PATH 中找不到 `go` 时自动查找 `D:\Go\bin`、`C:\Program Files\Go\bin`、`C:\Go\bin`。公司网络下首次拉取 `rsrc` 前需设置 `$env:HTTPS_PROXY`（必要时再设 `$env:GOPROXY`）。

## 使用

1. 运行 `dist\BoxBrowser.exe`。首次启动没有连接配置时会自动打开设置对话框。
2. 在“连接”页新建连接：
   - **JSON 路径**：Box 开发者控制台导出的技术用户 JSON（只读取，不修改、不复制）
   - **身份类型**：App User（需填写用户 ID）或服务账号
   - **起始文件夹 ID**：可选，默认 `0`（根目录）
3. 如需代理，在“网络”页设置。需要放行的域名：`api.box.com`、`upload.box.com`、`*.boxcloud.com`。
4. 点击“测试连接”确认后保存。

常用快捷键：`F5` 刷新、`F2` 编辑备注、`Ctrl+F` 搜索、`Enter` 进入文件夹、`Backspace` 上级、`Esc` 退出搜索、`Delete` 删除（仅读写模式）。

### 数据位置

| 内容 | 位置 |
| --- | --- |
| 设置 | `%APPDATA%\BoxBrowser\settings.json` |
| 本地标记（备注） | `%APPDATA%\BoxBrowser\marks.json`，按 Box 企业分开保存。每次启动时另存一份 `marks.json.bak`；文件损坏时改名为 `marks.corrupt-<时间>.json` 保留，并从 `.bak` 恢复。换电脑时复制这个文件即可 |
| 日志 | `%APPDATA%\BoxBrowser\logs\`（也可从菜单“帮助 → 打开日志文件夹”打开）：`app.log` 是运行日志，`audit.log` 是上传/删除的审计记录 |

代理密码使用 Windows DPAPI（当前用户）加密保存；私钥和 client secret 只存在于进程内存，不落盘、不写日志。

## 测试

```powershell
go test ./...
```

单元测试全部离线运行。需要用真实账号做只读的在线验证时，设置以下环境变量后运行 `go test ./internal/app -run TestLiveConnection -v`：

| 环境变量 | 说明 |
| --- | --- |
| `BOXBROWSER_LIVE_CONFIG` | 技术用户 JSON 的路径（必填） |
| `BOXBROWSER_LIVE_USER` | App User ID；不设则使用服务账号身份 |
| `BOXBROWSER_LIVE_PROXY` | 代理，形如 `host:port`；不设则直连 |

## 目录结构

```
main.go            入口
build.ps1          一键构建脚本
res/               清单文件与图标
tools/genicon/     生成 app.ico
internal/
  config/          settings.json 读写、DPAPI
  logx/            滚动文件日志
  netx/            HTTP Transport、代理、请求白名单、错误分类
  boxauth/         技术用户 JSON 解析、私钥解密、JWT 认证
  boxapi/          Box REST API 调用
  cache/           LRU 缓存
  marks/           本地标记（备注、收藏）的 marks.json 读写
  transfer/        下载和上传的任务队列
  app/             用例层（UI 只调用这一层）
  ui/              walk 界面
vendor/            第三方依赖
```
