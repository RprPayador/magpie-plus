param(
    [string]$Output = (Join-Path $PSScriptRoot 'dist'),
    [ValidatePattern('^[a-f0-9]{64}$')][string]$UpdatePublicKey
)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.IO.Compression
$destination = [IO.Path]::GetFullPath($Output)
$stage = Join-Path ([IO.Path]::GetTempPath()) ('family-build-' + [guid]::NewGuid())
$previous = @{}
foreach ($key in 'GOOS','GOARCH','CGO_ENABLED','GOWORK') {
    $previous[$key] = [Environment]::GetEnvironmentVariable($key)
}
Push-Location -LiteralPath $PSScriptRoot
try {
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    $env:GOWORK = 'off'
    $manifest = Get-Content -LiteralPath 'package.json' -Raw -Encoding UTF8 | ConvertFrom-Json
    $filename = "magpie-family-usage-$($manifest.version)-windows-x64.zip"
    $package = Join-Path $destination $filename
    [IO.Directory]::CreateDirectory($stage) | Out-Null
    [IO.Directory]::CreateDirectory($destination) | Out-Null
    $binary = Join-Path $stage 'family-member.exe'
    $flags = '-s -w'
    if ($UpdatePublicKey) { $flags += " -X main.releasePublicKey=$UpdatePublicKey" }
    go build -mod=readonly -buildvcs=false -trimpath -ldflags $flags -o $binary .
    if ($LASTEXITCODE) { throw 'Go build failed' }
    $libraries = go list -mod=readonly -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}|{{.Dir}}{{end}}{{end}}' .
    if ($LASTEXITCODE) { throw 'Dependency listing failed' }
    $files = [ordered]@{'family-member.exe'=$binary}
    foreach ($relative in 'package.json','host.mjs','page/index.html','page/boot.js','panel.html','INSTALL.md') {
        $files[$relative] = Join-Path $PSScriptRoot $relative
    }
    $files['licenses/Go.txt'] = Join-Path (go env GOROOT) 'LICENSE'
    foreach ($library in ($libraries | Sort-Object -Unique)) {
        if (!$library -or $library.StartsWith('github.com/RprPayador/magpie-plus/community-plugins/family-update|')) { continue }
        $name,$directory = $library.Split('|')
        $notices = Get-ChildItem -LiteralPath $directory -File -Filter 'LICENSE*' | Sort-Object Name
        if (!$notices) { throw "Missing notice for $name" }
        foreach ($notice in $notices) {
            $files["licenses/$name/$($notice.Name)"] = $notice.FullName
        }
    }
    $stream = [IO.File]::Create((Join-Path $stage $filename))
    try {
        $archive = [IO.Compression.ZipArchive]::new($stream,[IO.Compression.ZipArchiveMode]::Create)
        try {
            foreach ($relative in $files.Keys) {
                $entry = $archive.CreateEntry("magpie-family-usage/$relative")
                $entry.LastWriteTime = [DateTimeOffset]::new(2020,1,1,0,0,0,[TimeSpan]::Zero)
                $writer = $entry.Open()
                try {
                    $source = [IO.File]::OpenRead($files[$relative])
                    try { $source.CopyTo($writer) } finally { $source.Dispose() }
                } finally { $writer.Dispose() }
            }
        } finally { $archive.Dispose() }
    } finally { $stream.Dispose() }
    Copy-Item -LiteralPath (Join-Path $stage $filename) -Destination $package -Force
    $hash = (Get-FileHash -LiteralPath $package -Algorithm SHA256).Hash.ToLowerInvariant()
    [IO.File]::WriteAllText("$package.sha256", "$hash  $filename`n", [Text.Encoding]::ASCII)
    Write-Output "$hash  $package"
} finally {
    Pop-Location
    foreach ($key in $previous.Keys) { [Environment]::SetEnvironmentVariable($key,$previous[$key]) }
    if (Test-Path -LiteralPath $stage) {
        foreach ($file in 'family-member.exe',$filename) {
            if ($file -and (Test-Path -LiteralPath (Join-Path $stage $file) -PathType Leaf)) {
                Remove-Item -LiteralPath (Join-Path $stage $file)
            }
        }
        [IO.Directory]::Delete($stage)
    }
}
