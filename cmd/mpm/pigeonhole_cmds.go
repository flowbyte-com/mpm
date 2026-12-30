// cmd/mpm/pigeonhole_cmds.go — the `mpm pigeonhole` namespace.
//
// ONE IMPLEMENTATION, TWO DOORS: every verb here calls the shared
// pigeonhole service; the `mpm_pigeonhole` tool calls the same service.
// There is no second mailbox implementation.
//
// `mpm pigeonhole check` is correspondence discovery. The pre-existing
// `mpm check` engineering-queue command is untouched.

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/flowbyte-com/mpm-core/pigeonhole"
	"github.com/flowbyte-com/mpm-core/usererror"
)

// handlePigeonhole dispatches `mpm pigeonhole <verb>`.
func handlePigeonhole(args []string) int {
	if len(args) == 0 {
		printPigeonholeHelp()
		return 0
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "send":
		return runPigeonholeVerb(sub, rest, pigeonholeSendVerb)
	case "check":
		return runPigeonholeVerb(sub, rest, pigeonholeCheckVerb)
	case "read":
		return runPigeonholeVerb(sub, rest, pigeonholeReadVerb)
	case "ack":
		return runPigeonholeVerb(sub, rest, pigeonholeAckVerb)
	case "reply":
		return runPigeonholeVerb(sub, rest, pigeonholeReplyVerb)
	case "address":
		return runPigeonholeVerb(sub, rest, pigeonholeAddressVerb)
	case "sent":
		return runPigeonholeVerb(sub, rest, pigeonholeSentVerb)
	case "history":
		return runPigeonholeVerb(sub, rest, pigeonholeHistoryVerb)
	case "show":
		return runPigeonholeVerb(sub, rest, pigeonholeShowVerb)
	case "conversation":
		return runPigeonholeVerb(sub, rest, pigeonholeConversationVerb)
	case "peek":
		return runPigeonholeVerb(sub, rest, pigeonholePeekVerb)
	case "help", "-h", "--help":
		printPigeonholeHelp()
		return 0
	default:
		usererror.Error("mpm pigeonhole: unknown verb %q (available: send, check, read, ack, reply, address, sent, history, show, conversation, peek)", sub)
		return 1
	}
}

// pigeonholeFlags is the parsed flag set of one verb.
type pigeonholeFlags struct {
	json           bool
	projectID      string
	from           string
	to             string
	subject        string
	body           string
	bodySet        bool
	bodyFile       string
	reference      string
	referenceSet   bool
	idempotencyKey string
	address        string
	messageID      string
	messageIDs     []string
	dryRun         bool
	limit          int
	limitSet       bool
	cursor         string
	state          string
	since          int64
	sinceSet       bool
	maxPreview     int
	maxPreviewSet  bool
}

// pigeonholeVerbFn runs one verb against the shared service.
type pigeonholeVerbFn func(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error)

func runPigeonholeVerb(verb string, args []string, fn pigeonholeVerbFn) int {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "help" {
			return printPigeonholeHelp()
		}
	}
	f, err := parsePigeonholeFlags(args)
	if err != nil {
		usererror.Error("mpm pigeonhole: %v", err)
		return 1
	}
	// --dry-run is a preview mode for `ack` only. On every other verb it
	// would be silently ignored while the verb still writes or attributes a
	// read, so refuse it before touching the database.
	if f.dryRun && verb != "ack" {
		err := fmt.Errorf("--dry-run is only supported by `mpm pigeonhole ack`, not %q", verb)
		if f.json {
			_ = writePigeonholeJSON(map[string]interface{}{
				"success": false,
				"error":   err.Error(),
				"reason":  string(pigeonhole.CodeInvalid),
			})
		} else {
			usererror.Error("mpm pigeonhole: %v", err)
		}
		return 1
	}
	dm := getDBConcrete()
	if dm == nil {
		usererror.Error("database unavailable")
		return 1
	}
	out, err := fn(pigeonhole.NewStore(dm), f)
	if err != nil {
		if f.json {
			_ = writePigeonholeJSON(map[string]interface{}{
				"success": false,
				"error":   err.Error(),
				"reason":  string(pigeonhole.CodeOf(err)),
			})
		} else {
			usererror.Error("mpm pigeonhole: %v", err)
		}
		return 1
	}
	if f.json {
		if err := writePigeonholeJSON(out); err != nil {
			usererror.Error("json encode failed: %v", err)
			return 1
		}
		return 0
	}
	return renderPigeonhole(out)
}

