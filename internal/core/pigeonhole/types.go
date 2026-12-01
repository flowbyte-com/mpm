// Package pigeonhole is the durable, project-scoped addressed-correspondence
// service for Pigeonholes 001 and 002 (issue #258).
//
// A message is correspondence, not authority. Nothing in this package
// imports or writes assignments, claims leases, creates attempts, approves
// merges, launches runtimes or triggers execution. The store is the single
// implementation behind both the `mpm pigeonhole` CLI and the
// `mpm_pigeonhole` MCP tool.
package pigeonhole

import (
	"database/sql"
	"time"

	internal "github.com/flowbyte-com/mpm-core"
)

// Limits are the approved byte bounds from the design of record (§4, §6).
const (
	MaxAddressBytes   = 64
	MinAddressBytes   = 1
	MaxSubjectBytes   = 200
	MaxBodyBytes      = 65536
	MaxReferenceBytes = 2048
	MaxKeyBytes       = 128
	DefaultCheckLimit = 20
	MaxCheckLimit     = 100
	MaxHintMessages   = 3

	// Pigeonholes 002 bounds. The list limits reuse check's 20/100
	// envelope; conversation starts at 50 because a page is a thread, not
	// a mailbox.
	DefaultListLimit         = 20
	MaxListLimit             = 100
	DefaultConversationLimit = 50
	MaxConversationLimit     = 100

	// MaxConversationDepth bounds ancestor and descendant walking. It is
	// a depth bound only: width is bounded separately by
	// MaxConversationNodes, because 128 levels of fan-out is still
	// unbounded work.
	MaxConversationDepth = 128

	// MaxConversationNodes bounds the total number of rows a conversation
	// traversal will enumerate, including the root. Exceeding it is a
	// refusal, never a truncated "complete-looking" thread.
	MaxConversationNodes = 10000
)

// DB is the narrow substrate surface the Store needs. Both the
// DatabaseManager and CoreDB satisfy it.
type DB interface {
	WithTx(fn func(internal.DBNode) error) error
	SQLDB() *sql.DB
}

// Clock is the store's time source, in unix seconds. Tests inject a
// frozen or advancing clock; production uses time.Now().UTC().
type Clock func() time.Time

func realClock() time.Time { return time.Now().UTC() }

// Store is the pigeonhole service. It is safe for concurrent use: every
// mutation runs in one substrate transaction, and the idempotency
// uniqueness index is the concurrency authority.
type Store struct {
	db    DB
	clock Clock
}

// NewStore returns a Store backed by db with the production clock.
func NewStore(db DB) *Store { return NewStoreWithClock(db, realClock) }

// NewStoreWithClock returns a Store with an injected clock.
func NewStoreWithClock(db DB, clock Clock) *Store {
	if clock == nil {
		clock = realClock
	}
	return &Store{db: db, clock: clock}
}

// Now is the service's current time in unix seconds.
func (s *Store) Now() int64 { return s.clock().Unix() }

// Message is one stored correspondence row.
type Message struct {
	ID             string  `json:"id"`
	ProjectID      string  `json:"project_id"`
	Sender         string  `json:"sender"`
	Recipient      string  `json:"recipient"`
	Subject        string  `json:"subject"`
	Body           string  `json:"body"`
	Reference      *string `json:"reference"`
	ReplyTo        *string `json:"reply_to"`
	CreatedAt      int64   `json:"created_at"`
	ReadAt         *int64  `json:"read_at"`
	ReadBy         *string `json:"read_by"`
	AcknowledgedAt *int64  `json:"acknowledged_at"`
	AcknowledgedBy *string `json:"acknowledged_by"`
}

// Envelope is the bounded discovery projection used by check and the
// optional wake hint. It carries no body and no reference.
type Envelope struct {
	ID        string  `json:"id"`
	Sender    string  `json:"sender"`
	Subject   string  `json:"subject"`
	CreatedAt int64   `json:"created_at"`
	ReplyTo   *string `json:"reply_to"`
	ReadAt    *int64  `json:"read_at,omitempty"`
}

// SendParams is one addressed message. Body and Reference are validated
// as a pair: at least one is non-empty.
type SendParams struct {
	ProjectID      string
	Sender         string
	Recipient      string
	Subject        string
	Body           string
	Reference      *string
	IdempotencyKey string
	ReplyTo        *string // set by Reply, never by Send
}

// ReplyParams is one correlated reply. Recipient and project are derived
// from the original.
type ReplyParams struct {
	MessageID      string
	Sender         string
	Subject        string // empty means "Re: <original subject>"
	Body           string
	Reference      *string
	IdempotencyKey string
}

// SendResult is the durable receipt of a send or reply.
type SendResult struct {
	MessageID string  `json:"message_id"`
	ProjectID string  `json:"project_id"`
	Sender    string  `json:"sender"`
	Recipient string  `json:"recipient"`
	CreatedAt int64   `json:"created_at"`
	ReplyTo   *string `json:"reply_to"`
	Duplicate bool    `json:"duplicate"`
}

// CheckParams is one bounded inbox read.
type CheckParams struct {
	ProjectID string
	Address   string
	Limit     int
	Cursor    string
}

// CheckPage is the bounded, ordered inbox listing. Messages is never nil.
type CheckPage struct {
	ProjectID  string     `json:"project_id"`
	Address    string     `json:"address"`
	Messages   []Envelope `json:"messages"`
	Count      int        `json:"count"`
	NextCursor string     `json:"next_cursor"`
	Truncated  bool       `json:"truncated"`
}

