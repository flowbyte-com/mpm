// Package testbus provides a minimal fake D-Bus session bus for tests of the
// activation monitor's notification-service probe. It implements only the
// authentication, Hello and NameHasOwner exchanges the probe needs.
package testbus

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Bus is a fake Unix session bus. The notification service owner can be
// toggled at runtime to simulate a desktop login or disconnect.
type Bus struct {
	Path   string
	owned  atomic.Bool
	ln     *net.UnixListener
	once   sync.Once
	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

// Start starts a fake session bus in a temporary directory and closes it when
// the test ends.
func Start(t testing.TB, owned bool) *Bus {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bus")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	bus := &Bus{Path: path, ln: ln, conns: map[net.Conn]struct{}{}}
	bus.owned.Store(owned)
	// Register the accept goroutine before it starts so Close's WaitGroup
	// Wait cannot race a late Add from accept.
	bus.wg.Add(1)
	go bus.accept()
	t.Cleanup(bus.Close)
	return bus
}

// SetOwned toggles whether org.freedesktop.Notifications has an owner.
func (b *Bus) SetOwned(owned bool) { b.owned.Store(owned) }

// Close stops the bus and closes active connections.
func (b *Bus) Close() {
	b.once.Do(func() {
		_ = b.ln.Close()
		b.closeConns()
		b.wg.Wait()
	})
}

func (b *Bus) closeConns() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for conn := range b.conns {
		_ = conn.Close()
	}
}

func (b *Bus) addConn(conn net.Conn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	b.conns[conn] = struct{}{}
	return true
}

func (b *Bus) removeConn(conn net.Conn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.conns, conn)
}

func (b *Bus) accept() {
	defer b.wg.Done()
	for {
		conn, err := b.ln.AcceptUnix()
		if err != nil {
			return
		}
		if !b.addConn(conn) {
			_ = conn.Close()
			return
		}
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			defer func() {
				b.removeConn(conn)
				_ = conn.Close()
			}()
			b.serve(conn)
		}()
	}
}

func (b *Bus) serve(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	reader := bufio.NewReader(conn)
	if _, err := reader.ReadByte(); err != nil { // leading NUL credentials byte
		return
	}
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "AUTH EXTERNAL ") {
		_, _ = io.WriteString(conn, "REJECTED EXTERNAL\r\n")
		return
	}
	if _, err := io.WriteString(conn, "OK 1234567890abcdef\r\n"); err != nil {
		return
	}
	line, err = reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "BEGIN" {
		return
	}
	for {
		serial, member, err := readMethodCall(reader)
		if err != nil {
			return
		}
		switch member {
		case "Hello":
			if err := writeReply(conn, serial, "s", encodeString(":1.1")); err != nil {
				return
			}
		case "NameHasOwner":
			body := make([]byte, 4)
			if b.owned.Load() {
				binary.LittleEndian.PutUint32(body, 1)
			}
			if err := writeReply(conn, serial, "b", body); err != nil {
				return
			}
		default:
			return
		}
	}
}

func readMethodCall(r io.Reader) (uint32, string, error) {
	var fixed [16]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return 0, "", err
	}
	if fixed[0] != 'l' || fixed[1] != 1 {
		return 0, "", io.ErrUnexpectedEOF
	}
	bodyLen := binary.LittleEndian.Uint32(fixed[4:8])
	serial := binary.LittleEndian.Uint32(fixed[8:12])
	fieldsLen := binary.LittleEndian.Uint32(fixed[12:16])
	fields := make([]byte, fieldsLen)
	if _, err := io.ReadFull(r, fields); err != nil {
		return 0, "", err
	}
	var member string
	pos := 0
	for pos < len(fields) {
		pos = alignOffset(pos, 8)
		if pos >= len(fields) {
			break
		}
		code := fields[pos]
		pos++
		if pos+1 > len(fields) {
			return 0, "", io.ErrUnexpectedEOF
		}
		sigLen := int(fields[pos])
		pos++
		if pos+sigLen+1 > len(fields) {
			return 0, "", io.ErrUnexpectedEOF
		}
		sig := string(fields[pos : pos+sigLen])
		pos += sigLen + 1
		pos = alignOffset(pos, typeAlignment(sig))
		switch sig {
		case "s", "o":
			if pos+4 > len(fields) {
				return 0, "", io.ErrUnexpectedEOF
			}
			n := int(binary.LittleEndian.Uint32(fields[pos : pos+4]))
			pos += 4
			if pos+n+1 > len(fields) {
				return 0, "", io.ErrUnexpectedEOF
			}
			if code == 3 {
				member = string(fields[pos : pos+n])
			}
			pos += n + 1
		case "g":
			if pos+1 > len(fields) {
				return 0, "", io.ErrUnexpectedEOF
			}
			n := int(fields[pos])
			pos++
			if pos+n+1 > len(fields) {
				return 0, "", io.ErrUnexpectedEOF
			}
			pos += n + 1
		case "u":
			if pos+4 > len(fields) {
				return 0, "", io.ErrUnexpectedEOF
			}
			pos += 4
		default:
			return 0, "", io.ErrUnexpectedEOF
		}
	}
	headerLen := 16 + int(fieldsLen)
	pad := alignOffset(headerLen, 8) - headerLen
	if _, err := io.CopyN(io.Discard, r, int64(pad)+int64(bodyLen)); err != nil {
		return 0, "", err
	}
	return serial, member, nil
}

func writeReply(w io.Writer, replySerial uint32, signature string, body []byte) error {
	var fields bytes.Buffer
	appendField := func(code byte, variantSig string, value func(*bytes.Buffer)) {
		for fields.Len()%8 != 0 {
			fields.WriteByte(0)
		}
		fields.WriteByte(code)
		fields.WriteByte(byte(len(variantSig)))
		fields.WriteString(variantSig)
		fields.WriteByte(0)
		value(&fields)
	}
	appendField(5, "u", func(b *bytes.Buffer) {
		for b.Len()%4 != 0 {
			b.WriteByte(0)
		}
		writeUint32(b, replySerial)
	})
	if signature != "" {
		appendField(8, "g", func(b *bytes.Buffer) {
			b.WriteByte(byte(len(signature)))
			b.WriteString(signature)
			b.WriteByte(0)
		})
	}
	var msg bytes.Buffer
	msg.WriteByte('l')
	msg.WriteByte(2) // METHOD_RETURN
	msg.WriteByte(0)
	msg.WriteByte(1)
	writeUint32(&msg, uint32(len(body)))
	writeUint32(&msg, 1) // message serial
	writeUint32(&msg, uint32(fields.Len()))
	msg.Write(fields.Bytes())
	for msg.Len()%8 != 0 {
		msg.WriteByte(0)
	}
	msg.Write(body)
	_, err := w.Write(msg.Bytes())
	return err
}

func encodeString(s string) []byte {
	var out bytes.Buffer
	writeUint32(&out, uint32(len(s)))
	out.WriteString(s)
	out.WriteByte(0)
	return out.Bytes()
}

func writeUint32(w *bytes.Buffer, v uint32) {
	var tmp [4]byte
	binary.LittleEndian.PutUint32(tmp[:], v)
	w.Write(tmp[:])
}

func alignOffset(offset, alignment int) int {
	if alignment <= 1 {
		return offset
	}
	if rem := offset % alignment; rem != 0 {
		return offset + alignment - rem
	}
	return offset
}

func typeAlignment(sig string) int {
	switch sig {
	case "u", "b", "s", "o":
		return 4
	default:
		return 1
	}
}
