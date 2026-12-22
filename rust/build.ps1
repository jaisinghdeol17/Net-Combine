# Builds NetCombine and its Setup for x64 and ARM64 into rust\dist.
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
$env:PATH = "$env:USERPROFILE\.cargo\bin;$env:PATH"
New-Item -ItemType Directory -Force dist | Out-Null

& cargo test --workspace
if ($LASTEXITCODE -ne 0) { exit 1 }
& cargo clippy --workspace --all-targets -- -D warnings
if ($LASTEXITCODE -ne 0) { exit 1 }

# Both processor types at the same time, each in its own folder.
$build = {
    param($root, $target, $suffix)
    Set-Location $root
    $dir = "target\$suffix-release"
    & cmd /c "cargo build --release --target $target --target-dir $dir -p netcombine 2>&1"
    if ($LASTEXITCODE -ne 0) { throw "NetCombine for $target failed" }
    $tail = if ($suffix -eq "arm64") { "-arm64" } else { "" }
    Copy-Item "$dir\$target\release\netcombine.exe" "dist\NetCombine$tail.exe"
    # Setup carries the finished program inside it.
    $env:NETCOMBINE_EXE = (Resolve-Path "dist\NetCombine$tail.exe").Path
    & cmd /c "cargo build --release --target $target --target-dir $dir -p netcombine-setup 2>&1"
    if ($LASTEXITCODE -ne 0) { throw "Setup for $target failed" }
    Copy-Item "$dir\$target\release\netcombine-setup.exe" "dist\NetCombine-Setup$tail.exe"
}
$jobs = @(
    Start-Job $build -ArgumentList $PSScriptRoot, "x86_64-pc-windows-msvc", "x64"
    Start-Job $build -ArgumentList $PSScriptRoot, "aarch64-pc-windows-msvc", "arm64"
)
$jobs | Wait-Job | Receive-Job
if ($jobs.State -contains "Failed") { exit 1 }

Get-ChildItem dist\*.exe | Get-FileHash | ForEach-Object { "$($_.Hash.ToLower())  $(Split-Path $_.Path -Leaf)" } | Set-Content dist\SHA256SUMS.txt -Encoding ascii
Get-Item dist\* | Select-Object Name, Length
