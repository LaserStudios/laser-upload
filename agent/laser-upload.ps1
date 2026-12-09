<#
  Laser Upload Agent - Laser Studios
  Lädt große Drehs von mehreren Rechnern gleichzeitig in Kunden-Drive-Ordner hoch, ohne Doppelungen.
  Koordination über den Ordner "_laser-upload" im Workspace-Drive.

  Doppelklick auf laser-upload.cmd öffnet das Menü. Ohne Menü:
    laser-upload.cmd -Run                     alle Projekte dieses Rechners hochladen, bis alles fertig ist
    laser-upload.cmd -NewProject -Source "N:\2026\Dreh" -Folder "<Drive-Link>" [-Name X] [-SubFolder Y]
    laser-upload.cmd -Join [-Project ID] [-Path "D:\Kopie\Dreh"]
    laser-upload.cmd -Status
    laser-upload.cmd -Setup                   rclone prüfen/installieren und Google-Anmeldung einrichten
  Optionen: -Transfers 4  -BwLimit 8M  -SizeOnly (nur Größen prüfen statt Prüfsummen)  -NoUpdate
#>
[CmdletBinding()]
param(
  [switch]$Setup,
  [switch]$NewProject,
  [string]$Source,
  [string]$Folder,
  [string]$Name,
  [string]$SubFolder,
  [switch]$Join,
  [string]$Project,
  [string]$Path,
  [switch]$Run,
  [switch]$Status,
  [switch]$NoUpdate,
  [int]$Transfers = 4,
  [string]$BwLimit,
  [switch]$SizeOnly
)

$ErrorActionPreference = 'Continue'
try { [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false) } catch {}
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

# ------------------------------------------------------------------ settings
$LU = @{
  Repo          = 'LaserStudios/laser-upload'
  AppDir        = $PSScriptRoot
  DataDir       = (Join-Path $env:APPDATA 'laser-upload')
  Hub           = '_laser-upload'
  Domain        = 'laser-studios.de'
  UnitBytes     = 4GB          # Paketgröße: so viel reserviert ein Rechner auf einmal
  UnitFiles     = 300
  ClaimStaleMin = 10           # Reservierung ohne Lebenszeichen verfällt nach 10 min
  ClaimBeatSec  = 120
  Excludes      = @('Thumbs.db', 'desktop.ini', '.DS_Store', '._*', '#recycle', '@eaDir', '$RECYCLE.BIN', 'System Volume Information')
}
$LU.CfgFile = Join-Path $LU.DataDir 'config.json'
$LU.LogFile = Join-Path $LU.DataDir 'rclone.log'
$LU.TmpDir  = Join-Path $LU.DataDir 'tmp'
foreach ($dd in $LU.DataDir, $LU.TmpDir) { if (-not (Test-Path -LiteralPath $dd)) { New-Item -ItemType Directory -Path $dd -Force | Out-Null } }
$AgentVersion = '0.0.0'
$vf = Join-Path $LU.AppDir 'VERSION'
if (Test-Path -LiteralPath $vf) { $AgentVersion = (Get-Content -LiteralPath $vf -Raw).Trim() }
$Utf8 = New-Object System.Text.UTF8Encoding($false)

function Say([string]$t, [string]$c = 'Gray') { Write-Host ((Get-Date).ToString('HH:mm:ss') + '  ' + $t) -ForegroundColor $c }

# ------------------------------------------------------------------ local config
function Get-LuConfig {
  $c = $null
  if (Test-Path -LiteralPath $LU.CfgFile) { try { $c = Get-Content -LiteralPath $LU.CfgFile -Raw -Encoding UTF8 | ConvertFrom-Json } catch {} }
  if (-not $c) { $c = [pscustomobject]@{} }
  foreach ($k in 'remote', 'machine') { if (-not ($c.PSObject.Properties.Name -contains $k)) { $c | Add-Member -NotePropertyName $k -NotePropertyValue '' } }
  if (-not ($c.PSObject.Properties.Name -contains 'projects')) { $c | Add-Member -NotePropertyName projects -NotePropertyValue ([pscustomobject]@{}) }
  if (-not $c.remote) { $c.remote = 'ws' }
  if (-not $c.machine) { $c.machine = ($env:COMPUTERNAME -replace '[^A-Za-z0-9_\-]', '_') }
  return $c
}
function Save-LuConfig($c) { [IO.File]::WriteAllText($LU.CfgFile, ($c | ConvertTo-Json -Depth 6), $Utf8) }
$Cfg = Get-LuConfig
$Rem = [string]$Cfg.remote
$Me = [string]$Cfg.machine
$HubRoot = $Rem + ':' + $LU.Hub

