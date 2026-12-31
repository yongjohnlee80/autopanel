package app

import (
	"context"
	"errors"
	"sync"
	"time"

	hostcontrol "github.com/yongjohnlee80/autopanel/host/control"
)

// line is the panel's connection to the core, made again when the core has
// stopped and started: an upgrade does that under every open panel. A new
// connection is signed in to by no one, since a session is the connection's in
// the core's memory, so the panel is told and asks for the login again.
//
// A call that was on its way when the connection ended is not made again: it
// may have been carried out.
type line struct {
	dial func(ctx context.Context) (*hostcontrol.Client, error)

	mu     sync.Mutex
	c      *hostcontrol.Client
	ended  func() // told of each connection that ends
	closed bool
}

// How long a call waits for a core that is starting, and between two tries.
var (
	lineWait  = 15 * time.Second
	lineRetry = 300 * time.Millisecond
)

var errLineClosed = errors.New("the panel is closing")

// open makes the first connection: a core that is not there is said at once.
func (l *line) open(ctx context.Context) error {
	c, err := l.dial(ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.take(c)
	return nil
}

// take makes c the connection, and watches it. The caller holds mu.
func (l *line) take(c *hostcontrol.Client) {
	l.c = c
	go func() {
		<-c.Done()
		l.mu.Lock()
		if l.c == c {
			l.c = nil
		}
		ended, closed := l.ended, l.closed
		l.mu.Unlock()
		if ended != nil && !closed {
			ended()
		}
	}()
}

// OnEnd has fn told of each connection that ends, off the panel's loop.
func (l *line) OnEnd(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = fn
}

// client is the connection, made again when there is none: for a while, as a
// core that starts again is away for some seconds.
func (l *line) client(ctx context.Context) (*hostcontrol.Client, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for until := time.Now().Add(lineWait); ; {
		if l.closed {
			return nil, errLineClosed
		}
		if l.c != nil {
			return l.c, nil
		}
		c, err := l.dial(ctx)
		if err == nil {
			l.take(c)
			return c, nil
		}
		if time.Now().After(until) {
			return nil, err
		}
		// Others may take the lock meanwhile, and find the connection made.
		l.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-time.After(lineRetry):
		}
		l.mu.Lock()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
}

func (l *line) Call(ctx context.Context, verb string, param, result any) error {
	c, err := l.client(ctx)
	if err != nil {
		return err
	}
	return c.Call(ctx, verb, param, result)
}

func (l *line) Close() {
	l.mu.Lock()
	c := l.c
	l.closed, l.c = true, nil
	l.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}
