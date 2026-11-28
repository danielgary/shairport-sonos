package ipc

import (
	"errors"
	"io"
	"net"
	"sync"
)

// BufferedConn drains a pending local receiver into a fixed-size ring while the
// previous session completes its owned Stop. Overflow closes the connection;
// it never drops bytes or grows memory to hide a long downstream outage.
type BufferedConn struct {
	net.Conn
	mu           sync.Mutex
	buf          []byte
	start, count int
	err          error
	closed       bool
	changed      chan struct{}
}

func BufferConnection(conn net.Conn, capacity int) *BufferedConn {
	if capacity < 1 {
		panic("positive pending receiver capacity required")
	}
	b := &BufferedConn{Conn: conn, buf: make([]byte, capacity), changed: make(chan struct{})}
	go b.pump()
	return b
}
func (b *BufferedConn) notify() { close(b.changed); b.changed = make(chan struct{}) }
func (b *BufferedConn) pump() {
	defer b.Conn.Close()
	chunk := make([]byte, min(16384, len(b.buf)))
	for {
		n, e := b.Conn.Read(chunk)
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return
		}
		if n > len(b.buf)-b.count {
			b.err = errors.New("pending receiver buffer overflow")
			b.notify()
			b.mu.Unlock()
			return
		}
		for i := 0; i < n; i++ {
			b.buf[(b.start+b.count+i)%len(b.buf)] = chunk[i]
		}
		b.count += n
		if e != nil {
			b.err = e
		}
		b.notify()
		b.mu.Unlock()
		if e != nil {
			return
		}
	}
}
func (b *BufferedConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return 0, net.ErrClosed
		}
		if b.err != nil && b.err != io.EOF {
			e := b.err
			b.mu.Unlock()
			return 0, e
		}
		if b.count > 0 {
			n := min(len(p), b.count)
			first := copy(p[:n], b.buf[b.start:])
			copy(p[first:n], b.buf[:n-first])
			b.start = (b.start + n) % len(b.buf)
			b.count -= n
			b.mu.Unlock()
			return n, nil
		}
		if b.err != nil {
			e := b.err
			b.mu.Unlock()
			return 0, e
		}
		changed := b.changed
		b.mu.Unlock()
		<-changed
	}
}
func (b *BufferedConn) Close() error {
	b.mu.Lock()
	b.closed = true
	b.notify()
	b.mu.Unlock()
	return b.Conn.Close()
}
