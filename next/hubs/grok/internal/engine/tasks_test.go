package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTasks(t *testing.T) {
	tasks := newTasks()
	if err := tasks.wait(t.Context()); err != nil {
		t.Fatalf("idle: %v", err)
	}
	release := make(chan struct{})
	tasks.run(func(context.Context) { <-release })
	short, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if err := tasks.wait(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("busy: %v", err)
	}
	close(release)
	if err := tasks.wait(t.Context()); err != nil {
		t.Errorf("finished: %v", err)
	}

	tasks.run(func(ctx context.Context) { <-ctx.Done() })
	tasks.close()
	if err := tasks.wait(t.Context()); err != nil {
		t.Errorf("closed: %v", err)
	}
	tasks.run(func(context.Context) { t.Error("started after close") })
	if err := tasks.wait(t.Context()); err != nil {
		t.Error(err)
	}
}
