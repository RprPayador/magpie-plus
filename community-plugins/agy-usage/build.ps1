param(
    [string]$Output = (Join-Path $PSScriptRoot 'dist'),
    [ValidatePattern('^[a-f0-9]{64}$')][string]$UpdatePublicKey
)
$ErrorActionPreference = 'Stop'
$destination = [IO.Path]::GetFullPath($Output)
$stage = Join-Path $destination 'agy-usage'
$previous = @{}
foreach ($key in 'GOOS','GOARCH','CGO_ENABLED','GOWORK') {
    $previous[$key] = [Environment]::GetEnvironmentVariable($key)
}
Push-Location -LiteralPath $PSScriptRoot
try {
    [IO.Directory]::CreateDirectory($stage) | Out-Null
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    $env:GOWORK = 'off'
    $manifest = Get-Content -LiteralPath 'plugin.json' -Raw -Encoding UTF8 | ConvertFrom-Json
    $flags = '-s -w'
    if ($UpdatePublicKey) { $flags += " -X main.releasePublicKey=$UpdatePublicKey" }
    go build -mod=readonly -buildvcs=false -trimpath -ldflags $flags -o (Join-Path $stage 'agy-usage.exe') .
    if ($LASTEXITCODE) { throw 'Go build failed' }
    foreach ($relative in 'plugin.json','hooks.json','mcp_config.json','panel.html','INSTALL.md','NOTES.md','README.md') {
        Copy-Item -LiteralPath (Join-Path $PSScriptRoot $relative) -Destination (Join-Path $stage $relative)
    }
    $zip = Join-Path $destination "agy-usage-$($manifest.version).zip"
    if (Test-Path -LiteralPath $zip) { Remove-Item -LiteralPath $zip }
    Compress-Archive -Path (Join-Path $stage '*') -DestinationPath $zip
    Write-Output "Built $zip"
    Write-Output "Install with: agy plugin install `"$stage`""
}
finally {
    Pop-Location
    foreach ($key in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($key, $previous[$key])
    }
}
