#Requires -Version 5.1
$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocolType -bor [Net.SecurityProtocolType]::Tls12

$Repo = if ($env:APX_REPO) { $env:APX_REPO } else { "bberka/agentpassage" }
$Branch = if ($env:APX_BRANCH) { $env:APX_BRANCH } else { "main" }
$InstallDir = if ($env:APX_INSTALL_DIR) { $env:APX_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA "apx\bin" }
$MinGoMajor = 1
$MinGoMinor = 24

function Refresh-SessionPath {
    $parts = @()
    foreach ($scope in @("Machine", "User")) {
        $val = [Environment]::GetEnvironmentVariable("Path", $scope)
        if ($val) {
            $parts += ($val -split ";" | Where-Object { $_ -ne "" })
        }
    }
    if ($env:Path) {
        $parts += ($env:Path -split ";" | Where-Object { $_ -ne "" })
    }
    $seen = @{}
    $unique = @()
    foreach ($p in $parts) {
        $key = $p.TrimEnd("\").ToLowerInvariant()
        if (-not $seen.ContainsKey($key)) {
            $seen[$key] = $true
            $unique += $p
        }
    }
    $env:Path = $unique -join ";"
}

function Find-GoBinary {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }

    Refresh-SessionPath
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }

    $candidates = @()
    if ($env:ProgramFiles) { $candidates += Join-Path $env:ProgramFiles "Go\bin\go.exe" }
    if (${env:ProgramFiles(x86)}) { $candidates += Join-Path ${env:ProgramFiles(x86)} "Go\bin\go.exe" }
    if ($env:LOCALAPPDATA) { $candidates += Join-Path $env:LOCALAPPDATA "Programs\Go\bin\go.exe" }
    if ($env:USERPROFILE) { $candidates += Join-Path $env:USERPROFILE "scoop\apps\go\current\bin\go.exe" }
    if ($env:ChocolateyInstall) { $candidates += Join-Path $env:ChocolateyInstall "bin\go.exe" }

    foreach ($c in $candidates) {
        if (Test-Path $c) { return $c }
    }
    return $null
}

function Test-GoVersion {
    param([string]$GoExe)
    $out = "$(& $GoExe version 2>$null)"
    if ($LASTEXITCODE -ne 0 -or $out -notmatch "go(\d+)\.(\d+)") {
        return $false
    }
    $major = [int]$Matches[1]
    $minor = [int]$Matches[2]
    return ($major -gt $MinGoMajor) -or ($major -eq $MinGoMajor -and $minor -ge $MinGoMinor)
}

function Get-GoArch {
    $arch = $null
    try {
        $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
    } catch {
        $arch = ""
    }
    if (-not $arch) { $arch = "$env:PROCESSOR_ARCHITECTURE".ToLowerInvariant() }
    switch ($arch) {
        "x64"   { return "amd64" }
        "amd64" { return "amd64" }
        "arm64" { return "arm64" }
        default { throw "Unsupported Windows architecture for Go download: $arch" }
    }
}

function Install-PortableGo {
    param([string]$DestDir)
    $arch = Get-GoArch
    Write-Host "Fetching latest Go release metadata for windows/$arch..."
    $releases = Invoke-RestMethod -Uri "https://go.dev/dl/?mode=json" -UseBasicParsing
    $targetFile = $null
    $targetVersion = $null
    foreach ($rel in $releases) {
        if (-not $rel.stable) { continue }
        if ($rel.version -notmatch "^go(\d+)\.(\d+)") { continue }
        $major = [int]$Matches[1]
        $minor = [int]$Matches[2]
        if (-not (($major -gt $MinGoMajor) -or ($major -eq $MinGoMajor -and $minor -ge $MinGoMinor))) { continue }
        $f = $rel.files | Where-Object { $_.os -eq "windows" -and $_.arch -eq $arch -and $_.kind -eq "archive" } | Select-Object -First 1
        if ($f) {
            $targetFile = $f
            $targetVersion = $rel.version
            break
        }
    }
    if (-not $targetFile) {
        throw "Could not find a Go $MinGoMajor.$MinGoMinor+ archive for windows/$arch on https://go.dev/dl/"
    }

    $zipUrl = "https://go.dev/dl/$($targetFile.filename)"
    $zipPath = Join-Path $DestDir $targetFile.filename
    Write-Host "Downloading temporary Go toolchain ($targetVersion, windows/$arch)..."
    Invoke-WebRequest -Uri $zipUrl -OutFile $zipPath -UseBasicParsing

    if ($targetFile.sha256) {
        $actualHash = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
        $expectedHash = $targetFile.sha256.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "SHA256 mismatch for $($targetFile.filename): expected $expectedHash, got $actualHash"
        }
    }

    Write-Host "Extracting Go toolchain..."
    $extractRoot = Join-Path $DestDir "go-toolchain"
    New-Item -ItemType Directory -Path $extractRoot -Force | Out-Null
    try {
        Add-Type -AssemblyName System.IO.Compression.FileSystem
        [System.IO.Compression.ZipFile]::ExtractToDirectory($zipPath, $extractRoot)
    } catch {
        Expand-Archive -Path $zipPath -DestinationPath $extractRoot -Force
    }
    $goExe = Join-Path $extractRoot "go\bin\go.exe"
    if (-not (Test-Path $goExe)) {
        throw "Extracted Go archive did not contain $goExe"
    }
    return $goExe
}

$Tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("apx-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $Tmp -Force | Out-Null

try {
    $GoExe = Find-GoBinary
    if (-not $GoExe -or -not (Test-GoVersion $GoExe)) {
        if ($GoExe) {
            $oldVer = "$(& $GoExe version 2>$null)".Trim()
            Write-Host "Found $oldVer, which is older than Go $MinGoMajor.$MinGoMinor+; using a temporary Go toolchain."
        } else {
            Write-Host "Go ($MinGoMajor.$MinGoMinor+) not found; using a temporary Go toolchain."
        }
        $GoExe = Install-PortableGo -DestDir $Tmp
    }

    $SrcDir = Join-Path $Tmp "src"
    if (Get-Command git -ErrorAction SilentlyContinue) {
        Write-Host "Cloning AgentPassage ($Repo@$Branch)..."
        git clone --depth 1 --branch $Branch "https://github.com/$Repo.git" $SrcDir | Out-Null
    } else {
        $ZipUrl = "https://github.com/$Repo/archive/refs/heads/$Branch.zip"
        $ZipPath = Join-Path $Tmp "src.zip"
        Write-Host "Downloading AgentPassage source from $ZipUrl..."
        Invoke-WebRequest -Uri $ZipUrl -OutFile $ZipPath -UseBasicParsing
        Expand-Archive -Path $ZipPath -DestinationPath $Tmp -Force
        $Extracted = Get-ChildItem -Path $Tmp -Directory | Where-Object { $_.Name -ne "src" -and $_.Name -ne "go-toolchain" } | Select-Object -First 1
        Move-Item -Path $Extracted.FullName -Destination $SrcDir
    }

    Write-Host "Building apx.exe..."
    $OutExe = Join-Path $Tmp "apx.exe"
    $Commit = ""
    if (Test-Path (Join-Path $SrcDir ".git")) {
        $Commit = "$(& git -C $SrcDir rev-parse --short HEAD 2>$null)".Trim()
        if ($LASTEXITCODE -ne 0) { $Commit = "" }
    }
    Push-Location $SrcDir
    try {
        $env:CGO_ENABLED = "0"
        & $GoExe build -trimpath -ldflags="-s -w -X github.com/bberka/agentpassage/internal/gateway.Commit=$Commit" -o $OutExe ./cmd/apx
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed with exit code $LASTEXITCODE"
        }
    } finally {
        Pop-Location
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $TargetExe = Join-Path $InstallDir "apx.exe"
    $OldExe = Join-Path $InstallDir "apx.exe.old"

    if (Test-Path $OldExe) { Remove-Item $OldExe -Force -ErrorAction SilentlyContinue }
    if (Test-Path $TargetExe) {
        try {
            Move-Item -Path $TargetExe -Destination $OldExe -Force
        } catch {
            # If locked, try stopping service first
            & $TargetExe service stop 2>$null | Out-Null
            Start-Sleep -Milliseconds 500
            Move-Item -Path $TargetExe -Destination $OldExe -Force
        }
    }
    Move-Item -Path $OutExe -Destination $TargetExe -Force
    Remove-Item $OldExe -Force -ErrorAction SilentlyContinue

    # Add InstallDir to user PATH if not already present
    $UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $PathParts = @()
    if ($UserPath) { $PathParts = $UserPath -split ";" | Where-Object { $_ -ne "" } }
    if ($PathParts -notcontains $InstallDir) {
        $NewPath = ($PathParts + $InstallDir) -join ";"
        [Environment]::SetEnvironmentVariable("Path", $NewPath, "User")
        $env:Path = "$InstallDir;$env:Path"
        Write-Host "Added $InstallDir to your User PATH."
    }

    Write-Host "Installed apx to $TargetExe"

    # Restart background service if already installed
    $SvcStatus = (& $TargetExe service status 2>$null) -join "`n"
    if ($SvcStatus -match "Installed:\s*true") {
        Write-Host "Restarting apx background service..."
        & $TargetExe service restart | Out-Null
    }

    Write-Host ""
    Write-Host "Run 'apx' to open the TUI, or 'apx service install --auto-start' to run in the background."
} finally {
    Remove-Item -Path $Tmp -Recurse -Force -ErrorAction SilentlyContinue
}
