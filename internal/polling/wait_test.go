package polling

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		wake := make(chan struct{}, 1)
		wake <- struct{}{}
		if err := Wait(t.Context(), time.Hour, wake); err != nil || time.Now() != start {
			t.Fatalf("wake did not resume the worker immediately: %v", err)
		}
		if err := Delay(t.Context(), time.Second); err != nil || time.Since(start) != time.Second {
			t.Fatalf("timer did not resume the worker on schedule: %v", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := Wait(ctx, time.Hour, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("wait outlived the deadline: %v", err)
		}
	})
}
