package nbd

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// chunkServer answers one read request with one structured chunk of type
// typ: for a data chunk the 8-byte offset and dataLen bytes, for a hole or
// zero chunk the offset and a 32-bit length.
func chunkServer(srv net.Conn, typ uint16, offset uint64, dataLen int, holeLen uint32) {
	rq := make([]byte, 28)
	if _, err := io.ReadFull(srv, rq); err != nil {
		return
	}
	h := binary.BigEndian.Uint64(rq[8:])
	var payload []byte
	if typ == chunkOffsetData {
		payload = make([]byte, 8+dataLen)
		binary.BigEndian.PutUint64(payload, offset)
	} else {
		payload = make([]byte, 12)
		binary.BigEndian.PutUint64(payload, offset)
		binary.BigEndian.PutUint32(payload[8:], holeLen)
	}
	b := make([]byte, 20, 20+len(payload))
	binary.BigEndian.PutUint32(b[0:], magicStructured)
	binary.BigEndian.PutUint16(b[4:], chunkFlagDone)
	binary.BigEndian.PutUint16(b[6:], typ)
	binary.BigEndian.PutUint64(b[8:], h)
	binary.BigEndian.PutUint32(b[16:], uint32(len(payload)))
	srv.Write(append(b, payload...))
}

func chunkRead(t *testing.T, at int64, typ uint16, offset uint64, dataLen int, holeLen uint32) (err error) {
	t.Helper()
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close()
	go chunkServer(srv, typ, offset, dataLen, holeLen)
	c := &Conn{c: cli, size: 1 << 20, maxRead: defaultMaxRead, structured: true, ioTimeout: 5 * time.Second}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("offset %#x length %d: the reader panicked: %v", offset, dataLen, r)
		}
	}()
	_, err = c.ReadAt(make([]byte, 512), at)
	return err
}

// A reply chunk whose offset or length lies outside the request is an
// error that ends the connection, whatever the numbers: an offset near
// the top of the 64-bit range must not wrap the bound check into a slice
// out of range (a panic ends the reader process).
func TestChunkOutsideRequestIsAnError(t *testing.T) {
	cases := []struct {
		name    string
		at      int64
		typ     uint16
		offset  uint64
		dataLen int
		holeLen uint32
	}{
		{"data just past the buffer", 0, chunkOffsetData, 600, 16, 0},
		{"data offset near the top of int64", 0, chunkOffsetData, 0x7FFFFFFFFFFFFFF8, 16, 0},
		{"data offset with the top bit set", 0, chunkOffsetData, 0xFFFFFFFFFFFFFFF8, 16, 0},
		{"data before the request", 4096, chunkOffsetData, 0, 16, 0},
		{"data that runs past the end", 0, chunkOffsetData, 500, 16, 0},
		{"hole offset near the top of int64", 0, chunkOffsetHole, 0x7FFFFFFFFFFFFFF8, 0, 16},
		{"hole that runs past the end", 0, chunkOffsetHole, 0, 0, 0xFFFFFFFF},
		{"zero chunk offset with the top bit set", 0, chunkReadZero, 0xFFFFFFFFFFFFFF00, 0, 512},
	}
	for _, c := range cases {
		if err := chunkRead(t, c.at, c.typ, c.offset, c.dataLen, c.holeLen); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
	// Chunks inside the request are read as before.
	if err := chunkRead(t, 0, chunkOffsetData, 496, 16, 0); err != nil {
		t.Fatalf("data at the end of the request: %v", err)
	}
	if err := chunkRead(t, 4096, chunkOffsetData, 4096, 512, 0); err != nil {
		t.Fatalf("data filling the request: %v", err)
	}
	if err := chunkRead(t, 4096, chunkOffsetHole, 4096+256, 0, 256); err != nil {
		t.Fatalf("hole at the end of the request: %v", err)
	}
}
