// working_context.go — Omega's durable working-context continuity (issue #336).
//
// This is a narrow, fixed-scope Stage-2 reader/writer over the existing
// Stage-1 Project-Scoped Continuity tables (continuity_threads and
// continuity_checkpoints). It adds no table, column, migration or generic
// continuity API: one fixed Omega thread in the fixed institutional project
// carries a bounded compact operational context.
//
// The current checkpoint is named by continuity_threads.last_checkpoint_id.
// Replacement is an append-only checkpoint insert plus a revision-checked
// thread pointer update in one transaction; older checkpoints remain audit
// history and are never returned as current. Read is non-consuming and never
// creates a thread, checkpoint or project.
package internal

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// OmegaWorkingContextProjectID is the fixed institutional project.
	OmegaWorkingContextProjectID = "cpj-f2fe1ca0fc4475d6"
	// OmegaWorkingContextAgentID is the fixed trusted Omega identity.
	OmegaWorkingContextAgentID = "omega"
	// OmegaWorkingContextFocus is the fixed thread focus slug in the project.
	OmegaWorkingContextFocus = "omega-current-context"
	// OmegaWorkingContextTitle is the lazy thread title; 24 bytes (<=200).
	OmegaWorkingContextTitle = "Omega working context"

	// OmegaWorkingContextMaxContentBytes bounds the canonical JSON content of
	// a compact checkpoint. Oversize input is refused explicitly, never
	// silently truncated. The 500–1000 token range is a guideline; this is the
	// hard ceiling.
	OmegaWorkingContextMaxContentBytes        = 4096
	OmegaWorkingContextMaxObjectiveBytes      = 200
	OmegaWorkingContextMaxIdempotencyKeyBytes = 128
	OmegaWorkingContextMaxListItems           = 12
	OmegaWorkingContextMaxHypotheses          = 8
	OmegaWorkingContextMaxTextBytes           = 512
	OmegaWorkingContextMaxRefBytes            = 512
	OmegaWorkingContextMaxCommissions         = 8
	OmegaWorkingContextMaxSubjectBytes        = 200
	OmegaWorkingContextMaxBodyBytes           = 1024
	OmegaWorkingContextMaxReasonBytes         = 128
	OmegaWorkingContextMaxTargetBytes         = 64
	OmegaWorkingContextMaxStatusBytes         = 32
	OmegaWorkingContextMaxModelBytes          = 256
	OmegaWorkingContextMaxVariantBytes        = 64
)