# ------------------------------------------------------------------ rclone
function Get-RcloneExe {
  $cmd = Get-Command rclone -ErrorAction SilentlyContinue
  if ($cmd) { return $cmd.Source }
  $cands = @(Get-ChildItem -Path (Join-Path $env:LOCALAPPDATA 'Microsoft\WinGet\Packages') -Filter rclone.exe -Recurse -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending)
  if ($cands.Count) { return $cands[0].FullName }
  return $null
}
function ConvertTo-ArgLine([string[]]$Items) {
  $q = foreach ($a in $Items) {
    if ($a -eq '') { '""' }
    elseif ($a -match '[\s"]') { '"' + ($a -replace '(\\*)"', '$1$1\"' -replace '(\\+)$', '$1$1') + '"' }
    else { $a }
  }
  return ($q -join ' ')
}
function Invoke-Rc([string[]]$Arguments, [int]$TimeoutSec = 120) {
  $exe = Get-RcloneExe
  if (-not $exe) { return [pscustomobject]@{ Code = -2; Out = ''; Err = 'rclone nicht gefunden' } }
  $psi = New-Object System.Diagnostics.ProcessStartInfo
  $psi.FileName = $exe
  $psi.Arguments = ConvertTo-ArgLine $Arguments
  $psi.UseShellExecute = $false
  $psi.RedirectStandardOutput = $true
  $psi.RedirectStandardError = $true
  $psi.StandardOutputEncoding = $Utf8
  $psi.StandardErrorEncoding = $Utf8
  $psi.CreateNoWindow = $true
  $proc = [System.Diagnostics.Process]::Start($psi)
  $o = $proc.StandardOutput.ReadToEndAsync()
  $e = $proc.StandardError.ReadToEndAsync()
  if (-not $proc.WaitForExit($TimeoutSec * 1000)) {
    try { $proc.Kill() } catch {}
    return [pscustomobject]@{ Code = -1; Out = ''; Err = "Zeitüberschreitung nach $TimeoutSec s" }
  }
  $proc.WaitForExit()
  return [pscustomobject]@{ Code = $proc.ExitCode; Out = $o.Result; Err = $e.Result }
}
function Start-Rc([string[]]$Arguments) {
  $psi = New-Object System.Diagnostics.ProcessStartInfo
  $psi.FileName = Get-RcloneExe
  $psi.Arguments = ConvertTo-ArgLine $Arguments
  $psi.UseShellExecute = $false
  $psi.CreateNoWindow = $true
  return [System.Diagnostics.Process]::Start($psi)
}
function Get-ErrText($r) { $t = (($r.Err -split "`r?`n") | Where-Object { $_ -match 'ERROR|Failed|error|denied|not found' } | Select-Object -Last 2) -join ' '; if (-not $t) { $t = $r.Err.Trim() }; return $t }

# ------------------------------------------------------------------ hub (Drive) helpers
function Write-HubFile([string]$Rel, [string]$Text) {
  $tmp = Join-Path $LU.TmpDir ([IO.Path]::GetFileName($Rel))
  [IO.File]::WriteAllText($tmp, $Text, $Utf8)
  $r = Invoke-Rc @('copyto', $tmp, ($HubRoot + '/' + $Rel), '--ignore-times', '--retries', '3') 120
  Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
  return ($r.Code -eq 0)
}
function Read-HubFile([string]$Rel) {
  $r = Invoke-Rc @('cat', ($HubRoot + '/' + $Rel)) 300
  if ($r.Code -ne 0) { return $null }
  return $r.Out
}
function Remove-HubFile([string]$Rel) { [void](Invoke-Rc @('deletefile', ($HubRoot + '/' + $Rel)) 60) }
function Get-HubList([string]$Rel, [switch]$Dirs) {
  $a = @('lsjson', ($HubRoot + '/' + $Rel), $(if ($Dirs) { '--dirs-only' } else { '--files-only' }))
  $r = Invoke-Rc $a 120
  if ($r.Code -ne 0) { return $null }
  try { $arr = ($r.Out | ConvertFrom-Json) } catch { return $null }
  return , @($arr | ForEach-Object { $_ })   # PS 5.1 hands a JSON array over as one object
}
function Write-Beat([string]$State, [string]$Detail = '', $Proj = $null, [int]$Unit = -1, [string]$Speed = '') {
  $o = [ordered]@{ machine = $Me; user = $env:USERNAME; version = $AgentVersion; at = (Get-Date).ToUniversalTime().ToString('o')
    state = $State; detail = $Detail; project = ''; projectName = ''; unit = $Unit; speed = $Speed }
  if ($Proj) { $o.project = $Proj.id; $o.projectName = $Proj.name }
  [void](Write-HubFile ('machines/' + $Me + '.json') ($o | ConvertTo-Json -Compress))
}

# ------------------------------------------------------------------ self update (GitHub releases)
function Compare-Ver([string]$a, [string]$b) {
  try { return ([version]($a.TrimStart('v'))).CompareTo([version]($b.TrimStart('v'))) } catch { return 0 }
}
function Update-Self {
  if ($NoUpdate) { return $false }
  try {
    $rel = Invoke-RestMethod -Uri ('https://api.github.com/repos/' + $LU.Repo + '/releases/latest') -Headers @{ 'User-Agent' = 'laser-upload-agent' } -TimeoutSec 20
  } catch { return $false }
  $latest = [string]$rel.tag_name
  if (-not $latest -or (Compare-Ver $latest $AgentVersion) -le 0) { return $false }
  $asset = @($rel.assets | Where-Object { $_.name -eq 'laser-upload.zip' }) | Select-Object -First 1
  if (-not $asset) { return $false }
  Say ("Neue Version " + $latest + " gefunden (installiert: " + $AgentVersion + "), aktualisiere ...") 'Cyan'
  try {
    $zip = Join-Path $LU.TmpDir 'laser-upload.zip'
    $ex = Join-Path $LU.TmpDir 'update'
    Invoke-WebRequest -Uri $asset.browser_download_url -OutFile $zip -UseBasicParsing -TimeoutSec 120
    if (Test-Path -LiteralPath $ex) { Remove-Item -LiteralPath $ex -Recurse -Force }
    Expand-Archive -LiteralPath $zip -DestinationPath $ex -Force
    $srcDir = $ex
    if (-not (Test-Path -LiteralPath (Join-Path $srcDir 'laser-upload.ps1'))) { $srcDir = (Get-ChildItem -LiteralPath $ex -Recurse -Filter 'laser-upload.ps1' | Select-Object -First 1).DirectoryName }
    Get-ChildItem -LiteralPath $srcDir -File | ForEach-Object { Copy-Item -LiteralPath $_.FullName -Destination (Join-Path $LU.AppDir $_.Name) -Force }
    Say 'Aktualisiert. Starte neu ...' 'Green'
    return $true
  } catch { Say ('Update fehlgeschlagen: ' + $_.Exception.Message) 'Yellow'; return $false }
}
function Restart-Self {
  $argList = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', (Join-Path $LU.AppDir 'laser-upload.ps1'))
  foreach ($kv in $script:BoundArgs.GetEnumerator()) {
    if ($kv.Value -is [switch]) { if ($kv.Value) { $argList += ('-' + $kv.Key) } }
    else { $argList += @(('-' + $kv.Key), [string]$kv.Value) }
  }
  & powershell.exe @argList
  exit $LASTEXITCODE
}

