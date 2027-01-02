package procmgr_test

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"loomos/internal/pluginapi"
	"loomos/internal/procmgr"
)

func TestBatchedLinesAndTruncation(t *testing.T) {
	var mu sync.Mutex
	var batches [][]string
	done := make(chan struct{})
	proc, err := procmgr.Start(pluginapi.ProcessSpec{
		Command:         "sh",
		Args:            []string{"-c", "i=0; while [ $i -lt 40 ]; do echo line$i; i=$((i+1)); sleep 0.002; done; head -c 500 /dev/zero | tr '\\0' 'x'; echo"},
		FlushIntervalMS: 20,
		MaxBatchLines:   64,
		MaxBatchBytes:   32768,
		MaxLineBytes:    100,
		OnLines: func(lines []string) {
			mu.Lock()
			cp := append([]string(nil), lines...)
			batches = append(batches, cp)
			mu.Unlock()
		},
		OnExit: func(int, error) { close(done) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("process did not exit")
	}
	mu.Lock()
	defer mu.Unlock()
	total := 0
	truncatedSeen := false
	for _, b := range batches {
		if len(b) == 0 || len(b) > 64 {
			t.Fatalf("bad batch size %d", len(b))
		}
		total += len(b)
		for _, line := range b {
			if strings.Contains(line, "[loomos: line truncated]") {
				truncatedSeen = true
				if len(line) > 100+len("\n[loomos: line truncated]") {
					t.Fatalf("truncated line too long: %d", len(line))
				}
			}
		}
	}
	if total != 41 {
		t.Fatalf("total lines = %d, want 41", total)
	}
	if len(batches) >= 41 {
		t.Fatalf("lines were not batched: %d batches for %d lines", len(batches), total)
	}
	if !truncatedSeen {
		t.Fatal("oversized line was not marked truncated")
	}
}

func TestCloseTerminatesProcessGroup(t *testing.T) {
	childPIDCh := make(chan int, 1)
	proc, err := procmgr.Start(pluginapi.ProcessSpec{
		Command: "sh",
		Args:    []string{"-c", "sleep 30 & echo $!; wait"},
		OnLines: func(lines []string) {
			for _, line := range lines {
				line = strings.TrimSpace(line)
				if pid, err := strconv.Atoi(line); err == nil {
					select {
					case childPIDCh <- pid:
					default:
					}
				}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var childPID int
	select {
	case childPID = <-childPIDCh:
	case <-time.After(3 * time.Second):
		t.Fatal("did not receive grandchild pid")
	}
	if err := proc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(childPID, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("grandchild pid %d still alive after process group teardown", childPID)
}

func TestWriteLineAndExitCallback(t *testing.T) {
	linesCh := make(chan []string, 4)
	exitCh := make(chan int, 1)
	proc, err := procmgr.Start(pluginapi.ProcessSpec{
		Command: "sh",
		Args:    []string{"-c", "read line; echo got:$line"},
		OnLines: func(lines []string) { linesCh <- append([]string(nil), lines...) },
		OnExit:  func(code int, err error) { exitCh <- code },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.WriteLine("hello"); err != nil {
		t.Fatalf("WriteLine: %v", err)
	}
	select {
	case lines := <-linesCh:
		if len(lines) != 1 || lines[0] != "got:hello" {
			t.Fatalf("lines = %v", lines)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no line output")
	}
	select {
	case code := <-exitCh:
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no exit callback")
	}
	_ = fmt.Sprintf
}

func TestCloseTerminatesDetachedProcessGroup(t *testing.T) {
	childPIDCh := make(chan int, 1)
	proc, err := procmgr.Start(pluginapi.ProcessSpec{
		Command:        "sh",
		Args:           []string{"-c", "sleep 30 & echo $!; wait"},
		DetachTerminal: true,
		OnLines: func(lines []string) {
			for _, line := range lines {
				line = strings.TrimSpace(line)
				if pid, err := strconv.Atoi(line); err == nil {
					select {
					case childPIDCh <- pid:
					default:
					}
				}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var childPID int
	select {
	case childPID = <-childPIDCh:
	case <-time.After(3 * time.Second):
		t.Fatal("did not receive grandchild pid")
	}
	if err := proc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(childPID, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("grandchild pid %d still alive after detached process group teardown", childPID)
}

func TestPreserveEmptyLines(t *testing.T) {
	collect := func(preserve bool) []string {
		t.Helper()
		var mu sync.Mutex
		var got []string
		done := make(chan struct{})
		spec := pluginapi.ProcessSpec{
			Command:            "sh",
			Args:               []string{"-c", "printf 'a\\n\\nb\\n\\n'"},
			FlushIntervalMS:    5,
			PreserveEmptyLines: preserve,
			OnLines: func(lines []string) {
				mu.Lock()
				got = append(got, lines...)
				mu.Unlock()
			},
			OnExit: func(int, error) { close(done) },
		}
		proc, err := procmgr.Start(spec)
		if err != nil {
			t.Fatal(err)
		}
		defer proc.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("process did not exit")
		}
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}

	kept := collect(true)
	want := []string{"a", "", "b", ""}
	if fmt.Sprint(kept) != fmt.Sprint(want) {
		t.Fatalf("preserve empty lines = %q, want %q", kept, want)
	}
	dropped := collect(false)
	if len(dropped) != 2 || dropped[0] != "a" || dropped[1] != "b" {
		t.Fatalf("default mode lines = %q, want [a b]", dropped)
	}
}
