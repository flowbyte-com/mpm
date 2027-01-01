package activationmonitor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	sessionNotificationBusName = "org.freedesktop.Notifications"
	sessionBusProbeTimeout     = time.Second
	sessionBusMaxLine          = 1024
	sessionBusMaxHeaderFields  = 64 * 1024
	sessionBusMaxBody          = 64 * 1024
	sessionBusMaxMessages      = 16
)

// NotificationServiceStatus is the bounded result of probing the user session
// bus for a desktop notification service. Reason is a fixed, safe diagnostic
// suitable for logs when Available is false; it never contains environment
// values, bus addresses, or process output.
type NotificationServiceStatus struct {
	Available bool
	Reason    string
}

const (
	notificationReasonNoBus         = "no user session bus is configured"
	notificationReasonBusUnreach    = "the user session bus is not reachable"
	notificationReasonProbeFailed   = "the user session bus did not answer the notification-service query"
	notificationReasonServiceAbsent = "the desktop notification service is not available on the user session bus"
)

// CheckSessionNotificationService probes the existing user session bus
// (DBUS_SESSION_BUS_ADDRESS, or $XDG_RUNTIME_DIR/bus) for the well-known
// org.freedesktop.Notifications owner. It reads the bus state at call time
// rather than trusting process environment variables that cannot change after
// a systemd user service has started, so a monitor launched before graphical
// login can discover a notification service that appears later without a
// restart. The probe is bounded, read-only, and never starts or activates a
// service. It does not depend on DISPLAY or WAYLAND_DISPLAY.
func CheckSessionNotificationService(ctx context.Context) NotificationServiceStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, sessionBusProbeTimeout)
	defer cancel()
	candidates := sessionBusCandidates()
	if len(candidates) == 0 {
		return NotificationServiceStatus{Reason: notificationReasonNoBus}
	}
	connected := false
	queried := false
	for _, address := range candidates {
		if probeCtx.Err() != nil {
			break
		}
		conn, err := (&net.Dialer{}).DialContext(probeCtx, "unix", address)
		if err != nil {
			continue
		}
		connected = true
		owned, err := probeNotificationServiceOwner(probeCtx, conn)
		_ = conn.Close()
		if err != nil {
			continue
		}
		queried = true
		if owned {
			return NotificationServiceStatus{Available: true}
		}
	}
	switch {
	case queried:
		return NotificationServiceStatus{Reason: notificationReasonServiceAbsent}
	case connected:
		return NotificationServiceStatus{Reason: notificationReasonProbeFailed}
	default:
		return NotificationServiceStatus{Reason: notificationReasonBusUnreach}
	}
}

func sessionBusCandidates() []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(address string) {
		if address == "" {
			return
		}
		if _, ok := seen[address]; ok {
			return
		}
		seen[address] = struct{}{}
		out = append(out, address)
	}
	if raw := strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")); raw != "" {
		// libnotify/GDBus uses DBUS_SESSION_BUS_ADDRESS exclusively when it is
		// non-empty and only falls back to $XDG_RUNTIME_DIR/bus when unset.
		// The probe must observe the bus notify-send will actually use, so do
		// not append the runtime-dir bus here; an unsupported or unusable env
		// address means notifications are unavailable.
		for _, entry := range strings.Split(raw, ";") {
			if address := parseUnixBusAddress(entry); address != "" {
				add(address)
			}
		}
		return out
	}
	if dir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); dir != "" {
		add(filepath.Join(dir, "bus"))
	}
	return out
}

func parseUnixBusAddress(entry string) string {
	transport, rest, ok := strings.Cut(entry, ":")
	if !ok || transport != "unix" {
		return ""
	}
	parts := strings.Split(rest, ",")
	values := make(map[string]string, len(parts))
	for _, pair := range parts {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || key == "" {
			continue
		}
		values[key] = unescapeBusAddressValue(value)
	}
	if path := values["path"]; path != "" {
		return path
	}
	if abstract := values["abstract"]; abstract != "" {
		// Go's net package addresses the Linux abstract namespace with '@'.
		return "@" + abstract
	}
	if values["runtime"] == "yes" {
		if dir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); dir != "" {
			return filepath.Join(dir, "bus")
		}
	}
	return ""
}

