package ipc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"testing"
)

func testRecord(kind uint16) Record {
	r := Record{Type: kind, Rate: 44100, Session: 17, Generation: 1, Channels: 2, Bits: 16}
	switch kind {
	case PCM:
		r.Frames = 2
		r.Payload = []byte{1, 2, 3, 4, 5, 6, 7, 8}
	case Volume:
		r.Payload = make([]byte, 8)
	case Failure:
		r.Payload = []byte("synthetic discontinuity")
	}
	return r
}

type fragmentReader struct{ r io.Reader }

func (r fragmentReader) Read(p []byte) (int, error) {
	if len(p) > 3 {
		p = p[:3]
	}
	return r.r.Read(p)
}

type fragmentWriter struct{ bytes.Buffer }

func (w *fragmentWriter) Write(p []byte) (int, error) {
	if len(p) > 5 {
		p = p[:5]
	}
	return w.Buffer.Write(p)
}

type zeroWriter struct{}

func (zeroWriter) Write([]byte) (int, error) { return 0, nil }

func TestRoundTripWithPartialReadsAndWrites(t *testing.T) {
	for kind := Prepare; kind <= Volume; kind++ {
		r := testRecord(kind)
		r.Sequence, r.Timestamp, r.Playtime = 28, 0x1020304050607080, 0xabcdef0123456789
		var w fragmentWriter
		if err := Write(&w, r); err != nil {
			t.Fatal(err)
		}
		if len(w.Bytes()) != HeaderSize+len(r.Payload) {
			t.Fatal("invalid record length")
		}
		if binary.BigEndian.Uint64(w.Bytes()[40:48]) != r.Timestamp {
			t.Fatal("wrong timestamp byte order")
		}
		got, err := Read(fragmentReader{bytes.NewReader(w.Bytes())})
		if err != nil {
			t.Fatal(err)
		}
		// Both nil and empty payload represent a control with zero bytes.
		if len(r.Payload) == 0 {
			r.Payload = []byte{}
		}
		if !reflect.DeepEqual(got, r) {
			t.Fatalf("got %+v want %+v", got, r)
		}
	}
}

func TestTruncationAndOversizedWireLength(t *testing.T) {
	var b bytes.Buffer
	if err := Write(&b, testRecord(PCM)); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	for n := 0; n < len(data); n++ {
		_, err := Read(bytes.NewReader(data[:n]))
		if n == 0 {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("empty stream: %v", err)
			}
		} else if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncation %d: %v", n, err)
		}
	}
	header := append([]byte(nil), data[:HeaderSize]...)
	binary.BigEndian.PutUint32(header[8:12], MaxPayload+1)
	_, err := Read(bytes.NewReader(header))
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("oversized header was not rejected before payload read: %v", err)
	}
	for _, offset := range []int{0, 4, 5} {
		bad := append([]byte(nil), data...)
		bad[offset] ^= 0xff
		if _, err = Read(bytes.NewReader(bad)); err == nil {
			t.Fatalf("accepted invalid magic/version byte %d", offset)
		}
	}
}

func TestRecordValidationRejectsMalformedPayloads(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Record)
	}{
		{"unknown type", func(r *Record) { r.Type = 99 }},
		{"zero session", func(r *Record) { r.Session = 0 }},
		{"zero generation", func(r *Record) { r.Generation = 0 }},
		{"unsupported rate", func(r *Record) { r.Rate = 48000 }},
		{"mono", func(r *Record) { r.Channels = 1 }},
		{"24 bit", func(r *Record) { r.Bits = 24 }},
		{"frame mismatch", func(r *Record) { r.Frames++ }},
		{"empty PCM", func(r *Record) { r.Frames = 0; r.Payload = nil }},
		{"frame multiplication overflow", func(r *Record) { r.Frames = 1 << 30; r.Payload = nil }},
		{"oversized payload", func(r *Record) { r.Payload = make([]byte, MaxPayload+4); r.Frames = uint32(len(r.Payload) / 4) }},
		{"control payload", func(r *Record) { r.Type = Start; r.Frames = 0 }},
		{"control frames", func(r *Record) { r.Type = Stop; r.Payload = nil }},
		{"short volume", func(r *Record) { r.Type = Volume; r.Frames = 0; r.Payload = make([]byte, 4) }},
		{"volume frames", func(r *Record) { r.Type = Volume }},
		{"large failure", func(r *Record) { r.Type = Failure; r.Frames = 0; r.Payload = make([]byte, 1025) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := testRecord(PCM)
			tc.change(&r)
			if r.Validate() == nil {
				t.Fatal("accepted malformed record")
			}
			var b bytes.Buffer
			if Write(&b, r) == nil || b.Len() != 0 {
				t.Fatal("writer emitted malformed record")
			}
		})
	}
	if err := Write(zeroWriter{}, testRecord(Start)); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal(err)
	}
	r := testRecord(PCM)
	r.Payload = make([]byte, MaxPayload)
	r.Frames = MaxPayload / 4
	if err := r.Validate(); err != nil {
		t.Fatalf("maximum valid record rejected: %v", err)
	}
}

