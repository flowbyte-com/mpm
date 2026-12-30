package pigeonhole

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	internal "github.com/flowbyte-com/mpm-core"
)

// ── identifiers and validation ────────────────────────────────────────────

// newID mints a message id in the substrate's convention: `msg-` plus
// sixteen lowercase hex characters.
func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("pigeonhole: mint a message id: %w", err)
	}
	return "msg-" + hex.EncodeToString(b[:]), nil
}

func isLowerHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ValidProjectID reports whether id is exactly `cpj-` + 16 lowercase hex.
func ValidProjectID(id string) bool {
	return len(id) == 20 && strings.HasPrefix(id, "cpj-") && isLowerHex(id[4:])
}

// ValidMessageID reports whether id is exactly `msg-` + 16 lowercase hex.
func ValidMessageID(id string) bool {
	return len(id) == 20 && strings.HasPrefix(id, "msg-") && isLowerHex(id[4:])
}

func validAddress(a string) bool {
	n := len([]byte(a))
	return n >= MinAddressBytes && n <= MaxAddressBytes
}

func validateSubject(subject string) error {
	n := len([]byte(subject))
	if n < 1 || n > MaxSubjectBytes || strings.TrimSpace(subject) == "" {
		return invalidf("subject must be 1..%d bytes and not whitespace-only", MaxSubjectBytes)
	}
	return nil
}

func validateContent(body string, reference *string) error {
	if len([]byte(body)) > MaxBodyBytes {
		return invalidf("body is %d bytes, over the %d-byte maximum", len([]byte(body)), MaxBodyBytes)
	}
	if reference != nil {
		n := len([]byte(*reference))
		if n < 1 || n > MaxReferenceBytes {
			return invalidf("reference must be 1..%d bytes", MaxReferenceBytes)
		}
	}
	if strings.TrimSpace(body) == "" && reference == nil {
		return invalidf("a body or a reference is required")
	}
	return nil
}

func validateKey(key string) error {
	n := len([]byte(key))
	if n < 1 || n > MaxKeyBytes || strings.TrimSpace(key) == "" {
		return invalidf("idempotency_key must be 1..%d bytes and not whitespace-only", MaxKeyBytes)
	}
	return nil
}

func validateSend(p SendParams) error {
	if !ValidProjectID(p.ProjectID) {
		return invalidf("project_id must be a cpj- id")
	}
	if !validAddress(p.Sender) {
		return invalidf("sender must be 1..%d bytes", MaxAddressBytes)
	}
	if !validAddress(p.Recipient) {
		return invalidf("recipient must be 1..%d bytes", MaxAddressBytes)
	}
	if err := validateSubject(p.Subject); err != nil {
		return err
	}
	if err := validateContent(p.Body, p.Reference); err != nil {
		return err
	}
	return validateKey(p.IdempotencyKey)
}

// truncatePreviewBytes truncates s to at most limit UTF-8 bytes without
// splitting a rune. A limit smaller than the first rune yields the empty
// string (still valid UTF-8); the explicit BodyTruncated boolean reports
// the omission, so previews never exceed their byte bound.
func truncatePreviewBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	if limit <= 0 {
		return ""
	}
	prev := 0
	for i := range s {
		if i == 0 {
			continue
		}
		if i > limit {
			return s[:prev]
		}
		prev = i
	}
	return s[:prev]
}

