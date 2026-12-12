$ErrorActionPreference = "Stop"

$env:PATH = "C:\Program Files\Go\bin;" + $env:PATH
$env:CGO_ENABLED = "0"
# Baseline x86-64 (GOAMD64=v1) so the x64 build runs on every 64-bit Intel and AMD CPU.
$env:GOAMD64 = "v1"
# Profile-guided optimization: go build picks up cmd/netcombine/default.pgo automatically (-pgo=auto).
# The bundled profile comes from BenchmarkTCPDownload (~5% faster downloads). For a profile of real
# traffic, run elevated while combining:  NetCombine.exe -cpuprofile cmd\netcombine\default.pgo

$ldflags = "-H windowsgui -s -w"

# Output names per architecture: x64 keeps the classic names, ARM64 gets an -arm64 suffix.
function Get-OutputName([string]$base, [string]$arch) {
    $name = if ($arch -eq "amd64") { "$base.exe" } else { "$base-$arch.exe" }
    $proc = [IO.Path]::GetFileNameWithoutExtension($name)
    if (Get-Process -Name $proc -ErrorAction SilentlyContinue) {
        $alt = $name -replace '\.exe$', '-new.exe'
        Write-Host "Note: $name is currently running. Building to $alt..."
        return $alt
    }
    return $name
}

function Invoke-Go {
    & go @args
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}

Write-Host "Generating app icon and manifest resources (x64 + ARM64)..."
Invoke-Go run ./cmd/genicon

$outputs = @()
foreach ($arch in @("amd64", "arm64")) {
    $app = Get-OutputName "NetCombine" $arch
    Write-Host "Building $app ($arch)..."
    $env:GOARCH = $arch
    Invoke-Go build -trimpath "-ldflags=$ldflags" -o $app ./cmd/netcombine
    Remove-Item Env:GOARCH

    Write-Host "Packaging $arch installer payload & UAC resource..."
    Invoke-Go run ./cmd/geninstaller $app $arch
    $outputs += $app
}

Write-Host "Running go vet (x64 and ARM64)..."
Invoke-Go vet ./...
$env:GOARCH = "arm64"; Invoke-Go vet ./...; Remove-Item Env:GOARCH

Write-Host "Running unit tests..."
Invoke-Go test -count=1 -v ./...

foreach ($arch in @("amd64", "arm64")) {
    $setup = Get-OutputName "NetCombine-Setup" $arch
    Write-Host "Building installer $setup ($arch)..."
    $env:GOARCH = $arch
    Invoke-Go build -trimpath "-ldflags=$ldflags" -o $setup ./cmd/installer
    Remove-Item Env:GOARCH
    $outputs += $setup
}

Get-Item $outputs | Select-Object Name, Length, LastWriteTime
