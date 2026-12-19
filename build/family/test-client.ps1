$ErrorActionPreference = 'Stop'
Set-Location (Resolve-Path "$PSScriptRoot\..\..")
$caches = go env -json GOPATH GOMODCACHE GOCACHE GOROOT | ConvertFrom-Json
$temporary = Join-Path ([IO.Path]::GetTempPath()) ("magpie-family-qa-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $temporary | Out-Null
try {
    foreach ($entry in $caches.PSObject.Properties) {
        [Environment]::SetEnvironmentVariable($entry.Name, $entry.Value, 'Process')
    }
    if (!$env:NODE_PATH) { $env:NODE_PATH = "$env:USERPROFILE\.cache\codex-runtimes\codex-primary-runtime\dependencies\node\node_modules" }
    if (!$env:PLAYWRIGHT_BROWSERS_PATH) { $env:PLAYWRIGHT_BROWSERS_PATH = "$env:LOCALAPPDATA\ms-playwright" }
    $env:MAGPIE_FAMILY_SCREENSHOTS = Join-Path (Get-Location) 'release\family-rc4\evidence'
    foreach ($key in 'HOME','USERPROFILE','APPDATA','LOCALAPPDATA','XDG_CONFIG_HOME','XDG_CACHE_HOME') {
        [Environment]::SetEnvironmentVariable($key, $temporary, 'Process')
    }
    & go @args
    $result = $LASTEXITCODE
} finally {
    $resolved = (Resolve-Path -LiteralPath $temporary).Path
    if ((Split-Path -Parent $resolved) -eq ([IO.Path]::GetTempPath().TrimEnd('\')) -and (Split-Path -Leaf $resolved) -match '^magpie-family-qa-[0-9a-f]{32}$') {
        Remove-Item -LiteralPath $resolved -Recurse -Force
    }
}
exit $result
