#Requires -Version 5.1
<#
.SYNOPSIS
    Global updater for AgentPassage (apx), the official ACP registry, and all installed CLIs/adapters.
.EXAMPLE
    .\scripts\update-all.ps1
    .\scripts\update-all.ps1 -Check
    .\scripts\update-all.ps1 -Yes -Tools agy,claude
#>
[CmdletBinding()]
param(
    [switch]$Check,
    [switch]$Yes,
    [switch]$Force,
    [switch]$NoApx,
    [switch]$NoTools,
    [switch]$NoRegistry,
    [switch]$NoRestart,
    [switch]$CloseOld,
    [string[]]$Tools = @()
)

$ErrorActionPreference = "Stop"

$Repo = if ($env:APX_REPO) { $env:APX_REPO } else { "bberka/agentpassage" }
$Branch = if ($env:APX_BRANCH) { $env:APX_BRANCH } else { "main" }
$InstallDir = if ($env:APX_INSTALL_DIR) { $env:APX_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA "apx\bin" }

function Find-ApxBinary {
    $cmd = Get-Command apx -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    $fallback = Join-Path $InstallDir "apx.exe"
    if (Test-Path $fallback) { return $fallback }
    return $null
}

$ApxBin = Find-ApxBinary
$Failed = $false

if (-not $NoApx) {
    Write-Host "==> Updating apx..."
    if ($ApxBin) {
        $apxArgs = @("update")
        if ($Check) { $apxArgs += "--check" }
        if ($Yes) { $apxArgs += "--yes" }
        if ($Force) { $apxArgs += "--force" }
        if ($NoRestart) { $apxArgs += "--no-restart" }
        if ($CloseOld) { $apxArgs += "--close-old" }

        & $ApxBin @apxArgs
        if ($LASTEXITCODE -ne 0) {
            Write-Warning "apx self-update exited with code $LASTEXITCODE; continuing with tool updates."
            $Failed = $true
        }
    } elseif ($Check) {
        Write-Host "apx is not installed yet (would install via install.ps1)."
    } else {
        Write-Host "apx not found on PATH; running install.ps1..."
        $localInstaller = if ($PSScriptRoot) { Join-Path (Split-Path $PSScriptRoot -Parent) "install.ps1" } else { $null }
        if ($localInstaller -and (Test-Path $localInstaller)) {
            & $localInstaller
        } else {
            Invoke-Expression (Invoke-RestMethod -Uri "https://raw.githubusercontent.com/$Repo/$Branch/install.ps1")
        }
        $ApxBin = Find-ApxBinary
    }
}

if (-not $NoTools) {
    Write-Host ""
    Write-Host "==> Updating ACP registry, CLIs, and adapters..."
    if (-not $ApxBin) {
        Write-Error "apx binary not found; cannot update CLIs/tools."
        exit 1
    }
    $toolArgs = @("update", "tools")
    if ($Check) { $toolArgs += "--check" }
    if ($Yes) { $toolArgs += "--yes" }
    if ($NoRegistry) { $toolArgs += "--no-registry" }
    foreach ($t in $Tools) {
        if ($t -and $t.Trim() -ne "") {
            $toolArgs += $t.Trim()
        }
    }

    & $ApxBin @toolArgs
    if ($LASTEXITCODE -ne 0) {
        $Failed = $true
    }
}

Write-Host ""
if ($Failed) {
    Write-Error "Global update completed with errors."
    exit 1
}
Write-Host "Global update complete."