# ------------------------------------------------------------------ setup
# Asks Google which account the remote is logged in to (locally, token goes only to Google).
function Test-Identity {
  $r = Invoke-Rc @('about', ($Rem + ':'), '--json') 60
  if ($r.Code -ne 0) { return [pscustomobject]@{ Ok = $false; Account = ''; Err = (Get-ErrText $r) } }
  $acct = ''
  try {
    $d = Invoke-Rc @('config', 'dump') 30
    $conf = ($d.Out | ConvertFrom-Json).$Rem
    $at = ([string]$conf.token | ConvertFrom-Json).access_token
    $u = Invoke-RestMethod -Uri 'https://www.googleapis.com/drive/v3/about?fields=user' -Headers @{ Authorization = "Bearer $at" } -TimeoutSec 20
    $acct = [string]$u.user.emailAddress
  } catch {}
  return [pscustomobject]@{ Ok = $true; Account = $acct; Err = '' }
}
function Test-OwnDomain([string]$acct) { return ($acct.ToLower().EndsWith('@' + $LU.Domain)) }
function Invoke-Setup {
  Say 'Einrichtung dieses Rechners' 'Cyan'
  if (-not (Get-RcloneExe)) {
    Say 'rclone fehlt, installiere es mit winget (ohne Administrator) ...' 'Yellow'
    & winget install -e --id Rclone.Rclone --scope user --accept-source-agreements --accept-package-agreements
    $env:Path = [Environment]::GetEnvironmentVariable('Path', 'User') + ';' + [Environment]::GetEnvironmentVariable('Path', 'Machine')
    if (-not (Get-RcloneExe)) { Say 'rclone konnte nicht installiert werden. Bitte "winget install Rclone.Rclone" in einem normalen Terminal ausführen.' 'Red'; return $false }
  }
  $v = Invoke-Rc @('version') 30
  Say (($v.Out -split "`r?`n")[0]) 'Gray'

  $clientFile = Join-Path $LU.AppDir 'client.json'
  $client = $null
  if (Test-Path -LiteralPath $clientFile) { try { $client = Get-Content -LiteralPath $clientFile -Raw | ConvertFrom-Json } catch {} }

  $remotes = @((Invoke-Rc @('listremotes') 30).Out -split "`r?`n" | Where-Object { $_ } | ForEach-Object { $_.Trim().TrimEnd(':') })
  $needLogin = -not ($remotes -contains $Rem)
  $hasOwnClient = $false
  if (-not $needLogin) {
    try { $hasOwnClient = [bool](((Invoke-Rc @('config', 'dump') 30).Out | ConvertFrom-Json).$Rem.client_id) } catch {}
    $id = Test-Identity
    if (-not $id.Ok) { Say ('Anmeldung für "' + $Rem + '" funktioniert nicht: ' + $id.Err) 'Yellow'; $needLogin = $true }
    elseif ($id.Account -and -not (Test-OwnDomain $id.Account)) { Say ('"' + $Rem + '" ist mit ' + $id.Account + ' angemeldet, nicht mit einem Laser-Studios-Konto.') 'Yellow'; $needLogin = $true }
    else { Say ('"' + $Rem + '" ist angemeldet als ' + $id.Account) 'Green' }
  }
  if ($client -and $client.client_id -and -not $hasOwnClient) { $needLogin = $true; Say 'Stelle auf die eigene Laser-Studios-Anmeldung (eigene Client-ID) um.' 'Cyan' }

  if ($needLogin) {
    $confPath = ((Invoke-Rc @('config', 'file') 30).Out -split "`r?`n" | Where-Object { $_ -match '\.conf' } | Select-Object -Last 1)
    if ($confPath -and (Test-Path -LiteralPath $confPath.Trim())) {
      $bak = $confPath.Trim() + '.bak-' + (Get-Date).ToString('yyyyMMdd-HHmmss')
      Copy-Item -LiteralPath $confPath.Trim() -Destination $bak -Force
      Say ('Sicherung der rclone-Einstellungen: ' + $bak)
    }
    Write-Host ''
    Write-Host '  Gleich öffnet sich Google im Browser.' -ForegroundColor White
    Write-Host ('  Wähle dort dein Laser-Studios-Konto (@' + $LU.Domain + ') und klicke auf "Zulassen".') -ForegroundColor White
    Write-Host ''
    $ca = @('config', 'create', $Rem, 'drive', 'scope=drive')
    if ($client -and $client.client_id) { $ca += @(('client_id=' + $client.client_id), ('client_secret=' + $client.client_secret)) }
    $exe = Get-RcloneExe
    & $exe @ca | Out-Null
    $id = Test-Identity
    if (-not $id.Ok) { Say ('Anmeldung fehlgeschlagen: ' + $id.Err) 'Red'; return $false }
    if ($id.Account -and -not (Test-OwnDomain $id.Account)) { Say ('Achtung: angemeldet als ' + $id.Account + '. Bitte Menüpunkt 5 wiederholen und das Laser-Studios-Konto wählen.') 'Red'; return $false }
    Say ('Angemeldet als ' + $id.Account) 'Green'
  }
  $mk = Invoke-Rc @('mkdir', ($HubRoot + '/machines')) 60
  if ($mk.Code -ne 0) { Say ('Hub-Ordner konnte nicht angelegt werden: ' + (Get-ErrText $mk)) 'Red'; return $false }
  [void](Invoke-Rc @('mkdir', ($HubRoot + '/projects')) 60)
  Save-LuConfig $Cfg
  Write-Beat 'bereit' 'eingerichtet'
  Say ('Fertig. Dieser Rechner heißt im Dashboard "' + $Me + '".') 'Green'
  return $true
}

