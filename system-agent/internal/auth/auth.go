// Package auth checks the administrator's Linux password through the PAM helper. The
// account name is its only argument; passwords travel on stdin, never in argv or the
// environment.
package auth

import (
	"bytes"
	"context"
	"log"
	"os/exec"
	"sync"
	"time"
	"unicode/utf8"
)

const Helper = "/etc/valkyrie-install/auth.py"

type Verifier struct {
	mu       sync.Mutex
	attempts []time.Time
	Check    func(context.Context, []byte) bool
}

// New checks passwords of account (the administrator).
func New(account string) *Verifier {
	return &Verifier{Check: func(ctx context.Context, p []byte) bool { return PAM(ctx, account, p) }}
}

// Valid reports whether p could be a password at all (no PAM call).
func Valid(p []byte) bool {
	return len(p) >= 1 && len(p) <= 512 && !bytes.ContainsAny(p, "\x00\r\n") && utf8.Valid(p)
}

// Verify allows 5 checks a minute and one at a time, so nothing behind the agent
// can brute-force the password faster than that.
func (v *Verifier) Verify(ctx context.Context, p []byte) bool {
	if !Valid(p) {
		return false
	}
	if !v.mu.TryLock() {
		return false
	}
	defer v.mu.Unlock()
	now := time.Now()
	recent := v.attempts[:0]
	for _, t := range v.attempts {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	v.attempts = recent
	if len(recent) >= 5 {
		return false
	}
	v.attempts = append(v.attempts, now)
	ok := v.Check(ctx, p)
	if ok {
		v.attempts = v.attempts[:0]
	}
	log.Printf("PAM verification: success=%t", ok)
	return ok
}

func PAM(ctx context.Context, account string, password []byte) bool {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-IB", Helper, account)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	input := append(append([]byte(nil), password...), '\n')
	defer clear(input)
	cmd.Stdin = bytes.NewReader(input)
	return cmd.Run() == nil
}
