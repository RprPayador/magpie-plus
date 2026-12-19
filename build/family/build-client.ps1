$ErrorActionPreference = 'Stop'
Set-Location (Resolve-Path "$PSScriptRoot\..\..")
$root = (Get-Location).Path
$release = Join-Path $root 'release\family-rc4'
$build = Join-Path $release 'build'
$customer = Join-Path $release 'customer'
New-Item -ItemType Directory -Path $build,$customer -Force | Out-Null
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
go run ./build/assetpack internal/gui/assets "$build\assets.zip"
if ($LASTEXITCODE -ne 0) { throw 'GUI asset packaging failed' }
go run github.com/tc-hib/go-winres@v0.3.3 make --in build/windows/winres.json --arch amd64 --out "$build\rsrc" --file-version 0.1.5322.4 --product-version 0.1.5322.4
if ($LASTEXITCODE -ne 0) { throw 'Version metadata failed' }
go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$build\launcher-amd64.com" ./internal/update/launcher
if ($LASTEXITCODE -ne 0) { throw 'Launcher build failed' }
$replace = @{}
$replace["$root\internal\gui\assets.zip"] = "$build\assets.zip"
$replace["$root\internal\update\launcher-amd64.com"] = "$build\launcher-amd64.com"
$overlay = Join-Path $build 'overlay.json'
[IO.File]::WriteAllText($overlay, (@{Replace = $replace} | ConvertTo-Json), [Text.UTF8Encoding]::new($false))
Copy-Item -LiteralPath "$root\main.go","$root\THIRD_PARTY_NOTICES" -Destination $build
go build -overlay "$overlay" -tags 'production,comlauncher,packedassets,conptypair,grpcnotrace' -trimpath -buildvcs=false -ldflags="-s -w -X main.version=v0.1.5322-plus.family.rc4 -X main.pinned=true -H windowsgui" -o "$customer\magpie.exe" ./release/family-rc4/build
if ($LASTEXITCODE -ne 0) { throw 'Windows build failed' }
if ((Get-Item "$customer\magpie.exe").VersionInfo.FileVersion -ne '0.1.5322.4') { throw 'Unexpected file version' }
python build/family/package.py
if ($LASTEXITCODE -ne 0) { throw 'Client package checks failed' }

$makensis = @(
    "$env:ProgramFiles\NSIS\makensis.exe",
    "${env:ProgramFiles(x86)}\NSIS\makensis.exe"
) | Where-Object { Test-Path -LiteralPath $_ } | Select-Object -First 1
if ($makensis) {
    & $makensis /V2 "$root\build\family\setup.nsi"
    if ($LASTEXITCODE -ne 0) { throw 'Installer build failed' }
    # the installer is built after package.py wrote the sums: both hashes
    # are written here, once it is in
    $sums = foreach ($name in 'Magpie-Plus-Family-Windows-x64-RC4.zip', 'Magpie-Plus-Family-Setup-x64-RC4.exe') {
        $hash = (Get-FileHash -LiteralPath "$release\$name" -Algorithm SHA256).Hash.ToLower()
        "$hash  $name"
    }
    [IO.File]::WriteAllText("$release\SHA256SUMS.txt", ($sums -join "`n") + "`n", [Text.ASCIIEncoding]::new())
} else {
    Write-Warning 'NSIS not found: the setup .exe was not rebuilt'
}