# ------------------------------------------------------------------ drive link helpers
function Get-FolderId([string]$Link) {
  if (-not $Link) { return $null }
  if ($Link -match '/folders/([A-Za-z0-9_-]{10,})') { return $Matches[1] }
  if ($Link -match '[?&]id=([A-Za-z0-9_-]{10,})') { return $Matches[1] }
  if ($Link -match '^[A-Za-z0-9_-]{15,}$') { return $Link }
  return $null
}
function Get-DestArgs($Proj) {
  $d = $Rem + ':' + ([string]$Proj.sub).Trim('/')
  return @($d, '--drive-root-folder-id', [string]$Proj.folderId)
}

# ------------------------------------------------------------------ manifest
function Test-Excluded([string]$Rel) {
  foreach ($seg in ($Rel -split '/')) {
    foreach ($x in $LU.Excludes) { if ($seg -like $x) { return $true } }
  }
  return $false
}
function New-Manifest([string]$Root) {
  $rootFull = (Resolve-Path -LiteralPath $Root).ProviderPath.TrimEnd('\')
  Say ('Lese Dateiliste von ' + $rootFull + ' ...')
  $files = New-Object System.Collections.Generic.List[object]
  Get-ChildItem -LiteralPath $rootFull -Recurse -File -Force -ErrorAction SilentlyContinue | ForEach-Object {
    $rel = $_.FullName.Substring($rootFull.Length + 1) -replace '\\', '/'
    if (-not (Test-Excluded $rel)) { $files.Add([pscustomobject]@{ p = $rel; s = [int64]$_.Length }) }
  }
  $sorted = @($files | Sort-Object -Property p -CaseSensitive)
  $units = New-Object System.Collections.Generic.List[object]
  $cur = New-Object System.Collections.Generic.List[object]; $curBytes = [int64]0
  foreach ($f in $sorted) {
    if ($cur.Count -gt 0 -and (($curBytes + $f.s) -gt $LU.UnitBytes -or $cur.Count -ge $LU.UnitFiles)) {
      $units.Add([pscustomobject]@{ u = $units.Count; s = $curBytes; f = $cur.ToArray() })
      $cur = New-Object System.Collections.Generic.List[object]; $curBytes = [int64]0
    }
    $cur.Add($f); $curBytes += $f.s
  }
  if ($cur.Count -gt 0) { $units.Add([pscustomobject]@{ u = $units.Count; s = $curBytes; f = $cur.ToArray() }) }
  $total = [int64]0; foreach ($f in $sorted) { $total += $f.s }
  return [pscustomobject]@{ root = $rootFull; files = $sorted.Count; bytes = $total; units = $units.ToArray() }
}
function Format-Size([double]$b) {
  if ($b -ge 1TB) { return ('{0:N2} TB' -f ($b / 1TB)) }
  if ($b -ge 1GB) { return ('{0:N1} GB' -f ($b / 1GB)) }
  if ($b -ge 1MB) { return ('{0:N0} MB' -f ($b / 1MB)) }
  return ('{0:N0} B' -f $b)
}

# ------------------------------------------------------------------ projects
function Get-Projects {
  $dirs = Get-HubList 'projects' -Dirs
  $list = @()
  foreach ($d in @($dirs)) {
    if (-not $d) { continue }
    $t = Read-HubFile ('projects/' + $d.Name + '/project.json')
    if ($t) { try { $list += ($t | ConvertFrom-Json) } catch {} }
  }
  return @($list | Sort-Object created -Descending)
}
$script:ManifestCache = @{}
function Get-Manifest([string]$ProjId) {
  if ($script:ManifestCache.ContainsKey($ProjId)) { return $script:ManifestCache[$ProjId] }
  $t = Read-HubFile ('projects/' + $ProjId + '/manifest.json')
  if (-not $t) { return $null }
  $m = $t | ConvertFrom-Json
  $script:ManifestCache[$ProjId] = $m
  return $m
}
function Set-LocalPath([string]$ProjId, [string]$LocalPath) {
  if ($Cfg.projects.PSObject.Properties.Name -contains $ProjId) { $Cfg.projects.$ProjId = $LocalPath }
  else { $Cfg.projects | Add-Member -NotePropertyName $ProjId -NotePropertyValue $LocalPath }
  Save-LuConfig $Cfg
}
function Test-LocalCoverage($Man, [string]$LocalPath) {
  $have = 0; $total = 0
  foreach ($un in @($Man.units)) { foreach ($f in @($un.f)) {
      $total++
      $fi = Get-Item -LiteralPath (Join-Path $LocalPath ($f.p -replace '/', '\')) -ErrorAction SilentlyContinue
      if ($fi -and $fi.Length -eq [int64]$f.s) { $have++ }
    } }
  return [pscustomobject]@{ Have = $have; Total = $total }
}

# Windows folder picker (powershell.exe runs STA, so the dialog works). Returns $null if cancelled.
function Select-Folder([string]$Title, [string]$Start = '') {
  try {
    Add-Type -AssemblyName System.Windows.Forms
    $dlg = New-Object System.Windows.Forms.FolderBrowserDialog
    $dlg.Description = $Title
    $dlg.ShowNewFolderButton = $false
    if ($Start -and (Test-Path -LiteralPath $Start)) { $dlg.SelectedPath = $Start }
    $owner = New-Object System.Windows.Forms.Form -Property @{ TopMost = $true }
    $res = $dlg.ShowDialog($owner)
    $owner.Dispose()
    if ($res -eq [System.Windows.Forms.DialogResult]::OK) { return $dlg.SelectedPath }
  } catch {}
  return $null
}
function Read-Folder([string]$Prompt, [string]$Default = '') {
  $hint = $(if ($Default) { ' [Enter = ' + $Default + ', "?" = Ordner auswählen]' } else { ' [Enter = Ordner auswählen]' })
  $ans = (Read-Host ($Prompt + $hint)).Trim().Trim('"')
  if ($ans -eq '?' -or (-not $ans -and -not $Default)) {
    Write-Host '  Ordner-Auswahl ist offen (eventuell hinter diesem Fenster) ...'
    return (Select-Folder $Prompt $Default)
  }
  if (-not $ans) { return $Default }
  return $ans
}

function Invoke-NewProject {
  $src = $Source; $fold = $Folder; $nm = $Name; $sub = $SubFolder
  if (-not $src) { $src = Read-Folder 'Quellordner mit den Dateien' }
  if (-not $src) { Say 'Kein Ordner gewählt.' 'Yellow'; return }
  $src = $src.Trim().Trim('"')
  if (-not (Test-Path -LiteralPath $src)) { Say ('Ordner nicht gefunden: ' + $src) 'Red'; return }
  if (-not $fold) { $fold = Read-Host 'Drive-Link des Kundenordners' }
  $fid = Get-FolderId $fold.Trim()
  if (-not $fid) { Say 'Aus dem Link konnte keine Ordner-ID gelesen werden.' 'Red'; return }
  $leaf = Split-Path -Leaf $src.TrimEnd('\')
  if (-not $nm) { $n = Read-Host ('Projektname [' + $leaf + ']'); $nm = $(if ($n) { $n } else { $leaf }) }
  if (-not $script:BoundArgs.ContainsKey('SubFolder')) {
    $s = Read-Host ('Unterordner beim Kunden [' + $leaf + '], "." = direkt in den Ordner')
    $sub = $(if ($s) { $s } else { $leaf })
  }
  if ($sub -eq '.') { $sub = '' }
  $probe = Invoke-Rc @('lsf', ($Rem + ':'), '--drive-root-folder-id', $fid, '--max-depth', '1', '--dirs-only') 60
  if ($probe.Code -ne 0) { Say ('Kundenordner nicht erreichbar: ' + (Get-ErrText $probe)) 'Red'; return }
  $man = New-Manifest $src
  if ($man.files -eq 0) { Say 'Der Ordner ist leer.' 'Red'; return }
  $slug = ($nm -replace '[^A-Za-z0-9_\-]', '_')
  if ($slug.Length -gt 40) { $slug = $slug.Substring(0, 40) }
  $projId = (Get-Date).ToString('yyyyMMdd-HHmm') + '-' + $slug
  $proj = [ordered]@{ id = $projId; name = $nm; folderId = $fid; folderLink = $fold.Trim(); sub = $sub
    created = (Get-Date).ToUniversalTime().ToString('o'); createdBy = $Me; source = $man.root
    files = $man.files; bytes = $man.bytes; unitCount = @($man.units).Count; version = 1 }
  $manObj = [ordered]@{ id = $projId; files = $man.files; bytes = $man.bytes; units = $man.units }
  Say ('Lade Projekt hoch: ' + $man.files + ' Dateien, ' + (Format-Size $man.bytes) + ', ' + @($man.units).Count + ' Pakete')
  if (-not (Write-HubFile ('projects/' + $projId + '/manifest.json') ($manObj | ConvertTo-Json -Depth 6 -Compress))) { Say 'Speichern fehlgeschlagen.' 'Red'; return }
  [void](Write-HubFile ('projects/' + $projId + '/project.json') ($proj | ConvertTo-Json -Compress))
  Set-LocalPath $projId $man.root
  Say ('Projekt "' + $nm + '" angelegt. Andere Rechner kommen über Menüpunkt 3 "Mitmachen" dazu.') 'Green'
}

function Invoke-Join {
  $all = @(Get-Projects)
  if (-not $all.Count) { Say 'Noch keine Projekte.' 'Yellow'; return }
  $sel = $null
  if ($Project) { $sel = $all | Where-Object { $_.id -eq $Project -or $_.name -eq $Project } | Select-Object -First 1 }
  if (-not $sel) {
    for ($i = 0; $i -lt $all.Count; $i++) {
      $mine = $(if ($Cfg.projects.PSObject.Properties.Name -contains $all[$i].id) { '  [dabei: ' + $Cfg.projects.($all[$i].id) + ']' } else { '' })
      Write-Host ('  [' + ($i + 1) + '] ' + $all[$i].name + '  (' + (Format-Size $all[$i].bytes) + ', von ' + $all[$i].createdBy + ')' + $mine)
    }
    $k = Read-Host 'Welches Projekt?'
    if (-not ($k -match '^\d+$') -or [int]$k -lt 1 -or [int]$k -gt $all.Count) { return }
    $sel = $all[[int]$k - 1]
  }
  $lp = $Path
  if (-not $lp) {
    $def = $(if ($sel.source -and (Test-Path -LiteralPath $sel.source)) { $sel.source } else { '' })
    $lp = Read-Folder 'Wo liegen die Dateien auf diesem Rechner?' $def
  }
  if (-not $lp -or -not (Test-Path -LiteralPath $lp)) { Say 'Ordner nicht gefunden.' 'Red'; return }
  $lp = (Resolve-Path -LiteralPath $lp).ProviderPath.TrimEnd('\')
  $man = Get-Manifest $sel.id
  if (-not $man) { Say 'Dateiliste des Projekts nicht lesbar.' 'Red'; return }
  $cov = Test-LocalCoverage $man $lp
  Set-LocalPath $sel.id $lp
  $col = $(if ($cov.Have -eq $cov.Total) { 'Green' } elseif ($cov.Have -gt 0) { 'Yellow' } else { 'Red' })
  Say ('Auf diesem Rechner vorhanden: ' + $cov.Have + ' von ' + $cov.Total + ' Dateien. Dieser Rechner übernimmt nur Pakete, die er komplett hat.') $col
}

# ------------------------------------------------------------------ state of a project
function Get-ProjState([string]$ProjId) {
  $items = Get-HubList ('projects/' + $ProjId)
  if ($null -eq $items) { return $null }
  $done = @{}; $claims = @{}
  $now = (Get-Date).ToUniversalTime()
  foreach ($it in $items) {
    if ($it.Name -match '^done-(\d+)\.json$') { $done[[int]$Matches[1]] = $true; continue }
    if ($it.Name -match '^claim-(\d+)-(.+)\.json$') {
      $u = [int]$Matches[1]; $m = $Matches[2]
      $t = ([datetime]$it.ModTime).ToUniversalTime()
      $fresh = (($now - $t).TotalMinutes -lt $LU.ClaimStaleMin)
      if (-not $claims.ContainsKey($u)) { $claims[$u] = @() }
      $claims[$u] += [pscustomobject]@{ Machine = $m; Time = $t; Fresh = $fresh; Name = $it.Name }
    }
  }
  return [pscustomobject]@{ Done = $done; Claims = $claims }
}
function Get-ClaimName([int]$u) { return ('claim-' + $u.ToString('00000') + '-' + $Me + '.json') }
function Test-UnitLocal($Unit, [string]$LocalPath) {
  foreach ($f in @($Unit.f)) {
    $fi = Get-Item -LiteralPath (Join-Path $LocalPath ($f.p -replace '/', '\')) -ErrorAction SilentlyContinue
    if (-not $fi -or $fi.Length -ne [int64]$f.s) { return $false }
  }
  return $true
}
function Get-ClaimBody([int]$u) { return ((@{ machine = $Me; unit = $u; at = (Get-Date).ToUniversalTime().ToString('o') }) | ConvertTo-Json -Compress) }
# Reserve a unit: write marker, wait, the oldest fresh marker wins (ties: machine name).
function Request-Unit($Proj, [int]$u) {
  $rel = 'projects/' + $Proj.id + '/' + (Get-ClaimName $u)
  if (-not (Write-HubFile $rel (Get-ClaimBody $u))) { return $false }
  Start-Sleep -Seconds 4
  $st = Get-ProjState $Proj.id
  if (-not $st) { Remove-HubFile $rel; return $false }
  if ($st.Done.ContainsKey($u)) { Remove-HubFile $rel; return $false }
  $fresh = @($st.Claims[$u] | Where-Object { $_.Fresh } | Sort-Object Time, Machine)
  if ($fresh.Count -and $fresh[0].Machine -ne $Me) { Remove-HubFile $rel; return $false }
  foreach ($c in @($st.Claims[$u] | Where-Object { -not $_.Fresh -and $_.Machine -ne $Me })) { Remove-HubFile ('projects/' + $Proj.id + '/' + $c.Name) }
  return $true
}

# ------------------------------------------------------------------ upload + verify one unit
function Get-LastStats {
  if (-not (Test-Path -LiteralPath $LU.LogFile)) { return '' }
  $l = Get-Content -LiteralPath $LU.LogFile -Tail 40 -ErrorAction SilentlyContinue | Where-Object { $_ -match 'ETA' } | Select-Object -Last 1
  if (-not $l) { return '' }
  return (($l -replace '^.*?INFO\s*:\s*', '') -replace '\s+', ' ').Trim()
}
function Invoke-Unit($Proj, $Unit, [string]$LocalPath) {
  $u = [int]$Unit.u
  $listFile = Join-Path $LU.TmpDir ('files-' + $u + '.txt')
  [IO.File]::WriteAllText($listFile, ((@($Unit.f) | ForEach-Object { $_.p }) -join "`n") + "`n", $Utf8)
  $dest = Get-DestArgs $Proj
  $claimRel = 'projects/' + $Proj.id + '/' + (Get-ClaimName $u)
  $nFiles = @($Unit.f).Count
  $label = 'Paket ' + ($u + 1) + '/' + $Proj.unitCount + ' (' + $nFiles + ' Dateien, ' + (Format-Size $Unit.s) + ')'
  Say ($Proj.name + ': ' + $label + ' wird hochgeladen') 'Cyan'
  if ((Test-Path -LiteralPath $LU.LogFile) -and (Get-Item -LiteralPath $LU.LogFile).Length -gt 20MB) { Remove-Item -LiteralPath $LU.LogFile -Force }

  $ca = @('copy', $LocalPath, $dest[0], $dest[1], $dest[2], '--files-from-raw', $listFile, '--no-traverse',
    '--transfers', [string]$Transfers, '--checkers', '8', '--drive-chunk-size', '128M', '--drive-stop-on-upload-limit',
    '--retries', '5', '--low-level-retries', '20', '--timeout', '2m', '--contimeout', '30s',
    '--stats', '20s', '--stats-one-line', '--log-file', $LU.LogFile, '--log-level', 'INFO')
  if ($BwLimit) { $ca += @('--bwlimit', $BwLimit) }
  $lastClaim = Get-Date
  Write-Beat 'lädt hoch' $label $Proj $u
  $proc = Start-Rc $ca
  while (-not $proc.WaitForExit(30000)) {
    $sp = Get-LastStats
    Write-Beat 'lädt hoch' $label $Proj $u $sp
    if ($sp) { Say ('  ' + $sp) }
    if (((Get-Date) - $lastClaim).TotalSeconds -ge $LU.ClaimBeatSec) { [void](Write-HubFile $claimRel (Get-ClaimBody $u)); $lastClaim = Get-Date }
  }
  $proc.WaitForExit()
  if ($proc.ExitCode -ne 0) {
    $tail = (Get-Content -LiteralPath $LU.LogFile -Tail 80 -ErrorAction SilentlyContinue) -join "`n"
    if ($tail -match 'upload limit|uploadLimitExceeded|userRateLimitExceeded|quotaExceeded') { return 'limit' }
    return 'error'
  }

  Say ('  prüfe ' + $label + $(if ($SizeOnly) { ' (Größen)' } else { ' (Prüfsummen)' }))
  Write-Beat 'prüft' $label $Proj $u
  $local = @{}
  if (-not $SizeOnly) {
    $hp = Start-Rc @('md5sum', $LocalPath, '--files-from-raw', $listFile, '--no-traverse', '--checkers', '4', '--output-file', ($listFile + '.md5'))
    while (-not $hp.WaitForExit(30000)) {
      Write-Beat 'prüft' $label $Proj $u
      if (((Get-Date) - $lastClaim).TotalSeconds -ge $LU.ClaimBeatSec) { [void](Write-HubFile $claimRel (Get-ClaimBody $u)); $lastClaim = Get-Date }
    }
    foreach ($ln in @(Get-Content -LiteralPath ($listFile + '.md5') -Encoding UTF8 -ErrorAction SilentlyContinue)) {
      if ($ln -match '^([0-9a-f]{32})\s\s(.+)$') { $local[$Matches[2]] = $Matches[1] }
    }
  }
  $rl = Invoke-Rc @('lsjson', $dest[0], $dest[1], $dest[2], '--files-from-raw', $listFile, '--no-traverse', '--files-only', '--hash', '--hash-type', 'md5', '-R') 900
  $remote = @{}
  if ($rl.Code -eq 0) { $arr = ($rl.Out | ConvertFrom-Json); foreach ($x in $arr) { $remote[[string]$x.Path] = $x } }
  $bad = @(); $out = @()
  foreach ($f in @($Unit.f)) {
    $r = $remote[[string]$f.p]
    if (-not $r) { $bad += ('fehlt: ' + $f.p); continue }
    $md = $(if ($r.Hashes) { [string]$r.Hashes.md5 } else { '' })
    if ([int64]$r.Size -ne [int64]$f.s) { $bad += ('Größe falsch: ' + $f.p); continue }
    if (-not $SizeOnly) {
      if (-not $local.ContainsKey([string]$f.p)) { $bad += ('lokale Prüfsumme fehlt: ' + $f.p); continue }
      if ($md -ne $local[[string]$f.p]) { $bad += ('Prüfsumme falsch: ' + $f.p); continue }
    }
    $out += [ordered]@{ p = $f.p; s = [int64]$f.s; md5 = $md }
  }
  Remove-Item -LiteralPath $listFile, ($listFile + '.md5') -Force -ErrorAction SilentlyContinue
  if ($bad.Count) {
    Say ('  ' + $bad.Count + ' Datei(en) nicht in Ordnung: ' + (($bad | Select-Object -First 3) -join '; ')) 'Yellow'
    return 'mismatch'
  }
  $doneObj = [ordered]@{ unit = $u; machine = $Me; at = (Get-Date).ToUniversalTime().ToString('o'); verified = $(if ($SizeOnly) { 'size' } else { 'md5' }); files = $out }
  if (-not (Write-HubFile ('projects/' + $Proj.id + '/done-' + $u.ToString('00000') + '.json') ($doneObj | ConvertTo-Json -Depth 5 -Compress))) { return 'error' }
  Remove-HubFile $claimRel
  Say ('  ' + $label + ' fertig und geprüft') 'Green'
  return 'done'
}

# ------------------------------------------------------------------ worker loop
function Test-Net { try { $c = New-Object Net.Sockets.TcpClient; $ar = $c.BeginConnect('www.googleapis.com', 443, $null, $null); $ok = $ar.AsyncWaitHandle.WaitOne(5000); if ($ok) { $c.EndConnect($ar) }; $c.Close(); return $ok } catch { return $false } }
function Set-Awake([bool]$On) {
  if (-not ('LU.Power' -as [type])) { Add-Type -Namespace LU -Name Power -MemberDefinition '[DllImport("kernel32.dll")] public static extern uint SetThreadExecutionState(uint esFlags);' }
  if ($On) { [void][LU.Power]::SetThreadExecutionState([uint32]'0x80000001') } else { [void][LU.Power]::SetThreadExecutionState([uint32]'0x80000000') }
}
function Invoke-Worker {
  $joined = @($Cfg.projects.PSObject.Properties | ForEach-Object { $_.Name })
  if (-not $joined.Count) { Say 'Dieser Rechner macht noch bei keinem Projekt mit. Erst "Neues Projekt" oder "Mitmachen".' 'Yellow'; return }
  Set-Awake $true
  $failCount = @{}
  $lastUpdateCheck = Get-Date
  try {
    while ($true) {
      if (-not (Test-Net)) { Say 'Keine Verbindung zu Google (Hotel-Login?). Neuer Versuch in 60 s.' 'Yellow'; Start-Sleep 60; continue }
      if (((Get-Date) - $lastUpdateCheck).TotalMinutes -ge 60) { $lastUpdateCheck = Get-Date; if (Update-Self) { Write-Beat 'aktualisiert' ''; Restart-Self } }
      $projs = @(Get-Projects | Where-Object { $joined -contains $_.id })
      $worked = $false; $allDone = $true
      foreach ($pj in $projs) {
        $lp = [string]$Cfg.projects.($pj.id)
        if (-not (Test-Path -LiteralPath $lp)) { Say ($pj.name + ': Quelle ' + $lp + ' nicht erreichbar (Tailscale/Laufwerk?)') 'Yellow'; $allDone = $false; continue }
        $man = Get-Manifest $pj.id
        $st = Get-ProjState $pj.id
        if (-not $man -or -not $st) { $allDone = $false; continue }
        $open = @($man.units | Where-Object { -not $st.Done.ContainsKey([int]$_.u) })
        if (-not $open.Count) { continue }
        $allDone = $false
        $free = @($open | Where-Object {
            $uu = [int]$_.u
            $busy = @($st.Claims[$uu] | Where-Object { $_.Fresh -and $_.Machine -ne $Me }).Count -gt 0
            (-not $busy) -and ([int]$failCount["$($pj.id)/$uu"] -lt 3)
          })
        if (-not $free.Count) { continue }
        # pick among the first few free units at random, so machines starting together rarely collide
        $pickFrom = @($free | Select-Object -First 6)
        $cands = @($pickFrom | Get-Random -Count $pickFrom.Count)
        foreach ($cand in $cands) {
          if (-not (Test-UnitLocal $cand $lp)) { continue }
          if (-not (Request-Unit $pj ([int]$cand.u))) { continue }
          $res = Invoke-Unit $pj $cand $lp
          $worked = $true
          if ($res -eq 'done') { break }
          $key = "$($pj.id)/$([int]$cand.u)"
          $failCount[$key] = [int]$failCount[$key] + 1
          Remove-HubFile ('projects/' + $pj.id + '/' + (Get-ClaimName ([int]$cand.u)))
          if ($res -eq 'limit') {
            Say 'Google-Tageslimit (750 GB pro Konto in 24 h) erreicht. Warte 60 min.' 'Yellow'
            $failCount[$key] = 0
            Write-Beat 'Tageslimit' 'Google erlaubt 750 GB pro Tag und Konto, nächster Versuch in 60 min'
            Start-Sleep -Seconds 3600
          } else {
            Write-Beat 'Fehler' ('Paket ' + ([int]$cand.u + 1) + ' wird erneut versucht')
            Start-Sleep -Seconds 30
          }
          break
        }
        if (-not $worked -and -not @($free | Where-Object { Test-UnitLocal $_ $lp }).Count) {
          Say ($pj.name + ': die offenen Pakete liegen nicht (vollständig) auf diesem Rechner.') 'Yellow'
        }
        if ($worked) { break }
      }
      if ($worked) { continue }
      if ($allDone) {
        Write-Beat 'fertig' 'alle Projekte hochgeladen und geprüft'
        Say 'Alles hochgeladen und geprüft. Abschlussprüfung im Dashboard: https://upload.laser-studios.de' 'Green'
        break
      }
      Write-Beat 'wartet' 'restliche Pakete laufen auf anderen Rechnern'
      Say 'Restliche Pakete sind bei anderen Rechnern in Arbeit oder liegen hier nicht. Prüfe in 2 min erneut (Strg+C beendet).'
      Start-Sleep -Seconds 120
    }
  } finally { Set-Awake $false }
}

function Show-Status {
  foreach ($pj in @(Get-Projects)) {
    $st = Get-ProjState $pj.id
    $man = Get-Manifest $pj.id
    if (-not $st -or -not $man) { continue }
    $doneBytes = [int64]0; foreach ($un in @($man.units)) { if ($st.Done.ContainsKey([int]$un.u)) { $doneBytes += [int64]$un.s } }
    $act = @($st.Claims.Keys | ForEach-Object { $st.Claims[$_] } | Where-Object { $_.Fresh } | ForEach-Object { $_.Machine } | Select-Object -Unique)
    $here = $(if ($Cfg.projects.PSObject.Properties.Name -contains $pj.id) { ' [dabei]' } else { '' })
    Write-Host ('{0}{1}: {2}/{3} Pakete, {4} von {5}{6}' -f $pj.name, $here, $st.Done.Count, $pj.unitCount, (Format-Size $doneBytes), (Format-Size $pj.bytes), $(if ($act.Count) { ', aktiv: ' + ($act -join ', ') } else { '' }))
  }
}

# ------------------------------------------------------------------ main
$script:BoundArgs = $PSBoundParameters
Write-Host ('Laser Upload ' + $AgentVersion + '  ·  Rechner ' + $Me + '  ·  rclone-Remote ' + $Rem) -ForegroundColor White
if (-not $Setup -and (Update-Self)) { Restart-Self }

if ($Setup) { [void](Invoke-Setup); exit 0 }
if (-not (Get-RcloneExe)) { if (-not (Invoke-Setup)) { exit 1 } }
if ($NewProject) { Invoke-NewProject; if ($Run) { Invoke-Worker }; exit 0 }
if ($Join) { Invoke-Join; if ($Run) { Invoke-Worker }; exit 0 }
if ($Status) { Show-Status; exit 0 }
if ($Run) { Invoke-Worker; exit 0 }

while ($true) {
  Write-Host ''
  Write-Host '  [1] Hochladen starten (alle Projekte, bei denen dieser Rechner dabei ist)'
  Write-Host '  [2] Neues Projekt anlegen (Quellordner + Kunden-Drive-Link)'
  Write-Host '  [3] Bei einem Projekt mitmachen / Quellordner auf diesem Rechner festlegen'
  Write-Host '  [4] Status'
  Write-Host '  [5] Google-Anmeldung prüfen / erneuern'
  Write-Host '  [Q] Beenden'
  $choice = Read-Host 'Auswahl'
  switch -Regex ($choice) {
    '^1' { Invoke-Worker }
    '^2' { Invoke-NewProject }
    '^3' { Invoke-Join }
    '^4' { Show-Status }
    '^5' { [void](Invoke-Setup) }
    '^[qQ]' { exit 0 }
  }
}
