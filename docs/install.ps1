# Laser Upload: Installation auf einem Windows-Rechner.
# Wird von "LaserUpload-Setup.cmd" aufgerufen (Download im Dashboard). Die Setup-Datei setzt
# LU_CLIENT_ID / LU_CLIENT_SECRET (Desktop-Client aus Google Cloud), damit rclone die eigene Anmeldung nutzt.
$ErrorActionPreference = 'Stop'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
$repo = 'LaserStudios/laser-upload'
$dir = Join-Path $env:LOCALAPPDATA 'LaserUpload'
New-Item -ItemType Directory -Path $dir -Force | Out-Null
$tmp = Join-Path $env:TEMP ('laser-upload-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp -Force | Out-Null
$hdr = @{ 'User-Agent' = 'laser-upload-installer' }

Write-Host 'Lade Laser Upload herunter ...' -ForegroundColor Cyan
$zip = Join-Path $tmp 'lu.zip'
$fromRelease = $false
try {
  $rel = Invoke-RestMethod -Uri "https://api.github.com/repos/$repo/releases/latest" -Headers $hdr -TimeoutSec 30
  $asset = @($rel.assets | Where-Object { $_.name -eq 'laser-upload.zip' }) | Select-Object -First 1
  if ($asset) { Invoke-WebRequest -Uri $asset.browser_download_url -OutFile $zip -UseBasicParsing; $fromRelease = $true }
} catch {}
if (-not $fromRelease) {
  Invoke-WebRequest -Uri "https://github.com/$repo/archive/refs/heads/main.zip" -OutFile $zip -UseBasicParsing
}
Expand-Archive -LiteralPath $zip -DestinationPath $tmp -Force
$src = (Get-ChildItem -LiteralPath $tmp -Recurse -Filter 'laser-upload.ps1' | Select-Object -First 1).DirectoryName
Get-ChildItem -LiteralPath $src -File | ForEach-Object { Copy-Item -LiteralPath $_.FullName -Destination (Join-Path $dir $_.Name) -Force }
Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue

if ($env:LU_CLIENT_ID) {
  $c = @{ client_id = $env:LU_CLIENT_ID; client_secret = $env:LU_CLIENT_SECRET } | ConvertTo-Json
  [IO.File]::WriteAllText((Join-Path $dir 'client.json'), $c, (New-Object System.Text.UTF8Encoding($false)))
}

# Desktop shortcut
try {
  $ws = New-Object -ComObject WScript.Shell
  $lnk = $ws.CreateShortcut((Join-Path ([Environment]::GetFolderPath('Desktop')) 'Laser Upload.lnk'))
  $lnk.TargetPath = Join-Path $dir 'laser-upload.cmd'
  $lnk.WorkingDirectory = $dir
  $lnk.IconLocation = 'shell32.dll,238'
  $lnk.Save()
} catch {}

Write-Host ('Installiert in ' + $dir + '. Auf dem Desktop liegt jetzt "Laser Upload".') -ForegroundColor Green
& powershell.exe -NoProfile -ExecutionPolicy Bypass -File (Join-Path $dir 'laser-upload.ps1') -Setup
& powershell.exe -NoProfile -ExecutionPolicy Bypass -File (Join-Path $dir 'laser-upload.ps1') -NoUpdate
