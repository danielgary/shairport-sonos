package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func rtspFixture(t *testing.T, respond func(*net.TCPConn, int32)) (string, int, *atomic.Int32) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.AcceptTCP()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			respond(conn, attempts.Add(1))
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return "127.0.0.1", listener.Addr().(*net.TCPAddr).Port, &attempts
}

func rtspResponse(conn *net.TCPConn, status string) {
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if line == "\r\n" {
			_, _ = fmt.Fprintf(conn, "RTSP/1.0 %s\r\nCSeq: 1\r\n\r\n", status)
			return
		}
	}
}

func TestWaitOptionsRecoversFromStartupReset(t *testing.T) {
	address, port, attempts := rtspFixture(t, func(conn *net.TCPConn, attempt int32) {
		if attempt == 1 {
			_ = conn.SetLinger(0)
			return
		}
		rtspResponse(conn, "200 OK")
	})
	if err := waitOptions(context.Background(), address, port); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("wanted reset then success, got %d attempts", attempts.Load())
	}
}

func TestWaitOptionsDoesNotRetryBadRTSPStatus(t *testing.T) {
	address, port, attempts := rtspFixture(t, func(conn *net.TCPConn, _ int32) {
		rtspResponse(conn, "503 Service Unavailable")
	})
	if err := waitOptions(context.Background(), address, port); err == nil {
		t.Fatal("bad RTSP response passed readiness")
	}
	if attempts.Load() != 1 {
		t.Fatalf("bad RTSP response was retried %d times", attempts.Load())
	}
}

func TestWaitOptionsPersistentResetsHonorDeadline(t *testing.T) {
	address, port, _ := rtspFixture(t, func(conn *net.TCPConn, _ int32) {
		_ = conn.SetLinger(0)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := waitOptions(ctx, address, port); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("persistent failure did not preserve deadline: %v", err)
	}
}

func TestOptionsCancellationInterruptsStalledRead(t *testing.T) {
	connected := make(chan struct{})
	address, port, _ := rtspFixture(t, func(conn *net.TCPConn, _ int32) {
		close(connected)
		// Consume the request but deliberately send no response. Cancellation
		// should close the peer before the connection's two-second read deadline.
		buffer := make([]byte, 128)
		for {
			if _, err := conn.Read(buffer); err != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- options(ctx, address, port) }()
	<-connected
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled connection unexpectedly succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt RTSP read")
	}
}
