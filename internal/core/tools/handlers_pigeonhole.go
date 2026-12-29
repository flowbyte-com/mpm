// handlers_pigeonhole.go — the mpm_pigeonhole MCP/`mpm call` surface.
//
// IMPORTANT: the CLI (`mpm pigeonhole`) and this handler are two doors into
// the SAME service (github.com/flowbyte-com/mpm-core/pigeonhole). There is
// no second implementation of the mailbox, the idempotency comparison or
// the read/ack guards.
//
// A pigeonhole message is correspondence, not authority. No action here
// creates an assignment, claims a lease, creates an attempt, approves a
// merge, launches a runtime or triggers execution. There is deliberately
// no delete, broadcast, import/export or host-file action.

package tools

import (
	"encoding/json"
	"fmt"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/pigeonhole"
)

// handleMpmPigeonhole dispatches the eleven correspondence actions: the
// six lifecycle verbs, the four query-only history views and the bounded,
// non-consuming peek preview.
func handleMpmPigeonhole(dm mpminternal.CoreDB, _ mpminternal.ActiveContext, payload map[string]interface{}) (interface{}, error) {
	params, err := extractParamsOrFail("mpm_pigeonhole", payload)
	if err != nil {
		return nil, err
	}
	action, _ := payload["action"].(string)
	store := pigeonhole.NewStore(dm)

	switch action {
	case "send":
		p, err := pigeonholeSendParams(params)
		if err != nil {
			return pigeonholeRefusal(err)
		}
		res, err := store.Send(p)
		if err != nil {
			return pigeonholeRefusal(err)
		}
		return map[string]interface{}{
			"success":    true,
			"message_id": res.MessageID,
			"project_id": res.ProjectID,
			"sender":     res.Sender,
			"recipient":  res.Recipient,
			"created_at": float64(res.CreatedAt),
			"reply_to":   pigeonholeDeref(res.ReplyTo),
			"duplicate":  res.Duplicate,
		}, nil

	case "check":
		p := pigeonhole.CheckParams{
			ProjectID: pigeonholeString(params, "project_id"),
			Address:   pigeonholeString(params, "address"),
			Cursor:    pigeonholeString(params, "cursor"),
			State:     pigeonholeString(params, "state"),
			Sender:    pigeonholeString(params, "sender"),
			Subject:   pigeonholeString(params, "subject"),
			Reference: pigeonholeString(params, "reference"),
		}
		if n, present, err := pigeonholeInt(params, "limit"); err != nil {
			return pigeonholeRefusal(err)
		} else if present {
			p.Limit = n
		}
		if n, present, err := pigeonholeInt64(params, "since"); err != nil {
			return pigeonholeRefusal(err)
		} else if present {
			p.Since = n
		}
		page, err := store.Check(p)
		if err != nil {
			return pigeonholeRefusal(err)
		}
		doc := pigeonholeCheckDoc(page)
		// Keep the serialized mailbox page below the MCP spill threshold so
		// a large request can never turn into a recursive pointer envelope.
		// Trimming reduces the page limit and recomputes the cursor through
		// the same store.Check keyset path (no gaps, duplicates or orphan
		// continuation). The reserve leaves room for transport/wrapper bytes.
		budget := DefaultOutputThresholdBytes() - 1024
		if budget < 1 {
			budget = DefaultOutputThresholdBytes() / 2
		}
		if budget < 1 {
			budget = 1
		}
		for len(page.Messages) > 0 {
			raw, mErr := json.Marshal(doc)
			if mErr == nil && len(raw) <= budget {
				break
			}
			if len(page.Messages) == 1 {
				return nil, fmt.Errorf("mailbox response exceeds bounded output budget")
			}
			n := len(page.Messages)
			next := 1
			if mErr == nil && len(raw) > 0 {
				next = n * budget / len(raw)
			}
			if next >= n {
				next = n - 1
			}
			if next < 1 {
				next = 1
			}
			p.Limit = next
			page, err = store.Check(p)
			if err != nil {
				return pigeonholeRefusal(err)
			}
			doc = pigeonholeCheckDoc(page)
		}
		return doc, nil

	case "read":
		res, err := store.Read(pigeonholeString(params, "message_id"), pigeonholeString(params, "address"))
		if err != nil {
			return pigeonholeRefusal(err)
		}
		m := res.Message
		return map[string]interface{}{
			"success":    true,
			"first_read": res.FirstRead,
			"message": map[string]interface{}{
				"id": m.ID, "project_id": m.ProjectID, "sender": m.Sender,
				"recipient": m.Recipient, "subject": m.Subject, "body": m.Body,
				"reference": m.Reference, "reply_to": m.ReplyTo,
				"created_at": float64(m.CreatedAt), "read_at": m.ReadAt, "read_by": m.ReadBy,
				"acknowledged_at": m.AcknowledgedAt, "acknowledged_by": m.AcknowledgedBy,
			},
		}, nil

	case "ack":
		projectID := ""
		if raw, present := params["project_id"]; present {
			v, ok := raw.(string)
			if !ok || !pigeonhole.ValidProjectID(v) {
				return pigeonholeRefusal(pigeonholeInvalidf("project_id must be a cpj- id"))
			}
			projectID = v
		}
		res, err := store.AckInProject(projectID, pigeonholeString(params, "message_id"), pigeonholeString(params, "address"))
		if err != nil {
			return pigeonholeRefusal(err)
		}
		return map[string]interface{}{
			"success":              true,
			"message_id":           res.MessageID,
			"acknowledged_at":      float64(res.AcknowledgedAt),
			"already_acknowledged": res.AlreadyAcknowledged,
		}, nil

	case "reply":
		ref, err := pigeonholeReference(params)
		if err != nil {
			return pigeonholeRefusal(err)
		}
		res, err := store.Reply(pigeonhole.ReplyParams{
			MessageID:      pigeonholeString(params, "message_id"),
			Sender:         pigeonholeString(params, "sender"),
			Subject:        pigeonholeString(params, "subject"),
			Body:           pigeonholeString(params, "body"),
			Reference:      ref,
			IdempotencyKey: pigeonholeString(params, "idempotency_key"),
		})
		if err != nil {
			return pigeonholeRefusal(err)
		}
		return map[string]interface{}{
			"success":    true,
			"message_id": res.MessageID,
			"created_at": float64(res.CreatedAt),
			"reply_to":   pigeonholeDeref(res.ReplyTo),
			"duplicate":  res.Duplicate,
		}, nil

	case "address":
		status, err := store.Address(pigeonholeString(params, "project_id"), pigeonholeString(params, "address"))
		if err != nil {
			return pigeonholeRefusal(err)
		}
		return map[string]interface{}{
			"success":      true,
			"project_id":   status.ProjectID,
			"address":      status.Address,
			"project_live": status.ProjectLive,
			"outstanding":  float64(status.Outstanding),
			"counts":       pigeonholeCountsDoc(status.Counts),
		}, nil

	case "peek":
		p := pigeonhole.PeekParams{
			ProjectID: pigeonholeString(params, "project_id"),
			Address:   pigeonholeString(params, "address"),
			MessageID: pigeonholeString(params, "message_id"),
		}
		if n, present, err := pigeonholeInt(params, "max_preview_bytes"); err != nil {
			return pigeonholeRefusal(err)
		} else if present {
			p.MaxPreviewBytes = n
		}
		res, err := store.Peek(p)
		if err != nil {
			return pigeonholeRefusal(err)
		}
		return map[string]interface{}{
			"success":    true,
			"project_id": res.ProjectID,
			"address":    res.Address,
			"message": map[string]interface{}{
				"id": res.Message.ID, "project_id": res.Message.ProjectID,
				"sender": res.Message.Sender, "recipient": res.Message.Recipient,
				"subject": res.Message.Subject, "reference": res.Message.Reference,
				"reply_to": res.Message.ReplyTo, "created_at": float64(res.Message.CreatedAt),
				"read_at": res.Message.ReadAt, "read_by": res.Message.ReadBy,
				"acknowledged_at": res.Message.AcknowledgedAt,
				"acknowledged_by": res.Message.AcknowledgedBy,
			},
			"body_preview":   res.BodyPreview,
			"body_bytes":     float64(res.BodyBytes),
			"preview_bytes":  float64(res.PreviewBytes),
			"body_truncated": res.BodyTruncated,
		}, nil

	case "sent":
		p := pigeonhole.SentParams{
			ProjectID: pigeonholeString(params, "project_id"),
			Address:   pigeonholeString(params, "address"),
			Cursor:    pigeonholeString(params, "cursor"),
		}
		if n, present, err := pigeonholeInt(params, "limit"); err != nil {
			return pigeonholeRefusal(err)
		} else if present {
			p.Limit = n
		}
		page, err := store.Sent(p)
		if err != nil {
			return pigeonholeRefusal(err)
		}
		messages := make([]interface{}, 0, len(page.Messages))
		for _, e := range page.Messages {
			messages = append(messages, map[string]interface{}{
				"id": e.ID, "recipient": e.Recipient, "subject": e.Subject,
				"created_at": float64(e.CreatedAt), "reply_to": e.ReplyTo,
				"read_at": e.ReadAt, "read_by": e.ReadBy,
				"acknowledged_at": e.AcknowledgedAt, "acknowledged_by": e.AcknowledgedBy,
			})
		}
		return map[string]interface{}{
			"success":      true,
			"project_id":   page.ProjectID,
			"address":      page.Address,
			"project_live": page.ProjectLive,
			"messages":     messages,
			"count":        float64(page.Count),
			"next_cursor":  page.NextCursor,
			"truncated":    page.Truncated,
		}, nil

	case "history":
		p := pigeonhole.HistoryParams{
			ProjectID: pigeonholeString(params, "project_id"),
			Address:   pigeonholeString(params, "address"),
			Cursor:    pigeonholeString(params, "cursor"),
		}
		if n, present, err := pigeonholeInt(params, "limit"); err != nil {
			return pigeonholeRefusal(err)
		} else if present {
			p.Limit = n
		}
		page, err := store.History(p)
		if err != nil {
			return pigeonholeRefusal(err)
		}
		messages := make([]interface{}, 0, len(page.Messages))
		for _, e := range page.Messages {
			messages = append(messages, map[string]interface{}{
				"id": e.ID, "sender": e.Sender, "recipient": e.Recipient,
				"subject": e.Subject, "created_at": float64(e.CreatedAt),
				"reply_to": e.ReplyTo, "read_at": e.ReadAt, "read_by": e.ReadBy,
				"acknowledged_at": e.AcknowledgedAt, "acknowledged_by": e.AcknowledgedBy,
			})
		}
		return map[string]interface{}{
			"success":      true,
			"project_id":   page.ProjectID,
			"address":      page.Address,
			"project_live": page.ProjectLive,
			"messages":     messages,
			"count":        float64(page.Count),
			"next_cursor":  page.NextCursor,
			"truncated":    page.Truncated,
		}, nil

	case "show":
		m, err := store.Show(pigeonholeString(params, "message_id"), pigeonholeString(params, "address"))
		if err != nil {
			return pigeonholeRefusal(err)
		}
		return map[string]interface{}{
			"success": true,
			"message": map[string]interface{}{
				"id": m.ID, "project_id": m.ProjectID, "sender": m.Sender,
				"recipient": m.Recipient, "subject": m.Subject, "body": m.Body,
				"reference": m.Reference, "reply_to": m.ReplyTo,
				"created_at": float64(m.CreatedAt), "read_at": m.ReadAt, "read_by": m.ReadBy,
				"acknowledged_at": m.AcknowledgedAt, "acknowledged_by": m.AcknowledgedBy,
			},
		}, nil

	case "conversation":
		p := pigeonhole.ConversationParams{
			MessageID: pigeonholeString(params, "message_id"),
			Address:   pigeonholeString(params, "address"),
			Cursor:    pigeonholeString(params, "cursor"),
		}
		if n, present, err := pigeonholeInt(params, "limit"); err != nil {
			return pigeonholeRefusal(err)
		} else if present {
			p.Limit = n
		}
		page, err := store.Conversation(p)
		if err != nil {
			return pigeonholeRefusal(err)
		}
		messages := make([]interface{}, 0, len(page.Messages))
		for _, e := range page.Messages {
			messages = append(messages, map[string]interface{}{
				"id": e.ID, "reply_to": e.ReplyTo, "depth": float64(e.Depth),
				"sender": e.Sender, "recipient": e.Recipient, "subject": e.Subject,
				"created_at": float64(e.CreatedAt), "read_at": e.ReadAt, "read_by": e.ReadBy,
				"acknowledged_at": e.AcknowledgedAt, "acknowledged_by": e.AcknowledgedBy,
			})
		}
		return map[string]interface{}{
			"success":       true,
			"project_id":    page.ProjectID,
			"address":       page.Address,
			"project_live":  page.ProjectLive,
			"root_id":       page.RootID,
			"focus_id":      page.FocusID,
			"focus_on_page": page.FocusOnPage,
			"messages":      messages,
			"count":         float64(page.Count),
			"next_cursor":   page.NextCursor,
			"truncated":     page.Truncated,
			"depth_limited": page.DepthLimited,
		}, nil

	default:
		return nil, fmt.Errorf("unknown action %q for mpm_pigeonhole. Valid actions include send, check, read, ack, reply, address, sent, history, show, conversation, peek", action)
	}
}

