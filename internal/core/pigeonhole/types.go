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

	// Non-consuming peek preview bounds. A peek returns metadata plus a
	// bounded UTF-8-safe prefix of the body; the full body stays behind the
	// explicit read path. Over-maximum requests clamp, like list limits.
	DefaultPreviewBytes = 1024
	MaxPreviewBytes     = 8192

	// MaxConversationDepth bounds ancestor and descendant walking. It is
	// a depth bound only: width is bounded separately by
	// MaxConversationNodes, because 128 levels of fan-out is still
	// unbounded work.
	MaxConversationDepth = 128

	// MaxConversationNodes bounds the total number of rows a conversation
	// traversal will enumerate, including the root. Exceeding it is a
	// refusal, never a truncated "complete-looking" thread.
	MaxConversationNodes = 10000

	// MaxBatchAckIDs bounds one explicit operator acknowledgement selection.
	// Batch acknowledgement is an operator cleanup path: it accepts only
	// exact message ids in one exact (project_id, address) mailbox.
	MaxBatchAckIDs = 100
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
// optional wake hint. It carries no body and no reference. Read and
// acknowledgement attribution are projected verbatim so state filters can
// expose all four read/ack combinations without consulting another view.
type Envelope struct {
	ID             string  `json:"id"`
	Sender         string  `json:"sender"`
	Subject        string  `json:"subject"`
	CreatedAt      int64   `json:"created_at"`
	ReplyTo        *string `json:"reply_to"`
	ReadAt         *int64  `json:"read_at"`
	ReadBy         *string `json:"read_by"`
	AcknowledgedAt *int64  `json:"acknowledged_at"`
	AcknowledgedBy *string `json:"acknowledged_by"`
}

// MailboxCounts is the complete exact-(project, address) mailbox split by
// read and acknowledgement state. Counts ignore check filters, state,
// cursor and limit; they describe the whole mailbox. Reading never
// acknowledges, so the four combinations are distinct:
//
//	UnreadUnacknowledged — new mail: neither read_at nor acknowledged_at
//	ReadUnacknowledged   — read, still outstanding
//	UnreadAcknowledged   — acknowledged without ever being read
//	ReadAcknowledged     — read and acknowledged
//
// NewMail mirrors UnreadUnacknowledged; Outstanding is the unacknowledged
// view (new mail + read-unacknowledged); Unread is the read_at IS NULL
// view (new mail + unread-acknowledged). None of the three are synonyms.
type MailboxCounts struct {
	Total                int `json:"total"`
	NewMail              int `json:"new_mail"`
	Outstanding          int `json:"outstanding"`
	Unread               int `json:"unread"`
	UnreadUnacknowledged int `json:"unread_unacknowledged"`
	ReadUnacknowledged   int `json:"read_unacknowledged"`
	UnreadAcknowledged   int `json:"unread_acknowledged"`
	ReadAcknowledged     int `json:"read_acknowledged"`
}

// Check states. An empty state selects Outstanding (the unacknowledged
// inbox, with the accepted alias "unacked"). Unread is the explicit
// read_at IS NULL view, and all four exact read/ack combinations are
// selectable by name.
const (
	CheckStateOutstanding          = "outstanding"
	CheckStateUnread               = "unread"
	CheckStateUnreadUnacknowledged = "unread_unacknowledged"
	CheckStateReadUnacknowledged   = "read_unacknowledged"
	CheckStateUnreadAcknowledged   = "unread_acknowledged"
	CheckStateReadAcknowledged     = "read_acknowledged"
)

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

// CheckParams is one bounded inbox read. State defaults to outstanding
// (unacknowledged); Sender and Reference are exact matches, Subject is an
// ASCII case-insensitive substring, and Since is an inclusive lower bound
// on created_at in unix seconds.
type CheckParams struct {
	ProjectID string
	Address   string
	Limit     int
	Cursor    string
	State     string
	Sender    string
	Subject   string
	Reference string
	Since     int64
}

