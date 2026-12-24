//go:build windows

package runner

import (
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/config"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/index"
)

// Generous limits: on a loaded Windows machine PowerShell startup alone can
// take a minute. Normal runs finish far sooner.
const (
	warmTestWait   = 5 * time.Minute
	warmRunTimeout = 180
)

func newWarmTestRunners(t *testing.T) (warm, cold *Runner, work string) {
	t.Helper()
	return newWarmTestRunnersWithIndex(t, nil)
}

// newWarmTestRunnersWithIndex is newWarmTestRunners with both runners
// recording their runs in idx (nil records nothing).
func newWarmTestRunnersWithIndex(t *testing.T, idx *index.Index) (warm, cold *Runner, work string) {
	t.Helper()
	if testing.Short() {
		t.Skip("spawns PowerShell; skipped in -short")
	}
	if _, err := exec.LookPath("pwsh"); err != nil {
		if _, err := exec.LookPath("powershell"); err != nil {
			t.Skip("no PowerShell")
		}
	}
	work = t.TempDir()
	cfg := config.Default()
	cfg.AllowedRoots = []string{work}
	cold = New(t.TempDir(), cfg, idx, nil)

	wcfg := *cfg
	wcfg.WarmPowerShell = true
	warm = New(t.TempDir(), &wcfg, idx, nil)
	warm.Prewarm()
	t.Cleanup(warm.Close)
	if warm.warm == nil {
		t.Fatal("Prewarm did not create a pool")
	}
	deadline := time.Now().Add(warmTestWait)
	for {
		warm.warm.mu.Lock()
		ready := warm.warm.w != nil
		warm.warm.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("warm worker not ready")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return warm, cold, work
}

func workerPID(r *Runner) int {
	r.warm.mu.Lock()
	defer r.warm.mu.Unlock()
	if r.warm.w == nil || r.warm.w.isDead() {
		return 0
	}
	return r.warm.w.cmd.Process.Pid
}

func runPS(t *testing.T, r *Runner, work, code string, args map[string]string, timeout int) *Result {
	t.Helper()
	res, err := r.Run(context.Background(), Request{Kind: "exec", Code: code, Runtime: "powershell", Cwd: work, Args: args, TimeoutSec: timeout})
	if err != nil {
		t.Fatalf("run %q: %v", code, err)
	}
	return res
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// norm drops ANSI colour (cold pwsh emits it, the warm worker renders plain
// text), CRLF, trailing spaces and blank lines.
func norm(s string) string {
	s = ansiRe.ReplaceAllString(strings.ReplaceAll(s, "\r\n", "\n"), "")
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimRight(l, " "); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// The runs table records which runs used the warm worker, so a summary can
// report it without adding anything to the tool result.
func TestWarmRunRecordedAsWarm(t *testing.T) {
	idx, err := index.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	warm, cold, work := newWarmTestRunnersWithIndex(t, idx)
	runPS(t, cold, work, "Write-Output cold", nil, warmRunTimeout)
	runPS(t, warm, work, "Write-Output warm", nil, warmRunTimeout)
	runs, err := idx.SummaryRuns(false)
	if err != nil {
		t.Fatal(err)
	}
	var warmN, coldN int
	for _, r := range runs {
		if r.Warm {
			warmN++
		} else {
			coldN++
		}
	}
	if warmN != 1 || coldN != 1 {
		t.Fatalf("want 1 warm and 1 cold run, got warm=%d cold=%d (%+v)", warmN, coldN, runs)
	}
}

// TestWarmMatchesCold runs each snippet cold and warm and compares status and
// exit code, and the output too where it is not an error report (error reports
// differ in layout: the line number and wrapping, not the message).
func TestWarmMatchesCold(t *testing.T) {
	warm, cold, work := newWarmTestRunners(t)
	cases := []struct {
		code      string
		sameOut   bool
		errSubstr string // for error reports: must appear in both outputs
	}{
		{"Write-Output ok", true, ""},
		{"exit 5", true, ""},
		{"Write-Output a; exit 3; Write-Output b", true, ""},
		{"cmd /c exit 7", true, ""},
		{"cmd /c exit 7; Write-Output after", true, ""},
		{"cmd /c echo native-out", true, ""},
		{`cmd /c "echo native-err 1>&2"`, true, ""},
		{"Write-Error boom", true, ""},
		{"Write-Error boom; Write-Output after", true, ""},
		{`throw "fatal"`, false, "fatal"},
		{"Write-Host hosttext; Write-Warning warn1; Write-Output out1", true, ""},
		{"Get-Item nonexistent-xyz", false, "because it does not exist"},
		{"Write-Output $env:SV_ARG_foo", true, ""},
		{"(Get-Location).Path", true, ""},
		{"[pscustomobject]@{A=1;B='two'} | Format-Table -AutoSize", true, ""},
		{"Write-Output 'héllo wörld ✓'", true, ""},
		{"param([string]$x = 'dflt')\nWrite-Output $x", true, ""},
	}
	args := map[string]string{"foo": "bar"}
	for _, c := range cases {
		cr := runPS(t, cold, work, c.code, args, warmRunTimeout)
		wr := runPS(t, warm, work, c.code, args, warmRunTimeout)
		co, wo := norm(cr.Output), norm(wr.Output)
		bad := cr.Status != wr.Status || cr.ExitCode != wr.ExitCode
		if c.sameOut {
			bad = bad || co != wo
		} else {
			flat := func(s string) string { return strings.Join(strings.Fields(strings.ReplaceAll(s, "|", " ")), " ") }
			bad = bad || !strings.Contains(flat(co), c.errSubstr) || !strings.Contains(flat(wo), c.errSubstr)
		}
		if bad {
			t.Errorf("%q differs\n cold: status=%s exit=%d out=%q\n warm: status=%s exit=%d out=%q",
				c.code, cr.Status, cr.ExitCode, co, wr.Status, wr.ExitCode, wo)
		}
		if strings.Contains(wr.Output, ".ps1") {
			t.Errorf("%q: warm output names the temp script: %q", c.code, wr.Output)
		}
	}
}

// A `using` statement must come first in a script. The cold path prepends the
// UTF-8 console setup, so it fails there; the warm path runs the code as written.
func TestWarmAllowsUsingStatement(t *testing.T) {
	warm, _, work := newWarmTestRunners(t)
	got := runPS(t, warm, work, "using namespace System.Text\n[StringBuilder]::new('sb').ToString()", nil, warmRunTimeout)
	if got.Status != "ok" || strings.TrimSpace(got.Output) != "sb" {
		t.Fatalf("got status=%s out=%q", got.Status, got.Output)
	}
}

func TestWarmUsesWorkerAndIsolatesRuns(t *testing.T) {
	warm, _, work := newWarmTestRunners(t)
	pid := workerPID(warm)
	if got := runPS(t, warm, work, "$PID", nil, warmRunTimeout); strings.TrimSpace(got.Output) != strconv.Itoa(pid) {
		t.Fatalf("run did not use the warm worker: got %q, worker pid %d", got.Output, pid)
	}
	loc := norm(runPS(t, warm, work, "(Get-Location).Path", nil, warmRunTimeout).Output)
	runPS(t, warm, work, "$env:SV_LEAK = 'x'; $global:leak = 'y'; Set-Location ..; function Leak { 'z' }", nil, warmRunTimeout)
	got := runPS(t, warm, work, "\"[$env:SV_LEAK][$global:leak][$((Get-Command Leak -ErrorAction SilentlyContinue) -ne $null)]\"; (Get-Location).Path", nil, warmRunTimeout)
	if want := "[][][False]\n" + loc; norm(got.Output) != want {
		t.Fatalf("state leaked between runs: got %q want %q", norm(got.Output), want)
	}
}

func TestWarmTimeoutRecovers(t *testing.T) {
	warm, _, work := newWarmTestRunners(t)
	old := workerPID(warm)
	res := runPS(t, warm, work, "Start-Sleep -Seconds 30", nil, 2)
	if res.Status != "timeout" {
		t.Fatalf("status = %s, want timeout", res.Status)
	}
	deadline := time.Now().Add(warmTestWait)
	for {
		if p := workerPID(warm); p != 0 && p != old {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no replacement worker after timeout")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got := runPS(t, warm, work, "Write-Output back", nil, warmRunTimeout); strings.TrimSpace(got.Output) != "back" {
		t.Fatalf("after recovery got %q", got.Output)
	}
}