func pigeonholeCheckDoc(page *pigeonhole.CheckPage) map[string]interface{} {
	messages := make([]interface{}, 0, len(page.Messages))
	for _, e := range page.Messages {
		messages = append(messages, map[string]interface{}{
			"id":              e.ID,
			"sender":          e.Sender,
			"subject":         e.Subject,
			"created_at":      float64(e.CreatedAt),
			"reply_to":        e.ReplyTo,
			"read_at":         e.ReadAt,
			"read_by":         e.ReadBy,
			"acknowledged_at": e.AcknowledgedAt,
			"acknowledged_by": e.AcknowledgedBy,
		})
	}
	return map[string]interface{}{
		"success":     true,
		"project_id":  page.ProjectID,
		"address":     page.Address,
		"state":       page.State,
		"messages":    messages,
		"count":       float64(page.Count),
		"next_cursor": page.NextCursor,
		"truncated":   page.Truncated,
		"counts":      pigeonholeCountsDoc(page.Counts),
	}
}

func pigeonholeCountsDoc(c pigeonhole.MailboxCounts) map[string]interface{} {
	return map[string]interface{}{
		"total":                 float64(c.Total),
		"new_mail":              float64(c.NewMail),
		"outstanding":           float64(c.Outstanding),
		"unread":                float64(c.Unread),
		"unread_unacknowledged": float64(c.UnreadUnacknowledged),
		"read_unacknowledged":   float64(c.ReadUnacknowledged),
		"unread_acknowledged":   float64(c.UnreadAcknowledged),
		"read_acknowledged":     float64(c.ReadAcknowledged),
	}
}

