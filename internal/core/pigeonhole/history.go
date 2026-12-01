// history.go — Pigeonholes 002: query-only correspondence history and
// conversation traversal.
//
// Every operation in this file is a projection of the existing
// pigeonhole_messages rows. Nothing here inserts, updates or deletes; no
// read/ack attribution is recorded, no assignment is created and no
// execution is triggered. `show` is not `read`: it returns a message only
// to its sender and never touches the recipient's attribution.
//
// Conversation traversal is the one operation that must look at more than
// one row. It is bounded in three independent ways — response page size,
// ancestor/descendant depth, and a total traversal-node budget — because a
// depth bound alone does not bound the work of a wide fan-out.

package pigeonhole

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ── operation-scoped cursors ──────────────────────────────────────────────

// listCursorKind scopes a cursor to the operation that issued it. The
// check cursor keeps its original untagged format (Pigeonholes 001);
// Pigeonholes 002 cursors carry their kind so a cursor presented to a
// different operation is refused rather than silently misapplied.
type listCursorKind string

const (
	cursorSent         listCursorKind = "sent"
	cursorHistory      listCursorKind = "history"
	cursorConversation listCursorKind = "conversation"
)

// encodeListCursor renders base64url("<kind>:<created_at>:<id>").
func encodeListCursor(kind listCursorKind, createdAt int64, id string) string {
	raw := string(kind) + ":" + strconv.FormatInt(createdAt, 10) + ":" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeListCursor validates the kind and shape. A cursor is a position,
// not an authenticated token and not a frozen snapshot: it names the last
// row already returned, so a later page continues from that keyset.
func decodeListCursor(kind listCursorKind, cursor string) (int64, string, error) {
	if cursor == "" {
		return 0, "", nil
	}
	rawBytes, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, "", invalidf("invalid cursor")
	}
	raw := string(rawBytes)
	parts := strings.Split(raw, ":")
	if len(parts) != 3 || parts[0] != string(kind) || !ValidMessageID(parts[2]) {
		return 0, "", invalidf("invalid cursor for %s", kind)
	}
	createdAt, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || createdAt <= 0 {
		return 0, "", invalidf("invalid cursor")
	}
	return createdAt, parts[2], nil
}

// ── shared lookups ────────────────────────────────────────────────────────

// projectLiveDB reports whether the project row exists and whether it is
// live. A withdrawn project is readable; a missing one is not.
func projectLiveDB(db *sql.DB, id string) (exists, live bool, err error) {
	var deleted sql.NullInt64
	err = db.QueryRow(`SELECT deleted_at FROM projects WHERE id = ?`, id).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("pigeonhole: read project: %w", err)
	}
	return true, !deleted.Valid, nil
}

// getMessageDB reads one message outside a transaction.
func getMessageDB(db *sql.DB, id string) (*Message, error) {
	row := db.QueryRow(`SELECT `+messageColumns+` FROM pigeonhole_messages WHERE id = ?`, id)
	m, err := scanMessage(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: read message: %w", err)
	}
	return m, nil
}

// getMessageTxRaw reads one message inside a read-only transaction.
func getMessageTxRaw(tx *sql.Tx, id string) (*Message, error) {
	row := tx.QueryRow(`SELECT `+messageColumns+` FROM pigeonhole_messages WHERE id = ?`, id)
	m, err := scanMessage(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: read message: %w", err)
	}
	return m, nil
}

// listLimit applies the 0-means-default, clamp-above-maximum contract and
// refuses a negative value.
func listLimit(limit, def, max int) (int, error) {
	if limit < 0 {
		return 0, invalidf("limit must not be negative")
	}
	if limit == 0 {
		return def, nil
	}
	if limit > max {
		return max, nil
	}
	return limit, nil
}

// ── sent and history ──────────────────────────────────────────────────────

const sentSelect = `SELECT id, recipient, subject, created_at, reply_to,
		read_at, read_by, acknowledged_at, acknowledged_by
	FROM pigeonhole_messages
	WHERE project_id = ? AND sender = ?`

