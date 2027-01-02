// Package procmgr implements host-managed line-oriented subprocesses with
// bounded line sizes, time/count/byte batched callbacks, process-group
// teardown and cordis-go lifecycle integration.
package procmgr

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"loomos/internal/pluginapi"
)

const (
	defaultFlushInterval = 20 * time.Millisecond
	defaultMaxBatchLines = 64
	defaultMaxBatchBytes = 32 * 1024
	defaultMaxLineBytes  = 4 * 1024 * 1024
	truncatedSuffix      = "\n[loomos: line truncated]"
)

// Process is a running managed subprocess.
type Process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	pid    int
	done   chan struct{}
	exitMu sync.Mutex
	exit   error
	code   int
	closed atomic.Bool
	once   sync.Once
	writeM sync.Mutex
}

var _ pluginapi.ManagedProcess = (*Process)(nil)

// Start spawns spec.Command in its own process group. The caller owns Close
// (host plugin scopes bind it to cordis-go OnDispose).
func Start(spec pluginapi.ProcessSpec) (*Process, error) {
	command := strings.TrimSpace(spec.Command)
	if command == "" {
		return nil, fmt.Errorf("process command must not be empty")
	}
	cmd := exec.Command(command, spec.Args...)
	if spec.CWD != "" {
		cmd.Dir = spec.CWD
	}
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), spec.Env...)
	}
	setProcessGroup(cmd, spec.DetachTerminal)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start %s: %w", command, err)
	}

	flushInterval := time.Duration(clampInt(spec.FlushIntervalMS, 5, 100, 20)) * time.Millisecond
	if spec.FlushIntervalMS == 0 {
		flushInterval = defaultFlushInterval
	}
	maxBatchLines := spec.MaxBatchLines
	if maxBatchLines <= 0 {
		maxBatchLines = defaultMaxBatchLines
	}
	maxBatchBytes := spec.MaxBatchBytes
	if maxBatchBytes <= 0 {
		maxBatchBytes = defaultMaxBatchBytes
	}
	maxLineBytes := spec.MaxLineBytes
	if maxLineBytes <= 0 {
		maxLineBytes = defaultMaxLineBytes
	}

	p := &Process{
		cmd:   cmd,
		stdin: stdin,
		pid:   cmd.Process.Pid,
		done:  make(chan struct{}),
	}

	stdoutCh := make(chan string, 64)
	stderrCh := make(chan string, 64)
	var readers sync.WaitGroup
	var batchers sync.WaitGroup
	readers.Add(2)
	batchers.Add(2)

	readErrCh := make(chan error, 2)
	go func() {
		defer readers.Done()
		defer close(stdoutCh)
		if err := readLines(stdout, maxLineBytes, spec.PreserveEmptyLines, stdoutCh); err != nil {
			readErrCh <- err
		}
	}()
	go func() {
		defer readers.Done()
		defer close(stderrCh)
		if err := readLines(stderr, maxLineBytes, spec.PreserveEmptyLines, stderrCh); err != nil {
			readErrCh <- err
		}
	}()

	go func() {
		defer batchers.Done()
		batchLoop(stdoutCh, flushInterval, maxBatchLines, maxBatchBytes, spec.PreserveEmptyLines, spec.OnLines)
	}()
	go func() {
		defer batchers.Done()
		batchLoop(stderrCh, flushInterval, maxBatchLines, maxBatchBytes, spec.PreserveEmptyLines, spec.OnStderrLines)
	}()

	go func() {
		readers.Wait()
		waitErr := cmd.Wait()
		batchers.Wait()
		code := 0
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		p.exitMu.Lock()
		p.exit = waitErr
		p.code = code
		p.exitMu.Unlock()
		close(p.done)
		if spec.OnExit != nil {
			spec.OnExit(code, waitErr)
		}
	}()

	return p, nil
}

func clampInt(v, lo, hi, def int) int {
	if v == 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func readLines(r io.Reader, maxLine int, preserveEmpty bool, out chan<- string) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		line, truncated, err := readBoundedLine(br, maxLine)
		if truncated {
			line += truncatedSuffix
		}
		// A blank line arrives with err == nil; an empty buffer at EOF
		// arrives with err == io.EOF and is not a line.
		if line != "" || (preserveEmpty && err == nil) {
			select {
			case out <- line:
			default:
				out <- line
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func readBoundedLine(br *bufio.Reader, maxLine int) (string, bool, error) {
	var buf []byte
	truncated := false
	for {
		frag, err := br.ReadSlice('\n')
		if len(frag) > 0 {
			if len(buf) < maxLine {
				space := maxLine - len(buf)
				if len(frag) <= space {
					buf = append(buf, frag...)
				} else {
					buf = append(buf, frag[:space]...)
					truncated = true
				}
			} else {
				truncated = true
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		line := strings.TrimRight(string(buf), "\r\n")
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) == 0 && !truncated {
				return "", false, io.EOF
			}
			return line, truncated, err
		}
		return line, truncated, nil
	}
}

func batchLoop(in <-chan string, interval time.Duration, maxLines, maxBytes int, preserveEmpty bool, emit func([]string)) {
	if emit == nil {
		for range in {
		}
		return
	}
	var batch []string
	bytes := 0
	timer := time.NewTimer(interval)
	if !timer.Stop() {
		<-timer.C
	}
	armed := false
	flush := func() {
		if len(batch) == 0 {
			return
		}
		lines := batch
		batch = nil
		bytes = 0
		if armed {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			armed = false
		}
		emit(lines)
	}
	for {
		select {
		case line, ok := <-in:
			if !ok {
				flush()
				return
			}
			if line == "" && !preserveEmpty {
				continue
			}
			batch = append(batch, line)
			bytes += len(line)
			if !armed {
				timer.Reset(interval)
				armed = true
			}
			if len(batch) >= maxLines || bytes >= maxBytes {
				flush()
			}
		case <-timer.C:
			armed = false
			flush()
		}
	}
}

// PID returns the process id.
func (p *Process) PID() int { return p.pid }

// WriteLine writes one newline-terminated line to stdin.
func (p *Process) WriteLine(line string) error {
	if p.closed.Load() {
		return fmt.Errorf("process %d is closed", p.pid)
	}
	p.writeM.Lock()
	defer p.writeM.Unlock()
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	_, err := io.WriteString(p.stdin, line)
	return err
}

// Close terminates stdin and the entire process group using the bounded
// graceful -> SIGTERM -> SIGKILL sequence. It is safe to call repeatedly.
func (p *Process) Close() error {
	p.once.Do(func() {
		p.closed.Store(true)
		_ = p.stdin.Close()
		select {
		case <-p.done:
			return
		case <-time.After(500 * time.Millisecond):
		}
		_ = terminateProcessGroup(p.pid, false)
		select {
		case <-p.done:
			return
		case <-time.After(1500 * time.Millisecond):
		}
		_ = terminateProcessGroup(p.pid, true)
		select {
		case <-p.done:
		case <-time.After(2 * time.Second):
		}
	})
	return nil
}

// Done is closed when the process has exited and callbacks have returned.
func (p *Process) Done() <-chan struct{} { return p.done }
