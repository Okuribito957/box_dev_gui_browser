# Box Browser 一键构建脚本（设计文档 §11.2）
#
# 用法：
#   .\build.ps1            构建 dist\BoxBrowser.exe
#   .\build.ps1 -Test      先运行单元测试，再构建
#
# 产物只有 dist\BoxBrowser.exe 一个文件，复制到其他 Windows 10 / 11 x64 电脑即可运行。
# 不需要 gcc、Node、WebView2。公司网络下首次拉取依赖前需设置 $env:HTTPS_PROXY（必要时再设 $env:GOPROXY）。

param(
    [switch]$Test
)

$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

# 找到 go：优先用 PATH 里的，其次尝试常见安装位置
if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    foreach ($dir in 'D:\Go\bin', 'C:\Program Files\Go\bin', 'C:\Go\bin') {
        if (Test-Path (Join-Path $dir 'go.exe')) { $env:Path = "$dir;$env:Path"; break }
    }
}
if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw '找不到 go。请先安装 Go（https://go.dev/dl/）并把它的 bin 目录加入 PATH。'
}

# 纯 Go 构建，不使用 CGO
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'

function Invoke-Native {
    param([string]$What, [scriptblock]$Command)
    Write-Host "==> $What"
    & $Command
    if ($LASTEXITCODE -ne 0) { throw "$What 失败（退出码 $LASTEXITCODE）" }
}

# 1. 资源嵌入工具（仅首次安装）
$gobin = (& go env GOBIN)
if (-not $gobin) { $gobin = Join-Path (& go env GOPATH) 'bin' }
$rsrc = Join-Path $gobin 'rsrc.exe'
if (-not (Test-Path $rsrc)) {
    Invoke-Native '安装 rsrc' { go install github.com/akavel/rsrc@v0.10.2 }
}

# 2. 图标不存在时重新生成（图标是程序绘制的，见 tools\genicon）
if (-not (Test-Path 'res\app.ico')) {
    Invoke-Native '生成图标' { go run ./tools/genicon res/app.ico }
}

# 3. 把清单和图标编译成 .syso，随后 go build 会自动把它链接进 exe。
#    清单声明了通用控件 v6（缺少它 walk 启动即失败）和 Per-Monitor V2 DPI 感知。
Invoke-Native '嵌入清单和图标' { & $rsrc -arch amd64 -manifest res\app.manifest -ico res\app.ico -o rsrc_windows_amd64.syso }

# 格式化自己的源码（不含 vendor 下的第三方代码）
Invoke-Native '格式化代码' { gofmt -w main.go internal tools }

if ($Test) {
    Invoke-Native '静态检查' { go vet ./... }
    Invoke-Native '单元测试' { go test ./... }
}

# 4. 编译：-s -w 去掉符号表以减小体积；-H windowsgui 不弹出控制台窗口
New-Item -ItemType Directory -Force dist | Out-Null
Invoke-Native '编译' { go build -trimpath -ldflags '-s -w -H windowsgui' -o dist\BoxBrowser.exe . }

$exe = Get-Item dist\BoxBrowser.exe
Write-Host ('完成: {0}（{1:N1} MB）' -f $exe.FullName, ($exe.Length / 1MB))