func writePigeonholeJSON(v interface{}) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func parsePigeonholeFlags(args []string) (*pigeonholeFlags, error) {
	f := &pigeonholeFlags{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := strings.Cut(arg, "=")
		take := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "--json":
			f.json = true
		case "--project":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.projectID = v
		case "--from":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.from = v
		case "--to":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.to = v
		case "--subject":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.subject = v
		case "--body":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.body, f.bodySet = v, true
		case "--body-file":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.bodyFile = v
		case "--reference":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.reference, f.referenceSet = v, true
		case "--idempotency-key":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.idempotencyKey = v
		case "--address":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.address = v
		case "--id":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.messageID = v
			f.messageIDs = append(f.messageIDs, v)
		case "--dry-run":
			f.dryRun = true
		case "--limit":
			v, err := take()
			if err != nil {
				return nil, err
			}
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
				return nil, fmt.Errorf("--limit must be an integer, got %q", v)
			}
			f.limit, f.limitSet = n, true
		case "--cursor":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.cursor = v
		case "--state":
			v, err := take()
			if err != nil {
				return nil, err
			}
			f.state = v
		case "--since":
			v, err := take()
			if err != nil {
				return nil, err
			}
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("--since must be an integer (unix seconds), got %q", v)
			}
			f.since, f.sinceSet = n, true
		case "--max-preview-bytes":
			v, err := take()
			if err != nil {
				return nil, err
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, fmt.Errorf("--max-preview-bytes must be an integer, got %q", v)
			}
			f.maxPreview, f.maxPreviewSet = n, true
		default:
			return nil, fmt.Errorf("unknown flag: %s", arg)
		}
	}
	if f.bodySet && f.bodyFile != "" {
		return nil, fmt.Errorf("--body and --body-file are mutually exclusive")
	}
	if f.bodyFile != "" {
		body, err := readPigeonholeBodyFile(f.bodyFile)
		if err != nil {
			return nil, err
		}
		f.body, f.bodySet = body, true
	}
	return f, nil
}

// readPigeonholeBodyFile reads a bounded body file. Oversized input is an
// error, never a silent truncation.
func readPigeonholeBodyFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open body file: %v", err)
	}
	defer file.Close()
	limited := io.LimitReader(file, pigeonhole.MaxBodyBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return "", fmt.Errorf("read body file: %v", err)
	}
	if len(data) > pigeonhole.MaxBodyBytes {
		return "", fmt.Errorf("body file is larger than the %d-byte maximum", pigeonhole.MaxBodyBytes)
	}
	return string(data), nil
}

func pigeonholeReferencePtr(f *pigeonholeFlags) *string {
	if !f.referenceSet {
		return nil
	}
	v := f.reference
	return &v
}

func pigeonholeSendVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	res, err := store.Send(pigeonhole.SendParams{
		ProjectID:      f.projectID,
		Sender:         f.from,
		Recipient:      f.to,
		Subject:        f.subject,
		Body:           f.body,
		Reference:      pigeonholeReferencePtr(f),
		IdempotencyKey: f.idempotencyKey,
	})
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success":    true,
		"message_id": res.MessageID,
		"project_id": res.ProjectID,
		"sender":     res.Sender,
		"recipient":  res.Recipient,
		"created_at": res.CreatedAt,
		"reply_to":   res.ReplyTo,
		"duplicate":  res.Duplicate,
	}, nil
}

func pigeonholeCheckVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	limit := 0
	if f.limitSet {
		limit = f.limit
	}
	since := int64(0)
	if f.sinceSet {
		since = f.since
	}
	page, err := store.Check(pigeonhole.CheckParams{
		ProjectID: f.projectID,
		Address:   f.address,
		Limit:     limit,
		Cursor:    f.cursor,
		State:     f.state,
		Sender:    f.from,
		Subject:   f.subject,
		Reference: f.reference,
		Since:     since,
	})
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success":     true,
		"project_id":  page.ProjectID,
		"address":     page.Address,
		"state":       page.State,
		"messages":    page.Messages,
		"count":       page.Count,
		"next_cursor": page.NextCursor,
		"truncated":   page.Truncated,
		"counts":      pigeonholeCountsMap(page.Counts),
	}, nil
}

func pigeonholeCountsMap(c pigeonhole.MailboxCounts) map[string]interface{} {
	return map[string]interface{}{
		"total":                 c.Total,
		"new_mail":              c.NewMail,
		"outstanding":           c.Outstanding,
		"unread":                c.Unread,
		"unread_unacknowledged": c.UnreadUnacknowledged,
		"read_unacknowledged":   c.ReadUnacknowledged,
		"unread_acknowledged":   c.UnreadAcknowledged,
		"read_acknowledged":     c.ReadAcknowledged,
	}
}

func pigeonholeReadVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	res, err := store.Read(f.messageID, f.address)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success":    true,
		"message":    res.Message,
		"first_read": res.FirstRead,
	}, nil
}

func pigeonholeAckVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	// Single acknowledgement keeps its original wire shape (and optional
	// --project scope), so existing callers are unaffected.
	if len(f.messageIDs) == 1 && !f.dryRun {
		res, err := store.AckInProject(f.projectID, f.messageIDs[0], f.address)
		if err != nil {
			return nil, err
		}
		return map[string]interface{}{
			"success":              true,
			"message_id":           res.MessageID,
			"acknowledged_at":      res.AcknowledgedAt,
			"already_acknowledged": res.AlreadyAcknowledged,
		}, nil
	}
	// Batch acknowledgement and preview are the operator cleanup path:
	// exact project scope is mandatory and never inferred from the
	// current project or a filter.
	if f.projectID == "" {
		return nil, &pigeonhole.Error{
			Code:   pigeonhole.CodeInvalid,
			Detail: "batch acknowledgement and preview require an explicit --project <cpj-id>",
		}
	}
	if len(f.messageIDs) == 0 {
		return nil, &pigeonhole.Error{
			Code:   pigeonhole.CodeInvalid,
			Detail: "at least one --id <msg-id> is required",
		}
	}
	return store.AckBatch(pigeonhole.AckBatchParams{
		ProjectID:  f.projectID,
		Address:    f.address,
		MessageIDs: f.messageIDs,
		DryRun:     f.dryRun,
	})
}

func pigeonholeReplyVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	res, err := store.Reply(pigeonhole.ReplyParams{
		MessageID:      f.messageID,
		Sender:         f.from,
		Subject:        f.subject,
		Body:           f.body,
		Reference:      pigeonholeReferencePtr(f),
		IdempotencyKey: f.idempotencyKey,
	})
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success":    true,
		"message_id": res.MessageID,
		"created_at": res.CreatedAt,
		"reply_to":   res.ReplyTo,
		"duplicate":  res.Duplicate,
	}, nil
}

func pigeonholeAddressVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	res, err := store.Address(f.projectID, f.address)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success":      true,
		"project_id":   res.ProjectID,
		"address":      res.Address,
		"project_live": res.ProjectLive,
		"outstanding":  res.Outstanding,
		"counts":       pigeonholeCountsMap(res.Counts),
	}, nil
}

// ── Pigeonholes 002: query-only verbs ─────────────────────────────────────

func pigeonholeSentVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	limit := 0
	if f.limitSet {
		limit = f.limit
	}
	return store.Sent(pigeonhole.SentParams{
		ProjectID: f.projectID,
		Address:   f.address,
		Limit:     limit,
		Cursor:    f.cursor,
	})
}

func pigeonholeHistoryVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	limit := 0
	if f.limitSet {
		limit = f.limit
	}
	return store.History(pigeonhole.HistoryParams{
		ProjectID: f.projectID,
		Address:   f.address,
		Limit:     limit,
		Cursor:    f.cursor,
	})
}

func pigeonholeShowVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	msg, err := store.Show(f.messageID, f.address)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success": true,
		"message": msg,
	}, nil
}

func pigeonholeConversationVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	limit := 0
	if f.limitSet {
		limit = f.limit
	}
	return store.Conversation(pigeonhole.ConversationParams{
		MessageID: f.messageID,
		Address:   f.address,
		Limit:     limit,
		Cursor:    f.cursor,
	})
}

func pigeonholePeekVerb(store *pigeonhole.Store, f *pigeonholeFlags) (interface{}, error) {
	maxPreview := 0
	if f.maxPreviewSet {
		maxPreview = f.maxPreview
	}
	res, err := store.Peek(pigeonhole.PeekParams{
		ProjectID:       f.projectID,
		Address:         f.address,
		MessageID:       f.messageID,
		MaxPreviewBytes: maxPreview,
	})
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success":        true,
		"project_id":     res.ProjectID,
		"address":        res.Address,
		"message":        res.Message,
		"body_preview":   res.BodyPreview,
		"body_bytes":     res.BodyBytes,
		"preview_bytes":  res.PreviewBytes,
		"body_truncated": res.BodyTruncated,
	}, nil
}

