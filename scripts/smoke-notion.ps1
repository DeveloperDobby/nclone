# Smoke test of a built nclone against a real Notion page.
#
# It makes a new sub page called nclone-smoke-<date>-<time> under the remote
# you give, copies a few small files there, checks them, and moves that sub
# page to the Notion trash at the end. Nothing else on the page is touched.
#
# Usage (Windows PowerShell 5.1 or PowerShell 7):
#   powershell -ExecutionPolicy Bypass -File smoke-notion.ps1 -Nclone .\nclone.exe -Remote notion:
#
#   -Nclone PATH   the nclone program to test (default: nclone on the PATH)
#   -Remote NAME   the Notion remote, optionally with a sub folder (default: notion:)
#   -Config PATH   rclone config file to use (default: the one nclone finds)
#   -Extended      also check what v0.2.0 added: moves and renames done in
#                  Notion, touch, MD5 checksums, backend status, version --check
#   -Keep          keep the test page and the local files for a closer look
#
# The script never prints the token or the config file, and does not use
# --dump. It prints PASS or FAIL for each check, keeps the output of every
# nclone command in a log folder, and exits with 0 only if every check passed.
# The file is plain ASCII on purpose: Windows PowerShell 5.1 reads scripts
# without a byte order mark in the local code page.
[CmdletBinding()]
param(
    [string]$Nclone = "nclone",
    [string]$Remote = "notion:",
    [string]$Config = "",
    [switch]$Extended,
    [switch]$Keep
)

$ErrorActionPreference = "Continue"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8
$utf8 = New-Object System.Text.UTF8Encoding $false

function U([int[]]$codes) { -join ($codes | ForEach-Object { [char]$_ }) }
# Korean names, written as code points to keep this file ASCII
$report = (U 0xBCF4, 0xACE0, 0xC11C) + " " + (U 0xCD5C, 0xC885) + " v2.pdf"
$subdir = (U 0xD558, 0xC704) + " " + (U 0xD3F4, 0xB354)
$memo = (U 0xBA54, 0xBAA8) + ".txt"

$stamp = Get-Date -Format "yyyyMMdd-HHmmss"
$testDir = "nclone-smoke-$stamp"
$base = $Remote.TrimEnd("/")
if (-not $base.EndsWith(":")) { $base += "/" }
$target = $base + $testDir

$work = Join-Path ([IO.Path]::GetTempPath()) $testDir
$src = Join-Path $work "src"
$back = Join-Path $work "back"
$logs = Join-Path $work "logs"
New-Item -ItemType Directory -Force -Path (Join-Path $src $subdir), $logs | Out-Null

$common = @()
if ($Config -ne "") { $common += @("--config", $Config) }

$script:step = 0
$script:passed = 0
$script:failed = 0

# Run runs nclone with the given arguments and keeps its output in a log file.
function Run([string]$name, [string[]]$arguments) {
    $script:step++
    $log = Join-Path $logs ("{0:D2}-{1}.log" -f $script:step, $name)
    $all = @($arguments) + $common
    $out = @(& $Nclone @all 2>&1 | ForEach-Object { "$_" })
    $code = $LASTEXITCODE
    $out | Out-File -FilePath $log -Encoding utf8
    return @{ Code = $code; Out = ($out -join "`n"); Lines = $out; Log = $log }
}

function Check([bool]$ok, [string]$what) {
    if ($ok) {
        $script:passed++
        Write-Host "  PASS: $what"
    } else {
        $script:failed++
        Write-Host "  FAIL: $what"
    }
}

# Hashes returns relative path -> hash for every file under a folder.
function Hashes([string]$root, [string]$algorithm) {
    $map = @{}
    $full = (Resolve-Path -LiteralPath $root).Path
    Get-ChildItem -LiteralPath $full -Recurse -File | ForEach-Object {
        $rel = $_.FullName.Substring($full.Length).TrimStart("\", "/") -replace "\\", "/"
        $map[$rel] = (Get-FileHash -LiteralPath $_.FullName -Algorithm $algorithm).Hash.ToLower()
    }
    return $map
}

function SameMaps($a, $b) {
    if ($a.Count -ne $b.Count) { return $false }
    foreach ($key in $a.Keys) {
        if (-not $b.ContainsKey($key) -or $a[$key] -ne $b[$key]) { return $false }
    }
    return $true
}

function Listed($result) {
    return @($result.Lines | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne "" })
}

Write-Host "== nclone smoke test on $target"
$r = Run "version" @("version")
Check ($r.Code -eq 0) "nclone version runs"
if ($r.Lines.Count -gt 0) { Write-Host ("     " + $r.Lines[0]) }

$r = Run "lsf-top" @("lsf", $Remote)
Check ($r.Code -eq 0) "the top page of $Remote can be listed"
if ($r.Code -ne 0) {
    Write-Host "Stopped: nclone cannot read $Remote. See $($r.Log)"
    exit 1
}

# A few small files of types Notion accepts, one in a sub folder
$png = [Convert]::FromBase64String("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")
[IO.File]::WriteAllBytes((Join-Path $src "photo.png"), $png)
$pdf = "%PDF-1.4`n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj`n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj`n" +
    "3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]>>endobj`ntrailer<</Root 1 0 R>>`n%%EOF`n"
[IO.File]::WriteAllText((Join-Path $src $report), $pdf, $utf8)
[IO.File]::WriteAllText((Join-Path $src "notes.txt"), "first line`n", $utf8)
[IO.File]::WriteAllText((Join-Path (Join-Path $src $subdir) $memo), "memo`n", $utf8)

