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

// cursor is the opaque base64url form of `<created_at>:<id>`.
func encodeCursor(createdAt int64, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(createdAt, 10) + ":" + id))
}

func decodeCursor(cursor string) (int64, string, error) {
	if cursor == "" {
		return 0, "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, "", invalidf("invalid cursor")
	}
	parts := strings.SplitN(string(raw), ":", 2)
	if len(parts) != 2 || !ValidMessageID(parts[1]) {
		return 0, "", invalidf("invalid cursor")
	}
	createdAt, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || createdAt <= 0 {
		return 0, "", invalidf("invalid cursor")
	}
	return createdAt, parts[1], nil
}

// Check lists unacknowledged envelopes in stable (created_at, id) order.
// It is pure: never read, ack, delete or mutate.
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

	query := `SELECT id, sender, subject, created_at, reply_to, read_at
		FROM pigeonhole_messages
		WHERE project_id = ? AND recipient = ? AND acknowledged_at IS NULL`
	args := []interface{}{p.ProjectID, p.Address}
	if afterID != "" {
		query += ` AND (created_at > ? OR (created_at = ? AND id > ?))`
		args = append(args, afterAt, afterAt, afterID)
	}
	query += ` ORDER BY created_at ASC, id ASC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.SQLDB().Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: check inbox: %w", err)
	}
	defer rows.Close()

	page := &CheckPage{
		ProjectID: p.ProjectID,
		Address:   p.Address,
		Messages:  make([]Envelope, 0, limit),
	}
	for rows.Next() {
		var e Envelope
		var replyTo sql.NullString
		var readAt sql.NullInt64
		if err := rows.Scan(&e.ID, &e.Sender, &e.Subject, &e.CreatedAt, &replyTo, &readAt); err != nil {
			return nil, fmt.Errorf("pigeonhole: scan inbox: %w", err)
		}
		if replyTo.Valid {
			v := replyTo.String
			e.ReplyTo = &v
		}
		if readAt.Valid {
			v := readAt.Int64
			e.ReadAt = &v
		}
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
		if current == nil || current.Recipient != address {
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
	var outstanding int
	if err := s.db.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM pigeonhole_messages
		  WHERE project_id = ? AND recipient = ? AND acknowledged_at IS NULL`,
		projectID, address,
	).Scan(&outstanding); err != nil {
		return nil, fmt.Errorf("pigeonhole: count outstanding: %w", err)
	}
	return &AddressStatus{
		ProjectID:   projectID,
		Address:     address,
		ProjectLive: !deleted.Valid,
		Outstanding: outstanding,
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
	var outstanding int
	if err := s.db.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM pigeonhole_messages
		  WHERE project_id = ? AND recipient = ? AND acknowledged_at IS NULL`,
		projectID, address,
	).Scan(&outstanding); err != nil {
		return nil, fmt.Errorf("pigeonhole: count outstanding hint: %w", err)
	}
	hint := &Hint{
		Checked:        true,
		ProjectID:      projectID,
		Address:        address,
		Unacknowledged: outstanding,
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
