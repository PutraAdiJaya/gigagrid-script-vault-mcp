# Compares running a PowerShell command in an already-open terminal shell with
# sv_exec over MCP, cold (SV_WARM_POWERSHELL=0) and warm (=1). Windows, pwsh 7.
#
# Usage, from the repository root after `go build -o sv.exe ./cmd/sv`:
#   pwsh -NoProfile -File bench/latency/terminal-vs-mcp.ps1 [-N 7] [-Out terminal-vs-mcp.json]
param(
    [int]$N = 7,
    [string]$Repo = (Get-Location).Path,
    [string]$SvExe = (Join-Path (Get-Location).Path 'sv.exe'),
    [string]$Out = 'terminal-vs-mcp.json'
)
$ErrorActionPreference = 'Stop'
Set-Location $Repo

function Median([double[]]$xs) { $s = $xs | Sort-Object; $s[[int][math]::Floor($s.Count / 2)] }

function Rpc($s, $method, $params) {
    $s.id++
    $msg = @{ jsonrpc = '2.0'; id = $s.id; method = $method; params = $params } | ConvertTo-Json -Depth 10 -Compress
    $s.p.StandardInput.WriteLine($msg); $s.p.StandardInput.Flush()
    while ($true) {
        $line = $s.p.StandardOutput.ReadLine()
        if ($null -eq $line) { throw 'server closed' }
        $o = $line | ConvertFrom-Json
        if ($o.id -eq $s.id) { return $o }
    }
}

function Start-Sv([bool]$warm) {
    $svHome = Join-Path ([IO.Path]::GetTempPath()) ('sv-latency-' + [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Force -Path $svHome | Out-Null
    Set-Content -Path (Join-Path $svHome 'config.toml') -Value ("allowed_roots = ['" + ($Repo -replace '\\', '/') + "']`n") -Encoding ascii
    $psi = [System.Diagnostics.ProcessStartInfo]::new($SvExe)
    $psi.ArgumentList.Add('serve'); $psi.WorkingDirectory = $Repo; $psi.UseShellExecute = $false
    $psi.RedirectStandardInput = $true; $psi.RedirectStandardOutput = $true; $psi.RedirectStandardError = $true
    $psi.Environment['SV_HOME'] = $svHome
    $psi.Environment['SV_WARM_POWERSHELL'] = $(if ($warm) { '1' } else { '0' })
    $p = [System.Diagnostics.Process]::Start($psi); $null = $p.StandardError.ReadToEndAsync()
    $s = [pscustomobject]@{ p = $p; id = 0; home = $svHome }
    $null = Rpc $s 'initialize' @{ protocolVersion = '2025-06-18'; capabilities = @{}; clientInfo = @{ name = 'sv-latency'; version = '1' } }
    $p.StandardInput.WriteLine('{"jsonrpc":"2.0","method":"notifications/initialized"}'); $p.StandardInput.Flush()
    $s
}

function Exec($s, $code) {
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $r = Rpc $s 'tools/call' @{ name = 'sv_exec'; arguments = @{ command = $code; runtime = 'powershell'; cwd = $Repo } }
    [pscustomobject]@{ ms = $sw.Elapsed.TotalMilliseconds; out = $r.result.structuredContent.output }
}

$cases = @(
    @{ n = 'Write-Output ok'; c = 'Write-Output ok' },
    @{ n = 'Get-ChildItem first 5'; c = 'Get-ChildItem | Select-Object -First 5 Name, Length | Format-Table -AutoSize' },
    @{ n = 'git status --short'; c = 'git status --short' },
    @{ n = 'output + Write-Error'; c = 'Write-Output $env:USERNAME; Write-Error boom' }
)

$cold = Start-Sv $false
$warm = Start-Sv $true
try {
    # Runs land on the warm worker once `$PID` stops changing.
    $sw = [System.Diagnostics.Stopwatch]::StartNew(); $last = ''; $same = 0
    while ($same -lt 2 -and $sw.Elapsed.TotalSeconds -lt 300) {
        $o = (Exec $warm '$PID').out
        if ($o -eq $last) { $same++ } else { $same = 0; $last = $o }
        if ($same -lt 2) { Start-Sleep -Milliseconds 300 }
    }
    Write-Host "warm worker ready after $([int]$sw.Elapsed.TotalSeconds)s"

    $rows = foreach ($case in $cases) {
        # Terminal: the command runs inside this already-running shell.
        $sb = [scriptblock]::Create('$ErrorActionPreference = ''Continue''; ' + $case.c + ' 2>&1 | Out-String')
        $null = & $sb
        $t = @(); for ($i = 0; $i -lt $N; $i++) { $t += (Measure-Command { $null = & $sb }).TotalMilliseconds }
        $c = @(); $null = Exec $cold $case.c; for ($i = 0; $i -lt $N; $i++) { $c += (Exec $cold $case.c).ms }
        $w = @(); $null = Exec $warm $case.c; for ($i = 0; $i -lt $N; $i++) { $w += (Exec $warm $case.c).ms }
        $row = [pscustomobject]@{
            case         = $case.n
            terminal_ms  = [math]::Round((Median $t), 1)
            mcp_cold_ms  = [math]::Round((Median $c), 0)
            mcp_warm_ms  = [math]::Round((Median $w), 0)
            warm_vs_cold = [math]::Round((Median $c) / (Median $w), 1)
        }
        Write-Host ($row | ConvertTo-Json -Compress)
        $row
    }
} finally {
    foreach ($s in @($cold, $warm)) {
        $s.p.StandardInput.Close()
        if (-not $s.p.WaitForExit(5000)) { $s.p.Kill($true) }
        Remove-Item -Recurse -Force $s.home -ErrorAction SilentlyContinue
    }
}
$rows | Format-Table -AutoSize | Out-String -Width 200 | Write-Host
$rows | ConvertTo-Json | Set-Content -Path $Out -Encoding utf8
Write-Host "saved: $Out"
