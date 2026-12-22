# ScriptVault warm PowerShell worker host.
#
# Started once by the runner. Reads one JSON request per line from an anonymous
# pipe (handle in SV_WARM_REQ_HANDLE), runs the request's .ps1 file in a fresh
# runspace, and answers on stdout with one line: "##SVW##<nonce> <json>".
# stdin stays NUL, like a cold run, so child processes never read requests.
$ErrorActionPreference = 'Stop'
try { $PSStyle.OutputRendering = 'PlainText' } catch { }
$nonce = $env:SV_WARM_NONCE
$reqHandle = $env:SV_WARM_REQ_HANDLE
Remove-Item Env:SV_WARM_NONCE, Env:SV_WARM_REQ_HANDLE -ErrorAction SilentlyContinue

$pipe = [System.IO.Pipes.AnonymousPipeClientStream]::new([System.IO.Pipes.PipeDirection]::In, $reqHandle)
$reader = [System.IO.StreamReader]::new($pipe, [System.Text.UTF8Encoding]::new($false))
$stdout = [Console]::Out
$utf8 = [System.Text.Encoding]::UTF8

$iss = [System.Management.Automation.Runspaces.InitialSessionState]::CreateDefault2()
try { $iss.ExecutionPolicy = 'Bypass' } catch { }

function New-SvRunspace {
    $r = [runspacefactory]::CreateRunspace($iss)
    $r.Open()
    $r
}
function Send-SvLine($obj) {
    $stdout.WriteLine('##SVW##' + $nonce + ' ' + ($obj | ConvertTo-Json -Compress))
    $stdout.Flush()
}
function ConvertTo-SvB64([string]$s) { [Convert]::ToBase64String($utf8.GetBytes($s)) }

# Warm-up: pay type loading, formatting and JIT once, before the first request.
$warm = New-SvRunspace
$p = [powershell]::Create(); $p.Runspace = $warm
$null = $p.AddScript('Get-ChildItem -LiteralPath $env:SystemRoot | Select-Object -First 2 | Out-String; Write-Error x -ErrorAction SilentlyContinue')
$null = $p.Invoke(); $p.Dispose(); $warm.Dispose()
$null = Get-Item -LiteralPath $env:SystemRoot | Out-String
$next = New-SvRunspace
Send-SvLine @{ ready = $true }

$ErrorActionPreference = 'Continue'
while ($null -ne ($line = $reader.ReadLine())) {
    $req = $line | ConvertFrom-Json
    $rs = $next
    $sout = [System.Text.StringBuilder]::new()
    $serr = [System.Text.StringBuilder]::new()
    $exit = 0
    $envBefore = [Environment]::GetEnvironmentVariables()
    $cwdBefore = [Environment]::CurrentDirectory
    try {
        if ($req.env) {
            foreach ($kv in $req.env.PSObject.Properties) { [Environment]::SetEnvironmentVariable($kv.Name, [string]$kv.Value) }
        }
        [Environment]::CurrentDirectory = $req.cwd
        $null = $rs.SessionStateProxy.Path.SetLocation([System.Management.Automation.WildcardPattern]::Escape($req.cwd))

        $ps = [powershell]::Create(); $ps.Runspace = $rs
        $null = $ps.AddCommand($req.file)
        $ps.Commands.Commands[0].MergeMyResults('All', 'Output')
        $threw = $null
        $res = $null
        try { $res = $ps.Invoke() } catch {
            $threw = $_.Exception
            while ($threw -is [System.Management.Automation.MethodInvocationException] -and $threw.InnerException) { $threw = $threw.InnerException }
        }

        # Route merged records the way a cold `pwsh -Command` writes them.
        $batch = [System.Collections.Generic.List[object]]::new()
        foreach ($o in $res) {
            $isRec = $o -is [System.Management.Automation.ErrorRecord] -or $o -is [System.Management.Automation.WarningRecord] -or
                $o -is [System.Management.Automation.VerboseRecord] -or $o -is [System.Management.Automation.DebugRecord] -or
                $o -is [System.Management.Automation.InformationRecord]
            if (-not $isRec) { $batch.Add($o); continue }
            if ($batch.Count) { [void]$sout.Append(($batch | Out-String)); $batch.Clear() }
            if ($o -is [System.Management.Automation.ErrorRecord]) {
                if ("$($o.FullyQualifiedErrorId)" -like 'NativeCommandError*') { [void]$serr.AppendLine($o.ToString()) }
                else { [void]$serr.Append(($o | Out-String)) }
            } elseif ($o -is [System.Management.Automation.WarningRecord]) { [void]$sout.AppendLine('WARNING: ' + $o.Message) }
            elseif ($o -is [System.Management.Automation.VerboseRecord]) { [void]$sout.AppendLine('VERBOSE: ' + $o.Message) }
            elseif ($o -is [System.Management.Automation.DebugRecord]) { [void]$sout.AppendLine('DEBUG: ' + $o.Message) }
            else { [void]$sout.AppendLine([string]$o.MessageData) }
        }
        if ($batch.Count) { [void]$sout.Append(($batch | Out-String)) }

        # Exit code, matching `pwsh -Command`: explicit `exit N` wins; a terminating
        # error is 1; otherwise 1 when the last statement failed ($? false), else 0.
        # The runner appends `$global:__sv_warm_q = $?` to the script, so the variable
        # is set only when the script ran to its end.
        $q = $rs.SessionStateProxy.GetVariable('__sv_warm_q')
        if ($threw) {
            $exit = 1
            if ($threw -is [System.Management.Automation.IContainsErrorRecord] -and $threw.ErrorRecord) { [void]$serr.Append(($threw.ErrorRecord | Out-String)) }
            else { [void]$serr.AppendLine($threw.Message) }
        } elseif ($null -ne $q) {
            $exit = if ($q) { 0 } else { 1 }
        } else {
            $lec = $rs.SessionStateProxy.GetVariable('LASTEXITCODE')
            $exit = if ($lec -is [int]) { $lec } else { 0 }
        }
        $ps.Dispose()
    } catch {
        [void]$serr.AppendLine('warm worker: ' + $_.Exception.Message)
        $exit = 1
    } finally {
        # Undo process-wide changes so one run cannot leak into the next.
        $now = [Environment]::GetEnvironmentVariables()
        foreach ($k in @($now.Keys)) { if (-not $envBefore.Contains($k)) { [Environment]::SetEnvironmentVariable($k, $null) } }
        foreach ($k in @($envBefore.Keys)) { if ($now[$k] -ne $envBefore[$k]) { [Environment]::SetEnvironmentVariable($k, $envBefore[$k]) } }
        [Environment]::CurrentDirectory = $cwdBefore
        try { $rs.Dispose() } catch { }
    }
    # Error positions name the temp .ps1; show "line N" like an inline command would.
    # Match on the unique file name: the directory may be spelled long or 8.3-short.
    $leaf = [regex]::Escape([IO.Path]::GetFileName([string]$req.file))
    $errText = [regex]::Replace($serr.ToString(), '(?m)(?:[A-Za-z]:|\\\\)[^\r\n:]*?' + $leaf + ':', 'line ')
    Send-SvLine @{ id = $req.id; exit = $exit; stdout = (ConvertTo-SvB64 $sout.ToString()); stderr = (ConvertTo-SvB64 $errText) }
    # Open the next runspace after answering, off the caller's critical path.
    $next = New-SvRunspace
}
