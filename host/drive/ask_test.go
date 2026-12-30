package drive

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// held is a core that answers a renewal when it is let go, and counts them.
type held struct {
	Core
	in  chan struct{}
	out chan struct{}
}

func (h held) Renew(ctx context.Context, _ AttemptAsk) (int64, Status) {
	h.in <- struct{}{}
	select {
	case <-h.out:
	case <-ctx.Done():
	}
	return 1, OK
}

func serve(t *testing.T, core Core) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "core.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- ServeCore(l, core) }()
	t.Cleanup(func() {
		_ = l.Close()
		if err := <-done; err != nil {
			t.Errorf("the socket ended with %v", err)
		}
	})
	return sock
}

// TestTheCoresSocketAnswersOneBoundedQuestion: what is not one question gets
// no answer; past the questions in flight the next is told so at once, which
// its asker takes for no answer; and one let go makes room.
func TestTheCoresSocketAnswersOneBoundedQuestion(t *testing.T) {
	h := held{in: make(chan struct{}, AskInFlight+1), out: make(chan struct{})}
	sock := serve(t, h)
	say := func(line string) string {
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = c.Write([]byte(line)) // a peer that closes early ends the write: the read says the rest
		got, _ := bufio.NewReader(c).ReadString('\n')
		return got
	}
	for name, line := range map[string]string{
		"no JSON":       "hello\n",
		"no question":   "{}\n",
		"two questions": `{"renew":{"content":1},"abort":{"content":1}}` + "\n",
		"one too long":  `{"renew":{"content":1,"attempt":"` + strings.Repeat("A", AskMessage) + `"}}` + "\n",
	} {
		if got := say(line); got != "" {
			t.Errorf("%s was answered %q", name, got)
		}
	}
	// A line that never ends is given up at the bound, not at the time.
	began := time.Now()
	if got := say(strings.Repeat("A", 2*AskMessage)); got != "" || time.Since(began) > time.Second {
		t.Errorf("a line with no end was answered %q after %s", got, time.Since(began))
	}
	k, answers := NewClient(sock), make(chan error, AskInFlight)
	for range AskInFlight {
		go func() {
			_, st, err := k.Renew(context.Background(), AttemptAsk{Content: 1})
			if err == nil && st != OK {
				err = errors.New(string(st))
			}
			answers <- err
		}()
	}
	for range AskInFlight {
		<-h.in
	}
	if got := say(`{"renew":{"content":1}}` + "\n"); !strings.Contains(got, string(statusBusy)) {
		t.Errorf("one question too many was answered %q", got)
	}
	if _, _, err := k.Renew(context.Background(), AttemptAsk{Content: 1}); !errors.Is(err, ErrCoreDown) {
		t.Errorf("busy, to its asker: %v", err)
	}
	close(h.out)
	for range AskInFlight {
		if err := <-answers; err != nil {
			t.Errorf("a question in flight: %v", err)
		}
	}
	if _, st, err := k.Renew(context.Background(), AttemptAsk{Content: 1}); err != nil || st != OK {
		t.Errorf("a question after them: %q, %v", st, err)
	}
}

// TestAnAnswerThatLacksWhatItPromisesIsNone: an OK with nothing in it, no
// status, or half a line is the core not answering.
func TestAnAnswerThatLacksWhatItPromisesIsNone(t *testing.T) {
	for name, line := range map[string]string{"an empty ok": `{"status":"ok"}` + "\n", "no status": "{}\n", "half a line": `{"status":"ok"`, "nothing": ""} {
		sock := filepath.Join(t.TempDir(), "core.sock")
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				_, _ = bufio.NewReader(c).ReadBytes('\n')
				_, _ = c.Write([]byte(line))
				_ = c.Close()
			}
		}()
		k, ctx := NewClient(sock), context.Background()
		_, _, claim := k.Claim(ctx, ClaimAsk{})
		_, _, commit := k.Commit(ctx, CommitAsk{})
		_, _, read := k.Read(ctx, ReadAsk{})
		_, _, settings := k.Settings(ctx)
		for _, err := range []error{claim, commit, read, settings} {
			if !errors.Is(err, ErrCoreDown) {
				t.Errorf("%s: %v", name, err)
			}
		}
		_ = l.Close()
	}
}

// TestAnAskerThatGivesUpIsNotKept: its context ends the wait at once.
func TestAnAskerThatGivesUpIsNotKept(t *testing.T) {
	h := held{in: make(chan struct{}, 1), out: make(chan struct{})}
	k := NewClient(serve(t, h))
	defer close(h.out)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() { _, _, err := k.Renew(ctx, AttemptAsk{Content: 1}); got <- err }()
	<-h.in
	cancel()
	select {
	case err := <-got:
		if !errors.Is(err, ErrCoreDown) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("still waiting for the core")
	}
}

// TestTheLongestAnswerFits: a name of 255 bytes, each written as six in JSON.
func TestTheLongestAnswerFits(t *testing.T) {
	b, err := json.Marshal(answer{Status: OK, Read: &Source{Name: strings.Repeat("<", 255), Object: strings.Repeat("a", 52), Key: make([]byte, 60), Content: 1 << 62, Size: 1 << 62, Member: 1 << 62}})
	if err != nil || len(b)+1 > AskMessage {
		t.Fatalf("%d bytes, %v", len(b), err)
	}
}
