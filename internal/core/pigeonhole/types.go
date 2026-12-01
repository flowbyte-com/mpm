// Package pigeonhole is the durable, project-scoped addressed-correspondence
// service for Pigeonholes 001 (issue #258).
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