func TestOrderedResetRejectsStalePCMAndAllowsFreshStart(t *testing.T) {
	var o Order
	prepare := testRecord(Prepare)
	start := testRecord(Start)
	start.Sequence = 1
	pcm := testRecord(PCM)
	pcm.Sequence = 2
	for _, r := range []Record{prepare, start, pcm} {
		if err := o.Accept(r); err != nil {
			t.Fatal(err)
		}
	}
	flush := testRecord(Flush)
	flush.Generation = 2
	if err := o.Accept(flush); err != nil {
		t.Fatal(err)
	}
	if err := o.Accept(pcm); err == nil {
		t.Fatal("old generation PCM resurfaced")
	}
	start.Generation = 2
	if err := o.Accept(start); err != nil {
		t.Fatal(err)
	}
	pcm.Generation = 2
	if err := o.Accept(pcm); err != nil {
		t.Fatal(err)
	}
	stop := testRecord(Stop)
	stop.Generation = 2
	stop.Sequence = 3
	if err := o.Accept(stop); err != nil {
		t.Fatal(err)
	}
	pcm.Sequence = 4
	if err := o.Accept(pcm); err == nil {
		t.Fatal("PCM after stop accepted")
	}
	prepare.Session++
	if err := o.Accept(prepare); err != nil {
		t.Fatal("new session rejected:", err)
	}
}

func TestOrderingRejectsAtomically(t *testing.T) {
	tests := []struct {
		name    string
		started bool
		change  func(*Record)
	}{
		{"PCM before start", false, func(r *Record) { *r = testRecord(PCM); r.Sequence = 1 }},
		{"duplicate start", true, func(r *Record) { r.Type = Start; r.Sequence = 2 }},
		{"wrong session", true, func(r *Record) { r.Session++; r.Sequence = 2 }},
		{"sequence gap", true, func(r *Record) { r.Sequence = 3 }},
		{"duplicate sequence", true, func(r *Record) { r.Sequence = 1 }},
		{"stale generation", true, func(r *Record) { r.Generation = 2; r.Sequence = 2 }},
		{"nonadvancing flush", true, func(r *Record) { r.Type = Flush; r.Sequence = 0 }},
		{"skipped flush generation", true, func(r *Record) { r.Type = Flush; r.Generation = 3; r.Sequence = 0 }},
		{"nonzero flush sequence", true, func(r *Record) { r.Type = Flush; r.Generation = 2; r.Sequence = 2 }},
		{"duplicate prepare", true, func(r *Record) { r.Type = Prepare; r.Sequence = 0 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var o Order
			if err := o.Accept(testRecord(Prepare)); err != nil {
				t.Fatal(err)
			}
			if tc.started {
				r := testRecord(Start)
				r.Sequence = 1
				if err := o.Accept(r); err != nil {
					t.Fatal(err)
				}
			}
			before := o
			r := testRecord(Stop)
			tc.change(&r)
			if err := o.Accept(r); err == nil {
				t.Fatal("accepted invalid lifecycle")
			}
			if o != before {
				t.Fatal("rejected record mutated lifecycle state")
			}
		})
	}
}

func FuzzReadNeverPanics(f *testing.F) {
	var b bytes.Buffer
	_ = Write(&b, testRecord(PCM))
	f.Add(b.Bytes())
	f.Add([]byte("SASB"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := Read(bytes.NewReader(data))
		if err == nil && r.Validate() != nil {
			t.Fatal("decoder accepted invalid record")
		}
	})
}
