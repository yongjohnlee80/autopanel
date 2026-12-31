package app

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	hostcontrol "github.com/yongjohnlee80/autopanel/host/control"
	"github.com/yongjohnlee80/autopanel/internal/module"
)

type pinger struct{}

func (pinger) Name() string                 { return "t" }
func (pinger) Errors() []module.PublicError { return nil }
func (pinger) Verbs() []module.Verb {
	return []module.Verb{module.Handle(module.Contract{Verb: "t.ping", Open: true}, func(context.Context, struct{}) (string, error) { return "pong", nil })}
}

// TestThePanelsLineIsMadeAgain: a core that stopped and started is found again,
// the panel is told once for each end, and a core that does not come back is an
// error and not a wait for ever.
func TestThePanelsLineIsMadeAgain(t *testing.T) {
	wait := lineWait
	lineWait = 10 * time.Second
	defer func() { lineWait = wait }()
	dir, err := os.MkdirTemp("", "line") // a socket's path is short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s")
	core := func() (stop func()) {
		t.Helper()
		srv, err := hostcontrol.Listen(path, slog.New(slog.NewTextHandler(io.Discard, nil)), hostcontrol.Access{}, pinger{})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = srv.Run(ctx) }()
		return func() { cancel(); <-done }
	}
	ctx := context.Background()
	l := &line{dial: func(ctx context.Context) (*hostcontrol.Client, error) { return hostcontrol.Dial(ctx, path) }}
	if err := l.open(ctx); err == nil {
		t.Fatal("a core that is not there was reached")
	}
	stop := core()
	if err := l.open(ctx); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{}, 8)
	l.OnEnd(func() { ended <- struct{}{} })
	ping := func() error {
		var s string
		return l.Call(ctx, "t.ping", nil, &s)
	}
	if err := ping(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		stop()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatal("the panel was not told that its connection ended")
		}
		// It is asked for while the core is away, and answers once it is back.
		got := make(chan error, 1)
		go func() { got <- ping() }()
		time.Sleep(2 * lineRetry)
		stop = core()
		if err := <-got; err != nil {
			t.Fatalf("a call made while the core was away: %v", err)
		}
	}
	stop()
	<-ended
	lineWait = 0
	if err := ping(); err == nil {
		t.Error("a call with no core succeeded")
	}
	stop = core()
	defer stop()
	if err := ping(); err != nil {
		t.Errorf("a call once the core is back: %v", err)
	}
	l.Close()
	if err := ping(); err == nil {
		t.Error("a closed line answered")
	}
	select {
	case <-ended:
		t.Error("the panel's own close was told as an end")
	case <-time.After(100 * time.Millisecond):
	}
}