// ReadResult is one full message plus whether this call first recorded the
// read (or the existing first-read state).
type ReadResult struct {
	Message   *Message `json:"message"`
	FirstRead bool     `json:"first_read"`
}

// AckResult is the explicit receipt state.
type AckResult struct {
	MessageID           string `json:"message_id"`
	AcknowledgedAt      int64  `json:"acknowledged_at"`
	AlreadyAcknowledged bool   `json:"already_acknowledged"`
}

// AddressStatus is the mailbox identity report.
type AddressStatus struct {
	ProjectID   string `json:"project_id"`
	Address     string `json:"address"`
	ProjectLive bool   `json:"project_live"`
	Outstanding int    `json:"outstanding"`
}

// Hint is the bounded, non-consuming wake-context orientation. Messages
// never carry a body or a reference.
type Hint struct {
	Checked        bool       `json:"checked"`
	ProjectID      string     `json:"project_id,omitempty"`
	Address        string     `json:"address,omitempty"`
	Unacknowledged int        `json:"unacknowledged"`
	Messages       []Envelope `json:"messages"`
	Truncated      bool       `json:"truncated"`
}

// ── Pigeonholes 002: query-only history and traversal ────────────────────

// SentEnvelope is the sender-side view of one message. It carries the
// recipient's read and acknowledgement attribution verbatim; the status is
// derived from those fields, never stored twice.
type SentEnvelope struct {
	ID             string  `json:"id"`
	Recipient      string  `json:"recipient"`
	Subject        string  `json:"subject"`
	CreatedAt      int64   `json:"created_at"`
	ReplyTo        *string `json:"reply_to"`
	ReadAt         *int64  `json:"read_at"`
	ReadBy         *string `json:"read_by"`
	AcknowledgedAt *int64  `json:"acknowledged_at"`
	AcknowledgedBy *string `json:"acknowledged_by"`
}

// HistoryEnvelope is one acknowledged incoming message. acknowledged
// without read is a valid state and shows read_at: null; history never
// fabricates a read.
type HistoryEnvelope struct {
	ID             string  `json:"id"`
	Sender         string  `json:"sender"`
	Recipient      string  `json:"recipient"`
	Subject        string  `json:"subject"`
	CreatedAt      int64   `json:"created_at"`
	ReplyTo        *string `json:"reply_to"`
	ReadAt         *int64  `json:"read_at"`
	ReadBy         *string `json:"read_by"`
	AcknowledgedAt *int64  `json:"acknowledged_at"`
	AcknowledgedBy *string `json:"acknowledged_by"`
}

// ConversationEnvelope is one message in a flat, chronologically ordered
// thread page. Depth is 0 at the root; branches are represented by
// reply_to, not by nesting.
type ConversationEnvelope struct {
	ID             string  `json:"id"`
	ReplyTo        *string `json:"reply_to"`
	Depth          int     `json:"depth"`
	Sender         string  `json:"sender"`
	Recipient      string  `json:"recipient"`
	Subject        string  `json:"subject"`
	CreatedAt      int64   `json:"created_at"`
	ReadAt         *int64  `json:"read_at"`
	ReadBy         *string `json:"read_by"`
	AcknowledgedAt *int64  `json:"acknowledged_at"`
	AcknowledgedBy *string `json:"acknowledged_by"`
}

// SentParams is one bounded sent list read.
type SentParams struct {
	ProjectID string
	Address   string
	Limit     int
	Cursor    string
}

// HistoryParams is one bounded acknowledged-incoming read.
type HistoryParams struct {
	ProjectID string
	Address   string
	Limit     int
	Cursor    string
}

// SentPage is the bounded, newest-first sent listing. Messages is never
// nil.
type SentPage struct {
	Success     bool           `json:"success"`
	ProjectID   string         `json:"project_id"`
	Address     string         `json:"address"`
	ProjectLive bool           `json:"project_live"`
	Messages    []SentEnvelope `json:"messages"`
	Count       int            `json:"count"`
	NextCursor  string         `json:"next_cursor"`
	Truncated   bool           `json:"truncated"`
}

// HistoryPage is the bounded, newest-first acknowledged-incoming listing.
// Messages is never nil.
type HistoryPage struct {
	Success     bool              `json:"success"`
	ProjectID   string            `json:"project_id"`
	Address     string            `json:"address"`
	ProjectLive bool              `json:"project_live"`
	Messages    []HistoryEnvelope `json:"messages"`
	Count       int               `json:"count"`
	NextCursor  string            `json:"next_cursor"`
	Truncated   bool              `json:"truncated"`
}

// ConversationParams is one bounded thread page request.
type ConversationParams struct {
	MessageID string
	Address   string
	Limit     int
	Cursor    string
}

// ConversationPage is one bounded, chronologically ordered page of the
// thread rooted at RootID. It carries envelopes only: no body and no
// reference. FocusOnPage reports whether the requested focus is on this
// page; it may be on a later one. DepthLimited means the traversal stopped
// at MaxConversationDepth and the thread may be deeper. Truncated means only
// that the page was cut by Limit.
type ConversationPage struct {
	Success      bool                   `json:"success"`
	ProjectID    string                 `json:"project_id"`
	Address      string                 `json:"address"`
	ProjectLive  bool                   `json:"project_live"`
	RootID       string                 `json:"root_id"`
	FocusID      string                 `json:"focus_id"`
	FocusOnPage  bool                   `json:"focus_on_page"`
	Messages     []ConversationEnvelope `json:"messages"`
	Count        int                    `json:"count"`
	NextCursor   string                 `json:"next_cursor"`
	Truncated    bool                   `json:"truncated"`
	DepthLimited bool                   `json:"depth_limited"`
}
