package ipc

import (
	"bytes"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestPendingConnectionPreservesBytesAndEOF(t *testing.T) {
	sender, receiver := net.Pipe()
	pending := BufferConnection(receiver, 1024)
	defer pending.Close()
	data := bytes.Repeat([]byte{1, 2, 3, 4}, 128)
	done := make(chan struct{})
	go func() { sender.Write(data); sender.Close(); close(done) }()
	<-done
	got, e := io.ReadAll(pending)
	if e != nil || !bytes.Equal(got, data) {
		t.Fatalf("buffered bytes: %v %d", e, len(got))
	}
}
func TestPendingConnectionOverflowAndClose(t *testing.T) {
	sender, receiver := net.Pipe()
	pending := BufferConnection(receiver, 64)
	defer pending.Close()
	defer sender.Close()
	go sender.Write(make([]byte, 128))
	deadline := time.Now().Add(time.Second)
	for {
		pending.mu.Lock()
		e := pending.err
		pending.mu.Unlock()
		if e != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("overflow did not close connection")
		}
		time.Sleep(time.Millisecond)
	}
	var p [1]byte
	_, e := pending.Read(p[:])
	if e == nil || !strings.Contains(e.Error(), "overflow") {
		t.Fatalf("overflow: %v", e)
	}
	pending.Close()
	if _, e = pending.Read(p[:]); e == nil {
		t.Fatal("closed connection read succeeded")
	}
}
