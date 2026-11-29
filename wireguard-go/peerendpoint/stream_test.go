package peerendpoint

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestReadStreamWithIdleTimeoutDetectsStalledStream(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()

	err := ReadStreamWithIdleTimeout(
		context.Background(),
		reader,
		20*time.Millisecond,
		func(stream io.Reader) error {
			_, err := io.Copy(io.Discard, stream)
			return err
		},
	)
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("ReadStreamWithIdleTimeout error = %v, want idle timeout", err)
	}
}

func TestReadStreamWithIdleTimeoutResetsOnActivity(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()

	go func() {
		_, _ = writer.Write([]byte("a"))
		time.Sleep(50 * time.Millisecond)
		_, _ = writer.Write([]byte("b"))
	}()

	var received [2]byte
	err := ReadStreamWithIdleTimeout(
		context.Background(),
		reader,
		80*time.Millisecond,
		func(stream io.Reader) error {
			_, err := io.ReadFull(stream, received[:])
			return err
		},
	)
	if err != nil {
		t.Fatalf("ReadStreamWithIdleTimeout returned error: %v", err)
	}
	if string(received[:]) != "ab" {
		t.Fatalf("received %q, want %q", received, "ab")
	}
}

func TestReadStreamWithIdleTimeoutClosesOnContextCancel(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan error, 1)
	go func() {
		done <- ReadStreamWithIdleTimeout(
			ctx,
			reader,
			time.Second,
			func(stream io.Reader) error {
				_, err := io.Copy(io.Discard, stream)
				return err
			},
		)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stream reader did not stop after context cancellation")
	}
}