func unescapeBusAddressValue(raw string) string {
	if !strings.Contains(raw, "%") {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '%' && i+2 < len(raw) {
			if decoded, err := hex.DecodeString(raw[i+1 : i+3]); err == nil {
				b.Write(decoded)
				i += 2
				continue
			}
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

func probeNotificationServiceOwner(ctx context.Context, conn net.Conn) (bool, error) {
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return false, err
		}
	} else if err := conn.SetDeadline(time.Now().Add(sessionBusProbeTimeout)); err != nil {
		return false, err
	}
	reader := bufio.NewReader(conn)
	if err := dbusAuthenticate(conn, reader); err != nil {
		return false, err
	}
	hello := dbusMethodCall{
		serial: 1,
		path:   "/org/freedesktop/DBus",
		iface:  "org.freedesktop.DBus",
		member: "Hello",
		dest:   "org.freedesktop.DBus",
		endian: 'l',
	}
	if err := writeDBusMethodCall(conn, hello); err != nil {
		return false, err
	}
	if _, err := readDBusReply(reader, hello.serial); err != nil {
		return false, err
	}
	call := dbusMethodCall{
		serial:    2,
		path:      "/org/freedesktop/DBus",
		iface:     "org.freedesktop.DBus",
		member:    "NameHasOwner",
		dest:      "org.freedesktop.DBus",
		signature: "s",
		endian:    'l',
	}
	call.body = func(e *dbusEncoder) { e.str(sessionNotificationBusName) }
	if err := writeDBusMethodCall(conn, call); err != nil {
		return false, err
	}
	reply, err := readDBusReply(reader, call.serial)
	if err != nil {
		return false, err
	}
	if len(reply.body) < 4 {
		return false, errors.New("short boolean reply from session bus")
	}
	return reply.order.Uint32(reply.body[:4]) != 0, nil
}

func dbusAuthenticate(conn net.Conn, reader *bufio.Reader) error {
	if _, err := conn.Write([]byte{0}); err != nil {
		return err
	}
	uid := hex.EncodeToString([]byte(strconv.Itoa(os.Getuid())))
	if _, err := io.WriteString(conn, "AUTH EXTERNAL "+uid+"\r\n"); err != nil {
		return err
	}
	line, err := readDBusLine(reader)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "OK ") {
		return errors.New("session bus authentication was rejected")
	}
	if _, err := io.WriteString(conn, "BEGIN\r\n"); err != nil {
		return err
	}
	return nil
}

func readDBusLine(reader *bufio.Reader) (string, error) {
	line := make([]byte, 0, 64)
	for len(line) <= sessionBusMaxLine {
		b, err := reader.ReadByte()
		if err != nil {
			return "", err
		}
		line = append(line, b)
		if len(line) > sessionBusMaxLine {
			return "", errors.New("session bus authentication line too long")
		}
		if len(line) >= 2 && line[len(line)-2] == '\r' && b == '\n' {
			return string(line), nil
		}
	}
	return "", errors.New("session bus authentication line too long")
}

type dbusMethodCall struct {
	serial    uint32
	path      string
	iface     string
	member    string
	dest      string
	signature string
	endian    byte
	body      func(*dbusEncoder)
}

func writeDBusMethodCall(w io.Writer, call dbusMethodCall) error {
	fields := &dbusEncoder{endian: byteOrderFor(call.endian)}
	fields.field(1, "o", func(e *dbusEncoder) { e.str(call.path) })
	fields.field(2, "s", func(e *dbusEncoder) { e.str(call.iface) })
	fields.field(3, "s", func(e *dbusEncoder) { e.str(call.member) })
	fields.field(6, "s", func(e *dbusEncoder) { e.str(call.dest) })
	if call.signature != "" {
		fields.field(8, "g", func(e *dbusEncoder) { e.signature(call.signature) })
	}
	body := &dbusEncoder{endian: fields.endian}
	if call.body != nil {
		call.body(body)
	}
	var msg bytes.Buffer
	msg.WriteByte(call.endian)
	msg.WriteByte(1) // METHOD_CALL
	msg.WriteByte(0) // flags
	msg.WriteByte(1) // protocol version
	writeUint32(&msg, fields.endian, uint32(body.b.Len()))
	writeUint32(&msg, fields.endian, call.serial)
	writeUint32(&msg, fields.endian, uint32(fields.b.Len()))
	msg.Write(fields.b.Bytes())
	for msg.Len()%8 != 0 {
		msg.WriteByte(0)
	}
	msg.Write(body.b.Bytes())
	_, err := w.Write(msg.Bytes())
	return err
}

type dbusEncoder struct {
	b      bytes.Buffer
	endian binary.ByteOrder
}

func (e *dbusEncoder) align(n int) {
	for e.b.Len()%n != 0 {
		e.b.WriteByte(0)
	}
}

func (e *dbusEncoder) field(code byte, variantSig string, value func(*dbusEncoder)) {
	e.align(8)
	e.b.WriteByte(code)
	e.b.WriteByte(byte(len(variantSig)))
	e.b.WriteString(variantSig)
	e.b.WriteByte(0)
	value(e)
}

func (e *dbusEncoder) putUint32(v uint32) {
	var tmp [4]byte
	e.endian.PutUint32(tmp[:], v)
	e.b.Write(tmp[:])
}

func (e *dbusEncoder) str(s string) {
	e.align(4)
	e.putUint32(uint32(len(s)))
	e.b.WriteString(s)
	e.b.WriteByte(0)
}

func (e *dbusEncoder) signature(s string) {
	e.b.WriteByte(byte(len(s)))
	e.b.WriteString(s)
	e.b.WriteByte(0)
}

