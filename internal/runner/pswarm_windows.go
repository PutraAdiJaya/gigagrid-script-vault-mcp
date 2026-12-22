//go:build windows

package runner

import (
	"bufio"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed pswarm_host.ps1
var psWarmHost string

const (
	warmMarker       = "##SVW##"
	warmReadyTimeout = 3 * time.Minute // runs go cold meanwhile, so waiting costs nothing
)

// warmPool keeps one PowerShell process alive so powershell runs skip process
// startup (1-2 s on Windows). A run that finds the worker busy, starting or
// broken returns ok=false and the caller falls back to a cold spawn.
type warmPool struct {
	bin string
	env []string

	mu       sync.Mutex
	w        *psWorker
	starting bool
	closed   bool
}

type psWorker struct {
	busy    sync.Mutex
	cmd     *exec.Cmd
	job     windows.Handle
	reqW    *os.File
	nonce   string
	lines   chan string
	exited  chan struct{}
	dead    bool
	deadMu  sync.Mutex
	stopped sync.Once
}

type warmReply struct {
	ID     string `json:"id"`
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Ready  bool   `json:"ready"`
}

func newWarmPool(bin string, env []string) *warmPool {
	return &warmPool{bin: bin, env: env}
}

// start launches a worker in the background if none is alive or starting.
func (p *warmPool) start() {
	p.mu.Lock()
	if p.closed || p.starting || (p.w != nil && !p.w.isDead()) {
		p.mu.Unlock()
		return
	}
	p.starting = true
	p.mu.Unlock()

	go func() {
		w, err := spawnPSWorker(p.bin, p.env)
		p.mu.Lock()
		defer p.mu.Unlock()
		p.starting = false
		if err != nil {
			return
		}
		if p.closed {
			w.stop()
			return
		}
		p.w = w
	}()
}

func (p *warmPool) close() {
	p.mu.Lock()
	p.closed = true
	w := p.w
	p.w = nil
	p.mu.Unlock()
	if w != nil {
		w.stop()
	}
}

// run executes the .ps1 file on the warm worker. ok=false means the worker could
// not take the run (busy, starting, broken) and nothing was executed.
func (p *warmPool) run(ctx context.Context, file, cwd string, env map[string]string, timeout time.Duration) (stdout, stderr string, exit int, timedOut, ok bool) {
	p.mu.Lock()
	w := p.w
	p.mu.Unlock()
	if w == nil || w.isDead() {
		p.start()
		return "", "", 0, false, false
	}
	if !w.busy.TryLock() {
		return "", "", 0, false, false
	}
	defer w.busy.Unlock()

	id := randHex(8)
	req, _ := json.Marshal(map[string]any{"id": id, "file": file, "cwd": cwd, "env": env})
	if _, err := w.reqW.Write(append(req, '\n')); err != nil {
		w.stop()
		p.start()
		return "", "", 0, false, false
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var extra strings.Builder // stray lines a detached child wrote to the worker's stdout
	for {
		select {
		case line, open := <-w.lines:
			if !open {
				w.stop()
				p.start()
				return extra.String(), "warm worker exited during run\n", 1, false, true
			}
			rep, isReply := w.parse(line)
			if !isReply {
				extra.WriteString(line)
				extra.WriteByte('\n')
				continue
			}
			if rep.ID != id {
				continue
			}
			so, _ := base64.StdEncoding.DecodeString(rep.Stdout)
			se, _ := base64.StdEncoding.DecodeString(rep.Stderr)
			return extra.String() + string(so), string(se), rep.Exit, false, true
		case <-timer.C:
			w.stop()
			p.start()
			return extra.String(), "", -1, true, true
		case <-ctx.Done():
			w.stop()
			p.start()
			return extra.String(), "", -1, true, true
		}
	}
}

func (w *psWorker) isDead() bool {
	w.deadMu.Lock()
	defer w.deadMu.Unlock()
	return w.dead
}

// stop kills the worker and every process it started.
func (w *psWorker) stop() {
	w.stopped.Do(func() {
		w.deadMu.Lock()
		w.dead = true
		w.deadMu.Unlock()
		_ = windows.TerminateJobObject(w.job, 1)
		_ = windows.CloseHandle(w.job)
		_ = w.reqW.Close()
		if w.cmd.Process != nil {
			_ = w.cmd.Process.Kill()
		}
	})
}

func (w *psWorker) parse(line string) (warmReply, bool) {
	prefix := warmMarker + w.nonce + " "
	if !strings.HasPrefix(line, prefix) {
		return warmReply{}, false
	}
	var rep warmReply
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, prefix)), &rep); err != nil {
		return warmReply{}, false
	}
	return rep, true
}

func spawnPSWorker(bin string, env []string) (*psWorker, error) {
	reqR, reqW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	rh := windows.Handle(reqR.Fd())
	if err := windows.SetHandleInformation(rh, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		_ = reqR.Close()
		_ = reqW.Close()
		return nil, err
	}

	nonce := randHex(12)
	cmd := exec.Command(bin, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encodePSCommand(psWarmHost))
	cmd.Env = append(append([]string{}, env...),
		"SV_WARM_NONCE="+nonce,
		fmt.Sprintf("SV_WARM_REQ_HANDLE=%d", uintptr(rh)),
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:              windows.CREATE_NEW_PROCESS_GROUP,
		AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(rh)},
	}
	cmd.Stderr = io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = reqR.Close()
		_ = reqW.Close()
		return nil, err
	}

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		_ = reqR.Close()
		_ = reqW.Close()
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		_ = reqR.Close()
		_ = reqW.Close()
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		_ = reqR.Close()
		_ = reqW.Close()
		return nil, err
	}
	_ = reqR.Close() // the child holds its own copy
	if ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_INFORMATION,
		false, uint32(cmd.Process.Pid)); err == nil {
		_ = windows.AssignProcessToJobObject(job, ph)
		_ = windows.CloseHandle(ph)
	}

	w := &psWorker{cmd: cmd, job: job, reqW: reqW, nonce: nonce, lines: make(chan string, 64), exited: make(chan struct{})}
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
		for sc.Scan() {
			w.lines <- strings.TrimRight(sc.Text(), "\r")
		}
		close(w.lines)
	}()
	go func() {
		_ = cmd.Wait()
		close(w.exited)
		w.deadMu.Lock()
		w.dead = true
		w.deadMu.Unlock()
	}()

	// Wait for the ready line.
	deadline := time.NewTimer(warmReadyTimeout)
	defer deadline.Stop()
	for {
		select {
		case line, open := <-w.lines:
			if !open {
				w.stop()
				return nil, errors.New("warm worker exited before ready")
			}
			if rep, ok := w.parse(line); ok && rep.Ready {
				return w, nil
			}
		case <-deadline.C:
			w.stop()
			return nil, errors.New("warm worker not ready in time")
		}
	}
}

// encodePSCommand returns the base64 UTF-16LE form -EncodedCommand expects.
func encodePSCommand(s string) string {
	u := utf16.Encode([]rune(s))
	b := make([]byte, len(u)*2)
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[i*2:], c)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
