package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/config"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/index"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/redact"
	"github.com/PutraAdiJaya/gigagrid-script-vault-mcp/internal/secrets"
)

var (
	ErrRuntimeMissing = errors.New("runtime not found")
	ErrPathNotAllowed = errors.New("working directory outside allowed_roots")
	ErrRunNotFound    = errors.New("run log not found")
	runIDRe           = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
)

const maxStreamCaptureBytes = 10 * 1024 * 1024 // 10 MiB cap per stream to prevent OOM

// syncLimitedBuffer is a concurrency-safe, memory-bounded buffer for capturing process output.
type syncLimitedBuffer struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	maxBytes int
	dropped  int64
}

func newLimitedBuffer(maxBytes int) *syncLimitedBuffer {
	return &syncLimitedBuffer{maxBytes: maxBytes}
}

func (b *syncLimitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.maxBytes <= 0 {
		_, _ = b.buf.Write(p)
		return n, nil
	}
	rem := b.maxBytes - b.buf.Len()
	if rem > 0 {
		if n <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
			b.dropped += int64(n - rem)
		}
	} else {
		b.dropped += int64(n)
	}
	return n, nil
}

func (b *syncLimitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dropped > 0 {
		return b.buf.String() + fmt.Sprintf("\n[output truncated: %d bytes exceeded %d-byte capture limit]", b.dropped, b.maxBytes)
	}
	return b.buf.String()
}

// IsWindowsStoreStub reports whether path is a Microsoft Store app-execution
// alias (for example the python3.exe that only opens the Store).
func IsWindowsStoreStub(path string) bool { return isWindowsStoreStub(path) }

func isWindowsStoreStub(path string) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	return strings.Contains(strings.ToLower(filepath.ToSlash(path)), "/microsoft/windowsapps/")
}

// lookPOSIXShell resolves "bash" or "sh". An explicit config value always wins.
// On Windows an unconfigured shell prefers Git for Windows, and a bash.exe found
// under System32 (the WSL launcher, which sees a different filesystem and is slow
// to start) is never used implicitly.
func lookPOSIXShell(name, configured string) (string, error) {
	if configured != "" {
		return exec.LookPath(configured)
	}
	if runtime.GOOS != "windows" {
		return exec.LookPath(name)
	}
	var bases []string
	for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		if v := os.Getenv(env); v != "" {
			bases = append(bases, filepath.Join(v, "Git"))
		}
	}
	if v := os.Getenv("LOCALAPPDATA"); v != "" {
		bases = append(bases, filepath.Join(v, "Programs", "Git"))
	}
	for _, base := range bases {
		for _, rel := range []string{filepath.Join("usr", "bin"), "bin"} {
			p := filepath.Join(base, rel, name+".exe")
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	if strings.Contains(strings.ToLower(filepath.ToSlash(p)), "/windows/system32/") {
		return "", fmt.Errorf("%s resolves to the WSL launcher (%s); install Git for Windows or set [runtimes].%s in config.toml", name, p, name)
	}
	return p, nil
}

type Request struct {
	Kind       string // "script" | "exec"
	ScriptName string
	Code       string
	Runtime    string
	Args       map[string]string
	RawArgs    map[string]any
	Secrets    []string
	Cwd        string
	TimeoutSec int
	DryRun     bool
	Async      bool
}

type Result struct {
	RunID      string `json:"run_id"`
	Status     string `json:"status"` // "ok" | "failed" | "timeout" | "pending" | "dry_run"
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	Output     string `json:"output"`
	Truncated  bool   `json:"truncated"`
	TotalBytes int64  `json:"total_bytes"`
	CmdHash    string `json:"-"`
	DryCommand string `json:"command,omitempty"`
}

type Runner struct {
	home    string
	cfg     *config.Config
	idx     *index.Index
	secrets secrets.Provider
	warm    *warmPool // nil unless Prewarm enabled it
}

func New(home string, cfg *config.Config, idx *index.Index, sec secrets.Provider) *Runner {
	return &Runner{home: home, cfg: cfg, idx: idx, secrets: sec}
}

// WarmPowerShellEnabled reports whether warm PowerShell workers are switched on
// by config (warm_powershell) or by SV_WARM_POWERSHELL=1.
func (r *Runner) WarmPowerShellEnabled() bool {
	return r.cfg.WarmPowerShell || os.Getenv("SV_WARM_POWERSHELL") == "1"
}

// Prewarm starts the warm PowerShell worker in the background when enabled.
// Call it once, before the runner is used concurrently (sv serve does).
// Runs that arrive before the worker is ready use a cold spawn.
func (r *Runner) Prewarm() {
	if r.warm != nil || !r.WarmPowerShellEnabled() {
		return
	}
	bin, _, err := r.ResolveRuntime("powershell")
	if err != nil {
		return
	}
	r.warm = newWarmPool(bin, withGitUnixTools(buildCleanEnv(nil, nil), bin))
	if r.warm != nil {
		r.warm.start()
	}
}

// Close stops the warm worker, if any.
func (r *Runner) Close() {
	if r.warm != nil {
		r.warm.close()
	}
}

func DefaultExecRuntime() string {
	if runtime.GOOS == "windows" {
		return "powershell"
	}
	return "sh"
}

func NormalizeCmdHash(cmd string) string {
	fields := strings.Fields(cmd)
	sum := sha256.Sum256([]byte(strings.Join(fields, " ")))
	return hex.EncodeToString(sum[:])
}

func newRunID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "run_" + time.Now().UTC().Format("20060102T150405") + "_" + hex.EncodeToString(b)
}