func writeUint32(w io.Writer, order binary.ByteOrder, v uint32) {
	var tmp [4]byte
	order.PutUint32(tmp[:], v)
	_, _ = w.Write(tmp[:])
}

func byteOrderFor(endian byte) binary.ByteOrder {
	if endian == 'B' {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

type dbusReply struct {
	order   binary.ByteOrder
	msgType byte
	body    []byte
}

func readDBusReply(reader *bufio.Reader, wantSerial uint32) (dbusReply, error) {
	for i := 0; i < sessionBusMaxMessages; i++ {
		msgType, replySerial, order, body, err := readDBusMessage(reader)
		if err != nil {
			return dbusReply{}, err
		}
		if msgType == 4 { // signal; ignore while waiting for our reply
			continue
		}
		if replySerial != wantSerial {
			continue
		}
		if msgType == 3 {
			return dbusReply{}, errors.New("session bus returned an error reply")
		}
		if msgType != 2 {
			return dbusReply{}, errors.New("unexpected session bus message type")
		}
		return dbusReply{order: order, msgType: msgType, body: body}, nil
	}
	return dbusReply{}, errors.New("no matching session bus reply")
}

func readDBusMessage(reader *bufio.Reader) (byte, uint32, binary.ByteOrder, []byte, error) {
	var fixed [16]byte
	if _, err := io.ReadFull(reader, fixed[:]); err != nil {
		return 0, 0, nil, nil, err
	}
	var order binary.ByteOrder
	switch fixed[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return 0, 0, nil, nil, fmt.Errorf("invalid session bus endian marker")
	}
	msgType := fixed[1]
	bodyLen := order.Uint32(fixed[4:8])
	fieldsLen := order.Uint32(fixed[12:16])
	if bodyLen > sessionBusMaxBody || fieldsLen > sessionBusMaxHeaderFields {
		return 0, 0, nil, nil, errors.New("oversized session bus message")
	}
	fields := make([]byte, fieldsLen)
	if _, err := io.ReadFull(reader, fields); err != nil {
		return 0, 0, nil, nil, err
	}
	var replySerial uint32
	pos := 0
	for pos < len(fields) {
		pos = alignOffset(pos, 8)
		if pos >= len(fields) {
			break
		}
		code := fields[pos]
		pos++
		if pos+1 > len(fields) {
			return 0, 0, nil, nil, errors.New("truncated session bus header")
		}
		sigLen := int(fields[pos])
		pos++
		if pos+sigLen+1 > len(fields) {
			return 0, 0, nil, nil, errors.New("truncated session bus header signature")
		}
		sig := string(fields[pos : pos+sigLen])
		pos += sigLen
		if fields[pos] != 0 {
			return 0, 0, nil, nil, errors.New("malformed session bus header signature")
		}
		pos++
		pos = alignOffset(pos, dbusTypeAlignment(sig))
		switch sig {
		case "u":
			if pos+4 > len(fields) {
				return 0, 0, nil, nil, errors.New("truncated session bus uint32 header")
			}
			if code == 5 {
				replySerial = order.Uint32(fields[pos : pos+4])
			}
			pos += 4
		case "s", "o":
			if pos+4 > len(fields) {
				return 0, 0, nil, nil, errors.New("truncated session bus string header")
			}
			n := int(order.Uint32(fields[pos : pos+4]))
			pos += 4
			if n < 0 || pos+n+1 > len(fields) {
				return 0, 0, nil, nil, errors.New("truncated session bus string header")
			}
			pos += n + 1
		case "g":
			if pos+1 > len(fields) {
				return 0, 0, nil, nil, errors.New("truncated session bus signature header")
			}
			n := int(fields[pos])
			pos++
			if pos+n+1 > len(fields) {
				return 0, 0, nil, nil, errors.New("truncated session bus signature header")
			}
			pos += n + 1
		default:
			return 0, 0, nil, nil, fmt.Errorf("unsupported session bus header type %q", sig)
		}
	}
	headerLen := 16 + int(fieldsLen)
	pad := alignOffset(headerLen, 8) - headerLen
	if pad > 0 {
		if _, err := io.CopyN(io.Discard, reader, int64(pad)); err != nil {
			return 0, 0, nil, nil, err
		}
	}
	body := make([]byte, bodyLen)
	if _, err := io.ReadFull(reader, body); err != nil {
		return 0, 0, nil, nil, err
	}
	return msgType, replySerial, order, body, nil
}

func alignOffset(offset, alignment int) int {
	if alignment <= 1 {
		return offset
	}
	remainder := offset % alignment
	if remainder == 0 {
		return offset
	}
	return offset + alignment - remainder
}

func dbusTypeAlignment(sig string) int {
	switch sig {
	case "u", "b", "s", "o":
		return 4
	case "g":
		return 1
	default:
		return 1
	}
}
