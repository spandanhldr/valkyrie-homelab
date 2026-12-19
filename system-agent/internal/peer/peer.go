// Package peer authenticates Unix socket clients by kernel-supplied credentials.
package peer

import (
	"context"
	"net"
	"syscall"
)

// Listener accepts only connections from the allowed user IDs. A client cannot
// forge these credentials: the kernel fills SO_PEERCRED at connect time.
type Listener struct {
	*net.UnixListener
	Allowed map[uint32]bool
}

type Conn struct {
	net.Conn
	UID uint32
}

type key struct{}

func (l Listener) Accept() (net.Conn, error) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if uid, ok := credentials(c); ok && l.Allowed[uid] {
			return &Conn{Conn: c, UID: uid}, nil
		}
		c.Close()
	}
}

func credentials(c *net.UnixConn) (uint32, bool) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, false
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || cerr != nil || cred == nil {
		return 0, false
	}
	return cred.Uid, true
}

// ConnContext stores the peer UID in each request's context (http.Server.ConnContext).
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	if p, ok := c.(*Conn); ok {
		return WithUID(ctx, p.UID)
	}
	return ctx
}

func WithUID(ctx context.Context, uid uint32) context.Context {
	return context.WithValue(ctx, key{}, uid)
}

func UID(ctx context.Context) (uint32, bool) {
	uid, ok := ctx.Value(key{}).(uint32)
	return uid, ok
}
