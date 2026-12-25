package disks

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// lbu commit runs one at a time, a transient failure is tried again, and a lasting one is
// reported with lbu's own message.
func TestLbuCommitSerializedAndRetried(t *testing.T) {
	old, oldDelay := LbuRun, LbuRetryDelay
	defer func() { LbuRun, LbuRetryDelay = old, oldDelay }()
	LbuRetryDelay = time.Millisecond
	var running, most, calls atomic.Int32
	fail := atomic.Int32{}
	LbuRun = func(context.Context) ([]byte, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		calls.Add(1)
		time.Sleep(5 * time.Millisecond)
		if fail.Load() > 0 {
			fail.Add(-1)
			return []byte("tar: etc/valkyrie-agent/.watchdog-123: No such file or directory\nProblems creating archive. aborting"), errors.New("exit status 1")
		}
		return nil, nil
	}
	m := &Manager{}
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); m.LbuCommit(context.Background()) }()
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Fatalf("%d lbu commits ran at the same time", most.Load())
	}
	calls.Store(0)
	fail.Store(1) // a temporary file vanished during the archive: second try works
	if err := m.LbuCommit(context.Background()); err != nil || calls.Load() != 2 {
		t.Fatal(err, calls.Load())
	}
	calls.Store(0)
	fail.Store(10) // the USB is broken: gives up after three tries with lbu's message
	err := m.LbuCommit(context.Background())
	if err == nil || calls.Load() != 3 || !strings.Contains(err.Error(), "Problems creating archive") || !strings.Contains(err.Error(), "No such file") {
		t.Fatal(err, calls.Load())
	}
}