// escapeLike escapes LIKE wildcard and escape characters for a substring
// filter using ESCAPE '\'.
func escapeLike(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '%', '_':
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// truncateSubjectBytes truncates s to at most limit UTF-8 bytes without
// splitting a rune. The result is never empty if s is not.
func truncateSubjectBytes(s string, limit int) string {
	if len([]byte(s)) <= limit {
		return s
	}
	cut := 0
	for i := range s {
		if i > limit {
			break
		}
		cut = i
	}
	if cut == 0 {
		// A single rune longer than limit: keep the rune rather than
		// producing invalid UTF-8; Runes are at most 4 bytes and limit
		// is 200, so this is defensive only.
		for i := range s {
			if i > 0 {
				return s[:i]
			}
		}
		return s
	}
	return s[:cut]
}

// ── rows ──────────────────────────────────────────────────────────────────

const messageColumns = `id, project_id, sender, recipient, subject, body,
	reference, reply_to, created_at, read_at, read_by,
	acknowledged_at, acknowledged_by`

func scanMessage(scan func(...interface{}) error) (*Message, error) {
	var m Message
	var reference, replyTo, readBy, ackBy sql.NullString
	var readAt, ackAt sql.NullInt64
	if err := scan(&m.ID, &m.ProjectID, &m.Sender, &m.Recipient, &m.Subject,
		&m.Body, &reference, &replyTo, &m.CreatedAt, &readAt, &readBy,
		&ackAt, &ackBy); err != nil {
		return nil, err
	}
	if reference.Valid {
		v := reference.String
		m.Reference = &v
	}
	if replyTo.Valid {
		v := replyTo.String
		m.ReplyTo = &v
	}
	if readAt.Valid {
		v := readAt.Int64
		m.ReadAt = &v
	}
	if readBy.Valid {
		v := readBy.String
		m.ReadBy = &v
	}
	if ackAt.Valid {
		v := ackAt.Int64
		m.AcknowledgedAt = &v
	}
	if ackBy.Valid {
		v := ackBy.String
		m.AcknowledgedBy = &v
	}
	return &m, nil
}

func getMessageTx(node internal.DBNode, id string) (*Message, error) {
	row := node.QueryRowTracked(`SELECT `+messageColumns+` FROM pigeonhole_messages WHERE id = ?`, id)
	m, err := scanMessage(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: read message: %w", err)
	}
	return m, nil
}

func getByIdempotencyTx(node internal.DBNode, projectID, sender, key string) (*Message, error) {
	row := node.QueryRowTracked(`SELECT `+messageColumns+`
		FROM pigeonhole_messages
		WHERE project_id = ? AND sender = ? AND idempotency_key = ?`,
		projectID, sender, key)
	m, err := scanMessage(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: read idempotency record: %w", err)
	}
	return m, nil
}

// projectStateTx reports whether the project row exists and whether it is
// live, inside the caller's transaction.
func projectStateTx(node internal.DBNode, id string) (exists, live bool, err error) {
	var deleted sql.NullInt64
	err = node.QueryRowTracked(`SELECT deleted_at FROM projects WHERE id = ?`, id).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("pigeonhole: read project: %w", err)
	}
	return true, !deleted.Valid, nil
}

// projectEnvelopeEqual compares the caller-controlled immutable envelope.
// Server-generated id and created_at are deliberately excluded.
func sameEnvelope(m *Message, projectID, sender, recipient, subject, body string, reference, replyTo *string) bool {
	if m.ProjectID != projectID || m.Sender != sender || m.Recipient != recipient ||
		m.Subject != subject || m.Body != body {
		return false
	}
	return ptrEqual(m.Reference, reference) && ptrEqual(m.ReplyTo, replyTo)
}

func ptrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// ── send and reply ────────────────────────────────────────────────────────

const maxIDAttempts = 5

// insertMessageTx inserts one message only while the project is live, in
// the SAME statement. The liveness predicate is part of the write, so the
// validation and the insert cannot be separated by a concurrent
// withdrawal: if the withdrawal wins, the SELECT yields no row and nothing
// is inserted.
func insertMessageTx(node internal.DBNode, id string, p SendParams, recipient string, now int64) (int64, error) {
	res, err := node.ExecTracked(`
		INSERT INTO pigeonhole_messages
			(id, project_id, sender, recipient, subject, body, reference, reply_to, idempotency_key, created_at)
		SELECT ?, p.id, ?, ?, ?, ?, ?, ?, ?, ?
		  FROM projects p
		 WHERE p.id = ? AND p.deleted_at IS NULL
		ON CONFLICT(project_id, sender, idempotency_key) DO NOTHING`,
		5, id, p.Sender, recipient, p.Subject, p.Body, p.Reference, p.ReplyTo,
		p.IdempotencyKey, now, p.ProjectID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Send stores one addressed message and returns its durable receipt. The
// result is returned only after COMMIT.
func (s *Store) Send(p SendParams) (*SendResult, error) {
	if err := validateSend(p); err != nil {
		return nil, err
	}
	p.ReplyTo = nil // Send never creates a correlation; Reply does.
	recipient := p.Recipient

	for attempt := 0; attempt < maxIDAttempts; attempt++ {
		id, err := newID()
		if err != nil {
			return nil, err
		}
		var result *SendResult
		var idCollision bool
		now := s.Now()
		err = s.db.WithTx(func(node internal.DBNode) error {
			exists, live, err := projectStateTx(node, p.ProjectID)
			if err != nil {
				return err
			}
			if exists && !live {
				// An identical retry still returns its committed receipt.
				prev, gerr := getByIdempotencyTx(node, p.ProjectID, p.Sender, p.IdempotencyKey)
				if gerr != nil {
					return gerr
				}
				if prev != nil {
					if !sameEnvelope(prev, p.ProjectID, p.Sender, recipient, p.Subject, p.Body, p.Reference, nil) {
						return conflict("the idempotency key was used for a different message")
					}
					result = receipt(prev, true)
					return nil
				}
				return withdrawn("the project is withdrawn; new correspondence is refused")
			}
			if !exists {
				return notFound("the project does not exist")
			}

			prev, err := getByIdempotencyTx(node, p.ProjectID, p.Sender, p.IdempotencyKey)
			if err != nil {
				return err
			}
			if prev != nil {
				if !sameEnvelope(prev, p.ProjectID, p.Sender, recipient, p.Subject, p.Body, p.Reference, nil) {
					return conflict("the idempotency key was used for a different message")
				}
				result = receipt(prev, true)
				return nil
			}

			affected, err := insertMessageTx(node, id, p, recipient, now)
			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE constraint failed: pigeonhole_messages.id") {
					idCollision = true
					return nil
				}
				return fmt.Errorf("pigeonhole: insert message: %w", err)
			}
			if affected == 0 {
				// A concurrent writer may have won the idempotency key
				// between our read and this insert (or the project was
				// withdrawn). Both are resolved from durable state.
				prev, gerr := getByIdempotencyTx(node, p.ProjectID, p.Sender, p.IdempotencyKey)
				if gerr != nil {
					return gerr
				}
				if prev != nil {
					if !sameEnvelope(prev, p.ProjectID, p.Sender, recipient, p.Subject, p.Body, p.Reference, nil) {
						return conflict("the idempotency key was used for a different message")
					}
					result = receipt(prev, true)
					return nil
				}
				exists, live, perr := projectStateTx(node, p.ProjectID)
				if perr != nil {
					return perr
				}
				if !exists {
					return notFound("the project does not exist")
				}
				if !live {
					return withdrawn("the project is withdrawn; new correspondence is refused")
				}
				return fmt.Errorf("pigeonhole: the insert matched no row and no winner")
			}
			result = &SendResult{
				MessageID: id,
				ProjectID: p.ProjectID,
				Sender:    p.Sender,
				Recipient: recipient,
				CreatedAt: now,
				ReplyTo:   p.ReplyTo,
				Duplicate: false,
			}
			return nil
		})
		if err == nil && !idCollision {
			return result, nil
		}
		if err != nil {
			return nil, err
		}
		// Message-id collision: retry with a new id. It is never an
		// idempotency conflict (that path returns a receipt or error).
	}
	return nil, fmt.Errorf("pigeonhole: could not allocate a unique message id after %d attempts", maxIDAttempts)
}