func (r *Runner) ResolveRuntime(rt string) (string, []string, error) {
	rt = strings.ToLower(strings.TrimSpace(rt))
	if rt == "" {
		rt = DefaultExecRuntime()
	}
	switch rt {
	case "powershell":
		if r.cfg.Runtimes.PowerShell != "" {
			if p, err := exec.LookPath(r.cfg.Runtimes.PowerShell); err == nil {
				return p, []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command"}, nil
			}
			return "", nil, fmt.Errorf("%w: %s", ErrRuntimeMissing, r.cfg.Runtimes.PowerShell)
		}
		if p, err := exec.LookPath("pwsh"); err == nil {
			return p, []string{"-NoProfile", "-NonInteractive", "-Command"}, nil
		}
		if p, err := exec.LookPath("powershell"); err == nil {
			return p, []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command"}, nil
		}
		return "", nil, fmt.Errorf("%w: powershell/pwsh", ErrRuntimeMissing)
	case "bash":
		p, err := lookPOSIXShell("bash", r.cfg.Runtimes.Bash)
		if err != nil {
			return "", nil, fmt.Errorf("%w: bash (%v)", ErrRuntimeMissing, err)
		}
		return p, []string{"-c"}, nil
	case "sh":
		p, err := lookPOSIXShell("sh", r.cfg.Runtimes.Sh)
		if err != nil {
			return "", nil, fmt.Errorf("%w: sh (%v)", ErrRuntimeMissing, err)
		}
		return p, []string{"-c"}, nil
	case "cmd":
		bin := r.cfg.Runtimes.Cmd
		if bin == "" {
			bin = "cmd.exe"
		}
		p, err := exec.LookPath(bin)
		if err != nil {
			return "", nil, fmt.Errorf("%w: %s", ErrRuntimeMissing, bin)
		}
		return p, []string{"/C"}, nil
	case "python":
		bin := r.cfg.Runtimes.Python
		if bin != "" {
			p, err := exec.LookPath(bin)
			if err != nil {
				return "", nil, fmt.Errorf("%w: %s", ErrRuntimeMissing, bin)
			}
			return p, []string{"-c"}, nil
		}
		var fallback string
		for _, cand := range []string{"python3", "python"} {
			if p, err := exec.LookPath(cand); err == nil {
				if isWindowsStoreStub(p) {
					if fallback == "" {
						fallback = p
					}
					continue
				}
				return p, []string{"-c"}, nil
			}
		}
		if fallback != "" {
			return fallback, []string{"-c"}, nil
		}
		return "", nil, fmt.Errorf("%w: python3/python", ErrRuntimeMissing)
	case "node":
		bin := r.cfg.Runtimes.Node
		if bin == "" {
			bin = "node"
		}
		p, err := exec.LookPath(bin)
		if err != nil {
			return "", nil, fmt.Errorf("%w: %s", ErrRuntimeMissing, bin)
		}
		return p, []string{"-e"}, nil
	default:
		return "", nil, fmt.Errorf("%w: %s", ErrRuntimeMissing, rt)
	}
}

