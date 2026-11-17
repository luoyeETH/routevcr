package router

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestStreamWatchdogFirstChunkStall(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()

	wd := NewStreamWatchdog(pr, 40*time.Millisecond, 100*time.Millisecond)
	defer wd.Close()

	_, err := wd.Next(context.Background())
	if !errors.Is(err, ErrFirstChunkStall) {
		t.Fatalf("expected ErrFirstChunkStall, got %v", err)
	}
	if !IsStallError(err) {
		t.Fatalf("expected IsStallError(err)=true")
	}
	if wd.ChunksRead() != 0 {
		t.Fatalf("expected 0 chunks read, got %d", wd.ChunksRead())
	}
}

func TestStreamWatchdogMidStreamStall(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()

	go func() {
		_, _ = pw.Write([]byte("data: {\"ok\":1}\n\n"))
		// Hold open without writing the next chunk to trigger idle stall.
		time.Sleep(250 * time.Millisecond)
		_ = pw.Close()
	}()

	wd := NewStreamWatchdog(pr, 200*time.Millisecond, 45*time.Millisecond)
	defer wd.Close()

	ev, err := wd.Next(context.Background())
	if err != nil {
		t.Fatalf("expected first event, got err: %v", err)
	}
	if ev.Data != `{"ok":1}` {
		t.Fatalf("unexpected first event data: %q", ev.Data)
	}
	if wd.TTFT() <= 0 {
		t.Fatalf("expected positive TTFT")
	}

	_, err = wd.Next(context.Background())
	if !errors.Is(err, ErrMidStreamStall) {
		t.Fatalf("expected ErrMidStreamStall on second chunk, got %v", err)
	}
	if wd.ChunksRead() != 1 {
		t.Fatalf("expected 1 chunk read, got %d", wd.ChunksRead())
	}
}

func TestStreamWatchdogCleanEOF(t *testing.T) {
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("data: chunk1\n\ndata: [DONE]\n\n"))
		_ = pw.Close()
	}()

	wd := NewStreamWatchdog(pr, 200*time.Millisecond, 200*time.Millisecond)
	defer wd.Close()

	ev1, err := wd.Next(context.Background())
	if err != nil || ev1.Data != "chunk1" {
		t.Fatalf("unexpected ev1: %+v err=%v", ev1, err)
	}
	ev2, err := wd.Next(context.Background())
	if err != nil || !ev2.IsDone() {
		t.Fatalf("unexpected ev2: %+v err=%v", ev2, err)
	}
	_, err = wd.Next(context.Background())
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF, got %v", err)
	}
}
