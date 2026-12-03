package db

import (
	"context"
	"time"
)

// FetchRows checks cancellation even when the server has already buffered rows.
func FetchRows(ctx context.Context, next func() ([]any, error), yield func([]any) bool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := next()
		if err != nil {
			return err
		}
		if !yield(row) {
			return nil
		}
	}
}

// WatchInterrupt waits for any in-flight interrupt before the caller reuses the session.
// Retry while the command is active: the first signal may arrive before server execution.
func WatchInterrupt(ctx context.Context, interrupt func(context.Context) error) func() {
	if ctx.Done() == nil {
		return func() {}
	}
	finished, joined := make(chan struct{}), make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(joined)
		for {
			interruptCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = interrupt(interruptCtx)
			cancel()
			select {
			case <-finished:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
	return func() {
		close(finished)
		if !stop() {
			<-joined
		}
	}
}

// Next reads a single row from the cursor.
func Next(ctx context.Context, c Cursor) (row []any, err error) {
	err = c.Fetch(ctx, func(v []any) bool { row = v; return false })
	return
}
