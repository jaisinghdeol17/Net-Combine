# Installs an older release, updates it the way NetCombine updates itself, combines for a moment
# and uninstalls. It changes the PC it runs on, so it only runs on GitHub's throwaway machines.
param([string]$Suffix = "", [string]$From = "v1.0.2")
$ErrorActionPreference = "Stop"
if (-not $env:GITHUB_ACTIONS) { throw "This test is only for GitHub Actions" }

$dir = "$env:ProgramFiles\NetCombine"
$exe = "$dir\NetCombine.exe"
$key = "HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\NetCombine"
$desktop = "$env:PUBLIC\Desktop\NetCombine.lnk"
$menu = "$env:ProgramData\Microsoft\Windows\Start Menu\Programs\NetCombine"
$data = "$env:LOCALAPPDATA\NetCombine"
$setup = (Resolve-Path "dist\NetCombine-Setup$Suffix.exe").Path
$program = (Resolve-Path "dist\NetCombine$Suffix.exe").Path
$version = (Select-String -Path Cargo.toml -Pattern '^version = "(.+)"').Matches[0].Groups[1].Value
$script:failed = 0

function Check($what, $ok) {
    Write-Host ("{0}  {1}" -f $(if ($ok) { "ok    " } else { "FAILED" }), $what)
    if (-not $ok) { $script:failed++ }
}
function Run($file, $arguments) {
    $p = Start-Process $file $arguments -PassThru
    if (-not $p.WaitForExit(90000)) { $p.Kill(); return "no end after 90 s" }
    $p.ExitCode
}
function Wait-Until($seconds, $test) {
    $end = (Get-Date).AddSeconds($seconds)
    while (-not (& $test)) { if ((Get-Date) -gt $end) { return $false }; Start-Sleep -Milliseconds 200 }
    $true
}
function Stop-App { Get-Process NetCombine -ErrorAction SilentlyContinue | Stop-Process -Force; Start-Sleep 1 }

Write-Host "== Install $From"
gh release download $From --repo jaisinghdeol17/Net-Combine --pattern "NetCombine-Setup$Suffix.exe" --dir old
Check "old Setup succeeds" ((Run (Resolve-Path "old\NetCombine-Setup$Suffix.exe").Path "--quiet") -eq 0)
Check "old version is registered" ("v" + (Get-ItemProperty $key).DisplayVersion -eq $From)
New-Item -ItemType Directory -Force $data | Out-Null
Set-Content "$data\config.json" '{"mode":"equal","dnsServers":["1.1.1.1","8.8.8.8"],"adapters":{}}' -Encoding ascii
Remove-Item $desktop # the user doesn't want it; the update must not bring it back

Write-Host "== Update to $version"
Check "update succeeds" ((Run $setup "--quiet --update --dir `"$dir`"") -eq 0)
Check "the new program is in place" ((Get-FileHash $exe).Hash -eq (Get-FileHash $program).Hash)
Check "the new version is registered" ((Get-ItemProperty $key).DisplayVersion -eq $version)
Check "no Desktop shortcut came back" (-not (Test-Path $desktop))
Check "Start menu shortcuts exist" ((Get-ChildItem "$menu\*.lnk").Count -eq 2)
Check "NetCombine was started again" (Wait-Until 10 { Get-Process NetCombine -ErrorAction SilentlyContinue })
Start-Sleep 8
Check "it keeps running" ([bool](Get-Process NetCombine -ErrorAction SilentlyContinue))
Check "settings were kept" ((Get-Content "$data\config.json" -Raw) -match '"mode":\s*"equal"')
Stop-App

Write-Host "== Combine"
$p = Start-Process $exe "headless 20" -PassThru
$up = Wait-Until 12 { (Get-NetRoute -DestinationPrefix 0.0.0.0/1, 128.0.0.0/1 -ErrorAction SilentlyContinue).Count -ge 2 }
Check "the virtual adapter carries the traffic" $up
if ($up) {
    Start-Sleep 2
    curl.exe -s -o NUL --max-time 10 https://github.com
    Check "a website opens while combining" ($LASTEXITCODE -eq 0)
}
Check "it ends by itself" ($p.WaitForExit(60000) -and $p.ExitCode -eq 0)
Check "no routes are left" (-not (Get-NetRoute -DestinationPrefix 0.0.0.0/1, 128.0.0.0/1 -ErrorAction SilentlyContinue))
curl.exe -s -o NUL --max-time 20 https://github.com
Check "normal internet works afterwards" ($LASTEXITCODE -eq 0)

Write-Host "== Uninstall"
Check "uninstall succeeds" ((Run "$dir\Uninstall.exe" "--uninstall --quiet") -eq 0)
Check "the folder is gone" (Wait-Until 20 { -not (Test-Path $dir) })
Check "it is no longer registered" (-not (Test-Path $key))
Check "the shortcuts are gone" (-not (Test-Path $menu))

Write-Host "== Fresh install"
Check "Setup succeeds" ((Run $setup "--quiet") -eq 0)
Check "Desktop shortcut exists" (Test-Path $desktop)
Check "uninstall succeeds" ((Run "$dir\Uninstall.exe" "--uninstall --quiet") -eq 0)
Check "the folder is gone" (Wait-Until 20 { -not (Test-Path $dir) })
Check "Desktop shortcut is gone" (-not (Test-Path $desktop))

Check "nothing crashed" (-not (Test-Path "$data\crash.log") -or -not (Select-String "$data\crash.log" -Pattern "=== NetCombine $version" -Quiet))
Write-Host "== Log"; Get-Content "$data\netcombine.log" -Tail 40 -ErrorAction SilentlyContinue
if ($script:failed) { throw "$script:failed checks failed" }