Write-Host "== copy, list, check"
$r = Run "copy" @("copy", $src, $target, "-v")
Check ($r.Code -eq 0) "copy uploads the folder to a new page"
$r = Run "lsf" @("lsf", "-R", $target)
$listed = Listed $r
$want = @("notes.txt", "photo.png", $report, "$subdir/", "$subdir/$memo")
$missing = @($want | Where-Object { $listed -notcontains $_ })
Check (($r.Code -eq 0) -and ($missing.Count -eq 0)) "lsf -R shows every file and the sub folder"
$r = Run "check-download" @("check", $src, $target, "--download")
Check ($r.Code -eq 0) "check --download finds no differences"

if ($Extended) {
    $r = Run "check-md5" @("check", $src, $target)
    Check (($r.Code -eq 0) -and ($r.Out -notmatch "No common hash")) "check compares MD5 checksums without downloading"
    $r = Run "hashsum" @("hashsum", "MD5", $target)
    $remoteMd5 = @{}
    foreach ($line in $r.Lines) {
        if ($line -match "^([0-9a-f]{32})  (.+)$") { $remoteMd5[$matches[2]] = $matches[1] }
    }
    Check (($r.Code -eq 0) -and (SameMaps (Hashes $src "MD5") $remoteMd5)) "hashsum MD5 matches the local files"
}

Write-Host "== change a file, sync, copy back"
[IO.File]::WriteAllText((Join-Path $src "notes.txt"), "first line`nsecond line`n", $utf8)
$r = Run "sync" @("sync", $src, $target, "-v")
Check ($r.Code -eq 0) "sync sends the changed file"
$r = Run "check-after-sync" @("check", $src, $target, "--download")
Check ($r.Code -eq 0) "the changed file arrived intact"
$r = Run "copy-back" @("copy", $target, $back)
Check (($r.Code -eq 0) -and (SameMaps (Hashes $src "SHA256") (Hashes $back "SHA256"))) "files copied back are identical to the originals"

if ($Extended) {
    Write-Host "== changes made in Notion without uploading again"
    $r = Run "touch" @("touch", "$target/photo.png", "-t", "2020-01-02T03:04:05", "-v")
    Check ($r.Code -eq 0) "touch changes the time of a file"
    $r = Run "lsjson-photo" @("lsjson", "$target/photo.png")
    $kept = $false
    try {
        $entry = @($r.Out | ConvertFrom-Json)[0]
        $value = $entry.ModTime
        if ($value -is [DateTime]) { $utc = $value.ToUniversalTime() } else { $utc = ([DateTimeOffset]::Parse($value)).UtcDateTime }
        $kept = ($utc -eq [DateTime]::SpecifyKind([DateTime]"2020-01-02T03:04:05", [DateTimeKind]::Utc))
    } catch { $kept = $false }
    Check $kept "the new time is kept"

    $r = Run "moveto-rename" @("moveto", "$target/notes.txt", "$target/notes renamed.txt", "-v")
    Check (($r.Code -eq 0) -and ($r.Out -match "server-side")) "moveto renames a file in Notion (server-side)"
    $r = Run "movedir" @("moveto", "$target/$subdir", "$target/moved/$subdir 2", "-v")
    Check (($r.Code -eq 0) -and ($r.Out -match "Server side directory move succeeded")) "moveto moves and renames a folder in Notion (server-side)"
    $r = Run "lsf-after-moves" @("lsf", "-R", $target)
    $listed = Listed $r
    Check ((($listed -contains "notes renamed.txt") -and ($listed -notcontains "notes.txt") -and
            ($listed -contains "moved/$subdir 2/$memo") -and ($listed -notcontains "$subdir/"))) "the renamed file and the moved folder are where they should be"
    $r = Run "cat-moved" @("cat", "$target/moved/$subdir 2/$memo")
    Check (($r.Code -eq 0) -and ($r.Out.Trim() -eq "memo")) "the moved folder still holds its file"

    Write-Host "== backend status, version --check"
    $r = Run "backend-status" @("backend", "status", $Remote)
    Check (($r.Code -eq 0) -and ($r.Out -match "max_file_upload_size") -and ($r.Out -match "root_page")) "backend status reports the upload limit and the top page"
    $r = Run "version-check" @("version", "--check")
    Check (($r.Code -eq 0) -and ($r.Out -match "(?m)^latest:\s+v\d+\.\d+\.\d+")) "version --check looks up the latest nclone release"
} else {
    $r = Run "moveto" @("moveto", "$target/notes.txt", "$target/notes renamed.txt", "-v")
    $r2 = Run "lsf-after-moveto" @("lsf", $target)
    $listed = Listed $r2
    Check (($r.Code -eq 0) -and ($listed -contains "notes renamed.txt") -and ($listed -notcontains "notes.txt")) "moveto renames a file"
}

Write-Host "== delete"
$r = Run "deletefile" @("deletefile", "$target/photo.png")
Check ($r.Code -eq 0) "deletefile removes a file"
$r = Run "rmdir-not-empty" @("rmdir", $target)
Check ($r.Code -ne 0) "rmdir refuses a page that still holds files"
if (-not $Keep) {
    $r = Run "purge" @("purge", $target)
    Check ($r.Code -eq 0) "purge moves the test page to the Notion trash"
    $r = Run "lsf-top-after" @("lsf", $Remote)
    Check (($r.Code -eq 0) -and ($r.Out -notmatch [regex]::Escape($testDir))) "the test page is gone from the top page"
}

Write-Host ""
Write-Host ("{0} passed, {1} failed. Logs: {2}" -f $script:passed, $script:failed, $logs)
if ($Keep) {
    Write-Host "Kept: the page $target and the files in $work"
} elseif ($script:failed -eq 0) {
    Remove-Item -LiteralPath (Join-Path $work "src"), (Join-Path $work "back") -Recurse -Force -ErrorAction SilentlyContinue
}
if ($script:failed -eq 0) { exit 0 } else { exit 1 }
