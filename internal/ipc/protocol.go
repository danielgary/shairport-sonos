// Package ipc implements the bounded, network-byte-order SASB v1 protocol.
package ipc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	HeaderSize = 64
	MaxPayload = 65536
)
const (
	Prepare uint16 = 1 + iota
	Start
	PCM
	Flush
	Stop
	Failure
	Volume
)

type Record struct {
	Type                                     uint16
	Rate                                     uint32
	Session, Generation, Sequence, Timestamp uint64
	Frames                                   uint32
	Channels, Bits                           uint16
	Playtime                                 uint64
	Payload                                  []byte
}

func Read(r io.Reader) (Record, error) {
	var rec Record
	var h [HeaderSize]byte
	if _, e := io.ReadFull(r, h[:]); e != nil {
		return rec, e
	}
	b := binary.BigEndian
	if string(h[:4]) != "SASB" || b.Uint16(h[4:]) != 1 {
		return rec, errors.New("invalid IPC magic/version")
	}
	n := b.Uint32(h[8:])
	if n > MaxPayload {
		return rec, errors.New("IPC payload exceeds limit")
	}
	rec = Record{Type: b.Uint16(h[6:]), Rate: b.Uint32(h[12:]), Session: b.Uint64(h[16:]), Generation: b.Uint64(h[24:]), Sequence: b.Uint64(h[32:]), Timestamp: b.Uint64(h[40:]), Frames: b.Uint32(h[48:]), Channels: b.Uint16(h[52:]), Bits: b.Uint16(h[54:]), Playtime: b.Uint64(h[56:])}
	rec.Payload = make([]byte, int(n))
	if _, e := io.ReadFull(r, rec.Payload); e != nil {
		if e == io.EOF {
			e = io.ErrUnexpectedEOF
		}
		return rec, e
	}
	return rec, rec.Validate()
}
func (r Record) Validate() error {
	if r.Type < Prepare || r.Type > Volume || r.Session == 0 || r.Generation == 0 {
		return errors.New("invalid IPC type or zero identity")
	}
	if r.Rate != 44100 || r.Channels != 2 || r.Bits != 16 {
		return errors.New("IPC requires 44100 Hz stereo S16LE")
	}
	if len(r.Payload) > MaxPayload {
		return errors.New("IPC payload exceeds limit")
	}
	switch r.Type {
	case PCM:
		if r.Frames == 0 || uint64(r.Frames)*4 != uint64(len(r.Payload)) {
			return errors.New("PCM frame count does not match payload")
		}
	case Volume:
		if len(r.Payload) != 8 || r.Frames != 0 {
			return errors.New("invalid volume payload")
		}
	case Failure:
		if r.Frames != 0 || len(r.Payload) > 1024 {
			return errors.New("invalid error payload")
		}
	default:
		if len(r.Payload) != 0 || r.Frames != 0 {
			return errors.New("unexpected control payload")
		}
	}
	return nil
}
func Write(w io.Writer, r Record) error {
	if e := r.Validate(); e != nil {
		return e
	}
	h := make([]byte, HeaderSize+len(r.Payload))
	copy(h, "SASB")
	b := binary.BigEndian
	b.PutUint16(h[4:], 1)
	b.PutUint16(h[6:], r.Type)
	b.PutUint32(h[8:], uint32(len(r.Payload)))
	b.PutUint32(h[12:], r.Rate)
	b.PutUint64(h[16:], r.Session)
	b.PutUint64(h[24:], r.Generation)
	b.PutUint64(h[32:], r.Sequence)
	b.PutUint64(h[40:], r.Timestamp)
	b.PutUint32(h[48:], r.Frames)
	b.PutUint16(h[52:], r.Channels)
	b.PutUint16(h[54:], r.Bits)
	b.PutUint64(h[56:], r.Playtime)
	copy(h[64:], r.Payload)
	for len(h) > 0 {
		n, e := w.Write(h)
		if e != nil {
			return e
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		h = h[n:]
	}
	return nil
}

type Order struct {
	session, generation, sequence uint64
	prepared, started             bool
}

func (o *Order) Accept(r Record) error {
	if e := r.Validate(); e != nil {
		return e
	}
	if r.Type == Prepare {
		if o.prepared {
			return errors.New("prepare while session active")
		}
		if r.Sequence != 0 {
			return errors.New("prepare must begin sequence zero")
		}
		o.session = r.Session
		o.generation = r.Generation
		o.sequence = 0
		o.prepared = true
		o.started = false
		return nil
	}
	if !o.prepared || r.Session != o.session {
		return errors.New("IPC record outside prepared session")
	}
	if r.Type == Flush {
		if r.Generation != o.generation+1 || r.Sequence != 0 {
			return errors.New("reset must advance generation exactly once")
		}
		o.generation = r.Generation
		o.sequence = 0
		o.started = false
		return nil
	}
	if r.Generation != o.generation || r.Sequence != o.sequence+1 {
		return fmt.Errorf("stale or out-of-order IPC generation/sequence")
	}
	switch r.Type {
	case Start:
		if o.started {
			return errors.New("duplicate start")
		}
		o.started = true
	case PCM:
		if !o.started {
			return errors.New("PCM before start")
		}
	case Stop, Failure:
		o.prepared = false
		o.started = false
	}
	o.sequence = r.Sequence
	return nil
}
