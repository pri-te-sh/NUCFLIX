# Installs or updates iptv-proxy as an always-on background task on this Windows PC.
# Run from an administrator PowerShell in the folder that holds this script:
#   powershell -ExecutionPolicy Bypass -File .\install.ps1
#
# Access: any device that uses the username and password of an allowed IPTV line can
# stream, from any network. The first install asks for that login (typed here, stored
# only as a salted hash). Devices on the home network and on Tailscale are also
# allowed without a login.
#
#   -AddLogin   add another allowed IPTV line
#   -SetLogin   replace the allowed lines with a new one
#   -NoLogin    turn login-based access off (allow list only)
#   -Domain     also serve HTTPS for this name (e.g. nucflix.example.com) with a free
#               Let's Encrypt certificate. The name must point at the home IP and the
#               router must forward TCP 443 to this PC. Kept for later runs; -Domain none
#               turns HTTPS off.

#Requires -RunAsAdministrator
param(
    [int]$Port = 47080,
    # IPTV provider base URL. Empty: read upstream.txt next to this script, else the saved one.
    [string]$Upstream = "",
    # Networks allowed WITHOUT a login: Tailscale, home LAN, this PC.
    [string]$Allow = "100.64.0.0/10,fd7a:115c:a1e0::/48,192.168.0.0/16,10.0.0.0/8,172.16.0.0/12,127.0.0.0/8,::1/128",
    # Optional secret path prefix that works from any IP, e.g. -Token "<secret>".
    [string]$Token = "",
    [string]$Domain = "",
    [int]$HttpsPort = 443,
    [switch]$AddLogin,
    [switch]$SetLogin,
    [switch]$NoLogin
)
$ErrorActionPreference = "Stop"
$TaskName = "iptv-proxy"
$RuleName = "IPTV proxy (TCP $Port)"
$Dir = Join-Path $env:ProgramData "iptv-proxy"
$Logins = Join-Path $Dir "logins.txt"
$UpstreamFile = Join-Path $Dir "upstream.txt"
$DomainFile = Join-Path $Dir "domain.txt"
$Certs = Join-Path $Dir "certs"

$exeName = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "iptv-proxy-arm64.exe" } else { "iptv-proxy.exe" }
$src = Join-Path $PSScriptRoot $exeName
if (-not (Test-Path $src)) { throw "Cannot find $exeName next to this script." }

Write-Host "Stopping any running copy..."
Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
Get-Process -Name "iptv-proxy", "iptv-proxy-arm64" -ErrorAction SilentlyContinue | Stop-Process -Force
Start-Sleep -Seconds 1

Write-Host "Copying program to $Dir..."
New-Item -ItemType Directory -Force -Path $Dir | Out-Null
$exe = Join-Path $Dir "iptv-proxy.exe"
Copy-Item -Force $src $exe
Unblock-File $exe
& $exe -version

# The provider URL stays out of the public repo: -Upstream, upstream.txt beside this
# script, or the copy saved by an earlier install.
if (-not $Upstream) {
    foreach ($f in @((Join-Path $PSScriptRoot "upstream.txt"), $UpstreamFile)) {
        if (Test-Path $f) { $Upstream = (Get-Content $f -TotalCount 1).Trim(); if ($Upstream) { break } }
    }
}
if (-not $Upstream) { $Upstream = (Read-Host "IPTV provider base URL (for example http://provider.example)").Trim() }
if ($Upstream -notmatch '^https?://[^\s"]+$') { throw "The provider URL must start with http:// or https://" }
Set-Content -Path $UpstreamFile -Value $Upstream -Encoding ascii

# HTTPS name: -Domain, else the one saved by an earlier install. "none" turns it off.
if (-not $Domain -and (Test-Path $DomainFile)) { $Domain = (Get-Content $DomainFile -TotalCount 1).Trim() }
if ($Domain -eq "none") { $Domain = ""; Remove-Item $DomainFile -ErrorAction SilentlyContinue }
if ($Domain) {
    if ($Domain -notmatch '^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$') { throw "-Domain must be a name like nucflix.example.com" }
    Set-Content -Path $DomainFile -Value $Domain -Encoding ascii
    # The certificate's private key lives here: SYSTEM and Administrators only.
    New-Item -ItemType Directory -Force -Path $Certs | Out-Null
    icacls $Certs /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F" | Out-Null
}