// Reply stores one correlated reply. It never reads or acknowledges the
// original, and the original row is never modified.
func (s *Store) Reply(p ReplyParams) (*SendResult, error) {
	if !ValidMessageID(p.MessageID) {
		return nil, invalidf("message_id must be a msg- id")
	}
	if !validAddress(p.Sender) {
		return nil, invalidf("sender must be 1..%d bytes", MaxAddressBytes)
	}
	if p.Subject != "" {
		if err := validateSubject(p.Subject); err != nil {
			return nil, err
		}
	}
	if err := validateContent(p.Body, p.Reference); err != nil {
		return nil, err
	}
	if err := validateKey(p.IdempotencyKey); err != nil {
		return nil, err
	}

	for attempt := 0; attempt < maxIDAttempts; attempt++ {
		id, err := newID()
		if err != nil {
			return nil, err
		}
		var result *SendResult
		var idCollision bool
		var subject string
		var projectID, recipient string
		var replyTo *string
		now := s.Now()
		err = s.db.WithTx(func(node internal.DBNode) error {
			original, err := getMessageTx(node, p.MessageID)
			if err != nil {
				return err
			}
			if original == nil || original.Recipient != p.Sender {
				return notFound("no message is addressed to that sender")
			}
			projectID, recipient = original.ProjectID, original.Sender
			replyTo = &original.ID
			subject = p.Subject
			if subject == "" {
				subject = truncateSubjectBytes("Re: "+original.Subject, MaxSubjectBytes)
			}
			envelope := SendParams{
				ProjectID:      projectID,
				Sender:         p.Sender,
				Recipient:      recipient,
				Subject:        subject,
				Body:           p.Body,
				Reference:      p.Reference,
				IdempotencyKey: p.IdempotencyKey,
				ReplyTo:        replyTo,
			}
			if err := validateSend(envelope); err != nil {
				return err
			}

			prev, err := getByIdempotencyTx(node, projectID, p.Sender, p.IdempotencyKey)
			if err != nil {
				return err
			}
			if prev != nil {
				if !sameEnvelope(prev, projectID, p.Sender, recipient, subject, p.Body, p.Reference, replyTo) {
					return conflict("the idempotency key was used for a different reply")
				}
				result = receipt(prev, true)
				return nil
			}

			exists, live, err := projectStateTx(node, projectID)
			if err != nil {
				return err
			}
			if !exists {
				return notFound("the project does not exist")
			}
			if !live {
				return withdrawn("the project is withdrawn; new correspondence is refused")
			}

			affected, err := insertMessageTx(node, id, envelope, recipient, now)
			if err != nil {
				if strings.Contains(err.Error(), "UNIQUE constraint failed: pigeonhole_messages.id") {
					idCollision = true
					return nil
				}
				return fmt.Errorf("pigeonhole: insert reply: %w", err)
			}
			if affected == 0 {
				prev, gerr := getByIdempotencyTx(node, projectID, p.Sender, p.IdempotencyKey)
				if gerr != nil {
					return gerr
				}
				if prev != nil {
					if !sameEnvelope(prev, projectID, p.Sender, recipient, subject, p.Body, p.Reference, replyTo) {
						return conflict("the idempotency key was used for a different reply")
					}
					result = receipt(prev, true)
					return nil
				}
				exists, live, perr := projectStateTx(node, projectID)
				if perr != nil {
					return perr
				}
				if !exists {
					return notFound("the project does not exist")
				}
				if !live {
					return withdrawn("the project is withdrawn; new correspondence is refused")
				}
				return fmt.Errorf("pigeonhole: the reply insert matched no row and no winner")
			}
			result = &SendResult{
				MessageID: id,
				ProjectID: projectID,
				Sender:    p.Sender,
				Recipient: recipient,
				CreatedAt: now,
				ReplyTo:   replyTo,
				Duplicate: false,
			}
			return nil
		})
		if err == nil && !idCollision {
			return result, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("pigeonhole: could not allocate a unique message id after %d attempts", maxIDAttempts)
}

func receipt(m *Message, duplicate bool) *SendResult {
	return &SendResult{
		MessageID: m.ID,
		ProjectID: m.ProjectID,
		Sender:    m.Sender,
		Recipient: m.Recipient,
		CreatedAt: m.CreatedAt,
		ReplyTo:   m.ReplyTo,
		Duplicate: duplicate,
	}
}

// ── check, read, ack, address ─────────────────────────────────────────────

// checkCursorPrefix versions the newest-first check cursor. The pre-upgrade
// ascending check issued an untagged base64url("<created_at>:<id>") cursor;
// flipping the traversal direction made that legacy cursor indistinguishable
// from a descending one, so a legacy cursor is now refused instead of being
// silently reinterpreted.
const (
	checkCursorPrefix       = "check:v2:"
	legacyCheckCursorDetail = "legacy unversioned check cursor is incompatible with newest-first ordering; restart from a fresh check without a cursor and use the versioned next_cursor it returns"
)

// cursor is the opaque base64url form of
// `check:v2:<created_at>:<id>`, a versioned newest-first position.
func encodeCursor(createdAt int64, id string) string {
	raw := checkCursorPrefix + strconv.FormatInt(createdAt, 10) + ":" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(cursor string) (int64, string, error) {
	if cursor == "" {
		return 0, "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, "", invalidf("invalid cursor")
	}
	decoded := string(raw)
	if after, ok := strings.CutPrefix(decoded, checkCursorPrefix); ok {
		parts := strings.Split(after, ":")
		if len(parts) != 2 || !ValidMessageID(parts[1]) {
			return 0, "", invalidf("invalid cursor")
		}
		createdAt, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || createdAt <= 0 {
			return 0, "", invalidf("invalid cursor")
		}
		return createdAt, parts[1], nil
	}
	// The old ascending backend (and the unreleased unversioned descending
	// head) issued base64url("<created_at>:<msg-id>"). Reject that exact
	// legacy shape fail-closed with restart guidance; never apply it to the
	// descending keyset. Any other shape is simply invalid.
	if parts := strings.Split(decoded, ":"); len(parts) == 2 && ValidMessageID(parts[1]) {
		if createdAt, err := strconv.ParseInt(parts[0], 10, 64); err == nil && createdAt > 0 {
			return 0, "", invalidf("%s", legacyCheckCursorDetail)
		}
	}
	return 0, "", invalidf("invalid cursor")
}

// checkStateClause maps a requested view to its SQL predicate and canonical
// name. The four combination views are mutually exclusive; outstanding
// (alias unacked) and unread are the two explicit grouped views.
func checkStateClause(state string) (canonical, clause string, err error) {
	switch state {
	case "", CheckStateOutstanding, "unacked":
		return CheckStateOutstanding, " AND acknowledged_at IS NULL", nil
	case CheckStateUnread:
		return CheckStateUnread, " AND read_at IS NULL", nil
	case CheckStateUnreadUnacknowledged:
		return CheckStateUnreadUnacknowledged, " AND read_at IS NULL AND acknowledged_at IS NULL", nil
	case CheckStateReadUnacknowledged:
		return CheckStateReadUnacknowledged, " AND read_at IS NOT NULL AND acknowledged_at IS NULL", nil
	case CheckStateUnreadAcknowledged:
		return CheckStateUnreadAcknowledged, " AND read_at IS NULL AND acknowledged_at IS NOT NULL", nil
	case CheckStateReadAcknowledged:
		return CheckStateReadAcknowledged, " AND read_at IS NOT NULL AND acknowledged_at IS NOT NULL", nil
	default:
		return "", "", invalidf("state must be outstanding (or unacked), unread, unread_unacknowledged, read_unacknowledged, unread_acknowledged or read_acknowledged")
	}
}

// queryRower is the common QueryRow surface of *sql.DB and *sql.Tx.
type queryRower interface {
	QueryRow(query string, args ...interface{}) *sql.Row
}

// mailboxCountsFrom computes the whole exact-(project, address) mailbox
// split by read and acknowledgement state. SQLite SUM over an empty set
// returns NULL, so every aggregate is wrapped in COALESCE.
func mailboxCountsFrom(q queryRower, projectID, address string) (MailboxCounts, error) {
	var c MailboxCounts
	var uu, ru, ua, ra int
	err := q.QueryRow(`SELECT COUNT(*),
			COALESCE(SUM(CASE WHEN read_at IS NULL AND acknowledged_at IS NULL THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN read_at IS NOT NULL AND acknowledged_at IS NULL THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN read_at IS NULL AND acknowledged_at IS NOT NULL THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN read_at IS NOT NULL AND acknowledged_at IS NOT NULL THEN 1 ELSE 0 END), 0)
		FROM pigeonhole_messages
		WHERE project_id = ? AND recipient = ?`,
		projectID, address).Scan(&c.Total, &uu, &ru, &ua, &ra)
	if err != nil {
		return MailboxCounts{}, fmt.Errorf("pigeonhole: count mailbox states: %w", err)
	}
	c.UnreadUnacknowledged = uu
	c.ReadUnacknowledged = ru
	c.UnreadAcknowledged = ua
	c.ReadAcknowledged = ra
	c.NewMail = uu
	c.Outstanding = uu + ru
	c.Unread = uu + ua
	return c, nil
}

func mailboxCountsQuery(db *sql.DB, projectID, address string) (MailboxCounts, error) {
	return mailboxCountsFrom(db, projectID, address)
}

// Check lists inbox envelopes newest first (created_at DESC, id DESC) with
// a deterministic id tie-breaker. It is pure: never read, ack, delete or
// mutate. The default state is outstanding (unacknowledged); explicit
// states expose unread and all four read/ack combinations. An unknown
// project is pigeonhole_not_found and a withdrawn project is
// pigeonhole_withdrawn, so a stale project id is never reported as an
// empty inbox.
//
// Cursors are keyset positions naming the last returned row, not frozen
// snapshots. Continuation returns only rows strictly older than that key,
// so a page walk never repeats or drops an older eligible message; new
// arrivals that sort before the cursor are discovered by a fresh check.
// Check cursors are versioned; a legacy unversioned cursor is refused
// fail-closed with restart-from-fresh-check guidance.
func (s *Store) Check(p CheckParams) (*CheckPage, error) {
	if !ValidProjectID(p.ProjectID) {
		return nil, invalidf("project_id must be a cpj- id")
	}
	if !validAddress(p.Address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	if p.Limit < 0 {
		return nil, invalidf("limit must not be negative")
	}
	if len([]byte(p.Sender)) > MaxAddressBytes {
		return nil, invalidf("sender filter must be at most %d bytes", MaxAddressBytes)
	}
	if len([]byte(p.Subject)) > MaxSubjectBytes {
		return nil, invalidf("subject filter must be at most %d bytes", MaxSubjectBytes)
	}
	if len([]byte(p.Reference)) > MaxReferenceBytes {
		return nil, invalidf("reference filter must be at most %d bytes", MaxReferenceBytes)
	}
	if p.Since < 0 {
		return nil, invalidf("since must not be negative")
	}
	canonicalState, stateClause, err := checkStateClause(p.State)
	if err != nil {
		return nil, err
	}
	limit := p.Limit
	if limit == 0 {
		limit = DefaultCheckLimit
	}
	if limit > MaxCheckLimit {
		limit = MaxCheckLimit
	}
	afterAt, afterID, err := decodeCursor(p.Cursor)
	if err != nil {
		return nil, err
	}
	exists, live, err := projectLiveDB(s.db.SQLDB(), p.ProjectID)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, notFound("the project does not exist")
	}
	if !live {
		return nil, withdrawn("the project is withdrawn")
	}

	query := `SELECT id, sender, subject, created_at, reply_to, read_at, read_by,
			acknowledged_at, acknowledged_by
		FROM pigeonhole_messages
		WHERE project_id = ? AND recipient = ?` + stateClause
	args := []interface{}{p.ProjectID, p.Address}
	if afterID != "" {
		query += ` AND (created_at < ? OR (created_at = ? AND id < ?))`
		args = append(args, afterAt, afterAt, afterID)
	}
	if p.Sender != "" {
		query += ` AND sender = ?`
		args = append(args, p.Sender)
	}
	if p.Subject != "" {
		query += ` AND subject LIKE ? ESCAPE '\'`
		args = append(args, "%"+escapeLike(p.Subject)+"%")
	}
	if p.Reference != "" {
		query += ` AND reference = ?`
		args = append(args, p.Reference)
	}
	if p.Since > 0 {
		query += ` AND created_at >= ?`
		args = append(args, p.Since)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.SQLDB().Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: check inbox: %w", err)
	}
	defer rows.Close()

	page := &CheckPage{
		ProjectID: p.ProjectID,
		Address:   p.Address,
		State:     canonicalState,
		Messages:  make([]Envelope, 0, limit),
	}
	for rows.Next() {
		var e Envelope
		var replyTo, readBy, ackBy sql.NullString
		var readAt, ackAt sql.NullInt64
		if err := rows.Scan(&e.ID, &e.Sender, &e.Subject, &e.CreatedAt, &replyTo,
			&readAt, &readBy, &ackAt, &ackBy); err != nil {
			return nil, fmt.Errorf("pigeonhole: scan inbox: %w", err)
		}
		e.ReplyTo = nullStringPtr(replyTo)
		e.ReadAt = nullIntPtr(readAt)
		e.ReadBy = nullStringPtr(readBy)
		e.AcknowledgedAt = nullIntPtr(ackAt)
		e.AcknowledgedBy = nullStringPtr(ackBy)
		page.Messages = append(page.Messages, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pigeonhole: read inbox: %w", err)
	}
	if len(page.Messages) > limit {
		page.Messages = page.Messages[:limit]
		page.Truncated = true
		last := page.Messages[len(page.Messages)-1]
		page.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	page.Count = len(page.Messages)
	counts, err := mailboxCountsQuery(s.db.SQLDB(), p.ProjectID, p.Address)
	if err != nil {
		return nil, err
	}
	page.Counts = counts
	return page, nil
}

// Read records first-read attribution and returns the full message. A
// non-recipient gets not_found; reading never acknowledges.
func (s *Store) Read(messageID, address string) (*ReadResult, error) {
	if !ValidMessageID(messageID) {
		return nil, invalidf("message_id must be a msg- id")
	}
	if !validAddress(address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	var message *Message
	first := false
	now := s.Now()
	err := s.db.WithTx(func(node internal.DBNode) error {
		current, err := getMessageTx(node, messageID)
		if err != nil {
			return err
		}
		if current == nil || current.Recipient != address {
			return notFound("no message is addressed to that recipient")
		}
		res, err := node.ExecTracked(`UPDATE pigeonhole_messages
			SET read_at = ?, read_by = ?
			WHERE id = ? AND read_at IS NULL`,
			5, now, address, messageID)
		if err != nil {
			return fmt.Errorf("pigeonhole: record read: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("pigeonhole: read rows affected: %w", err)
		}
		first = affected == 1
		message, err = getMessageTx(node, messageID)
		if err != nil {
			return err
		}
		if message == nil {
			return notFound("the message disappeared during read")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &ReadResult{Message: message, FirstRead: first}, nil
}

// Ack records explicit receipt exactly once. Ack is allowed without read
// and never implies an assignment transition.
func (s *Store) Ack(messageID, address string) (*AckResult, error) {
	return s.AckInProject("", messageID, address)
}

// AckInProject records explicit receipt exactly once, additionally enforcing
// that the exact message belongs to projectID when it is non-empty. This
// keeps a fixed-project gateway acknowledgement scoped to both its project
// and recipient even if another project has mail addressed to the same label.
func (s *Store) AckInProject(projectID, messageID, address string) (*AckResult, error) {
	if projectID != "" && !ValidProjectID(projectID) {
		return nil, invalidf("project_id must be a cpj- id")
	}
	if !ValidMessageID(messageID) {
		return nil, invalidf("message_id must be a msg- id")
	}
	if !validAddress(address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	var result *AckResult
	now := s.Now()
	err := s.db.WithTx(func(node internal.DBNode) error {
		current, err := getMessageTx(node, messageID)
		if err != nil {
			return err
		}
		if current == nil || current.Recipient != address ||
			(projectID != "" && current.ProjectID != projectID) {
			return notFound("no message is addressed to that recipient")
		}
		res, err := node.ExecTracked(`UPDATE pigeonhole_messages
			SET acknowledged_at = ?, acknowledged_by = ?
			WHERE id = ? AND acknowledged_at IS NULL`,
			5, now, address, messageID)
		if err != nil {
			return fmt.Errorf("pigeonhole: record acknowledgement: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("pigeonhole: ack rows affected: %w", err)
		}
		final, err := getMessageTx(node, messageID)
		if err != nil {
			return err
		}
		if final == nil || final.AcknowledgedAt == nil {
			return fmt.Errorf("pigeonhole: acknowledgement was not persisted")
		}
		result = &AckResult{
			MessageID:           final.ID,
			AcknowledgedAt:      *final.AcknowledgedAt,
			AlreadyAcknowledged: affected == 0,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// projectAcknowledgedCounts projects the whole-mailbox split counts after
// acknowledging the not-yet-acknowledged messages in msgs. It is used only
// by the non-mutating dry-run preview; apply recomputes counts from the
// transaction after the writes.
func projectAcknowledgedCounts(before MailboxCounts, msgs []*Message) MailboxCounts {
	after := before
	for _, m := range msgs {
		if m.AcknowledgedAt != nil {
			continue
		}
		after.Outstanding--
		if m.ReadAt == nil {
			after.NewMail--
			after.UnreadUnacknowledged--
			after.UnreadAcknowledged++
		} else {
			after.ReadUnacknowledged--
			after.ReadAcknowledged++
		}
	}
	return after
}

// AckBatch previews or applies one explicit, bounded acknowledgement
// selection in an exact (project_id, address) mailbox. It is atomic: every
// selected id must be valid and belong to that exact project mailbox before
// any row is written, so an unsafe or out-of-scope selection changes
// nothing. Duplicate ids collapse in first-seen order; already-acknowledged
// messages are idempotent successes with their original attribution.
// DryRun validates the same selection and reports a preview without writing.
// Ack never deletes a row, never changes reply_to/thread edges and never
// affects correspondence outside the exact mailbox.
func (s *Store) AckBatch(p AckBatchParams) (*AckBatchResult, error) {
	if !ValidProjectID(p.ProjectID) {
		return nil, invalidf("project_id must be a cpj- id")
	}
	if !validAddress(p.Address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	if len(p.MessageIDs) == 0 {
		return nil, invalidf("at least one message_id is required")
	}
	if len(p.MessageIDs) > MaxBatchAckIDs {
		return nil, invalidf("batch acknowledgement accepts at most %d message ids", MaxBatchAckIDs)
	}
	ids := make([]string, 0, len(p.MessageIDs))
	seen := make(map[string]bool, len(p.MessageIDs))
	duplicates := 0
	for _, id := range p.MessageIDs {
		if !ValidMessageID(id) {
			return nil, invalidf("message_id must be a msg- id")
		}
		if seen[id] {
			duplicates++
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}

	var result *AckBatchResult
	now := s.Now()
	err := s.db.WithTx(func(node internal.DBNode) error {
		exists, live, err := projectStateTx(node, p.ProjectID)
		if err != nil {
			return err
		}
		if !exists {
			return notFound("the project does not exist")
		}
		// Existing correspondence remains ackable after a project is
		// withdrawn, matching single-message AckInProject semantics; the
		// result truthfully reports project_live.
		tx := node.Tx()
		before, err := mailboxCountsFrom(tx, p.ProjectID, p.Address)
		if err != nil {
			return err
		}
		selected := make([]*Message, 0, len(ids))
		for _, id := range ids {
			m, err := getMessageTx(node, id)
			if err != nil {
				return err
			}
			if m == nil || m.ProjectID != p.ProjectID || m.Recipient != p.Address {
				return notFound("no message in that project mailbox matches the selected id")
			}
			selected = append(selected, m)
		}
		items := make([]AckBatchItem, 0, len(selected))
		would, newly, already := 0, 0, 0
		for _, m := range selected {
			item := AckBatchItem{
				MessageID:      m.ID,
				Sender:         m.Sender,
				Subject:        m.Subject,
				CreatedAt:      m.CreatedAt,
				ReplyTo:        m.ReplyTo,
				ReadAt:         m.ReadAt,
				ReadBy:         m.ReadBy,
				AcknowledgedAt: m.AcknowledgedAt,
				AcknowledgedBy: m.AcknowledgedBy,
			}
			if m.AcknowledgedAt != nil {
				item.Status = AckItemAlreadyAcknowledged
				already++
				items = append(items, item)
				continue
			}
			would++
			if p.DryRun {
				item.Status = AckItemWouldAcknowledge
				items = append(items, item)
				continue
			}
			res, err := node.ExecTracked(`UPDATE pigeonhole_messages
				SET acknowledged_at = ?, acknowledged_by = ?
				WHERE id = ? AND acknowledged_at IS NULL`,
				5, now, p.Address, m.ID)
			if err != nil {
				return fmt.Errorf("pigeonhole: record batch acknowledgement: %w", err)
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("pigeonhole: batch ack rows affected: %w", err)
			}
			final, err := getMessageTx(node, m.ID)
			if err != nil {
				return err
			}
			if final == nil || final.AcknowledgedAt == nil {
				return fmt.Errorf("pigeonhole: batch acknowledgement was not persisted")
			}
			if affected == 1 {
				newly++
			}
			item.AcknowledgedAt = final.AcknowledgedAt
			item.AcknowledgedBy = final.AcknowledgedBy
			item.Status = AckItemAcknowledged
			items = append(items, item)
		}
		after := before
		if p.DryRun {
			after = projectAcknowledgedCounts(before, selected)
		} else {
			after, err = mailboxCountsFrom(tx, p.ProjectID, p.Address)
			if err != nil {
				return err
			}
		}
		result = &AckBatchResult{
			Success:             true,
			ProjectID:           p.ProjectID,
			Address:             p.Address,
			ProjectLive:         live,
			DryRun:              p.DryRun,
			Selected:            len(ids),
			DuplicatesRemoved:   duplicates,
			WouldAcknowledge:    would,
			NewlyAcknowledged:   newly,
			AlreadyAcknowledged: already,
			Items:               items,
			CountsBefore:        before,
			CountsAfter:         after,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Address reports the mailbox identity and its outstanding count. It does
// not create or register an agent.
func (s *Store) Address(projectID, address string) (*AddressStatus, error) {
	if !ValidProjectID(projectID) {
		return nil, invalidf("project_id must be a cpj- id")
	}
	if !validAddress(address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	var deleted sql.NullInt64
	err := s.db.SQLDB().QueryRow(
		`SELECT deleted_at FROM projects WHERE id = ?`, projectID,
	).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("the project does not exist")
	}
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: read project: %w", err)
	}
	counts, err := mailboxCountsQuery(s.db.SQLDB(), projectID, address)
	if err != nil {
		return nil, err
	}
	return &AddressStatus{
		ProjectID:   projectID,
		Address:     address,
		ProjectLive: !deleted.Valid,
		Outstanding: counts.Outstanding,
		Counts:      counts,
	}, nil
}

// Hint builds the bounded, non-consuming wake-context orientation. It is
// always "checked"; the caller decides whether to call it at all.
func (s *Store) Hint(projectID, address string) (*Hint, error) {
	if !ValidProjectID(projectID) {
		return nil, invalidf("project_id must be a cpj- id")
	}
	if !validAddress(address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	page, err := s.Check(CheckParams{
		ProjectID: projectID,
		Address:   address,
		Limit:     MaxHintMessages + 1,
	})
	if err != nil {
		return nil, err
	}
	hint := &Hint{
		Checked:        true,
		ProjectID:      projectID,
		Address:        address,
		Unacknowledged: page.Counts.Outstanding,
		Messages:       make([]Envelope, 0, MaxHintMessages),
		Truncated:      len(page.Messages) > MaxHintMessages,
	}
	for i, e := range page.Messages {
		if i >= MaxHintMessages {
			break
		}
		hint.Messages = append(hint.Messages, e)
	}
	return hint, nil
}

// Peek returns one message's metadata plus a bounded UTF-8-safe body
// preview without recording read or acknowledgement. It is exact
// (project_id, address) scoped: the message must belong to the project and
// the address must be its sender or recipient. It never mutates any row.
func (s *Store) Peek(p PeekParams) (*PeekResult, error) {
	if !ValidProjectID(p.ProjectID) {
		return nil, invalidf("project_id must be a cpj- id")
	}
	if !validAddress(p.Address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	if !ValidMessageID(p.MessageID) {
		return nil, invalidf("message_id must be a msg- id")
	}
	if p.MaxPreviewBytes < 0 {
		return nil, invalidf("max_preview_bytes must not be negative")
	}
	previewLimit := p.MaxPreviewBytes
	if previewLimit == 0 {
		previewLimit = DefaultPreviewBytes
	}
	if previewLimit > MaxPreviewBytes {
		previewLimit = MaxPreviewBytes
	}

	m, err := getMessageDB(s.db.SQLDB(), p.MessageID)
	if err != nil {
		return nil, err
	}
	if m == nil || m.ProjectID != p.ProjectID ||
		(p.Address != m.Sender && p.Address != m.Recipient) {
		return nil, notFound("no message is visible to that project and address")
	}
	preview := truncatePreviewBytes(m.Body, previewLimit)
	return &PeekResult{
		Success:   true,
		ProjectID: p.ProjectID,
		Address:   p.Address,
		Message: PeekMessage{
			ID:             m.ID,
			ProjectID:      m.ProjectID,
			Sender:         m.Sender,
			Recipient:      m.Recipient,
			Subject:        m.Subject,
			Reference:      m.Reference,
			ReplyTo:        m.ReplyTo,
			CreatedAt:      m.CreatedAt,
			ReadAt:         m.ReadAt,
			ReadBy:         m.ReadBy,
			AcknowledgedAt: m.AcknowledgedAt,
			AcknowledgedBy: m.AcknowledgedBy,
		},
		BodyPreview:   preview,
		BodyBytes:     len([]byte(m.Body)),
		PreviewBytes:  len([]byte(preview)),
		BodyTruncated: len([]byte(m.Body)) > previewLimit,
	}, nil
}