const historySelect = `SELECT id, sender, recipient, subject, created_at, reply_to,
		read_at, read_by, acknowledged_at, acknowledged_by
	FROM pigeonhole_messages
	WHERE project_id = ? AND recipient = ? AND acknowledged_at IS NOT NULL`

// Sent lists a sender's correspondence newest first. It is pure: it never
// marks read or acknowledged and never changes a row.
func (s *Store) Sent(p SentParams) (*SentPage, error) {
	if !ValidProjectID(p.ProjectID) {
		return nil, invalidf("project_id must be a cpj- id")
	}
	if !validAddress(p.Address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	limit, err := listLimit(p.Limit, DefaultListLimit, MaxListLimit)
	if err != nil {
		return nil, err
	}
	afterAt, afterID, err := decodeListCursor(cursorSent, p.Cursor)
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

	query := sentSelect
	args := []interface{}{p.ProjectID, p.Address}
	if afterID != "" {
		query += ` AND (created_at < ? OR (created_at = ? AND id < ?))`
		args = append(args, afterAt, afterAt, afterID)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.SQLDB().Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: list sent: %w", err)
	}
	defer rows.Close()

	page := &SentPage{
		Success:     true,
		ProjectID:   p.ProjectID,
		Address:     p.Address,
		ProjectLive: live,
		Messages:    make([]SentEnvelope, 0, limit),
	}
	for rows.Next() {
		var e SentEnvelope
		var replyTo, readBy, ackBy sql.NullString
		var readAt, ackAt sql.NullInt64
		if err := rows.Scan(&e.ID, &e.Recipient, &e.Subject, &e.CreatedAt, &replyTo,
			&readAt, &readBy, &ackAt, &ackBy); err != nil {
			return nil, fmt.Errorf("pigeonhole: scan sent: %w", err)
		}
		e.ReplyTo = nullStringPtr(replyTo)
		e.ReadAt = nullIntPtr(readAt)
		e.ReadBy = nullStringPtr(readBy)
		e.AcknowledgedAt = nullIntPtr(ackAt)
		e.AcknowledgedBy = nullStringPtr(ackBy)
		page.Messages = append(page.Messages, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pigeonhole: read sent: %w", err)
	}
	if len(page.Messages) > limit {
		page.Messages = page.Messages[:limit]
		page.Truncated = true
		last := page.Messages[len(page.Messages)-1]
		page.NextCursor = encodeListCursor(cursorSent, last.CreatedAt, last.ID)
	}
	page.Count = len(page.Messages)
	return page, nil
}

// History lists acknowledged incoming correspondence newest first. It
// deliberately includes acknowledged-without-read rows, which carry a null
// read attribution; it never fabricates a read.
func (s *Store) History(p HistoryParams) (*HistoryPage, error) {
	if !ValidProjectID(p.ProjectID) {
		return nil, invalidf("project_id must be a cpj- id")
	}
	if !validAddress(p.Address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	limit, err := listLimit(p.Limit, DefaultListLimit, MaxListLimit)
	if err != nil {
		return nil, err
	}
	afterAt, afterID, err := decodeListCursor(cursorHistory, p.Cursor)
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

	query := historySelect
	args := []interface{}{p.ProjectID, p.Address}
	if afterID != "" {
		query += ` AND (created_at < ? OR (created_at = ? AND id < ?))`
		args = append(args, afterAt, afterAt, afterID)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.SQLDB().Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: list history: %w", err)
	}
	defer rows.Close()

	page := &HistoryPage{
		Success:     true,
		ProjectID:   p.ProjectID,
		Address:     p.Address,
		ProjectLive: live,
		Messages:    make([]HistoryEnvelope, 0, limit),
	}
	for rows.Next() {
		var e HistoryEnvelope
		var replyTo, readBy, ackBy sql.NullString
		var readAt, ackAt sql.NullInt64
		if err := rows.Scan(&e.ID, &e.Sender, &e.Recipient, &e.Subject, &e.CreatedAt,
			&replyTo, &readAt, &readBy, &ackAt, &ackBy); err != nil {
			return nil, fmt.Errorf("pigeonhole: scan history: %w", err)
		}
		e.ReplyTo = nullStringPtr(replyTo)
		e.ReadAt = nullIntPtr(readAt)
		e.ReadBy = nullStringPtr(readBy)
		e.AcknowledgedAt = nullIntPtr(ackAt)
		e.AcknowledgedBy = nullStringPtr(ackBy)
		page.Messages = append(page.Messages, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pigeonhole: read history: %w", err)
	}
	if len(page.Messages) > limit {
		page.Messages = page.Messages[:limit]
		page.Truncated = true
		last := page.Messages[len(page.Messages)-1]
		page.NextCursor = encodeListCursor(cursorHistory, last.CreatedAt, last.ID)
	}
	page.Count = len(page.Messages)
	return page, nil
}

// ── show ──────────────────────────────────────────────────────────────────

// Show returns one full sent message to its sender. It is sender-only by
// contract: an incoming message stays behind `read`, which records
// first-read attribution. Show never updates the row, so it cannot be used
// to claim a read.
func (s *Store) Show(messageID, address string) (*Message, error) {
	if !ValidMessageID(messageID) {
		return nil, invalidf("message_id must be a msg- id")
	}
	if !validAddress(address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	m, err := getMessageDB(s.db.SQLDB(), messageID)
	if err != nil {
		return nil, err
	}
	if m == nil || m.Sender != address {
		return nil, notFound("no message was sent by that address")
	}
	return m, nil
}

// ── conversation ──────────────────────────────────────────────────────────

// conversationChildSelect enumerates one node's children.
//
// There is deliberately NO ORDER BY here. The reply index returns children
// in index order and stops as soon as LIMIT rows have been produced; an
// ORDER BY would make SQLite build a temporary B-tree over the parent's
// ENTIRE fan-out before limiting, so enumeration work would grow with
// fan-out even though the returned row count does not. The whole thread is
// sorted chronologically once, after validation, in Conversation.
//
// LIMIT is always supplied: the traversal never materialises an unbounded
// fan-out just to discover that it is over budget.
const conversationChildSelect = `SELECT id, project_id, sender, recipient, subject, created_at,
		reply_to, read_at, read_by, acknowledged_at, acknowledged_by
	FROM pigeonhole_messages
	WHERE reply_to = ?
	LIMIT ?`

// conversationNode is one traversed row plus its depth from the root.
type conversationNode struct {
	Message *Message
	Depth   int
}

// Conversation returns a bounded, chronological page of the thread rooted
// at the focus's discovered root.
//
// Root discovery and graph validation run inside ONE read-only snapshot:
// the transaction is opened for reads only and is always rolled back, so
// the traversal can never observe two different graphs within one page and
// can never write. Every page repeats the full bounded traversal (the
// graph must be validated as a whole before any page is returned, or a
// malformed row outside the page could be silently hidden); the repeated
// work is bounded by MaxConversationDepth ancestors and
// MaxConversationNodes rows.
func (s *Store) Conversation(p ConversationParams) (*ConversationPage, error) {
	if !ValidMessageID(p.MessageID) {
		return nil, invalidf("message_id must be a msg- id")
	}
	if !validAddress(p.Address) {
		return nil, invalidf("address must be 1..%d bytes", MaxAddressBytes)
	}
	limit, err := listLimit(p.Limit, DefaultConversationLimit, MaxConversationLimit)
	if err != nil {
		return nil, err
	}
	afterAt, afterID, err := decodeListCursor(cursorConversation, p.Cursor)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.SQLDB().Begin()
	if err != nil {
		return nil, fmt.Errorf("pigeonhole: open conversation snapshot: %w", err)
	}
	// Read-only by construction: only SELECTs run below, and the
	// transaction is rolled back rather than committed.
	defer tx.Rollback()

	focus, err := getMessageTxRaw(tx, p.MessageID)
	if err != nil {
		return nil, err
	}
	if focus == nil ||
		(p.Address != focus.Sender && p.Address != focus.Recipient) {
		return nil, notFound("no message is visible to that participant")
	}

	var deleted sql.NullInt64
	if err := tx.QueryRow(`SELECT deleted_at FROM projects WHERE id = ?`,
		focus.ProjectID).Scan(&deleted); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, malformed("the conversation's project row is missing")
		}
		return nil, fmt.Errorf("pigeonhole: read project: %w", err)
	}
	projectLive := !deleted.Valid

	root, err := s.conversationRoot(tx, focus)
	if err != nil {
		return nil, err
	}

	nodes, depthLimited, err := s.conversationNodes(tx, root)
	if err != nil {
		return nil, err
	}

	// The thread order is chronological, not the traversal order: sibling
	// branches interleave by creation time and reply_to/depth preserve the
	// tree. The root is therefore not promised to be the physical first
	// row when timestamps are equal or non-monotonic; root_id is
	// authoritative.
	sort.Slice(nodes, func(i, j int) bool {
		a, b := nodes[i].Message, nodes[j].Message
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt < b.CreatedAt
		}
		return a.ID < b.ID
	})

	start := 0
	if afterID != "" {
		for start < len(nodes) {
			m := nodes[start].Message
			if m.CreatedAt > afterAt || (m.CreatedAt == afterAt && m.ID > afterID) {
				break
			}
			start++
		}
	}
	end := start + limit
	if end > len(nodes) {
		end = len(nodes)
	}

	page := &ConversationPage{
		Success:      true,
		ProjectID:    focus.ProjectID,
		Address:      p.Address,
		ProjectLive:  projectLive,
		RootID:       root.ID,
		FocusID:      focus.ID,
		FocusOnPage:  false,
		Messages:     make([]ConversationEnvelope, 0, end-start),
		Truncated:    end < len(nodes),
		DepthLimited: depthLimited,
	}
	for _, n := range nodes[start:end] {
		m := n.Message
		env := ConversationEnvelope{
			ID:             m.ID,
			ReplyTo:        m.ReplyTo,
			Depth:          n.Depth,
			Sender:         m.Sender,
			Recipient:      m.Recipient,
			Subject:        m.Subject,
			CreatedAt:      m.CreatedAt,
			ReadAt:         m.ReadAt,
			ReadBy:         m.ReadBy,
			AcknowledgedAt: m.AcknowledgedAt,
			AcknowledgedBy: m.AcknowledgedBy,
		}
		if m.ID == focus.ID {
			page.FocusOnPage = true
		}
		page.Messages = append(page.Messages, env)
	}
	page.Count = len(page.Messages)
	if page.Truncated && page.Count > 0 {
		last := page.Messages[page.Count-1]
		page.NextCursor = encodeListCursor(cursorConversation, last.CreatedAt, last.ID)
	}
	return page, nil
}

// conversationRoot walks reply_to upward from the focus and enforces the
// graph contract on every ancestor: same project, exact participant
// reversal, no cycle, bounded depth.
func (s *Store) conversationRoot(tx *sql.Tx, focus *Message) (*Message, error) {
	seen := map[string]bool{focus.ID: true}
	current := focus
	ancestors := 0
	for current.ReplyTo != nil {
		if ancestors >= MaxConversationDepth {
			return nil, tooDeep(fmt.Sprintf(
				"the conversation has more than %d ancestors", MaxConversationDepth))
		}
		parent, err := getMessageTxRaw(tx, *current.ReplyTo)
		if err != nil {
			return nil, err
		}
		if parent == nil {
			return nil, malformed("a referenced parent message is missing")
		}
		if parent.ProjectID != focus.ProjectID {
			return nil, malformed("a parent message belongs to another project")
		}
		if !reverses(current, parent) {
			return nil, malformed("a parent message does not reverse its child's participants")
		}
		if seen[parent.ID] {
			return nil, malformed("the reply chain contains a cycle")
		}
		seen[parent.ID] = true
		current = parent
		ancestors++
	}
	return current, nil
}

// conversationNodes expands the thread from the root, validating every
// traversed edge and enforcing both the depth bound and the total node
// budget. The budget is checked before each row is appended, and the child
// query is itself LIMITed to the remaining budget plus one, so a pathological
// fan-out is refused without being materialised.
func (s *Store) conversationNodes(tx *sql.Tx, root *Message) ([]conversationNode, bool, error) {
	nodes := make([]conversationNode, 0, 32)
	nodes = append(nodes, conversationNode{Message: root})
	visited := map[string]bool{root.ID: true}
	depthLimited := false

	for i := 0; i < len(nodes); i++ {
		parent := nodes[i]
		if parent.Depth >= MaxConversationDepth {
			var one int
			err := tx.QueryRow(
				`SELECT 1 FROM pigeonhole_messages WHERE reply_to = ? LIMIT 1`,
				parent.Message.ID,
			).Scan(&one)
			if err == nil {
				depthLimited = true
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, false, fmt.Errorf("pigeonhole: probe thread depth: %w", err)
			}
			continue
		}

		remaining := MaxConversationNodes - len(nodes)
		if remaining <= 0 {
			// Any child at all would exceed the budget. Ask for one row
			// rather than expanding the subtree.
			var one int
			err := tx.QueryRow(
				`SELECT 1 FROM pigeonhole_messages WHERE reply_to = ? LIMIT 1`,
				parent.Message.ID,
			).Scan(&one)
			if err == nil {
				return nil, false, tooLarge(fmt.Sprintf(
					"the conversation exceeds the %d-node traversal budget", MaxConversationNodes))
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, false, fmt.Errorf("pigeonhole: probe thread size: %w", err)
			}
			continue
		}

		rows, err := tx.Query(conversationChildSelect, parent.Message.ID, remaining+1)
		if err != nil {
			return nil, false, fmt.Errorf("pigeonhole: expand conversation: %w", err)
		}
		children := make([]conversationNode, 0, 4)
		for rows.Next() {
			var m Message
			var replyTo, readBy, ackBy sql.NullString
			var readAt, ackAt sql.NullInt64
			if err := rows.Scan(&m.ID, &m.ProjectID, &m.Sender, &m.Recipient,
				&m.Subject, &m.CreatedAt, &replyTo, &readAt, &readBy,
				&ackAt, &ackBy); err != nil {
				rows.Close()
				return nil, false, fmt.Errorf("pigeonhole: scan conversation: %w", err)
			}
			m.ReplyTo = nullStringPtr(replyTo)
			m.ReadAt = nullIntPtr(readAt)
			m.ReadBy = nullStringPtr(readBy)
			m.AcknowledgedAt = nullIntPtr(ackAt)
			m.AcknowledgedBy = nullStringPtr(ackBy)
			children = append(children, conversationNode{Message: &m, Depth: parent.Depth + 1})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, false, fmt.Errorf("pigeonhole: read conversation: %w", err)
		}
		rows.Close()

		if len(children) > remaining {
			return nil, false, tooLarge(fmt.Sprintf(
				"the conversation exceeds the %d-node traversal budget", MaxConversationNodes))
		}
		for _, child := range children {
			if child.Message.ProjectID != parent.Message.ProjectID {
				return nil, false, malformed("a child message belongs to another project")
			}
			if !reverses(child.Message, parent.Message) {
				return nil, false, malformed("a child message does not reverse its parent's participants")
			}
			if visited[child.Message.ID] {
				return nil, false, malformed("the conversation contains a cycle")
			}
			visited[child.Message.ID] = true
			nodes = append(nodes, child)
		}
	}
	return nodes, depthLimited, nil
}

// reverses reports whether child is the reply of parent: the Reply contract
// swaps sender and recipient. A self-addressed message reverses itself.
func reverses(child, parent *Message) bool {
	return child.Sender == parent.Recipient && child.Recipient == parent.Sender
}

// ── small scan helpers ────────────────────────────────────────────────────

func nullStringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

func nullIntPtr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}
