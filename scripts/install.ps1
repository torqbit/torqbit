# Torqbit installer for Windows (PowerShell 5.1 or later).
# Served at https://get.torqbit.com/install.ps1:
#
#   irm https://get.torqbit.com/install.ps1 | iex
#
# It downloads the latest GitHub release for this CPU (amd64 or arm64),
# verifies its SHA-256 checksum, installs torqbit.exe for the current user
# (no administrator rights needed) and adds it to the user PATH.
#
# Options, as environment variables set before running:
#   $env:TORQBIT_VERSION      = "v1.2.0"           # default: latest
#   $env:TORQBIT_INSTALL_DIR  = "C:\tools\torqbit"  # default: %LOCALAPPDATA%\Programs\torqbit
#   $env:TORQBIT_REPO         = "torqbit/torqbit"
#   $env:TORQBIT_DOWNLOAD_URL = "https://mirror.example.com/releases"  # default: GitHub
#
# Everything runs inside a script block invoked on the last line, so a
# partially downloaded script runs nothing.

& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # Invoke-WebRequest is much faster without the progress bar
    # PowerShell 5.1 may default to TLS 1.0, which GitHub rejects.
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $repo = if ($env:TORQBIT_REPO) { $env:TORQBIT_REPO } else { 'torqbit/torqbit' }
    $binary = 'torqbit'

    # Save-WithProgress URL FILE: downloads in chunks and draws a progress bar.
    # Invoke-WebRequest's own bar makes downloads many times slower on
    # PowerShell 5.1, so it stays off and this one updates at most once per percent.
    function Save-WithProgress([string]$url, [string]$file) {
        $req = [Net.HttpWebRequest]::Create($url)
        $req.UserAgent = 'torqbit-installer'
        $resp = $req.GetResponse()
        try {
            $total = $resp.ContentLength
            $in = $resp.GetResponseStream()
            $out = [IO.File]::Create($file)
            try {
                $buf = New-Object byte[] 65536
                $done = [long]0
                $shown = -1
                $activity = "Downloading $(Split-Path -Leaf $file)"
                while (($n = $in.Read($buf, 0, $buf.Length)) -gt 0) {
                    $out.Write($buf, 0, $n)
                    $done += $n
                    if ($total -gt 0) {
                        $pct = [int][Math]::Floor($done * 100 / $total)
                        if ($pct -ne $shown) {
                            $shown = $pct
                            $status = '{0:N1} of {1:N1} MB' -f ($done / 1MB), ($total / 1MB)
                            Write-Progress -Activity $activity -Status $status -PercentComplete $pct
                        }
                    }
                }
            } finally {
                $out.Close()
                $in.Close()
            }
        } finally {
            $resp.Close()
        }
    }

    function Fail([string]$msg) {
        Write-Host "torqbit install: error: $msg" -ForegroundColor Red
        throw $msg
    }

    # CPU architecture. PROCESSOR_ARCHITEW6432 is set when a 32-bit shell runs on 64-bit Windows.
    $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = switch ($cpu) {
        'AMD64' { 'amd64' }
        'ARM64' { 'arm64' }
        default { Fail "unsupported CPU architecture: $cpu (builds exist for amd64 and arm64)" }
    }

    $version = $env:TORQBIT_VERSION
    if (-not $version -or $version -eq 'latest') {
        $version = $null
        # The /releases/latest page redirects to /releases/tag/<tag>; reading the
        # redirect avoids the GitHub API's 60 requests/hour limit.
        try {
            $req = [Net.HttpWebRequest]::Create("https://github.com/$repo/releases/latest")
            $req.Method = 'HEAD'
            $req.AllowAutoRedirect = $false
            $req.UserAgent = 'torqbit-installer'
            $resp = $req.GetResponse()
            try {
                $location = $resp.Headers['Location']
                if ($location -match '/releases/tag/([^/?#]+)$') { $version = $Matches[1] }
            } finally { $resp.Close() }
        } catch { }
        if (-not $version) {
            try {
                $release = Invoke-RestMethod -UseBasicParsing -Headers @{ 'User-Agent' = 'torqbit-installer' } `
                    -Uri "https://api.github.com/repos/$repo/releases/latest"
                $version = $release.tag_name
            } catch {
                Fail "could not find a release of $repo. Is one published at https://github.com/$repo/releases ?"
            }
        }
        if (-not $version) { Fail "could not determine the latest release of $repo" }
    }
    if (-not $version.StartsWith('v')) { $version = "v$version" }
    $num = $version.Substring(1)

    $name = "${binary}_${num}_windows_${arch}"
    $base = if ($env:TORQBIT_DOWNLOAD_URL) { $env:TORQBIT_DOWNLOAD_URL.TrimEnd('/') } else { "https://github.com/$repo/releases" }
    $base = "$base/download/$version"

    $dir = if ($env:TORQBIT_INSTALL_DIR) { $env:TORQBIT_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\torqbit' }
    $tmp = Join-Path ([IO.Path]::GetTempPath()) ("torqbit-" + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp -Force | Out-Null

    try {
        Write-Host "Installing torqbit $version for windows/$arch"
        $zip = Join-Path $tmp "$name.zip"
        $sums = Join-Path $tmp 'checksums.txt'
        try {
            $ProgressPreference = 'Continue'
            Save-WithProgress "$base/$name.zip" $zip
        } catch {
            Fail "download failed: $base/$name.zip (does release $version have a windows/$arch build?)"
        } finally {
            Write-Progress -Activity "Downloading $name.zip" -Completed
            $ProgressPreference = 'SilentlyContinue'
        }
        try {
            Invoke-WebRequest -UseBasicParsing -Uri "$base/${binary}_${num}_checksums.txt" -OutFile $sums
        } catch {
            Fail "download failed: $base/${binary}_${num}_checksums.txt"
        }

        $want = $null
        foreach ($line in Get-Content $sums) {
            $parts = $line -split '\s+', 2
            if ($parts.Count -eq 2 -and $parts[1].TrimStart('*') -eq "$name.zip") { $want = $parts[0].ToLower() }
        }
        if (-not $want) { Fail "$name.zip is not listed in the release checksums" }
        $got = (Get-FileHash -Algorithm SHA256 -Path $zip).Hash.ToLower()
        if ($got -ne $want) { Fail "checksum mismatch for $name.zip (expected $want, got $got)" }

        Expand-Archive -Path $zip -DestinationPath $tmp -Force
        $exe = Join-Path $tmp "$name\$binary.exe"
        if (-not (Test-Path $exe)) { Fail "archive does not contain $name\$binary.exe" }

        New-Item -ItemType Directory -Path $dir -Force | Out-Null
        $target = Join-Path $dir "$binary.exe"
        try {
            Copy-Item -Path $exe -Destination $target -Force
        } catch {
            Fail "could not write $target. If torqbit is running, stop it and run the installer again."
        }

        # Add the directory to the user PATH (persistent) and to this session.
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        $entries = @($userPath -split ';' | Where-Object { $_ })
        if ($entries -notcontains $dir) {
            [Environment]::SetEnvironmentVariable('Path', (($entries + $dir) -join ';'), 'User')
            Write-Host "Added $dir to your user PATH. Open a new terminal to use it everywhere."
        }
        if (($env:Path -split ';') -notcontains $dir) { $env:Path = "$env:Path;$dir" }

        $installed = & $target version 2>$null
        if (-not $installed) { $installed = "torqbit $version" }
        Write-Host "Installed $installed to $target"
        Write-Host @'

Next steps

  Audit from the terminal, without the web interface:
    torqbit audit --demo       # a report from built-in demo data
    torqbit audit              # a report of your own cloud accounts

  Start the server and web interface with demo data:
    torqbit serve --demo --data-dir .\torqbit-demo
    # open http://127.0.0.1:8081 and sign in with the password in
    # .\torqbit-demo\admin-password

  Connect your cloud accounts (read-only access is enough):
    AWS           https://torqbit.com/docs/credentials/aws-gcp#aws
    Google Cloud  https://torqbit.com/docs/credentials/aws-gcp#gcp
    Azure         https://torqbit.com/docs/credentials/azure
'@
    } finally {
        Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
    }
}