if (-not $NoLogin) {
    $needLogin = $SetLogin -or $AddLogin -or -not (Test-Path $Logins) -or
        -not (Get-Content $Logins -ErrorAction SilentlyContinue | Where-Object { $_ -match '^[0-9a-f]+:[0-9a-f]{64}$' })
    if ($needLogin) {
        Write-Host ""
        Write-Host "Enter the IPTV line login that is allowed to use the proxy."
        Write-Host "It is the same username and password you type into NucFlix / IPTV Smarters."
        $user = Read-Host "IPTV username"
        $secure = Read-Host "IPTV password" -AsSecureString
        $bstr = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secure)
        try { $pass = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($bstr) }
        finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($bstr) }
        if (-not $user -or -not $pass) { throw "Username and password must not be empty." }

        # Windows PowerShell pipes ASCII by default, which would mangle non-ASCII passwords.
        $OutputEncoding = New-Object System.Text.UTF8Encoding $false
        $line = ($user, $pass) -join "`n" | & $exe -hash-login
        $pass = $null
        if ($LASTEXITCODE -ne 0 -or -not $line) { throw "Could not hash the login." }

        if ($AddLogin -and (Test-Path $Logins)) {
            Add-Content -Path $Logins -Value $line -Encoding ascii
        } else {
            Set-Content -Path $Logins -Value $line -Encoding ascii
        }
        # Only SYSTEM and Administrators may read the file.
        icacls $Logins /inheritance:r /grant:r "*S-1-5-18:F" "*S-1-5-32-544:F" | Out-Null
        Write-Host "Login saved (as a salted hash) to $Logins"
    } else {
        Write-Host "Using the existing allowed login(s) in $Logins"
    }
}

$argLine = "-listen :$Port -upstream $Upstream -allow $Allow -log `"$Dir\iptv-proxy.log`""
if (-not $NoLogin) { $argLine += " -logins `"$Logins`"" }
if ($Token) { $argLine += " -token $Token" }
if ($Domain) { $argLine += " -tls-domain $Domain -tls-listen :$HttpsPort -tls-cache `"$Certs`"" }

Write-Host "Registering startup task '$TaskName' (runs as SYSTEM, restarts if it stops)..."
$action    = New-ScheduledTaskAction -Execute $exe -Argument $argLine -WorkingDirectory $Dir
$trigger   = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId "SYSTEM" -LogonType ServiceAccount -RunLevel Highest
$settings  = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
    -StartWhenAvailable -ExecutionTimeLimit ([TimeSpan]::Zero) `
    -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -MultipleInstances IgnoreNew
Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Principal $principal `
    -Settings $settings -Force | Out-Null

Write-Host "Opening Windows Firewall for TCP $Port..."
Get-NetFirewallRule -DisplayName $RuleName -ErrorAction SilentlyContinue | Remove-NetFirewallRule
New-NetFirewallRule -DisplayName $RuleName -Direction Inbound -Protocol TCP -LocalPort $Port `
    -Action Allow -Profile Any | Out-Null
$HttpsRule = "IPTV proxy HTTPS"
Get-NetFirewallRule -DisplayName $HttpsRule -ErrorAction SilentlyContinue | Remove-NetFirewallRule
if ($Domain) {
    Write-Host "Opening Windows Firewall for TCP $HttpsPort (HTTPS)..."
    New-NetFirewallRule -DisplayName $HttpsRule -Direction Inbound -Protocol TCP -LocalPort $HttpsPort `
        -Action Allow -Profile Any | Out-Null
}

Write-Host "Starting..."
Start-ScheduledTask -TaskName $TaskName
Start-Sleep -Seconds 2
try {
    $r = Invoke-WebRequest -UseBasicParsing -TimeoutSec 5 "http://127.0.0.1:$Port/_status"
    Write-Host ""
    Write-Host $r.Content
    $started = Get-Content (Join-Path $Dir "iptv-proxy.log") -Tail 20 | Select-String "listening on" | Select-Object -Last 1
    if ($started) { Write-Host $started.Line }
    Write-Host "Installed. Log file: $Dir\iptv-proxy.log"
    Write-Host "Dashboard: http://localhost:$Port/_ui/  (from outside the home: http://<home IP>:$Port/_ui/ with your IPTV login)"
    if ($Domain) {
        $sfx = if ($HttpsPort -eq 443) { "" } else { ":$HttpsPort" }
        Write-Host "Web app: https://$Domain$sfx/  (the certificate arrives within a minute; see the log for 'TLS certificate')"
        Start-Sleep -Seconds 4
        $tls = Get-Content (Join-Path $Dir "iptv-proxy.log") -Tail 20 | Select-String "TLS certificate" | Select-Object -Last 1
        if ($tls) { Write-Host $tls.Line }
    }
} catch {
    Write-Warning "The proxy did not answer on port $Port. Check $Dir\iptv-proxy.log"
}