func (r *Runner) resolveCwd(cwd string) (string, error) {
	if strings.TrimSpace(cwd) == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		cwd = wd
	}
	ok, clean, err := r.cfg.IsPathAllowed(cwd)
	if err != nil || !ok {
		return "", fmt.Errorf("%w: %s", ErrPathNotAllowed, cwd)
	}
	return clean, nil
}

func (r *Runner) resolveSecrets(names []string) (map[string]string, []string, error) {
	secMap := make(map[string]string, len(names))
	secVals := make([]string, 0, len(names))
	for _, n := range names {
		if r.secrets == nil {
			return nil, nil, fmt.Errorf("secret %q requested but secret provider unavailable", n)
		}
		v, err := r.secrets.Get(n)
		if err != nil {
			return nil, nil, fmt.Errorf("secret %q unavailable: %w", n, err)
		}
		secMap[n] = v
		secVals = append(secVals, v)
	}
	return secMap, secVals, nil
}

func (r *Runner) Run(ctx context.Context, req Request) (*Result, error) {
	bin, baseArgs, err := r.ResolveRuntime(req.Runtime)
	if err != nil {
		return nil, err
	}
	cwd, err := r.resolveCwd(req.Cwd)
	if err != nil {
		return nil, err
	}
	secMap, secVals, err := r.resolveSecrets(req.Secrets)
	if err != nil {
		return nil, err
	}
	red := redact.New(secVals)

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = r.cfg.DefaultTimeoutSec
	}
	if timeoutSec > r.cfg.MaxTimeoutSec {
		timeoutSec = r.cfg.MaxTimeoutSec
	}

	rt := strings.ToLower(strings.TrimSpace(req.Runtime))
	if rt == "" {
		rt = DefaultExecRuntime()
	}
	execCode := wrapCodeForUTF8(rt, req.Code)

	if req.DryRun {
		var envPreview []string
		for k, v := range req.Args {
			envPreview = append(envPreview, fmt.Sprintf("SV_ARG_%s=%q", k, red.Redact(v)))
		}
		for _, sn := range req.Secrets {
			envPreview = append(envPreview, fmt.Sprintf("%s=%s", sn, redact.Mask))
		}
		preview := fmt.Sprintf("cwd=%s runtime=%s (%s)\nenv: %s\ncode:\n%s",
			cwd, rt, filepath.Base(bin), strings.Join(envPreview, " "), red.Redact(req.Code))
		return &Result{
			RunID:      "dry_run",
			Status:     "dry_run",
			ExitCode:   0,
			Output:     preview,
			DryCommand: preview,
		}, nil
	}

	runID := newRunID()
	cmdHash := NormalizeCmdHash(req.Code)
	argsJSON, _ := json.Marshal(red.RedactMap(req.RawArgs))
	startedAt := time.Now().UTC().Format(time.RFC3339)

	if r.idx != nil {
		_ = r.idx.RecordRun(index.RunRecord{
			RunID:        runID,
			Kind:         req.Kind,
			ScriptName:   req.ScriptName,
			CmdHash:      cmdHash,
			ArgsRedacted: string(argsJSON),
			Status:       "pending",
			OS:           runtime.GOOS,
			StartedAt:    startedAt,
		})
	}

	if req.Async {
		go func() {
			_, _ = r.execute(context.Background(), runID, cmdHash, startedAt, string(argsJSON), bin, baseArgs, execCode, cwd, timeoutSec, req, secMap, red)
		}()
		return &Result{
			RunID:   runID,
			Status:  "pending",
			Output:  fmt.Sprintf("Started async run %s. Poll with sv_output(run_id=%q).", runID, runID),
			CmdHash: cmdHash,
		}, nil
	}

	return r.execute(ctx, runID, cmdHash, startedAt, string(argsJSON), bin, baseArgs, execCode, cwd, timeoutSec, req, secMap, red)
}