// renderPigeonhole prints the human form. The empty inbox is exactly
// "GTFO"; JSON and MCP never contain that literal. The Pigeonholes 002
// views are not inboxes and deliberately print explicit prose instead of
// inheriting the sentinel.
func renderPigeonhole(out interface{}) int {
	switch v := out.(type) {
	case *pigeonhole.SentPage:
		if len(v.Messages) == 0 {
			fmt.Println("No sent correspondence.")
			return 0
		}
		for _, e := range v.Messages {
			fmt.Printf("%s  -> %-16s  %-12s  %s  (%s)\n",
				e.ID, e.Recipient, pigeonholeSentStatus(e.ReadAt, e.AcknowledgedAt),
				e.Subject, formatPigeonholeTime(e.CreatedAt))
		}
		return 0
	case *pigeonhole.HistoryPage:
		if len(v.Messages) == 0 {
			fmt.Println("No acknowledged correspondence.")
			return 0
		}
		for _, e := range v.Messages {
			ack := "acknowledged"
			if e.AcknowledgedAt != nil {
				ack = formatPigeonholeTime(*e.AcknowledgedAt)
			}
			fmt.Printf("%s  <- %-16s  %s  %s  (%s)\n",
				e.ID, e.Sender, ack, e.Subject, formatPigeonholeTime(e.CreatedAt))
		}
		return 0
	case *pigeonhole.ConversationPage:
		if len(v.Messages) == 0 {
			fmt.Println("No messages in this conversation.")
			return 0
		}
		for _, e := range v.Messages {
			fmt.Printf("%s%s → %s  %s  (%s)\n",
				strings.Repeat("  ", e.Depth), e.Sender, e.Recipient,
				e.Subject, formatPigeonholeTime(e.CreatedAt))
		}
		return 0
	case *pigeonhole.AckBatchResult:
		mode := "acknowledged"
		if v.DryRun {
			mode = "preview (dry run; nothing changed)"
		}
		fmt.Printf("%s: project %s  address %s  live=%t\n", mode, v.ProjectID, v.Address, v.ProjectLive)
		fmt.Printf("selected=%d  would_acknowledge=%d  newly_acknowledged=%d  already_acknowledged=%d  duplicates_removed=%d\n",
			v.Selected, v.WouldAcknowledge, v.NewlyAcknowledged, v.AlreadyAcknowledged, v.DuplicatesRemoved)
		for _, it := range v.Items {
			fmt.Printf("  %-21s  %s  %-16s  %s  (%s)\n",
				it.Status, it.MessageID, it.Sender, it.Subject, formatPigeonholeTime(it.CreatedAt))
		}
		fmt.Printf("outstanding: before=%d after=%d  unread: %d  total: %d\n",
			v.CountsBefore.Outstanding, v.CountsAfter.Outstanding, v.CountsAfter.Unread, v.CountsAfter.Total)
		return 0
	case map[string]interface{}:
		if preview, ok := v["body_preview"].(string); ok {
			if msg, ok := v["message"].(pigeonhole.PeekMessage); ok {
				fmt.Printf("%s  %s -> %s\n", msg.ID, msg.Sender, msg.Recipient)
				fmt.Printf("subject: %s\n", msg.Subject)
				if msg.Reference != nil {
					fmt.Printf("reference: %s\n", *msg.Reference)
				}
				fmt.Printf("created: %s\n", formatPigeonholeTime(msg.CreatedAt))
			}
			fmt.Printf("preview: %v of %v bytes (truncated=%v)\n", v["preview_bytes"], v["body_bytes"], v["body_truncated"])
			if preview != "" {
				fmt.Println(preview)
			}
			return 0
		}
		if page, ok := v["messages"].([]pigeonhole.Envelope); ok {
			if len(page) == 0 {
				fmt.Println("GTFO")
				return 0
			}
			for _, e := range page {
				fmt.Printf("%s  %-16s  %s  (%s)\n", e.ID, e.Sender, e.Subject, formatPigeonholeTime(e.CreatedAt))
			}
			if c, ok := v["counts"].(map[string]interface{}); ok {
				fmt.Printf("outstanding=%v  unread=%v  new_mail=%v  read_unacknowledged=%v  unread_acknowledged=%v  read_acknowledged=%v\n",
					c["outstanding"], c["unread"], c["new_mail"], c["read_unacknowledged"],
					c["unread_acknowledged"], c["read_acknowledged"])
			}
			return 0
		}
		if msg, ok := v["message"].(*pigeonhole.Message); ok && msg != nil {
			fmt.Printf("%s  %s -> %s\n", msg.ID, msg.Sender, msg.Recipient)
			fmt.Printf("subject: %s\n", msg.Subject)
			if msg.Reference != nil {
				fmt.Printf("reference: %s\n", *msg.Reference)
			}
			fmt.Printf("created: %s\n", formatPigeonholeTime(msg.CreatedAt))
			if msg.ReadAt != nil {
				fmt.Printf("read: %s by %s\n", formatPigeonholeTime(*msg.ReadAt), derefPigeonhole(msg.ReadBy))
			}
			if msg.AcknowledgedAt != nil {
				fmt.Printf("acknowledged: %s by %s\n", formatPigeonholeTime(*msg.AcknowledgedAt), derefPigeonhole(msg.AcknowledgedBy))
			}
			if msg.Body != "" {
				fmt.Println()
				fmt.Println(msg.Body)
			}
			return 0
		}
		if id, ok := v["message_id"].(string); ok {
			if dup, _ := v["duplicate"].(bool); dup {
				fmt.Printf("%s (duplicate)\n", id)
			} else {
				fmt.Println(id)
			}
			return 0
		}
		if live, ok := v["project_live"].(bool); ok {
			fmt.Printf("%s  address %s  live=%t  outstanding=%v\n",
				v["project_id"], v["address"], live, v["outstanding"])
			return 0
		}
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	return 0
}

func formatPigeonholeTime(unix int64) string {
	return time.Unix(unix, 0).UTC().Format("2006-01-02 15:04:05Z")
}

// pigeonholeSentStatus derives the recipient-side status from the one
// stored attribution. Delivery is the commit itself (created_at), so there
// is no separate delivered state to invent.
func pigeonholeSentStatus(readAt, acknowledgedAt *int64) string {
	switch {
	case acknowledgedAt != nil:
		return "acknowledged"
	case readAt != nil:
		return "read"
	default:
		return "unread"
	}
}

func derefPigeonhole(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func printPigeonholeHelp() int {
	fmt.Println(`mpm pigeonhole — durable, project-scoped addressed correspondence

A message is correspondence, not authority. No verb here creates an
assignment, claims a lease, creates an attempt, approves a merge, launches
a runtime or triggers execution.

  send     place one addressed message in a recipient's inbox
             --project <cpj-id> --from <addr> --to <addr> --subject <text>
             [--body <text> | --body-file <path>] [--reference <ptr>]
             --idempotency-key <key> [--json]
  check    list inbox envelopes newest first (read-only; never marks read)
             --project <cpj-id> --address <addr>
             [--state <outstanding|unread|unread_unacknowledged|read_unacknowledged|unread_acknowledged|read_acknowledged>]
             [--from <addr>] [--subject <text>] [--reference <ptr>] [--since <unix-seconds>]
             [--limit N] [--cursor <opaque>] [--json]
           Ordinary check defaults to outstanding (unacknowledged), aliases
           --state unacked, and reports whole-mailbox split counts for the four
           read/ack state combinations plus new_mail, outstanding and unread.
           Check cursors are versioned positions; a legacy unversioned cursor
           is refused with pigeonhole_invalid: discard it and restart from a
           fresh check without --cursor.
           Use --state read_unacknowledged with --limit/--cursor to inspect
           completed candidates before an explicit batch acknowledgement.
  read     fetch one message and record first-read attribution
             --id <msg-id> --address <addr> [--json]
  ack      explicitly confirm receipt of one exact message (idempotent)
             --id <msg-id> --address <addr> [--project <cpj-id>] [--json]
           --project scopes acknowledgement to that project mailbox; omitting
           it preserves legacy unscoped acknowledgement for a single id.
           Batch preview/acknowledge selected completed correspondence:
             --project <cpj-id> --address <addr> --id <msg-id> [--id <msg-id>...]
             [--dry-run] [--json]
           One to 100 exact ids in one exact project/address mailbox; --project
           is mandatory (never inferred). --dry-run previews the selection,
           per-item status, and before/after projected counts without
           mutating. Apply is atomic: any malformed, nonexistent or
           out-of-mailbox id refuses the whole batch and changes nothing.
           Duplicate ids collapse; already-acknowledged items are idempotent.
           Batch/preview acks never delete rows or alter reply threads and
           are CLI-only operator operations. --dry-run is accepted only by
           ack; every other pigeonhole verb refuses it before reading or
           writing.
  reply    send a correlated reply from the original recipient to the sender
             --id <msg-id> --from <addr> [--subject <text>]
             [--body <text> | --body-file <path>] [--reference <ptr>]
             --idempotency-key <key> [--json]
  address  report a mailbox identity and its outstanding count
             --project <cpj-id> --address <addr> [--json]

  sent     list correspondence you sent, newest first (read-only)
             --project <cpj-id> --address <addr>
             [--limit N] [--cursor <opaque>] [--json]
  history  list acknowledged correspondence you received, newest first
             --project <cpj-id> --address <addr>
             [--limit N] [--cursor <opaque>] [--json]
  show     fetch one full message YOU SENT (never marks it read)
             --id <msg-id> --address <addr> [--json]
  conversation
           reconstruct the thread around one message, oldest first
             --id <msg-id> --address <addr>
             [--limit N] [--cursor <opaque>] [--json]
  peek     preview one message body without marking read or acknowledging
             --project <cpj-id> --address <participant> --id <msg-id>
             [--max-preview-bytes N] [--json]
           Default preview 1024 bytes, maximum 8192, UTF-8-safe; JSON reports
           body_preview, body_bytes, preview_bytes and body_truncated.

The empty human inbox prints exactly: GTFO
JSON and MCP return an empty typed "messages" array and never GTFO.
check, peek, sent, history, show and conversation are query-only views of
the same rows: they never mark read, acknowledge or mutate. An empty
non-check view prints explicit prose, not GTFO, because it is not an inbox.
The address is a caller-supplied label in the existing single-operator
trust domain; it is not authenticated identity.`)
	return 0
}
