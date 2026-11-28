// tools/miniscram-gui/runner.go
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// runningState is the snapshot of an in-flight subprocess.
type runningState struct {
	Action     string // "pack" | "unpack" | "verify"
	Input      string // source file path
	Output     string // optional; destination path for pack/unpack
	StartedAt  time.Time
	LastLine   string // most recent non-empty stderr line
	Cancelling bool   // set between Cancel() and process exit
}

// actionResult is what wait() sends on the done channel when a subprocess finishes.
type actionResult struct {
	Action     string
	Input      string
	Output     string
	DurationMs int64
	Status     string // "success" | "fail" | "cancelled"
	Error      string // tail of stderr on fail
	OutputSize int64  // os.Stat(output).Size() on success, 0 otherwise
}

// actionRunner orchestrates a single in-flight miniscram subprocess.
// Single-flight: Start refuses while one is running.
type actionRunner struct {
	mu         sync.Mutex
	binary     string // defaults to "miniscram"; tests override
	cmd        *exec.Cmd
	state      *runningState
	done       chan actionResult // buffered; drained by the UI loop
	invalidate func()

	// onUnusedScram is called from the readStderr goroutine (not the UI
	// goroutine) whenever an {"type":"unused-scram",...} event arrives.
	// This avoids the Gio frame-coalescing race — a "fail" event arriving
	// immediately after would overwrite LastLine before FrameEvent runs.
	onUnusedScram func(path string, size int64)
}

func newActionRunner(invalidate func()) *actionRunner {
	return &actionRunner{
		binary:     resolveMiniscram(),
		invalidate: invalidate,
		done:       make(chan actionResult, 1),
	}
}

// resolveMiniscram returns the path to the miniscram CLI. Looks first
// next to the running miniscram-gui binary (matches the nix package
// layout where both binaries live in the same bin/), then two
// directories up (matches the local-dev layout where `go build` at
// repo root produces ./miniscram and `go build` in tools/miniscram-gui
// produces ./tools/miniscram-gui/miniscram-gui). Falls back to plain
// "miniscram" so PATH lookup happens at exec time.
func resolveMiniscram() string {
	name := "miniscram"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe, err := os.Executable()
	if err != nil {
		return name
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	for _, candidate := range []string{
		filepath.Join(dir, name),             // sibling (nix package)
		filepath.Join(dir, "..", "..", name), // local-dev (tools/miniscram-gui/ → repo root)
	} {
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			abs, err := filepath.Abs(candidate)
			if err != nil {
				return candidate
			}
			return abs
		}
	}
	return name // PATH lookup at exec time
}

// Snapshot returns a copy of the current state, or nil when idle.
// Safe to call from any goroutine.
func (r *actionRunner) Snapshot() *runningState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == nil {
		return nil
	}
	s := *r.state
	return &s
}

// Running reports whether a subprocess is in flight.
func (r *actionRunner) Running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state != nil
}

var errAlreadyRunning = errors.New("an action is already running")

// Start spawns miniscram with the given args. action/input/output are
// recorded in runningState for UI display; they do NOT shape the
// command line — caller passes the literal argv via args.
//
// Returns errAlreadyRunning if single-flight is violated.
func (r *actionRunner) Start(action, input, output string, args ...string) error {
	r.mu.Lock()
	if r.state != nil {
		r.mu.Unlock()
		return errAlreadyRunning
	}
	cmd := exec.Command(r.binary, args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		r.mu.Unlock()
		return err
	}
	if err := cmd.Start(); err != nil {
		r.mu.Unlock()
		return err
	}
	r.cmd = cmd
	r.state = &runningState{
		Action:    action,
		Input:     input,
		Output:    output,
		StartedAt: time.Now(),
	}
	r.mu.Unlock()

	go r.readStderr(stderr)
	go r.wait()
	return nil
}

func terminateProcess(p *os.Process) error {
	if runtime.GOOS == "windows" {
		return p.Kill()
	}
	return p.Signal(syscall.SIGTERM)
}

// Cancel sends SIGTERM (or Kill on Windows) to the in-flight subprocess. No-op if idle.
func (r *actionRunner) Cancel() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == nil || r.cmd == nil || r.cmd.Process == nil {
		return
	}
	r.state.Cancelling = true
	_ = terminateProcess(r.cmd.Process)
	if r.invalidate != nil {
		r.invalidate()
	}
}

// readStderr line-tails the subprocess stderr into state.LastLine.
// Runs on its own goroutine; exits when the pipe closes.
func (r *actionRunner) readStderr(stderr io.ReadCloser) {
	scanner := bufio.NewScanner(stderr)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		r.mu.Lock()
		if r.state != nil {
			r.state.LastLine = line
		}
		r.mu.Unlock()

		// Fire onUnusedScram directly from this goroutine before
		// invalidating. Gio coalesces consecutive invalidate() calls
		// into one frame, so a "fail" event arriving immediately after
		// an "unused-scram" event would overwrite LastLine before the
		// FrameEvent loop inspects it. Dispatching here guarantees the
		// event is never dropped.
		if r.onUnusedScram != nil && len(line) > 0 && line[0] == '{' {
			var ev progressEvent
			if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == "unused-scram" && ev.Path != "" {
				r.onUnusedScram(ev.Path, ev.Size)
			}
		}

		if r.invalidate != nil {
			r.invalidate()
		}
	}
}

// wait blocks until the subprocess exits, sends the classified result
// on r.done, and clears state for the next Start.
func (r *actionRunner) wait() {
	err := r.cmd.Wait()

	r.mu.Lock()
	state := r.state
	r.cmd = nil
	r.state = nil
	r.mu.Unlock()
	if state == nil {
		// Defensive: wait runs exactly once per Start, so this is unreachable
		// unless a future change clears state from elsewhere. Don't panic.
		return
	}

	res := actionResult{
		Action:     state.Action,
		Input:      state.Input,
		Output:     state.Output,
		DurationMs: time.Since(state.StartedAt).Milliseconds(),
	}
	switch {
	case state.Cancelling:
		res.Status = "cancelled"
	case err != nil:
		res.Status = "fail"
		res.Error = prettyProgressLine(state.LastLine)
		if res.Error == "" {
			res.Error = err.Error()
		}
	default:
		res.Status = "success"
		if state.Output != "" {
			if st, err := os.Stat(state.Output); err == nil {
				res.OutputSize = st.Size()
			}
		}
	}

	// non-blocking send; the UI loop drains in FrameEvent.
	select {
	case r.done <- res:
	default:
		// shouldn't happen with cap-1 channel + single-flight; drop on the
		// floor rather than block the wait goroutine.
	}
	if r.invalidate != nil {
		r.invalidate()
	}
}