func (r *Runner) execute(
	ctx context.Context,
	runID, cmdHash, startedAt, argsJSON string,
	bin string,
	baseArgs []string,
	execCode, cwd string,
	timeoutSec int,
	req Request,
	secMap map[string]string,
	red *redact.Redactor,
) (*Result, error) {
	start := time.Now()
	rtName := strings.ToLower(strings.TrimSpace(req.Runtime))
	if rtName == "" {
		rtName = DefaultExecRuntime()
	}
	if r.warm != nil && rtName == "powershell" {
		if res, ok := r.executeWarm(ctx, runID, cmdHash, startedAt, argsJSON, cwd, timeoutSec, req, secMap, red, start); ok {
			return res, nil
		}
	}
	args := append([]string{}, baseArgs...)
	args = append(args, execCode)

	cmd := exec.Command(bin, args...)
	cmd.Dir = cwd
	cmd.Env = withGitUnixTools(buildCleanEnv(req.Args, secMap), bin)
	configureProcAttr(cmd)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}

	killFn, cleanupFn, err := startProcess(cmd)
	if err != nil {
		return nil, err
	}
	defer cleanupFn()

	outBuf := newLimitedBuffer(maxStreamCaptureBytes)
	errBuf := newLimitedBuffer(maxStreamCaptureBytes)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(outBuf, stdoutPipe)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(errBuf, stderrPipe)
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer timer.Stop()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitCh:
	case <-timer.C:
		timedOut = true
		killFn()
		select {
		case waitErr = <-waitCh:
		case <-time.After(2 * time.Second):
		}
	case <-ctx.Done():
		timedOut = true
		killFn()
		select {
		case waitErr = <-waitCh:
		case <-time.After(2 * time.Second):
		}
	}

	// Drain pipes with a 2-second deadline so orphaned children holding handles never hang.
	pipesDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(pipesDone)
	}()
	select {
	case <-pipesDone:
	case <-time.After(2 * time.Second):
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
	}

	exitCode := 0
	status := "ok"
	if timedOut {
		status = "timeout"
		exitCode = -1
	} else if waitErr != nil {
		status = "failed"
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}
	return r.finish(runID, cmdHash, startedAt, argsJSON, req, start, status, exitCode, outBuf.String(), errBuf.String(), red, false), nil
}

// executeWarm runs a powershell request on the warm worker. ok=false means the
// worker could not take it and nothing ran; the caller then spawns cold.
func (r *Runner) executeWarm(
	ctx context.Context,
	runID, cmdHash, startedAt, argsJSON, cwd string,
	timeoutSec int,
	req Request,
	secMap map[string]string,
	red *redact.Redactor,
	start time.Time,
) (*Result, bool) {
	dir := filepath.Join(r.home, "runs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false
	}
	file := filepath.Join(dir, runID+".ps1")
	// The trailing line records $? of the last statement, so the worker can give
	// the exit code `pwsh -Command` would; an `exit N` skips it. The BOM keeps
	// Windows PowerShell 5.1 reading the file as UTF-8.
	body := "\ufeff" + req.Code + "\n$global:__sv_warm_q = $?\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		return nil, false
	}
	defer os.Remove(file)

	env := make(map[string]string, len(req.Args)+len(secMap))
	for k, v := range req.Args {
		env["SV_ARG_"+k] = v
	}
	for k, v := range secMap {
		env[k] = v
	}
	stdout, stderr, exitCode, timedOut, ok := r.warm.run(ctx, file, cwd, env, time.Duration(timeoutSec)*time.Second)
	if !ok {
		return nil, false
	}
	status := "ok"
	switch {
	case timedOut:
		status, exitCode = "timeout", -1
	case exitCode != 0:
		status = "failed"
	}
	return r.finish(runID, cmdHash, startedAt, argsJSON, req, start, status, exitCode, stdout, stderr, red, true), true
}

