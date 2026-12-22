# Downloads, verifies and starts the Computronium single-machine install on Windows; the twin of computronium_install.sh.
param(
  [string]$Version = '',
  [string]$From = '',
  [switch]$NoStart,
  [switch]$Help
)

# The release signing public key, the same as install.sh's. Changing it breaks no install, only which releases this
# script accepts.
$SigningKey = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHgEwduGTLwGoPpqKC3P2Eg0oLteb5FzgKEXLeJZL5U1'

# Throws rather than exits: run through iex, exit would close the user's PowerShell window.
function Die([string]$msg) { throw "install.ps1: $msg" }

# Everything runs in this function, so iex leaves the user's session settings alone.
function Install-Computronium {
  $ErrorActionPreference = 'Stop'
  # Invoke-WebRequest's progress bar slows downloads many times over in Windows PowerShell 5.1.
  $ProgressPreference = 'SilentlyContinue'
  $Repo = 'https://github.com/causalens-labs/computronium'
  $Platform = 'windows-amd64'
  $VCRedist = 'https://aka.ms/vs/17/release/vc_redist.x64.exe'

  if ($Help) {
    @'
Usage: install.ps1 [-Version VERSION] [-From DIR] [-NoStart]

Install Computronium on this machine and start it. Downloads the latest release (or VERSION, e.g. 2026.12.04) from
GitHub, checks the release's signature over SHA256SUMS and the package's sha256, unpacks it into
%USERPROFILE%\computronium\app (replacing an earlier install, keeping its data) and runs its bin\computronium.exe,
which asks a few questions on the first run. -From DIR installs from a folder holding a release's files instead of
downloading them. -NoStart only installs.

  irm https://computronium.causalens.com/install.ps1 | iex
  & ([scriptblock]::Create((irm https://computronium.causalens.com/install.ps1))) -Version 2026.12.04
'@
    return
  }

  $identity = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
  if ($identity.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Die 'do not run as administrator: PostgreSQL runs as your user, so use a terminal not started with "Run as administrator"'
  }
  if (-not [Environment]::Is64BitOperatingSystem -or 'ARM64' -in @($env:PROCESSOR_ARCHITEW6432, $env:PROCESSOR_ARCHITECTURE)) {
    Die 'only x64 Windows is supported'
  }
  if (-not [Environment]::Is64BitProcess) { Die 'run this from 64-bit PowerShell, not "Windows PowerShell (x86)"' }
  if (-not (Get-Command ssh-keygen -ErrorAction SilentlyContinue)) {
    Die 'ssh-keygen is missing, which checks the release signature: add the "OpenSSH Client" optional feature in Settings > System > Optional features'
  }

  # The bundled PostgreSQL needs Microsoft's Visual C++ runtime, which most Windows machines have from other programs.
  if (-not (Test-Path "$env:SystemRoot\System32\vcruntime140.dll")) {
    Write-Host 'The Microsoft Visual C++ runtime, which PostgreSQL needs, is missing.'
    $answer = Read-Host 'Install it now from Microsoft (asks for administrator rights)? (Y/n)'
    if ($answer -notin @('', 'y', 'Y', 'yes')) { Die "install it from $VCRedist, then run this again" }
    $exe = Join-Path $env:TEMP 'vc_redist.x64.exe'
    Invoke-WebRequest -UseBasicParsing $VCRedist -OutFile $exe
    $sig = Get-AuthenticodeSignature $exe
    if ($sig.Status -ne 'Valid' -or $sig.SignerCertificate.Subject -notlike 'CN=Microsoft Corporation,*') {
      Die "$exe is not signed by Microsoft"
    }
    $p = Start-Process $exe -ArgumentList '/install', '/quiet', '/norestart' -Verb RunAs -Wait -PassThru
    Remove-Item $exe -ErrorAction SilentlyContinue
    # 3010: installed, a restart is pending, which the runtime does not need.
    if ($p.ExitCode -notin @(0, 3010)) { Die "the Visual C++ runtime installer failed with exit code $($p.ExitCode)" }
  }

  # ssh-keygen verifies the release signature; its -Y verify needs OpenSSH 8.1, newer than older Windows 10 builds ship.
  $sshVersion = "$(cmd /c 'ssh -V 2>&1')"
  if ($sshVersion -notmatch 'OpenSSH\w*_(\d+)\.(\d+)' -or [version]"$($Matches[1]).$($Matches[2])" -lt [version]'8.1') {
    Die ("OpenSSH 8.1 or later is needed to verify the release signature, found '$sshVersion': " +
      'update Windows, or install OpenSSH from https://github.com/PowerShell/Win32-OpenSSH/releases')
  }

  # smolvm, which runs the workers' VMs, needs the Windows Hypervisor Platform.
  $whp = Get-CimInstance Win32_OptionalFeature -Filter "Name='HypervisorPlatform'" -ErrorAction SilentlyContinue
  if (-not $NoStart -and (-not $whp -or $whp.InstallState -ne 1)) {
    Write-Warning ('the Windows Hypervisor Platform is off, so workers cannot run: turn it on in "Turn Windows features on or off", ' +
      'then restart Windows')
  }

  $home_ = Join-Path $env:USERPROFILE 'computronium'
  # A running computronium holds its state dir's lock.
  $lockFile = Join-Path $home_ 'run\computronium.lock'
  if (Test-Path $lockFile) {
    $f = [IO.File]::Open($lockFile, 'Open', 'ReadWrite', 'ReadWrite')
    try { $f.Lock(0, 1); $f.Unlock(0, 1) } catch { Die 'Computronium is running: stop it first' } finally { $f.Close() }
  }
  New-Item -ItemType Directory -Force $home_ | Out-Null
  # Downloads go next to the install, keeping them on the same disk as the unpacked app.
  $tmp = Join-Path $home_ ('.install.' + [guid]::NewGuid().ToString('N').Substring(0, 8))
  New-Item -ItemType Directory $tmp | Out-Null

  try {
    if ($Version) { $base = "$Repo/releases/download/v$Version" } else { $base = "$Repo/releases/latest/download" }
    function Fetch([string]$name) {
      $dest = Join-Path $tmp $name
      if ($From) {
        $src = Join-Path $From $name
        if (-not (Test-Path $src)) { Die "$name is missing in $From" }
        Copy-Item $src $dest
      } else {
        try { Invoke-WebRequest -UseBasicParsing "$base/$name" -OutFile $dest } catch { Die "could not download $base/${name}: $_" }
      }
      $dest
    }

    $sums = Fetch 'SHA256SUMS'
    $sig = Fetch 'SHA256SUMS.sig'
    $signers = Join-Path $tmp 'allowed_signers'
    Set-Content -Encoding ascii $signers "computronium namespaces=`"computronium-release`" $SigningKey"
    # cmd's < passes the file's bytes unchanged; PowerShell 5.1's pipe would re-encode them.
    cmd /c "ssh-keygen -Y verify -f `"$signers`" -I computronium -n computronium-release -s `"$sig`" < `"$sums`" >NUL 2>&1"
    if ($LASTEXITCODE -ne 0) { Die 'SHA256SUMS is not signed by the Computronium release key' }

    $suffix = "-$Platform.zip"
    $entries = Get-Content $sums | ForEach-Object { $f = $_ -split '\s+', 2; [pscustomobject]@{ Sum = $f[0]; Name = $f[1] } } |
      Where-Object { $_.Name -like 'computronium-*' -and $_.Name.EndsWith($suffix) } | Sort-Object Name
    if (-not $entries) { Die "the release has no package for $Platform" }
    $pkg = @($entries)[-1]
    Write-Host "downloading $($pkg.Name)"
    $zip = Fetch $pkg.Name
    if ((Get-FileHash -Algorithm SHA256 $zip).Hash.ToLower() -ne $pkg.Sum.ToLower()) {
      Die "$($pkg.Name) does not match the signed SHA256SUMS"
    }

    $app = Join-Path $home_ 'app'
    $staging = Join-Path $tmp 'unpacked'
    Write-Host "unpacking $($pkg.Name) into $app"
    Expand-Archive -Path $zip -DestinationPath $staging
    $top = @(Get-ChildItem $staging -Directory)
    if ($top.Count -ne 1) { Die "$($pkg.Name) does not hold one top-level folder" }
    # Renamed, not deleted, first: Windows cannot delete a running program's files, and a half-deleted app would not start.
    $old = "$app.old"
    if (Test-Path $old) { Remove-Item -Recurse -Force $old }
    if (Test-Path $app) {
      try { Rename-Item $app $old } catch { Die "cannot replace $app, a program has files in it open: stop Computronium first" }
    }
    Move-Item $top[0].FullName $app
    Remove-Item -Recurse -Force $old -ErrorAction SilentlyContinue
  } finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
  }

  if ($NoStart) {
    Write-Host "installed into $app; not started (-NoStart)"
    return
  }
  & (Join-Path $app 'bin\computronium.exe')
}

try {
  Install-Computronium
} catch {
  [Console]::Error.WriteLine($_.Exception.Message)
  $global:LASTEXITCODE = 1
  # Run as a file (powershell -File), fail its exit code; through iex, keep the user's window open.
  if ($PSCommandPath) { exit 1 }
}