func pigeonholeSendParams(params map[string]interface{}) (pigeonhole.SendParams, error) {
	ref, err := pigeonholeReference(params)
	if err != nil {
		return pigeonhole.SendParams{}, err
	}
	return pigeonhole.SendParams{
		ProjectID:      pigeonholeString(params, "project_id"),
		Sender:         pigeonholeString(params, "sender"),
		Recipient:      pigeonholeString(params, "recipient"),
		Subject:        pigeonholeString(params, "subject"),
		Body:           pigeonholeString(params, "body"),
		Reference:      ref,
		IdempotencyKey: pigeonholeString(params, "idempotency_key"),
	}, nil
}

func pigeonholeReference(params map[string]interface{}) (*string, error) {
	raw, present := params["reference"]
	if !present || raw == nil {
		return nil, nil
	}
	s, ok := raw.(string)
	if !ok {
		return nil, pigeonholeInvalidf("reference must be a string, got %T", raw)
	}
	if s == "" {
		return nil, pigeonholeInvalidf("reference must not be empty")
	}
	return &s, nil
}

func pigeonholeString(params map[string]interface{}, key string) string {
	s, _ := params[key].(string)
	return s
}

// pigeonholeInt parses a JSON-shaped number, distinguishing absent from
// malformed.
func pigeonholeInt(params map[string]interface{}, key string) (int, bool, error) {
	n, present, err := pigeonholeInt64(params, key)
	return int(n), present, err
}