// finish redacts and stores the output of a completed run and builds its Result.
func (r *Runner) finish(
	runID, cmdHash, startedAt, argsJSON string,
	req Request,
	start time.Time,
	status string,
	exitCode int,
	stdoutRaw, stderrRaw string,
	red *redact.Redactor,
	warm bool,
) *Result {
	durMS := time.Since(start).Milliseconds()
	stdoutStr := red.Redact(stdoutRaw)
	stderrStr := red.Redact(stderrRaw)
	combined := combineStreams(stdoutStr, stderrStr)

	_ = r.writeRunLogs(runID, stdoutStr, stderrStr, combined)
	go r.pruneOldLogs()

	outText, truncated := formatOutput(status, exitCode, stdoutStr, stderrStr, r.cfg.MaxOutputChars)
	totalBytes := int64(len(combined))

	if r.idx != nil {
		_ = r.idx.RecordRun(index.RunRecord{
			RunID:        runID,
			Kind:         req.Kind,
			ScriptName:   req.ScriptName,
			CmdHash:      cmdHash,
			ArgsRedacted: argsJSON,
			ExitCode:     exitCode,
			Status:       status,
			DurationMS:   durMS,
			OutBytes:     totalBytes,
			Truncated:    truncated,
			OS:           runtime.GOOS,
			StartedAt:    startedAt,
			Warm:         warm,
		})
	}

	return &Result{
		RunID:      runID,
		Status:     status,
		ExitCode:   exitCode,
		DurationMS: durMS,
		Output:     outText,
		Truncated:  truncated,
		TotalBytes: totalBytes,
		CmdHash:    cmdHash,
	}
}

func wrapCodeForUTF8(rt, code string) string {
	switch rt {
	case "powershell":
		return "[Console]::InputEncoding=[System.Text.Encoding]::UTF8; [Console]::OutputEncoding=[System.Text.Encoding]::UTF8; $OutputEncoding=[System.Text.Encoding]::UTF8;\n" + code
	case "cmd":
		return "chcp 65001 >nul & " + code
	default:
		return code
	}
}

var allowedEnvKeys = []string{
	"PATH", "HOME", "USER", "USERNAME", "LOGNAME", "SHELL", "TERM",
	"TMPDIR", "TEMP", "TMP",
	"LANG", "LC_ALL", "LC_CTYPE",
	// Windows essentials
	"USERPROFILE", "HOMEDRIVE", "HOMEPATH",
	"APPDATA", "LOCALAPPDATA", "PROGRAMDATA",
	"SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT",
	"PROGRAMFILES", "PROGRAMFILES(X86)", "COMMONPROGRAMFILES",
	"OS", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS",
	"SYSTEMDRIVE", "COMPUTERNAME",
}

// withGitUnixTools makes Git for Windows' sh/bash usable outside a Git Bash
// terminal. Launched directly, they inherit only the Windows PATH, so sleep, sed,
// grep etc. (in <Git>\usr\bin) are "command not found". When bin lives inside a
// Git install, that install's usr\bin and bin are prepended to the child's PATH.
func withGitUnixTools(env []string, bin string) []string {
	if runtime.GOOS != "windows" {
		return env
	}
	dir := filepath.Dir(bin)
	var root string
	switch strings.ToLower(filepath.Base(dir)) {
	case "bin":
		root = filepath.Dir(dir)
		if strings.EqualFold(filepath.Base(root), "usr") {
			root = filepath.Dir(root)
		}
	default:
		return env
	}
	if !strings.EqualFold(filepath.Base(root), "git") {
		return env
	}
	prefix := filepath.Join(root, "usr", "bin") + ";" + filepath.Join(root, "bin")
	for i, kv := range env {
		if eq := strings.IndexByte(kv, '='); eq > 0 && strings.EqualFold(kv[:eq], "PATH") {
			env[i] = kv[:eq] + "=" + prefix + ";" + kv[eq+1:]
			return env
		}
	}
	return append(env, "PATH="+prefix)
}

func buildCleanEnv(args map[string]string, secMap map[string]string) []string {
	allow := make(map[string]bool, len(allowedEnvKeys))
	for _, k := range allowedEnvKeys {
		allow[k] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		k := kv[:eq]
		ku := strings.ToUpper(k)
		if allow[ku] || ku == "SV_HOME" {
			env = append(env, kv)
		}
	}
	env = append(env, "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8")
	for k, v := range args {
		env = append(env, fmt.Sprintf("SV_ARG_%s=%s", k, v))
	}
	for k, v := range secMap {
		env = append(env, fmt.Sprintf("%s=%s", k, v))
	}
	return env
}

