$ErrorActionPreference = "Stop"

$env:PATH = "C:\Program Files\Go\bin;" + $env:PATH
$env:CGO_ENABLED = "0"
# x86-64-v2 (SSE4.2/POPCNT): every CPU that runs Windows 11, and nearly every 64-bit PC since 2009.
$env:GOAMD64 = "v2"
# Profile-guided optimization: go build picks up cmd/netcombine/default.pgo automatically (-pgo=auto).
# The bundled profile comes from BenchmarkTCPDownload (~5% faster downloads). For a profile of real
# traffic, run elevated while combining:  NetCombine.exe -cpuprofile cmd\netcombine\default.pgo

Write-Host "Generating app icon resource..."
go run ./cmd/genicon
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$target = "NetCombine.exe"
$running = Get-Process -Name "NetCombine" -ErrorAction SilentlyContinue
if ($running) {
    $target = "NetCombine-new.exe"
    Write-Host "Note: NetCombine.exe is currently running (PID $($running.Id -join ',')). Building to $target..."
}

Write-Host "Building single-binary native $target..."
go build -trimpath -ldflags="-H windowsgui -s -w" -o $target ./cmd/netcombine
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Packaging NetCombine installer payload & UAC resource..."
go run ./cmd/geninstaller $target
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Running go vet..."
go vet ./...
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host "Running unit tests..."
go test -count=1 -v ./...
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$setupTarget = "NetCombine-Setup.exe"
$setupRunning = Get-Process -Name "NetCombine-Setup" -ErrorAction SilentlyContinue
if ($setupRunning) {
    $setupTarget = "NetCombine-Setup-new.exe"
    Write-Host "Note: NetCombine-Setup.exe is currently running. Building to $setupTarget..."
}

Write-Host "Building native Windows installer $setupTarget..."
go build -trimpath -ldflags="-H windowsgui -s -w" -o $setupTarget ./cmd/installer
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Get-Item $target, $setupTarget | Select-Object Name, Length, LastWriteTime