// pigeonholeInt64 is the 64-bit form used for unix-second bounds.
func pigeonholeInt64(params map[string]interface{}, key string) (int64, bool, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return 0, false, nil
	}
	var f float64
	switch v := raw.(type) {
	case float64:
		f = v
	case int:
		f = float64(v)
	case int64:
		f = float64(v)
	default:
		return 0, true, pigeonholeInvalidf("%s must be an integer, got %T", key, raw)
	}
	n := int64(f)
	if float64(n) != f {
		return 0, true, pigeonholeInvalidf("%s must be an integer, got %v", key, f)
	}
	return n, true, nil
}

func pigeonholeInvalidf(format string, args ...interface{}) error {
	return &pigeonhole.Error{Code: pigeonhole.CodeInvalid, Detail: fmt.Sprintf(format, args...)}
}

// pigeonholeRefusal maps a typed refusal onto a machine-readable
// success:false document. Substrate errors stay Go errors and therefore
// reach the transport's existing failure envelope.
func pigeonholeRefusal(err error) (interface{}, error) {
	if code := pigeonhole.CodeOf(err); code != "" {
		return map[string]interface{}{
			"success": false,
			"reason":  string(code),
			"error":   err.Error(),
		}, nil
	}
	return nil, err
}

func pigeonholeDeref(s *string) interface{} {
	if s == nil {
		return nil
	}
	return *s
}