func combineStreams(stdoutStr, stderrStr string) string {
	if stdoutStr != "" && stderrStr != "" {
		if !strings.HasSuffix(stdoutStr, "\n") {
			return stdoutStr + "\n" + stderrStr
		}
		return stdoutStr + stderrStr
	}
	if stdoutStr != "" {
		return stdoutStr
	}
	return stderrStr
}

func formatOutput(status string, exitCode int, stdoutStr, stderrStr string, maxChars int) (string, bool) {
	if maxChars <= 0 {
		maxChars = 2000
	}
	if status == "ok" {
		if summary, ok := extractSummaryBlock(stdoutStr); ok {
			return truncateRunes(summary, maxChars)
		}
		text := stdoutStr
		if text == "" {
			text = stderrStr
		}
		return tailLinesAndCap(text, 20, maxChars)
	}
	// Failure or timeout: prefer stderr, fallback to stdout
	src := stderrStr
	if strings.TrimSpace(src) == "" {
		src = stdoutStr
	}
	body, trunc := tailLinesAndCap(src, 40, maxChars)
	if status == "timeout" {
		prefix := "Timed out."
		if body != "" {
			return truncateRunes(prefix+"\n"+body, maxChars)
		}
		return prefix, trunc
	}
	prefix := fmt.Sprintf("Exit code %d.", exitCode)
	if body != "" {
		res, t2 := truncateRunes(prefix+"\n"+body, maxChars)
		return res, trunc || t2
	}
	return prefix, trunc
}

func extractSummaryBlock(s string) (string, bool) {
	const marker = "##SV_SUMMARY##"
	idx := strings.Index(s, marker)
	if idx < 0 {
		return "", false
	}
	rest := strings.TrimSpace(s[idx+len(marker):])
	if end := strings.Index(rest, marker); end >= 0 {
		rest = strings.TrimSpace(rest[:end])
	}
	return rest, true
}

func tailLinesAndCap(s string, maxLines, maxChars int) (string, bool) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	trimmed := strings.TrimRight(s, "\n")
	if trimmed == "" {
		return "", false
	}
	lines := strings.Split(trimmed, "\n")
	trunc := false
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
		trunc = true
	}
	joined := strings.Join(lines, "\n")
	out, t2 := truncateRunes(joined, maxChars)
	return out, trunc || t2
}

func truncateRunes(s string, maxChars int) (string, bool) {
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s, false
	}
	return string(runes[len(runes)-maxChars:]), true
}

func (r *Runner) writeRunLogs(runID, stdoutStr, stderrStr, combined string) error {
	dir := filepath.Join(r.home, "runs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.WriteFile(filepath.Join(dir, runID+".stdout"), []byte(stdoutStr), 0o600)
	_ = os.WriteFile(filepath.Join(dir, runID+".stderr"), []byte(stderrStr), 0o600)
	return os.WriteFile(filepath.Join(dir, runID+".log"), []byte(combined), 0o600)
}

func (r *Runner) ReadOutput(runID, stream string, offset, length int) (content string, nextOffset int, totalBytes int64, eof bool, err error) {
	if !runIDRe.MatchString(runID) {
		return "", 0, 0, true, ErrRunNotFound
	}
	if offset < 0 {
		offset = 0
	}
	if length <= 0 {
		length = 2000
	}
	if length > 20000 {
		length = 20000
	}
	ext := ".log"
	switch stream {
	case "stdout":
		ext = ".stdout"
	case "stderr":
		ext = ".stderr"
	default:
		ext = ".log"
	}
	path := filepath.Join(r.home, "runs", runID+ext)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", 0, 0, true, ErrRunNotFound
		}
		return "", 0, 0, true, err
	}
	totalBytes = int64(len(data))
	if offset >= len(data) {
		return "", len(data), totalBytes, true, nil
	}
	end := offset + length
	if end >= len(data) {
		end = len(data)
		eof = true
	}
	return string(data[offset:end]), end, totalBytes, eof, nil
}

func (r *Runner) pruneOldLogs() {
	days := r.cfg.LogRetentionDays
	if days <= 0 {
		days = 14
	}
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	dir := filepath.Join(r.home, "runs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