var (
	workingContextStatusPattern    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	workingContextMessageIDPattern = regexp.MustCompile(`^msg-[0-9a-f]{16}$`)
	workingContextReceiptPattern   = regexp.MustCompile(`^req-[0-9a-f]{16}$`)
	workingContextRefPattern       = regexp.MustCompile(`^mpm://(memory|work|lesson|theory|blob|assignment|handoff|decision|evidence)/[A-Za-z0-9_-]{1,128}$`)
	// workingContextCorrespondenceRefPattern mirrors the gateway
	// correspondence reference allowlist exactly: pending send/reply
	// recovery envelopes must replay through omega_pigeonhole_send/reply,
	// which rejects decision/evidence pointers. Context-only references
	// (authority_references, evidence_references and non-pending commission
	// references) keep workingContextRefPattern above.
	workingContextCorrespondenceRefPattern = regexp.MustCompile(`^mpm://(memory|work|lesson|theory|blob|assignment|handoff)/[A-Za-z0-9_-]{1,128}$`)
	workingContextHTTPSRefPattern          = regexp.MustCompile(`^https://[^\s<>]+$`)
	workingContextModelPattern             = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/+=@~-]{0,255}$`)
	workingContextVariantPattern           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	// workingContextActivationTargetPattern mirrors the gateway activation
	// target grammar so a persisted pending_activation envelope can replay
	// through omega_activation_request.
	workingContextActivationTargetPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

// WorkingContextCommission is one typed active-commission/receipt pointer.
// Optional pending-recovery envelope fields (target, subject, body, reply_to,
// reason, reference, model, variant) let an interrupted send/activation be
// retried with the same exact idempotency envelope instead of fabricating a
// second operation.
type WorkingContextCommission struct {
	Status         string `json:"status"`
	MessageID      string `json:"message_id,omitempty"`
	Receipt        string `json:"receipt,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	Target         string `json:"target,omitempty"`
	ReplyTo        string `json:"reply_to,omitempty"`
	Subject        string `json:"subject,omitempty"`
	Body           string `json:"body,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Reference      string `json:"reference,omitempty"`
	Model          string `json:"model,omitempty"`
	Variant        string `json:"variant,omitempty"`
}

// WorkingContextContent is the bounded structured compact state.
type WorkingContextContent struct {
	Objective           string                     `json:"objective"`
	VerifiedBaseline    []string                   `json:"verified_baseline"`
	ActiveCommissions   []WorkingContextCommission `json:"active_commissions"`
	NextActions         []string                   `json:"next_actions"`
	AuthorityReferences []string                   `json:"authority_references"`
	Blockers            []string                   `json:"blockers"`
	EvidenceReferences  []string                   `json:"evidence_references"`
	Hypotheses          []string                   `json:"hypotheses"`
}

// WorkingContextWriter is the writer metadata recorded on a checkpoint row.
type WorkingContextWriter struct {
	MPMSessionID       string
	FrameworkSessionID string
	ActorKind          string
	FrameworkName      string
	ModelName          string
}

// WorkingContextError is a typed refusal for continuity read/replace.
type WorkingContextError struct {
	Code                string
	Detail              string
	CurrentRevision     int64
	CurrentCheckpointID string
	CurrentAgeSeconds   int64
	HasCurrent          bool
}

func (e *WorkingContextError) Error() string {
	if e == nil {
		return ""
	}
	if e.Detail != "" {
		return e.Code + ": " + e.Detail
	}
	return e.Code
}

func workingContextErr(code, detail string) *WorkingContextError {
	return &WorkingContextError{Code: code, Detail: detail}
}

// WorkingContextCheckpoint is the current checkpoint projection returned by read.
type WorkingContextCheckpoint struct {
	ID                  string                     `json:"id"`
	ThreadID            string                     `json:"thread_id"`
	ProjectID           string                     `json:"project_id"`
	RecordedRevision    int64                      `json:"recorded_revision"`
	Objective           string                     `json:"objective"`
	VerifiedBaseline    []string                   `json:"verified_baseline"`
	ActiveCommissions   []WorkingContextCommission `json:"active_commissions"`
	NextActions         []string                   `json:"next_actions"`
	AuthorityReferences []string                   `json:"authority_references"`
	Blockers            []string                   `json:"blockers"`
	EvidenceReferences  []string                   `json:"evidence_references"`
	Hypotheses          []string                   `json:"hypotheses"`
	Supersedes          string                     `json:"supersedes,omitempty"`
	CreatedAt           int64                      `json:"created_at"`
	AgeSeconds          int64                      `json:"age_seconds"`
	SizeBytes           int                        `json:"size_bytes"`
	Writer              WorkingContextWriter       `json:"writer"`
}

// WorkingContextReadResult is the non-consuming current-context read result.
type WorkingContextReadResult struct {
	ProjectID           string                    `json:"project_id"`
	AgentID             string                    `json:"agent_id"`
	ThreadID            string                    `json:"thread_id,omitempty"`
	Focus               string                    `json:"focus"`
	ThreadState         string                    `json:"thread_state,omitempty"`
	Exists              bool                      `json:"exists"`
	HasCheckpoint       bool                      `json:"has_checkpoint"`
	Revision            int64                     `json:"revision"`
	CurrentCheckpointID string                    `json:"current_checkpoint_id,omitempty"`
	Checkpoint          *WorkingContextCheckpoint `json:"checkpoint,omitempty"`
}

// WorkingContextReplaceParams is the bounded replacement input.
type WorkingContextReplaceParams struct {
	ProjectID        string
	AgentID          string
	ExpectedRevision int64
	IdempotencyKey   string
	Content          WorkingContextContent
	Writer           WorkingContextWriter
	Now              time.Time
}

// WorkingContextReplaceResult is the durable replacement receipt.
type WorkingContextReplaceResult struct {
	ProjectID           string `json:"project_id"`
	AgentID             string `json:"agent_id"`
	ThreadID            string `json:"thread_id"`
	Focus               string `json:"focus"`
	Duplicate           bool   `json:"duplicate"`
	CheckpointID        string `json:"checkpoint_id"`
	Revision            int64  `json:"revision"`
	CurrentRevision     int64  `json:"current_revision"`
	CurrentCheckpointID string `json:"current_checkpoint_id,omitempty"`
	CreatedAt           int64  `json:"created_at"`
	AgeSeconds          int64  `json:"age_seconds"`
	SizeBytes           int    `json:"size_bytes"`
}

// ValidateWorkingContextContent normalizes and validates bounded content.
func ValidateWorkingContextContent(c *WorkingContextContent) error {
	if c == nil {
		return workingContextErr("invalid_input", "content is required")
	}
	c.VerifiedBaseline = nonNilStrings(c.VerifiedBaseline)
	c.NextActions = nonNilStrings(c.NextActions)
	c.AuthorityReferences = nonNilStrings(c.AuthorityReferences)
	c.Blockers = nonNilStrings(c.Blockers)
	c.EvidenceReferences = nonNilStrings(c.EvidenceReferences)
	c.Hypotheses = nonNilStrings(c.Hypotheses)
	if c.ActiveCommissions == nil {
		c.ActiveCommissions = []WorkingContextCommission{}
	}
	if err := workingContextBoundedText("objective", c.Objective, OmegaWorkingContextMaxObjectiveBytes, true); err != nil {
		return err
	}
	if len(c.VerifiedBaseline) > OmegaWorkingContextMaxListItems {
		return workingContextErr("invalid_input", fmt.Sprintf("verified_baseline exceeds %d items", OmegaWorkingContextMaxListItems))
	}
	if len(c.NextActions) > OmegaWorkingContextMaxListItems {
		return workingContextErr("invalid_input", fmt.Sprintf("next_actions exceeds %d items", OmegaWorkingContextMaxListItems))
	}
	if len(c.Blockers) > OmegaWorkingContextMaxListItems {
		return workingContextErr("invalid_input", fmt.Sprintf("blockers exceeds %d items", OmegaWorkingContextMaxListItems))
	}
	if len(c.Hypotheses) > OmegaWorkingContextMaxHypotheses {
		return workingContextErr("invalid_input", fmt.Sprintf("hypotheses exceeds %d items", OmegaWorkingContextMaxHypotheses))
	}
	if len(c.AuthorityReferences) > OmegaWorkingContextMaxListItems {
		return workingContextErr("invalid_input", fmt.Sprintf("authority_references exceeds %d items", OmegaWorkingContextMaxListItems))
	}
	if len(c.EvidenceReferences) > OmegaWorkingContextMaxListItems+4 {
		return workingContextErr("invalid_input", "evidence_references exceeds 16 items")
	}
	if len(c.ActiveCommissions) > OmegaWorkingContextMaxCommissions {
		return workingContextErr("invalid_input", fmt.Sprintf("active_commissions exceeds %d items", OmegaWorkingContextMaxCommissions))
	}
	for i, s := range c.VerifiedBaseline {
		if err := workingContextBoundedText(fmt.Sprintf("verified_baseline[%d]", i), s, OmegaWorkingContextMaxTextBytes, true); err != nil {
			return err
		}
	}
	for i, s := range c.NextActions {
		if err := workingContextBoundedText(fmt.Sprintf("next_actions[%d]", i), s, OmegaWorkingContextMaxTextBytes, true); err != nil {
			return err
		}
	}
	for i, s := range c.Blockers {
		if err := workingContextBoundedText(fmt.Sprintf("blockers[%d]", i), s, OmegaWorkingContextMaxTextBytes, true); err != nil {
			return err
		}
	}
	for i, s := range c.Hypotheses {
		if err := workingContextBoundedText(fmt.Sprintf("hypotheses[%d]", i), s, OmegaWorkingContextMaxTextBytes, true); err != nil {
			return err
		}
	}
	for i, s := range c.AuthorityReferences {
		if err := workingContextBoundedRef(fmt.Sprintf("authority_references[%d]", i), s); err != nil {
			return err
		}
	}
	for i, s := range c.EvidenceReferences {
		if err := workingContextBoundedRef(fmt.Sprintf("evidence_references[%d]", i), s); err != nil {
			return err
		}
	}
	for i := range c.ActiveCommissions {
		if err := validateWorkingContextCommission(i, &c.ActiveCommissions[i]); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("working context: marshal content: %w", err)
	}
	if len(raw) > OmegaWorkingContextMaxContentBytes {
		return workingContextErr("oversize", fmt.Sprintf("compact context content is %d bytes; maximum is %d bytes (narrow the state; no truncation is performed)", len(raw), OmegaWorkingContextMaxContentBytes))
	}
	return nil
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func workingContextBoundedText(field, s string, max int, required bool) error {
	if !utf8.ValidString(s) {
		return workingContextErr("invalid_input", field+" must be valid UTF-8")
	}
	if required && strings.TrimSpace(s) == "" {
		return workingContextErr("invalid_input", field+" must not be empty")
	}
	if len([]byte(s)) > max {
		return workingContextErr("invalid_input", fmt.Sprintf("%s exceeds %d bytes", field, max))
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return workingContextErr("invalid_input", field+" contains control characters")
		}
	}
	return nil
}

func workingContextBoundedRef(field, s string) error {
	return workingContextBoundedRefWithPattern(field, s, workingContextRefPattern)
}

func workingContextCorrespondenceRef(field, s string) error {
	return workingContextBoundedRefWithPattern(field, s, workingContextCorrespondenceRefPattern)
}

func workingContextBoundedRefWithPattern(field, s string, typed *regexp.Regexp) error {
	if !utf8.ValidString(s) {
		return workingContextErr("invalid_input", field+" must be valid UTF-8")
	}
	if len([]byte(s)) > OmegaWorkingContextMaxRefBytes {
		return workingContextErr("invalid_input", fmt.Sprintf("%s exceeds %d bytes", field, OmegaWorkingContextMaxRefBytes))
	}
	if workingContextHasControl(s) {
		return workingContextErr("invalid_input", field+" contains control characters")
	}
	if !typed.MatchString(s) && !workingContextHTTPSRefPattern.MatchString(s) {
		return workingContextErr("invalid_input", field+" must be an allowlisted mpm:// pointer or https:// URL")
	}
	return nil
}

func workingContextHasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validateWorkingContextCommission(i int, c *WorkingContextCommission) error {
	prefix := fmt.Sprintf("active_commissions[%d]", i)
	if !workingContextStatusPattern.MatchString(c.Status) {
		return workingContextErr("invalid_input", prefix+".status must be a bounded lowercase status token")
	}
	if c.MessageID != "" && !workingContextMessageIDPattern.MatchString(c.MessageID) {
		return workingContextErr("invalid_input", prefix+".message_id must be msg-<16 hex>")
	}
	if c.Receipt != "" && !workingContextReceiptPattern.MatchString(c.Receipt) {
		return workingContextErr("invalid_input", prefix+".receipt must be req-<16 hex>")
	}
	if c.ReplyTo != "" && !workingContextMessageIDPattern.MatchString(c.ReplyTo) {
		return workingContextErr("invalid_input", prefix+".reply_to must be msg-<16 hex>")
	}
	if c.IdempotencyKey != "" {
		if err := workingContextBoundedText(prefix+".idempotency_key", c.IdempotencyKey, OmegaWorkingContextMaxIdempotencyKeyBytes, true); err != nil {
			return err
		}
	}
	if strings.HasPrefix(c.Status, "pending_") && c.IdempotencyKey == "" {
		return workingContextErr("invalid_input", prefix+".idempotency_key is required for pending_* recovery entries")
	}
	if c.Target != "" {
		if err := workingContextBoundedText(prefix+".target", c.Target, OmegaWorkingContextMaxTargetBytes, true); err != nil {
			return err
		}
	}
	if c.Subject != "" {
		if err := workingContextBoundedText(prefix+".subject", c.Subject, OmegaWorkingContextMaxSubjectBytes, true); err != nil {
			return err
		}
	}
	if c.Body != "" {
		if err := workingContextBoundedText(prefix+".body", c.Body, OmegaWorkingContextMaxBodyBytes, true); err != nil {
			return err
		}
	}
	if c.Reason != "" {
		if err := workingContextBoundedText(prefix+".reason", c.Reason, OmegaWorkingContextMaxReasonBytes, true); err != nil {
			return err
		}
	}
	if c.Reference != "" {
		if err := workingContextBoundedRef(prefix+".reference", c.Reference); err != nil {
			return err
		}
	}
	if c.Model != "" && (!workingContextModelPattern.MatchString(c.Model) || strings.Contains(c.Model, "#")) {
		return workingContextErr("invalid_input", prefix+".model must be a bounded provider/model without a variant suffix")
	}
	if i := strings.Index(c.Model, "/"); c.Model != "" && (i <= 0 || i >= len(c.Model)-1) {
		return workingContextErr("invalid_input", prefix+".model must be a provider/model reference")
	}
	if c.Variant != "" && !workingContextVariantPattern.MatchString(c.Variant) {
		return workingContextErr("invalid_input", prefix+".variant must be a bounded variant token")
	}
	if (c.Model == "") != (c.Variant == "") {
		return workingContextErr("invalid_input", prefix+".model and "+prefix+".variant must be supplied together")
	}
	// Pending recovery intents must be replayable exactly as stored: each
	// status needs its operation's minimal sufficient envelope and may not
	// carry fields belonging to a different operation.
	rejectPendingField := func(name, value string, allowed bool) error {
		if !allowed && value != "" {
			return workingContextErr("invalid_input", prefix+"."+name+" is not valid for "+c.Status+" recovery entries")
		}
		return nil
	}
	switch c.Status {
	case "pending_send":
		if strings.TrimSpace(c.Target) == "" {
			return workingContextErr("invalid_input", prefix+".target is required for pending_send recovery entries")
		}
		if strings.TrimSpace(c.Subject) == "" {
			return workingContextErr("invalid_input", prefix+".subject is required for pending_send recovery entries")
		}
		if strings.TrimSpace(c.Body) == "" && c.Reference == "" {
			return workingContextErr("invalid_input", prefix+" requires a body or reference for pending_send recovery entries")
		}
		if c.Reference != "" {
			if err := workingContextCorrespondenceRef(prefix+".reference", c.Reference); err != nil {
				return err
			}
		}
		for _, f := range []struct {
			name  string
			value string
		}{
			{"reply_to", c.ReplyTo}, {"message_id", c.MessageID}, {"receipt", c.Receipt},
			{"reason", c.Reason}, {"model", c.Model}, {"variant", c.Variant},
		} {
			if err := rejectPendingField(f.name, f.value, false); err != nil {
				return err
			}
		}
	case "pending_reply":
		if c.ReplyTo == "" {
			return workingContextErr("invalid_input", prefix+".reply_to is required for pending_reply recovery entries")
		}
		if strings.TrimSpace(c.Body) == "" && c.Reference == "" {
			return workingContextErr("invalid_input", prefix+" requires a body or reference for pending_reply recovery entries")
		}
		if c.Reference != "" {
			if err := workingContextCorrespondenceRef(prefix+".reference", c.Reference); err != nil {
				return err
			}
		}
		for _, f := range []struct {
			name  string
			value string
		}{
			{"target", c.Target}, {"message_id", c.MessageID}, {"receipt", c.Receipt},
			{"reason", c.Reason}, {"model", c.Model}, {"variant", c.Variant},
		} {
			if err := rejectPendingField(f.name, f.value, false); err != nil {
				return err
			}
		}
	case "pending_activation":
		if strings.TrimSpace(c.Target) == "" {
			return workingContextErr("invalid_input", prefix+".target is required for pending_activation recovery entries")
		}
		if !workingContextActivationTargetPattern.MatchString(c.Target) {
			return workingContextErr("invalid_input", prefix+".target must be a bounded registered agent label")
		}
		if strings.EqualFold(c.Target, "omega") {
			return workingContextErr("invalid_input", prefix+".target omega is reserved and cannot be activated")
		}
		if c.MessageID == "" {
			return workingContextErr("invalid_input", prefix+".message_id is required for pending_activation recovery entries")
		}
		if strings.TrimSpace(c.Reason) == "" {
			return workingContextErr("invalid_input", prefix+".reason is required for pending_activation recovery entries")
		}
		for _, f := range []struct {
			name  string
			value string
		}{
			{"reply_to", c.ReplyTo}, {"receipt", c.Receipt}, {"subject", c.Subject},
			{"body", c.Body}, {"reference", c.Reference},
		} {
			if err := rejectPendingField(f.name, f.value, false); err != nil {
				return err
			}
		}
	default:
		if strings.HasPrefix(c.Status, "pending_") && c.IdempotencyKey == "" {
			return workingContextErr("invalid_input", prefix+".idempotency_key is required for pending_* recovery entries")
		}
	}
	if c.MessageID == "" && c.Receipt == "" && c.IdempotencyKey == "" {
		return workingContextErr("invalid_input", prefix+" requires message_id, receipt or idempotency_key")
	}
	return nil
}

// workingContextStateEntry is the typed encoding of operational state entries
// stored in continuity_checkpoints.state (JSON array).
type workingContextStateEntry struct {
	Kind       string                    `json:"kind"`
	Commission *WorkingContextCommission `json:"commission,omitempty"`
	Reference  string                    `json:"reference,omitempty"`
	Text       string                    `json:"text,omitempty"`
}

func workingContextThreadID(projectID, focus string) string {
	sum := sha256.Sum256([]byte(projectID + "\x00" + focus))
	return "ct-" + hex.EncodeToString(sum[:8])
}

func workingContextCheckpointID(threadID, idempotencyKey string) string {
	sum := sha256.Sum256([]byte(threadID + "\x00" + idempotencyKey))
	return "ck-" + hex.EncodeToString(sum[:8])
}

func workingContextEncodeContent(c WorkingContextContent) (headline, facts, hypotheses, state, nextActions string, err error) {
	headline = c.Objective
	f, err := json.Marshal(c.VerifiedBaseline)
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("working context: marshal facts: %w", err)
	}
	h, err := json.Marshal(c.Hypotheses)
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("working context: marshal hypotheses: %w", err)
	}
	entries := make([]workingContextStateEntry, 0, len(c.ActiveCommissions)+len(c.AuthorityReferences)+len(c.Blockers)+len(c.EvidenceReferences))
	for i := range c.ActiveCommissions {
		cc := c.ActiveCommissions[i]
		entries = append(entries, workingContextStateEntry{Kind: "active_commission", Commission: &cc})
	}
	for _, ref := range c.AuthorityReferences {
		entries = append(entries, workingContextStateEntry{Kind: "authority_reference", Reference: ref})
	}
	for _, b := range c.Blockers {
		entries = append(entries, workingContextStateEntry{Kind: "blocker", Text: b})
	}
	for _, ref := range c.EvidenceReferences {
		entries = append(entries, workingContextStateEntry{Kind: "evidence_reference", Reference: ref})
	}
	st, err := json.Marshal(entries)
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("working context: marshal state: %w", err)
	}
	na, err := json.Marshal(c.NextActions)
	if err != nil {
		return "", "", "", "", "", fmt.Errorf("working context: marshal next_actions: %w", err)
	}
	return headline, string(f), string(h), string(st), string(na), nil
}

func workingContextDecodeContent(headline, factsJSON, hypothesesJSON, stateJSON, nextActionsJSON string) (WorkingContextContent, error) {
	c := WorkingContextContent{Objective: headline}
	if err := json.Unmarshal([]byte(factsJSON), &c.VerifiedBaseline); err != nil {
		return c, workingContextErr("invalid_checkpoint", "stored facts are not a string array")
	}
	if err := json.Unmarshal([]byte(hypothesesJSON), &c.Hypotheses); err != nil {
		return c, workingContextErr("invalid_checkpoint", "stored hypotheses are not a string array")
	}
	if err := json.Unmarshal([]byte(nextActionsJSON), &c.NextActions); err != nil {
		return c, workingContextErr("invalid_checkpoint", "stored next_actions are not a string array")
	}
	var entries []workingContextStateEntry
	if err := json.Unmarshal([]byte(stateJSON), &entries); err != nil {
		return c, workingContextErr("invalid_checkpoint", "stored state is not a typed entry array")
	}
	c.ActiveCommissions = []WorkingContextCommission{}
	c.AuthorityReferences = []string{}
	c.Blockers = []string{}
	c.EvidenceReferences = []string{}
	for _, e := range entries {
		switch e.Kind {
		case "active_commission":
			if e.Commission == nil || e.Reference != "" || e.Text != "" {
				return c, workingContextErr("invalid_checkpoint", "malformed active_commission state entry")
			}
			c.ActiveCommissions = append(c.ActiveCommissions, *e.Commission)
		case "authority_reference":
			if e.Reference == "" || e.Commission != nil || e.Text != "" {
				return c, workingContextErr("invalid_checkpoint", "malformed authority_reference state entry")
			}
			c.AuthorityReferences = append(c.AuthorityReferences, e.Reference)
		case "blocker":
			if e.Text == "" || e.Commission != nil || e.Reference != "" {
				return c, workingContextErr("invalid_checkpoint", "malformed blocker state entry")
			}
			c.Blockers = append(c.Blockers, e.Text)
		case "evidence_reference":
			if e.Reference == "" || e.Commission != nil || e.Text != "" {
				return c, workingContextErr("invalid_checkpoint", "malformed evidence_reference state entry")
			}
			c.EvidenceReferences = append(c.EvidenceReferences, e.Reference)
		default:
			return c, workingContextErr("invalid_checkpoint", "unknown stored state entry kind")
		}
	}
	if err := ValidateWorkingContextContent(&c); err != nil {
		var we *WorkingContextError
		if errors.As(err, &we) {
			return c, workingContextErr("invalid_checkpoint", we.Detail)
		}
		return c, err
	}
	return c, nil
}

func workingContextContentEqual(a, b WorkingContextContent) bool {
	// Both sides are normalized by ValidateWorkingContextContent before this
	// comparison. Canonical JSON equality avoids slice-nil footguns.
	aj, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bj, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(aj) == string(bj)
}

type workingContextThreadRow struct {
	ID               string
	State            string
	Revision         int64
	LastCheckpointID sql.NullString
	CreatedAt        int64
	UpdatedAt        int64
}

type workingContextCheckpointRow struct {
	ID                 string
	ThreadID           string
	ProjectID          string
	Revision           int64
	Headline           sql.NullString
	Facts              string
	Hypotheses         string
	State              string
	NextActions        string
	Supersedes         sql.NullString
	CreatedAt          int64
	MPMSessionID       sql.NullString
	FrameworkSessionID sql.NullString
	ActorKind          sql.NullString
	FrameworkName      sql.NullString
	ModelName          sql.NullString
}

func scanWorkingContextCheckpoint(row interface{ Scan(...interface{}) error }) (*workingContextCheckpointRow, error) {
	var c workingContextCheckpointRow
	err := row.Scan(&c.ID, &c.ThreadID, &c.ProjectID, &c.Revision, &c.Headline,
		&c.Facts, &c.Hypotheses, &c.State, &c.NextActions, &c.Supersedes, &c.CreatedAt,
		&c.MPMSessionID, &c.FrameworkSessionID, &c.ActorKind, &c.FrameworkName, &c.ModelName)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

const workingContextCheckpointColumns = `id, thread_id, project_id, revision, headline, facts, hypotheses, state, next_actions, supersedes, created_at, mpm_session_id, framework_session_id, actor_kind, framework_name, model_name`

type workingContextQuerier interface {
	QueryRowTracked(query string, args ...interface{}) *sql.Row
}

func workingContextProjectLive(q workingContextQuerier, projectID string) (bool, error) {
	var deleted sql.NullInt64
	err := q.QueryRowTracked(`SELECT deleted_at FROM projects WHERE id = ?`, projectID).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, workingContextErr("project_not_found", "fixed project does not exist")
	}
	if err != nil {
		return false, fmt.Errorf("working context: read project: %w", err)
	}
	if deleted.Valid {
		return false, workingContextErr("project_withdrawn", "fixed project is withdrawn")
	}
	return true, nil
}

func workingContextThreadByFocus(q workingContextQuerier, projectID, focus string) (*workingContextThreadRow, error) {
	var t workingContextThreadRow
	err := q.QueryRowTracked(
		`SELECT id, state, revision, last_checkpoint_id, created_at, updated_at
		   FROM continuity_threads
		  WHERE project_id = ? AND focus = ? AND deleted_at IS NULL AND state != 'superseded'`,
		projectID, focus,
	).Scan(&t.ID, &t.State, &t.Revision, &t.LastCheckpointID, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("working context: read thread: %w", err)
	}
	return &t, nil
}

func workingContextCurrentCheckpoint(q workingContextQuerier, thread *workingContextThreadRow) (*workingContextCheckpointRow, error) {
	if thread == nil || !thread.LastCheckpointID.Valid || thread.LastCheckpointID.String == "" {
		return nil, nil
	}
	c, err := scanWorkingContextCheckpoint(q.QueryRowTracked(
		`SELECT `+workingContextCheckpointColumns+`
		   FROM continuity_checkpoints
		  WHERE id = ? AND thread_id = ? AND project_id = ?`,
		thread.LastCheckpointID.String, thread.ID, OmegaWorkingContextProjectID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, workingContextErr("invalid_checkpoint", "thread resume pointer names no checkpoint of this thread")
	}
	if err != nil {
		return nil, fmt.Errorf("working context: read current checkpoint: %w", err)
	}
	return c, nil
}

func workingContextAge(nowUnix, createdAt int64) int64 {
	if nowUnix < createdAt {
		return 0
	}
	return nowUnix - createdAt
}

func workingContextRowToCheckpoint(c *workingContextCheckpointRow, nowUnix int64) (*WorkingContextCheckpoint, error) {
	content, err := workingContextDecodeContent(
		nullStringValue(c.Headline), c.Facts, c.Hypotheses, c.State, c.NextActions,
	)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return nil, fmt.Errorf("working context: measure checkpoint: %w", err)
	}
	return &WorkingContextCheckpoint{
		ID: c.ID, ThreadID: c.ThreadID, ProjectID: c.ProjectID,
		RecordedRevision:    c.Revision,
		Objective:           content.Objective,
		VerifiedBaseline:    content.VerifiedBaseline,
		ActiveCommissions:   content.ActiveCommissions,
		NextActions:         content.NextActions,
		AuthorityReferences: content.AuthorityReferences,
		Blockers:            content.Blockers,
		EvidenceReferences:  content.EvidenceReferences,
		Hypotheses:          content.Hypotheses,
		Supersedes:          nullStringValue(c.Supersedes),
		CreatedAt:           c.CreatedAt,
		AgeSeconds:          workingContextAge(nowUnix, c.CreatedAt),
		SizeBytes:           len(raw),
		Writer: WorkingContextWriter{
			MPMSessionID:       nullStringValue(c.MPMSessionID),
			FrameworkSessionID: nullStringValue(c.FrameworkSessionID),
			ActorKind:          nullStringValue(c.ActorKind),
			FrameworkName:      nullStringValue(c.FrameworkName),
			ModelName:          nullStringValue(c.ModelName),
		},
	}, nil
}

func nullStringValue(ns sql.NullString) string {
	if ns.Valid {
		return ns.String
	}
	return ""
}

func workingContextNullString(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

// ReadOmegaWorkingContext returns only the current checkpoint of the fixed
// Omega thread. It is non-consuming and performs no write of any kind.
func ReadOmegaWorkingContext(dm CoreDB, now time.Time) (*WorkingContextReadResult, error) {
	if dm == nil {
		return nil, workingContextErr("unavailable", "database unavailable")
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowUnix := now.Unix()
	if _, err := workingContextProjectLive(dm, OmegaWorkingContextProjectID); err != nil {
		return nil, err
	}
	thread, err := workingContextThreadByFocus(dm, OmegaWorkingContextProjectID, OmegaWorkingContextFocus)
	if err != nil {
		return nil, err
	}
	out := &WorkingContextReadResult{
		ProjectID: OmegaWorkingContextProjectID,
		AgentID:   OmegaWorkingContextAgentID,
		Focus:     OmegaWorkingContextFocus,
	}
	if thread == nil {
		return out, nil
	}
	out.Exists = true
	out.ThreadID = thread.ID
	out.ThreadState = thread.State
	out.Revision = thread.Revision
	if thread.LastCheckpointID.Valid {
		out.CurrentCheckpointID = thread.LastCheckpointID.String
	}
	row, err := workingContextCurrentCheckpoint(dm, thread)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return out, nil
	}
	cp, err := workingContextRowToCheckpoint(row, nowUnix)
	if err != nil {
		return nil, err
	}
	out.HasCheckpoint = true
	out.Checkpoint = cp
	return out, nil
}

// ReplaceOmegaWorkingContext atomically appends a new checkpoint and advances
// the fixed thread's resume pointer under an expected-revision CAS. A retry
// with the same idempotency key and exact content returns the original
// durable receipt; conflicting key reuse and stale revisions are typed
// refusals and write nothing.
func ReplaceOmegaWorkingContext(dm CoreDB, p WorkingContextReplaceParams) (*WorkingContextReplaceResult, error) {
	if dm == nil {
		return nil, workingContextErr("unavailable", "database unavailable")
	}
	if p.ProjectID != OmegaWorkingContextProjectID || p.AgentID != OmegaWorkingContextAgentID {
		return nil, workingContextErr("invalid_input", "only the fixed Omega project/identity may use working-context replace")
	}
	if p.ExpectedRevision < 0 {
		return nil, workingContextErr("invalid_input", "expected_revision must be >= 0")
	}
	if err := workingContextBoundedText("idempotency_key", p.IdempotencyKey, OmegaWorkingContextMaxIdempotencyKeyBytes, true); err != nil {
		return nil, err
	}
	if err := ValidateWorkingContextContent(&p.Content); err != nil {
		return nil, err
	}
	now := p.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowUnix := now.Unix()
	contentJSON, err := json.Marshal(p.Content)
	if err != nil {
		return nil, fmt.Errorf("working context: marshal content: %w", err)
	}
	contentBytes := len(contentJSON)

	var result *WorkingContextReplaceResult
	err = dm.WithTx(func(node DBNode) error {
		if _, err := workingContextProjectLive(node, OmegaWorkingContextProjectID); err != nil {
			return err
		}
		thread, err := workingContextThreadByFocus(node, OmegaWorkingContextProjectID, OmegaWorkingContextFocus)
		if err != nil {
			return err
		}
		if thread == nil {
			if p.ExpectedRevision != 0 {
				return &WorkingContextError{
					Code: "revision_conflict", Detail: "expected_revision does not match the current thread revision",
					CurrentRevision: 0, CurrentCheckpointID: "", CurrentAgeSeconds: 0, HasCurrent: false,
				}
			}
			id := workingContextThreadID(OmegaWorkingContextProjectID, OmegaWorkingContextFocus)
			if _, err := node.ExecTracked(
				`INSERT INTO continuity_threads (id, project_id, title, focus, state, revision, created_at, updated_at)
				 VALUES (?, ?, ?, ?, 'active', 0, ?, ?)`,
				5, id, OmegaWorkingContextProjectID, OmegaWorkingContextTitle, OmegaWorkingContextFocus, nowUnix, nowUnix,
			); err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "unique") {
					return &WorkingContextError{
						Code: "revision_conflict", Detail: "concurrent thread initialisation; retry from a fresh read",
						CurrentRevision: 0, HasCurrent: false,
					}
				}
				return fmt.Errorf("working context: create fixed thread: %w", err)
			}
			thread = &workingContextThreadRow{ID: id, State: "active", Revision: 0, CreatedAt: nowUnix, UpdatedAt: nowUnix}
		}
		if thread.State != "active" {
			return workingContextErr("thread_inactive", "fixed working-context thread is not active")
		}

		// Current checkpoint metadata for conflict details / idempotency replay.
		current, err := workingContextCurrentCheckpoint(node, thread)
		if err != nil {
			return err
		}
		currentID := ""
		currentAge := int64(0)
		if current != nil {
			currentID = current.ID
			currentAge = workingContextAge(nowUnix, current.CreatedAt)
		}

		checkpointID := workingContextCheckpointID(thread.ID, p.IdempotencyKey)
		existing, err := scanWorkingContextCheckpoint(node.QueryRowTracked(
			`SELECT `+workingContextCheckpointColumns+`
			   FROM continuity_checkpoints
			  WHERE id = ? AND thread_id = ? AND project_id = ?`,
			checkpointID, thread.ID, OmegaWorkingContextProjectID,
		))
		if err == nil {
			content, decodeErr := workingContextDecodeContent(
				nullStringValue(existing.Headline), existing.Facts, existing.Hypotheses, existing.State, existing.NextActions,
			)
			if decodeErr != nil {
				return decodeErr
			}
			if existing.Revision != p.ExpectedRevision || !workingContextContentEqual(content, p.Content) {
				return &WorkingContextError{
					Code: "idempotency_conflict", Detail: "idempotency key was already used with a different revision/content",
					CurrentRevision: thread.Revision, CurrentCheckpointID: currentID, CurrentAgeSeconds: currentAge, HasCurrent: current != nil,
				}
			}
			result = &WorkingContextReplaceResult{
				ProjectID:           OmegaWorkingContextProjectID,
				AgentID:             OmegaWorkingContextAgentID,
				ThreadID:            thread.ID,
				Focus:               OmegaWorkingContextFocus,
				Duplicate:           true,
				CheckpointID:        existing.ID,
				Revision:            existing.Revision + 1,
				CurrentRevision:     thread.Revision,
				CurrentCheckpointID: currentID,
				CreatedAt:           existing.CreatedAt,
				AgeSeconds:          workingContextAge(nowUnix, existing.CreatedAt),
				SizeBytes:           contentBytes,
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("working context: check idempotency checkpoint: %w", err)
		}

		if thread.Revision != p.ExpectedRevision {
			return &WorkingContextError{
				Code: "revision_conflict", Detail: "expected_revision does not match the current thread revision",
				CurrentRevision: thread.Revision, CurrentCheckpointID: currentID, CurrentAgeSeconds: currentAge, HasCurrent: current != nil,
			}
		}

		headline, facts, hypotheses, state, nextActions, err := workingContextEncodeContent(p.Content)
		if err != nil {
			return err
		}
		var supersedes interface{}
		if thread.LastCheckpointID.Valid && thread.LastCheckpointID.String != "" {
			supersedes = thread.LastCheckpointID.String
		}
		if _, err := node.ExecTracked(
			`INSERT INTO continuity_checkpoints
			 (id, thread_id, project_id, revision, headline, facts, hypotheses, state, next_actions, supersedes, created_at,
			  mpm_session_id, framework_session_id, actor_kind, framework_name, model_name)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			5, checkpointID, thread.ID, OmegaWorkingContextProjectID, p.ExpectedRevision,
			headline, facts, hypotheses, state, nextActions, supersedes, nowUnix,
			workingContextNullString(p.Writer.MPMSessionID), workingContextNullString(p.Writer.FrameworkSessionID),
			workingContextNullString(p.Writer.ActorKind), workingContextNullString(p.Writer.FrameworkName), workingContextNullString(p.Writer.ModelName),
		); err != nil {
			return fmt.Errorf("working context: insert checkpoint: %w", err)
		}
		res, err := node.ExecTracked(
			`UPDATE continuity_threads
			    SET revision = revision + 1, last_checkpoint_id = ?, updated_at = ?
			  WHERE id = ? AND project_id = ? AND revision = ? AND state = 'active' AND deleted_at IS NULL`,
			5, checkpointID, nowUnix, thread.ID, OmegaWorkingContextProjectID, p.ExpectedRevision,
		)
		if err != nil {
			return fmt.Errorf("working context: advance thread pointer: %w", err)
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("working context: advance thread rows: %w", err)
		}
		if rows != 1 {
			return &WorkingContextError{
				Code: "revision_conflict", Detail: "thread revision changed concurrently",
				CurrentRevision: thread.Revision, CurrentCheckpointID: currentID, CurrentAgeSeconds: currentAge, HasCurrent: current != nil,
			}
		}
		// Write-path read-back: verify both the checkpoint and the thread
		// pointer before commit; any mismatch rolls the transaction back.
		readback, err := scanWorkingContextCheckpoint(node.QueryRowTracked(
			`SELECT `+workingContextCheckpointColumns+`
			   FROM continuity_checkpoints
			  WHERE id = ? AND thread_id = ? AND project_id = ?`,
			checkpointID, thread.ID, OmegaWorkingContextProjectID,
		))
		if err != nil {
			return fmt.Errorf("working context: read-back checkpoint: %w", err)
		}
		if readback.Revision != p.ExpectedRevision || readback.CreatedAt != nowUnix || nullStringValue(readback.Headline) != p.Content.Objective {
			return fmt.Errorf("working context: read-back checkpoint mismatch")
		}
		var lastID string
		var revision int64
		if err := node.QueryRowTracked(
			`SELECT COALESCE(last_checkpoint_id, ''), revision FROM continuity_threads WHERE id = ? AND project_id = ?`,
			thread.ID, OmegaWorkingContextProjectID,
		).Scan(&lastID, &revision); err != nil {
			return fmt.Errorf("working context: read-back thread: %w", err)
		}
		if lastID != checkpointID || revision != p.ExpectedRevision+1 {
			return fmt.Errorf("working context: read-back thread pointer mismatch")
		}
		result = &WorkingContextReplaceResult{
			ProjectID:           OmegaWorkingContextProjectID,
			AgentID:             OmegaWorkingContextAgentID,
			ThreadID:            thread.ID,
			Focus:               OmegaWorkingContextFocus,
			Duplicate:           false,
			CheckpointID:        checkpointID,
			Revision:            revision,
			CurrentRevision:     revision,
			CurrentCheckpointID: checkpointID,
			CreatedAt:           nowUnix,
			AgeSeconds:          0,
			SizeBytes:           contentBytes,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("working context: replacement completed without result")
	}
	return result, nil
}
