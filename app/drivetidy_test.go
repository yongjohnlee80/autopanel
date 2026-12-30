package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/yongjohnlee80/autopanel/core/audit"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
)

type passes struct {
	n     int
	actor string
	at    chan int
}

func (p *passes) Tidy(ctx context.Context) (coredrive.Tidied, error) {
	p.n++
	p.actor = audit.Actor(ctx)
	defer func() { p.at <- p.n }()
	if p.n == 1 {
		return coredrive.Tidied{Trashed: 2}, errors.New("one drive could not be held")
	}
	return coredrive.Tidied{}, nil
}

// TestTheDrivesPassRunsAtOnceAndAgain: the first at the core's start, the
// next after one that failed, in nobody's name but the program's; and it ends
// with the core.
func TestTheDrivesPassRunsAtOnceAndAgain(t *testing.T) {
	first := &passes{at: make(chan int, 1)}
	short, over := context.WithCancel(context.Background())
	defer over()
	go func() { _ = tidyDrives(short, first, time.Hour, slog.New(slog.DiscardHandler)) }()
	select {
	case <-first.at:
	case <-time.After(10 * time.Second):
		t.Fatal("the first pass waited for the hour")
	}
	p := &passes{at: make(chan int, 64)}
	var said bytes.Buffer
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- tidyDrives(ctx, p, 5*time.Millisecond, slog.New(slog.NewTextHandler(&said, nil))) }()
	for want := 1; want <= 3; want++ {
		select {
		case <-p.at:
		case <-time.After(10 * time.Second):
			t.Fatalf("pass %d never ran", want)
		}
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("it ended by %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it did not end with the core")
	}
	if p.actor != "autopanel" {
		t.Errorf("the log would name %q", p.actor)
	}
	if s := said.String(); strings.Count(s, "level=ERROR") != 1 || strings.Count(s, "level=INFO") != 1 || !strings.Contains(s, "trashed=2") {
		t.Errorf("it said:\n%s", s)
	}
}
