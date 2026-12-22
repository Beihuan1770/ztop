# 构建 ztop 的 Linux 安装包（rpm + deb）
# 使用前确保已安装 nfpm（当前固定 v2.49.2）：
#   go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

$env:GOOS = 'linux'
$env:GOARCH = 'amd64'
$env:CGO_ENABLED = '0'

Write-Host '[1/2] 交叉编译 ztop（linux/amd64）'
go build -trimpath -ldflags='-s -w' -o ztop-linux-amd64 .
if ($LASTEXITCODE -ne 0) { throw '编译失败' }

$nfpm = (Get-Command nfpm -ErrorAction SilentlyContinue).Source
if (-not $nfpm) {
    throw '未找到 nfpm，请先执行：go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2'
}

Write-Host '[2/2] 使用 nfpm 打包 rpm + deb'
New-Item -ItemType Directory -Force dist | Out-Null
& $nfpm pkg -f nfpm.yaml -p rpm -t dist/
if ($LASTEXITCODE -ne 0) { throw 'rpm 打包失败' }
& $nfpm pkg -f nfpm.yaml -p deb -t dist/
if ($LASTEXITCODE -ne 0) { throw 'deb 打包失败' }

Get-ChildItem dist | Select-Object Name, Length
