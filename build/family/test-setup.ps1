$ErrorActionPreference = 'Stop'
$release = (Resolve-Path "$PSScriptRoot\..\..\release\family-rc4").Path
$setup = Get-Item "$release\Magpie-Plus-Family-Setup-x64-RC4.exe"
$startupKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
$previous = (Get-ItemProperty -LiteralPath $startupKey -Name magpie -ErrorAction SilentlyContinue).magpie
$folder = "$env:LOCALAPPDATA\Programs\MagpiePlusFamily"
$shortcut = Join-Path ([Environment]::GetFolderPath('Programs')) 'Magpie Plus Family.lnk'
$registration = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\MagpiePlusFamily'
if ((Test-Path $folder) -or (Test-Path $shortcut) -or (Test-Path $registration) -or ($previous -eq ('"' + $folder + '\magpie.exe" tray'))) {
    throw 'Existing installation detected. Use a clean test account.'
}
$original = (Get-FileHash "$release\customer\magpie.exe").Hash
$marker = Join-Path $folder ([IO.Path]::GetRandomFileName())
try {
    foreach ($phase in @('Install','Reinstall')) {
        $process = Start-Process -FilePath $setup.FullName -ArgumentList '/S' -WindowStyle Hidden -Wait -PassThru
        if ($process.ExitCode -ne 0) { throw "$phase failed" }
        if ((Get-FileHash "$folder\magpie.exe").Hash -ne $original) { throw 'Content mismatch' }
        if ((Get-ItemProperty $registration).InstallLocation -ne $folder) { throw 'Incorrect registration' }
        if (!(Test-Path $shortcut)) { throw 'Shortcut missing' }
        $link = (New-Object -ComObject WScript.Shell).CreateShortcut($shortcut)
        if ($link.TargetPath -ne "$folder\magpie.exe" -or $link.Arguments -ne 'gui family-setup') { throw 'Incorrect shortcut' }
        if ((Get-ItemProperty $registration).DisplayVersion -ne '0.1.5322-plus.family.rc4') { throw 'Incorrect release' }
        if ((Get-ItemProperty -LiteralPath $startupKey -Name magpie -ErrorAction SilentlyContinue).magpie -ne $previous) { throw 'Changed startup' }
        if ($phase -eq 'Install') { [IO.File]::WriteAllText($marker, 'preserve') }
        if ([IO.File]::ReadAllText($marker) -ne 'preserve') { throw 'Local data lost' }
        Write-Output "$phase passed"
    }
} finally {
    if (Test-Path "$folder\Uninstall.exe") {
        Start-Process -FilePath "$folder\Uninstall.exe" -ArgumentList '/S' -WindowStyle Hidden -Wait
    }
}
if ((Test-Path $shortcut) -or (Test-Path $registration) -or (Test-Path "$folder\magpie.exe")) { throw 'Uninstall incomplete' }
if ((Get-ItemProperty -LiteralPath $startupKey -Name magpie -ErrorAction SilentlyContinue).magpie -ne $previous) { throw 'Uninstall changed unrelated startup' }
if ([IO.File]::ReadAllText($marker) -ne 'preserve') { throw 'Uninstall removed user data' }
Remove-Item -LiteralPath $marker
[IO.Directory]::Delete($folder, $false)
Write-Output 'Uninstall and data preservation passed'
$manifest = Join-Path $release 'SHA256SUMS.txt'
$lines = @(Get-Content $manifest | Where-Object { !$_.EndsWith($setup.Name) })
$lines += (Get-FileHash $setup.FullName).Hash.ToLowerInvariant() + '  ' + $setup.Name
Set-Content -LiteralPath $manifest -Value $lines -Encoding ascii
