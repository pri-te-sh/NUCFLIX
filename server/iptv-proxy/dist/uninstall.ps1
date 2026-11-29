# Removes iptv-proxy, its startup task, firewall rules and folder (with its certificate).
#   powershell -ExecutionPolicy Bypass -File .\uninstall.ps1

#Requires -RunAsAdministrator
$TaskName = "iptv-proxy"
Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false -ErrorAction SilentlyContinue
Get-Process -Name "iptv-proxy" -ErrorAction SilentlyContinue | Stop-Process -Force
Get-NetFirewallRule -DisplayName "IPTV proxy (TCP *" -ErrorAction SilentlyContinue | Remove-NetFirewallRule
Get-NetFirewallRule -DisplayName "IPTV proxy HTTPS" -ErrorAction SilentlyContinue | Remove-NetFirewallRule
Start-Sleep -Seconds 1
Remove-Item -Recurse -Force (Join-Path $env:ProgramData "iptv-proxy") -ErrorAction SilentlyContinue
Write-Host "iptv-proxy removed."
