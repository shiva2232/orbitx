package peerendpoint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

const (
	FirebaseResponseHeaderTimeout = 15 * time.Second
	FirebaseStreamIdleTimeout     = 90 * time.Second
)

var ErrStreamIdle = errors.New("Firebase peer stream idle timeout")

type activityReader struct {
	reader   io.Reader
	activity chan<- struct{}
}

func (reader activityReader) Read(buffer []byte) (int, error) {
	n, err := reader.reader.Read(buffer)
	if n > 0 {
		select {
		case reader.activity <- struct{}{}:
		default:
		}
	}
	return n, err
}

func ReadStreamWithIdleTimeout(
	ctx context.Context,
	body io.ReadCloser,
	timeout time.Duration,
	read func(io.Reader) error,
) error {
	if timeout <= 0 {
		return fmt.Errorf("stream idle timeout must be positive")
	}

	activity := make(chan struct{}, 1)
	done := make(chan struct{})
	watchdogDone := make(chan struct{})
	var idle atomic.Bool

	go func() {
		defer close(watchdogDone)
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				_ = body.Close()
				return
			case <-done:
				return
			case <-activity:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(timeout)
			case <-timer.C:
				idle.Store(true)
				_ = body.Close()
				return
			}
		}
	}()

	err := read(activityReader{reader: body, activity: activity})
	close(done)
	<-watchdogDone
	if idle.Load() {
		return fmt.Errorf("%w after %s", ErrStreamIdle, timeout)
	}
	return err
}