// CheckPage is the bounded, newest-first inbox listing. Messages is never
// nil. Counts always describes the whole exact mailbox, independent of
// State, filters, Cursor and Limit. Count is the number of messages on
// this page; NextCursor/Truncated describe whether more pages exist.
type CheckPage struct {
	ProjectID  string        `json:"project_id"`
	Address    string        `json:"address"`
	State      string        `json:"state"`
	Messages   []Envelope    `json:"messages"`
	Count      int           `json:"count"`
	NextCursor string        `json:"next_cursor"`
	Truncated  bool          `json:"truncated"`
	Counts     MailboxCounts `json:"counts"`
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

// AckBatchParams is one explicit, bounded acknowledgement selection. It is
// exact (project_id, address) scoped: no filter, read state or implicit
// current project ever selects mail. DryRun validates the same selection
// and reports a preview without mutating any row.
type AckBatchParams struct {
	ProjectID  string
	Address    string
	MessageIDs []string
	DryRun     bool
}

// Batch acknowledgement item statuses.
const (
	AckItemWouldAcknowledge    = "would_acknowledge"
	AckItemAcknowledged        = "acknowledged"
	AckItemAlreadyAcknowledged = "already_acknowledged"
)

// AckBatchItem is one selected message in a preview or applied batch.
// Preview items carry the current attribution and status
// would_acknowledge (or already_acknowledged); applied items carry the
// durable post-write attribution and status acknowledged (or
// already_acknowledged).
type AckBatchItem struct {
	MessageID      string  `json:"message_id"`
	Sender         string  `json:"sender"`
	Subject        string  `json:"subject"`
	CreatedAt      int64   `json:"created_at"`
	ReplyTo        *string `json:"reply_to"`
	ReadAt         *int64  `json:"read_at"`
	ReadBy         *string `json:"read_by"`
	AcknowledgedAt *int64  `json:"acknowledged_at"`
	AcknowledgedBy *string `json:"acknowledged_by"`
	Status         string  `json:"status"`
}

// AckBatchResult is the preview or applied result of AckBatch. CountsBefore
// and CountsAfter are whole-mailbox split counts at the exact scope; in a
// preview CountsAfter is the projected state if the previewed selection
// were acknowledged. Selected is the distinct id count after duplicate
// removal; WouldAcknowledge counts selected messages not yet acknowledged;
// NewlyAcknowledged counts rows actually updated (always zero in preview);
// AlreadyAcknowledged counts idempotent repeats.
type AckBatchResult struct {
	Success             bool           `json:"success"`
	ProjectID           string         `json:"project_id"`
	Address             string         `json:"address"`
	ProjectLive         bool           `json:"project_live"`
	DryRun              bool           `json:"dry_run"`
	Selected            int            `json:"selected"`
	DuplicatesRemoved   int            `json:"duplicates_removed"`
	WouldAcknowledge    int            `json:"would_acknowledge"`
	NewlyAcknowledged   int            `json:"newly_acknowledged"`
	AlreadyAcknowledged int            `json:"already_acknowledged"`
	Items               []AckBatchItem `json:"items"`
	CountsBefore        MailboxCounts  `json:"counts_before"`
	CountsAfter         MailboxCounts  `json:"counts_after"`
}

// AddressStatus is the mailbox identity report. Outstanding is retained
// for compatibility and equals Counts.Outstanding.
type AddressStatus struct {
	ProjectID   string        `json:"project_id"`
	Address     string        `json:"address"`
	ProjectLive bool          `json:"project_live"`
	Outstanding int           `json:"outstanding"`
	Counts      MailboxCounts `json:"counts"`
}

// PeekParams is one bounded, non-consuming body preview request. Preview
// bytes are exact project/address scoped: the address must be a
// participant (sender or recipient) in that project, and a wrong project
// or address is not_found.
type PeekParams struct {
	ProjectID       string
	Address         string
	MessageID       string
	MaxPreviewBytes int
}

// PeekMessage is the metadata projection returned by Peek. It deliberately
// has no body: the body is returned only as the bounded BodyPreview.
type PeekMessage struct {
	ID             string  `json:"id"`
	ProjectID      string  `json:"project_id"`
	Sender         string  `json:"sender"`
	Recipient      string  `json:"recipient"`
	Subject        string  `json:"subject"`
	Reference      *string `json:"reference"`
	ReplyTo        *string `json:"reply_to"`
	CreatedAt      int64   `json:"created_at"`
	ReadAt         *int64  `json:"read_at"`
	ReadBy         *string `json:"read_by"`
	AcknowledgedAt *int64  `json:"acknowledged_at"`
	AcknowledgedBy *string `json:"acknowledged_by"`
}

// PeekResult is a bounded, non-consuming preview. BodyBytes is the full
// stored body size; PreviewBytes is len(BodyPreview) and never exceeds the
// requested bound; BodyTruncated reports whether bytes were omitted.
// Peek never changes read_at, acknowledgement, handoffs or wakes.
type PeekResult struct {
	Success       bool        `json:"success"`
	ProjectID     string      `json:"project_id"`
	Address       string      `json:"address"`
	Message       PeekMessage `json:"message"`
	BodyPreview   string      `json:"body_preview"`
	BodyBytes     int         `json:"body_bytes"`
	PreviewBytes  int         `json:"preview_bytes"`
	BodyTruncated bool        `json:"body_truncated"`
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
