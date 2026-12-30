// Package policy is the gateway capability boundary.
//
// Exactly the approved read operations exist. Validation is strict: unknown
// tools, unknown fields, wrong types, and out-of-range values are refused
// before anything reaches the backend. Translation maps each gateway
// operation to one explicit (tool, action, params) backend call.
package policy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

// BackendCall is one explicit backend invocation.
type BackendCall struct {
	Tool   string
	Action string
	Params map[string]interface{}
}

// Op describes a public gateway operation and its strict input schema.
type Op struct {
	Name          string
	Description   string
	BackendTool   string
	BackendAction string
	Props         map[string]interface{}
	Required      []string
}

func strProp(desc string) map[string]interface{} {
	return map[string]interface{}{"type": "string", "description": desc}
}

func intProp(desc string, min, max int) map[string]interface{} {
	return map[string]interface{}{"type": "integer", "description": desc, "minimum": min, "maximum": max}
}

func enumProp(desc string, values ...string) map[string]interface{} {
	return map[string]interface{}{"type": "string", "description": desc, "enum": values}
}

func boolProp(desc string) map[string]interface{} {
	return map[string]interface{}{"type": "boolean", "description": desc}
}

func strOrNumberProp(desc string) map[string]interface{} {
	return map[string]interface{}{
		"description": desc,
		"oneOf": []map[string]interface{}{
			{"type": "string"},
			{"type": "number"},
		},
	}
}

func rejectLogsOverrides(args map[string]interface{}) error {
	for _, k := range []string{
		"project_id", "project", "agent_id", "agent", "sender", "owner", "identity",
		"address", "path", "file", "filepath", "unit", "units", "journal", "journalctl",
		"backend", "backend_tool", "backend_action", "tool", "action", "workspace",
		"command", "max_bytes", "max_results", "timeout", "follow",
	} {
		if _, present := args[k]; present {
			return fmt.Errorf("%s is fixed by trusted configuration and cannot be supplied", k)
		}
	}
	return nil
}

func validateLogsTime(raw interface{}) (int64, error) {
	if raw == nil {
		return 0, nil
	}
	switch v := raw.(type) {
	case float64:
		if v != float64(int64(v)) || v <= 0 {
			return 0, fmt.Errorf("timestamp must be a positive integer epoch or RFC3339 string")
		}
		return int64(v), nil
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0, nil
		}
		if allDigits(s) {
			var n int64
			for _, c := range s {
				n = n*10 + int64(c-'0')
				if n > 1<<62 {
					return 0, fmt.Errorf("timestamp out of range")
				}
			}
			if n <= 0 {
				return 0, fmt.Errorf("timestamp must be positive")
			}
			return n, nil
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.Unix(), nil
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Unix(), nil
		}
		return 0, fmt.Errorf("timestamp must be positive epoch seconds or RFC3339")
	default:
		return 0, fmt.Errorf("timestamp must be epoch seconds or RFC3339")
	}
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func queryProps() map[string]interface{} {
	return map[string]interface{}{
		"query": strProp("Bounded free-text query (1..N chars)."),
		"limit": intProp("Maximum results (1..25).", 1, 25),
	}
}

func stringArrayProp(desc string) map[string]interface{} {
	return map[string]interface{}{
		"type":        "array",
		"items":       map[string]interface{}{"type": "string"},
		"description": desc,
	}
}

func workingContextCommissionsProp() map[string]interface{} {
	return map[string]interface{}{
		"type": "array",
		"items": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"status":          strProp("Bounded lowercase status token (pending_send, sent, pending_reply, pending_activation, queued, running, complete, ...)."),
				"message_id":      strProp("msg-<16 hex> commission/result or source message id (required for pending_activation)."),
				"receipt":         strProp("req-<16 hex> activation receipt."),
				"idempotency_key": strProp("Stable retry key (required for pending_send, pending_reply and pending_activation recovery entries)."),
				"target":          strProp("Bounded recipient/target address (required for pending_send and pending_activation)."),
				"reply_to":        strProp("msg-<16 hex> original message (required for pending_reply)."),
				"subject":         strProp("Pending-send subject (<=200 bytes; required for pending_send)."),
				"body":            strProp("Compact message body (<=1024 bytes; a body or reference is required for pending_send and pending_reply)."),
				"reason":          strProp("Activation reason (<=128 bytes; required for pending_activation)."),
				"reference":       strProp("Allowlisted mpm:// pointer or https:// URL (pending_send/pending_reply require the correspondence-replayable mpm:// kinds memory/work/lesson/theory/blob/assignment/handoff or https://)."),
				"model":           strProp("Pending-activation approved provider/model (pair with variant)."),
				"variant":         strProp("Pending-activation approved native variant (pair with model)."),
			},
			"required":             []string{"status"},
			"additionalProperties": false,
		},
		"description": "Typed active commission/receipt pointers and pending recovery intents (<=8 items). Each entry needs message_id, receipt or idempotency_key; pending_send requires target+subject+body-or-reference (correspondence-replayable reference), pending_reply requires reply_to+body-or-reference (correspondence-replayable reference), pending_activation requires target+message_id+reason with the activation target grammar excluding reserved omega and pairs model with variant.",
	}
}

var (
	idPattern                   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	recordIDPattern             = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	messageIDPattern            = regexp.MustCompile(`^msg-[0-9a-f]{16}$`)
	typedRefPattern             = regexp.MustCompile(`^mpm://(memory|work|lesson|theory|blob|assignment|handoff)/[A-Za-z0-9_-]{1,128}$`)
	httpsRefPattern             = regexp.MustCompile(`^https://[^\s<>]+$`)
	activationProjectPattern    = regexp.MustCompile(`^cpj-[0-9a-f]{16}$`)
	activationRequestPattern    = regexp.MustCompile(`^req-[0-9a-f]{16}$`)
	activationTargetPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	activationModelPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/+=@~-]{0,255}$`)
	activationVariantPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	remoteBashLabelPattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	compactionWakeIDPattern     = regexp.MustCompile(`^wk-[0-9a-f]{32}$`)
	logsSessionPattern          = regexp.MustCompile(`^[A-Za-z0-9_.:@-]{1,128}$`)
	workingContextRefPattern    = regexp.MustCompile(`^mpm://(memory|work|lesson|theory|blob|assignment|handoff|decision|evidence)/[A-Za-z0-9_-]{1,128}$`)
	workingContextStatusPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

const maxRemoteBashCommandBytes = 4096

const (
	maxWorkingContextContentBytes   = 4096
	maxWorkingContextObjectiveBytes = 200
	maxWorkingContextListItems      = 12
	maxWorkingContextHypotheses     = 8
	maxWorkingContextTextBytes      = 512
	maxWorkingContextRefBytes       = 512
	maxWorkingContextCommissions    = 8
	maxWorkingContextSubjectBytes   = 200
	maxWorkingContextBodyBytes      = 1024
	maxWorkingContextReasonBytes    = 128
	maxWorkingContextTargetBytes    = 64
	maxWorkingContextModelBytes     = 256
	maxWorkingContextVariantBytes   = 64
	maxWorkingContextSafeInteger    = int64(9007199254740991)
	maxCompactionWakeBatches        = 8
	defaultCompactionWakeBatches    = 5
	maxLogsLimit                    = 25
	defaultLogsLimit                = 25
	maxLogsCursorBytes              = 512
)

const (
	maxSubjectBytes   = 200
	maxBodyBytes      = 16384 // stricter than the backend's 65536 ceiling
	maxReferenceBytes = 2048
	maxKeyBytes       = 128
	maxCursorBytes    = 128
)

// Ops is the complete approved B1 surface. No writes, no passthrough, no
// correspondence or skill-authoring mutation is present.
var Ops = []Op{
	{Name: "mpm_search_memories", Description: "Search pilot or authorised institutional memories (summary).", BackendTool: "mpm_memory", BackendAction: "query", Props: queryProps(), Required: []string{"query"}},
	{Name: "mpm_get_memory", Description: "Retrieve one memory by exact ID (summary).", BackendTool: "mpm_memory", BackendAction: "show", Props: map[string]interface{}{"id": strProp("Exact record ID.")}, Required: []string{"id"}},
	{Name: "mpm_search_decisions", Description: "Search institutional decisions (bounded).", BackendTool: "mpm_decisions", BackendAction: "query", Props: queryProps(), Required: []string{"query"}},
	{Name: "mpm_get_decision", Description: "Retrieve one decision by exact ID.", BackendTool: "mpm_decisions", BackendAction: "show", Props: map[string]interface{}{"id": strProp("Exact record ID.")}, Required: []string{"id"}},
	{Name: "mpm_search_lessons", Description: "Search trusted lessons (summary).", BackendTool: "mpm_lessons", BackendAction: "search", Props: queryProps(), Required: []string{"query"}},
	{Name: "omega_get_context", Description: "Read operator directives (non-consuming).", BackendTool: "mpm_context", BackendAction: "read_directives", Props: map[string]interface{}{}, Required: []string{}},
	{Name: "omega_list_theories", Description: "List theories by status.", BackendTool: "mpm_theories", BackendAction: "list", Props: map[string]interface{}{"status": enumProp("Theory status filter.", "pending", "all")}, Required: []string{}},
	{Name: "omega_get_theory", Description: "Retrieve one theory by exact ID.", BackendTool: "mpm_theories", BackendAction: "show", Props: map[string]interface{}{"id": strProp("Exact record ID.")}, Required: []string{"id"}},
	{Name: "omega_list_evidence", Description: "List evidence attached to one typed artifact.", BackendTool: "mpm_evidence", BackendAction: "list", Props: map[string]interface{}{"artifact_id": strProp("Exact artifact ID."), "artifact_type": enumProp("Artifact type.", "memory", "theory", "decision", "lesson", "work")}, Required: []string{"artifact_id", "artifact_type"}},
	{Name: "omega_search_references", Description: "Search the reference corpus.", BackendTool: "mpm_references", BackendAction: "search", Props: queryProps(), Required: []string{"query"}},
	{Name: "omega_get_reference", Description: "Read one reference document by ID.", BackendTool: "mpm_references", BackendAction: "read", Props: map[string]interface{}{"id": strProp("Reference document ID.")}, Required: []string{"id"}},
	{Name: "omega_list_work", Description: "List work items by status/visibility.", BackendTool: "mpm_work", BackendAction: "list", Props: map[string]interface{}{"limit": intProp("Maximum results.", 1, 50), "status": enumProp("Lifecycle status.", "open", "done", "cancelled", "all"), "visibility": enumProp("Operational view.", "active", "archived", "all")}, Required: []string{}},
	{Name: "omega_get_work", Description: "Retrieve one work item by exact ID.", BackendTool: "mpm_work", BackendAction: "show", Props: map[string]interface{}{"id": strProp("Exact work ID.")}, Required: []string{"id"}},
	{Name: "omega_assignment_inbox", Description: "List assignments addressed to Omega.", BackendTool: "mpm_assignment", BackendAction: "inbox", Props: map[string]interface{}{"limit": intProp("Maximum results.", 1, 50)}, Required: []string{}},
	{Name: "omega_assignment_show", Description: "Retrieve one assignment by exact ID.", BackendTool: "mpm_assignment", BackendAction: "show", Props: map[string]interface{}{"id": strProp("Exact assignment ID.")}, Required: []string{"id"}},
	{Name: "omega_handoff_list", Description: "List handoffs without consuming them.", BackendTool: "mpm_handoff", BackendAction: "list", Props: map[string]interface{}{"limit": intProp("Maximum results.", 1, 50), "unread": boolProp("Only unread handoffs.")}, Required: []string{}},
	{Name: "omega_handoff_read", Description: "Read a handoff without marking it read.", BackendTool: "mpm_handoff", BackendAction: "read", Props: map[string]interface{}{"id": strProp("Exact handoff ID (empty means latest).")}, Required: []string{}},
	{Name: "omega_resolve_pointer", Description: "Resolve a bounded mpm:// pointer.", BackendTool: "mpm_resolve", BackendAction: "resolve", Props: map[string]interface{}{"uri": strProp("mpm://memory|work|lesson|theory|blob/<id>"), "max_bytes": intProp("Bounded materialisation ceiling.", 1, 65536)}, Required: []string{"uri"}},
	// RCN-003B2 correspondence slice. Sender, project and mailbox are always
	// taken from trusted config; no caller-supplied routing is accepted.
	{Name: "omega_pigeonhole_address", Description: "Verify Omega's registered project mailbox (non-consuming).", BackendTool: "mpm_pigeonhole", BackendAction: "address", Props: map[string]interface{}{}, Required: []string{}},
	{Name: "omega_pigeonhole_check", Description: "List Omega's own durable inbox envelopes (non-destructive). Responses are bounded below the MCP spill threshold; use state=unread (or unread_unacknowledged) to retrieve newest unread mail without scanning the outstanding backlog.", BackendTool: "mpm_pigeonhole", BackendAction: "check", Props: map[string]interface{}{
		"limit":  intProp("Page size (1..limits.max_limit, at most 50; the backend further trims to stay below the spill threshold).", 1, 50),
		"cursor": strProp("Opaque operation-scoped cursor."),
		"state":  enumProp("Inbox view: outstanding (default), unread, or an exact read/ack combination.", "outstanding", "unread", "unread_unacknowledged", "read_unacknowledged", "unread_acknowledged", "read_acknowledged"),
	}, Required: []string{}},
	{Name: "omega_pigeonhole_read", Description: "Read one message addressed to Omega (first-read attribution).", BackendTool: "mpm_pigeonhole", BackendAction: "read", Props: map[string]interface{}{"message_id": strProp("Durable msg-<16 hex> identifier.")}, Required: []string{"message_id"}},
	{Name: "omega_pigeonhole_ack", Description: "Explicitly acknowledge one exact message addressed to fixed Omega in the fixed project. Idempotent by exact message_id; requires operator opt-in by explicitly adding this operation to permitted_operations.", BackendTool: "mpm_pigeonhole", BackendAction: "ack", Props: map[string]interface{}{"message_id": strProp("Durable msg-<16 hex> identifier addressed to Omega in the fixed project.")}, Required: []string{"message_id"}},
	{Name: "omega_pigeonhole_send", Description: "Send one durable message as fixed Omega to an approved registered recipient.", BackendTool: "mpm_pigeonhole", BackendAction: "send", Props: map[string]interface{}{
		"recipient":       strProp("Registered recipient address from the trusted allowlist."),
		"subject":         strProp("Subject (1..200 bytes)."),
		"body":            strProp("Message body (bounded; a body or reference is required)."),
		"reference":       strProp("Typed institutional reference (mpm://… or https://…)."),
		"idempotency_key": strProp("Stable retry key (1..128 bytes)."),
	}, Required: []string{"recipient", "subject", "idempotency_key"}},
	{Name: "omega_pigeonhole_reply", Description: "Reply in a thread whose original is addressed to fixed Omega.", BackendTool: "mpm_pigeonhole", BackendAction: "reply", Props: map[string]interface{}{
		"message_id":      strProp("Durable msg-<16 hex> identifier of the original."),
		"subject":         strProp("Optional subject (1..200 bytes)."),
		"body":            strProp("Message body (bounded; a body or reference is required)."),
		"reference":       strProp("Typed institutional reference (mpm://… or https://…)."),
		"idempotency_key": strProp("Stable retry key (1..128 bytes)."),
	}, Required: []string{"message_id", "idempotency_key"}},
	// Issue #317 bounded remote activation. Request is fixed to the trusted
	// Omega project identity; target and exact message provenance are checked
	// by the backend ledger transaction. Status is read-only and may carry an
	// omitted receipt to read the armed pilot's approved choices/defaults.
	{Name: "omega_activation_request", Description: "Submit one exact-message activation request for a registered target in the fixed Omega project, optionally selecting an operator-approved model+native-variant pair (omit both for the target default). Refusals write no activation row.", BackendTool: "mpm_activation", BackendAction: "request", Props: map[string]interface{}{
		"message_id":      strProp("Durable msg-<16 hex> identifier of an existing pending Omega-sent message addressed to target."),
		"target":          strProp("Operator-registered logical target label: any bounded 1..64-byte [A-Za-z0-9][A-Za-z0-9_.-]* label explicitly on the configured recipient allowlist and armed policy; omega is reserved and refused case-insensitively."),
		"reason":          strProp("Bounded request reason (1..128 bytes)."),
		"idempotency_key": strProp("Stable retry key (1..128 bytes); conflicting reuse is refused."),
		"model":           strProp("Optional operator-approved provider/model from status readback; must be supplied with variant."),
		"variant":         strProp("Optional operator-approved native OpenCode model variant (e.g. default, low, high, max); must be supplied with model."),
	}, Required: []string{"message_id", "target", "reason", "idempotency_key"}},
	{Name: "omega_activation_status", Description: "Read-only bounded activation status: armed pilot limits, authority expiry/time remaining, enabled/expired state, optional count-ceiling budget counters and approved model+variant choices/defaults, or the exact request/attempt identity, receipt and truthful admission/dispatch (including expired) barriers for a req- receipt.", BackendTool: "mpm_activation", BackendAction: "status", Props: map[string]interface{}{
		"receipt": strProp("Optional exact req-<16 hex> receipt; omit to read armed pilot policy, approved choices/defaults and budget."),
	}, Required: []string{}},
	// Issue #336 durable Omega working-context continuity. Fixed identity and
	// thread only; no generic continuity API, no project/agent/thread override.
	{Name: "omega_working_context_read", Description: "Read the current durable Omega working-context checkpoint from the fixed project/agent thread (non-consuming; returns only the current checkpoint; context is informational, never authority).", BackendTool: "mpm_continuity", BackendAction: "read", Props: map[string]interface{}{}, Required: []string{}},
	{Name: "omega_working_context_replace", Description: "Atomically replace the bounded compact Omega working-context checkpoint with expected-revision compare-and-swap and retry-safe idempotency (<=4096 bytes canonical content; explicit oversize refusal, no truncation). Older checkpoints remain append-only audit history. Context never authorises operations.", BackendTool: "mpm_continuity", BackendAction: "replace", Props: map[string]interface{}{
		"expected_revision":    intProp("Required current thread revision observed before replacement (0 initial).", 0, 9007199254740991),
		"idempotency_key":      strProp("Required stable 1..128 byte retry key; identical retries return the original receipt, conflicting reuse is refused."),
		"objective":            strProp("Required current objective (1..200 bytes)."),
		"verified_baseline":    stringArrayProp("Verified baseline statements (<=12 items, each <=512 bytes)."),
		"active_commissions":   workingContextCommissionsProp(),
		"next_actions":         stringArrayProp("Ordered next actions (<=12 items, each <=512 bytes)."),
		"authority_references": stringArrayProp("Allowlisted mpm:// pointers or https:// URLs to authoritative records (<=12 items)."),
		"blockers":             stringArrayProp("Current blockers (<=12 items, each <=512 bytes)."),
		"evidence_references":  stringArrayProp("Allowlisted mpm:// pointers or https:// URLs to evidence (<=16 items)."),
		"hypotheses":           stringArrayProp("Unverified assumptions (<=8 items, each <=512 bytes)."),
	}, Required: []string{"expected_revision", "idempotency_key", "objective"}},
	// Issue #327 restricted remote Bash. Fixed Omega/project identity comes
	// from trusted config; the operator owns identity, approved workspace
	// labels, limits and enablement. Remote callers only run a bounded command
	// in one approved workspace and can never change policy or controls.
	{Name: "omega_bash_run", Description: "Run one bounded bash command in an operator-approved workspace under restricted remote-bash isolation (fixed Omega identity; no enable/disable, policy, limit or identity control).", BackendTool: "mpm_remote_bash", BackendAction: "run", Props: map[string]interface{}{
		"workspace": strProp("Operator-approved workspace label (not a path)."),
		"command":   strProp("Bounded bash command string."),
	}, Required: []string{"workspace", "command"}},
	// Issue #347 fixed-Omega epistemic-compaction wake disposition. The
	// scheduler delivers the wake; this path only lets remote Omega inspect
	// and disposition it through existing pressure/compaction/wake machinery.
	// force is structurally fixed false; stale (>24h) wakes retire without
	// compacting; the durable disposition receipt is replay-safe by wake_id.
	{Name: "omega_compaction_status", Description: "Read-only fixed-Omega epistemic compaction status: canonical pressure gauge plus bounded recent cron:epistemic-compaction wakes with full ids, age/staleness and recorded disposition outcome (never compacts, retires or acknowledges a wake).", BackendTool: "mpm_system", BackendAction: "compaction_wake_status", Props: map[string]interface{}{}, Required: []string{}},
	{Name: "omega_compaction_dispose", Description: "Disposition one exact fixed-Omega cron:epistemic-compaction wake: a stale (>24h) wake is retired with a durable reason and NOT compacted; a timely wake runs one bounded force=false drain (max_batches 1..8, default 5) recording PENDING lesson proposals and a truthful durable replay-safe receipt. Repeating the same wake_id returns the recorded receipt without another drain.", BackendTool: "mpm_system", BackendAction: "compaction_wake_dispose", Props: map[string]interface{}{
		"wake_id":     strProp("Exact wk-<32 hex> cron:epistemic-compaction wake id."),
		"max_batches": intProp("Optional semantic-stage budget for the bounded force=false drain (1..8, default 5).", 1, maxCompactionWakeBatches),
	}, Required: []string{"wake_id"}},
	// Issue #381 read-only unified diagnostic logs. Fixed Omega/project scope;
	// gateway-local audit is merged with backend core logs under one cursor.
	{Name: "omega_logs", Description: "Read-only bounded diagnostic logs across fixed MPM sources. Gateway merges its metadata-only audit with core audit/watchdog/invocations/activation/coordination metadata, redacted and byte-capped below the MCP spill threshold. Local-only sources (mirror/update metadata, fixed journal tails) return an explicit denied status; no paths, units, commands, output, transcripts, mail bodies or arbitrary selectors are accepted.", BackendTool: "mpm_system", BackendAction: "logs", Props: map[string]interface{}{
		"source":   enumProp("Fixed source name or all. Local-only/denied names return an explicit denied source status.", "all", "audit", "watchdog", "invocations", "activation", "gateway", "coordination", "mirror", "update", "scheduler-journal", "gateway-journal", "monitor-journal", "bash-local", "bash-remote", "transcripts"),
		"severity": enumProp("Minimum normalized severity threshold.", "debug", "info", "warn", "error", "critical"),
		"since":    strOrNumberProp("Window start: positive epoch seconds or RFC3339. Default 24h before until/now."),
		"until":    strOrNumberProp("Window end: positive epoch seconds or RFC3339. Default now."),
		"session":  strProp("Exact session identifier filter; gateway scope allows only the gateway backend session and fixed-project activation sessions."),
		"limit":    intProp("Maximum entries per page (1..25; default 25).", 1, maxLogsLimit),
		"cursor":   strProp("Opaque keyset cursor from next_cursor."),
	}, Required: []string{}},
}

var opByName = func() map[string]Op {
	m := make(map[string]Op, len(Ops))
	for _, o := range Ops {
		m[o.Name] = o
	}
	return m
}()

func allowedNames() string {
	names := make([]string, 0, len(Ops))
	for _, o := range Ops {
		names = append(names, o.Name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// takeOnly returns args restricted to named keys, marking unknown keys so
// they can be refused with a stable message.
func takeOnly(args map[string]interface{}, keys ...string) map[string]interface{} {
	allowed := map[string]bool{}
	for _, k := range keys {
		allowed[k] = true
	}
	out := map[string]interface{}{}
	for k, v := range args {
		if !allowed[k] {
			out["!unknown:"+k] = v
		} else {
			out[k] = v
		}
	}
	return out
}

func rejectUnknown(args map[string]interface{}) error {
	for k := range args {
		if strings.HasPrefix(k, "!unknown:") {
			return fmt.Errorf("unknown field %q", strings.TrimPrefix(k, "!unknown:"))
		}
	}
	return nil
}

func validatedQuery(args map[string]interface{}) (string, error) {
	if err := rejectUnknown(args); err != nil {
		return "", err
	}
	q, _ := args["query"].(string)
	if q == "" {
		return "", fmt.Errorf("query is required (1..N chars)")
	}
	return q, nil
}

func validatedID(args map[string]interface{}, key string) (string, error) {
	if err := rejectUnknown(args); err != nil {
		return "", err
	}
	id, _ := args[key].(string)
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("id must match [A-Za-z0-9_-]{1,128}")
	}
	return id, nil
}

func validatedLimit(args map[string]interface{}, cfg *config.Config, max int) (int, error) {
	v, present := args["limit"]
	if !present || v == nil {
		return cfg.Limits.DefaultLimit, nil
	}
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) {
		return 0, fmt.Errorf("limit must be an integer")
	}
	n := int(f)
	if n < 1 || n > max {
		return 0, fmt.Errorf("limit out of range (1..%d)", max)
	}
	return n, nil
}

func validatedEnum(args map[string]interface{}, key string, allowed ...string) (string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	for _, a := range allowed {
		if s == a {
			return s, nil
		}
	}
	return "", fmt.Errorf("%s out of range", key)
}

// operationExplicitlyAllowed reports whether the operator's trusted
// permitted_operations list explicitly names an opt-in operation. Unlike
// the baseline read surface, an empty allowlist never enables opt-in writes.
func operationExplicitlyAllowed(cfg *config.Config, name string) bool {
	if cfg == nil {
		return false
	}
	for _, n := range cfg.Operations {
		if n == name {
			return true
		}
	}
	return false
}

// noControl refuses hidden characters in every correspondence field.
func noControl(s string) error {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("control characters are not allowed")
		}
	}
	return nil
}

func validatedMessageID(args map[string]interface{}, key string) (string, error) {
	v, _ := args[key].(string)
	if !messageIDPattern.MatchString(v) {
		return "", fmt.Errorf("%s must be a durable msg-<16 hex> identifier", key)
	}
	return v, nil
}

func validatedRecipient(args map[string]interface{}, cfg *config.Config) (string, error) {
	v, _ := args["recipient"].(string)
	if !config.ValidCorrespondenceAddress(v) || noControl(v) != nil {
		return "", fmt.Errorf("recipient must be a registered address")
	}
	approved := false
	for _, r := range cfg.Correspondence.AllowedRecipients {
		if r == v {
			approved = true
			break
		}
	}
	if !approved {
		return "", fmt.Errorf("recipient is not in the trusted correspondence allowlist")
	}
	return v, nil
}

func validatedText(args map[string]interface{}, key string, max int, required bool) (string, error) {
	v, present := args[key]
	if !present || v == nil {
		if required {
			return "", fmt.Errorf("%s is required", key)
		}
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	if err := noControl(s); err != nil {
		return "", fmt.Errorf("%s: %w", key, err)
	}
	if len([]byte(s)) > max || (required && strings.TrimSpace(s) == "") {
		return "", fmt.Errorf("%s out of range (1..%d bytes)", key, max)
	}
	return s, nil
}

func validatedReference(args map[string]interface{}) (string, bool, error) {
	v, present := args["reference"]
	if !present || v == nil {
		return "", false, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", false, fmt.Errorf("reference must be a string")
	}
	if err := noControl(s); err != nil || len([]byte(s)) > maxReferenceBytes {
		return "", false, fmt.Errorf("reference out of range")
	}
	if !typedRefPattern.MatchString(s) && !httpsRefPattern.MatchString(s) {
		return "", false, fmt.Errorf("reference must be an allowlisted mpm:// pointer or https:// URL")
	}
	return s, true, nil
}

func validatedCorrespondenceParams(args map[string]interface{}, subjectRequired bool) (subject, body, reference, key string, hasRef bool, err error) {
	subject, err = validatedText(args, "subject", maxSubjectBytes, subjectRequired)
	if err != nil {
		return
	}
	body, err = validatedText(args, "body", maxBodyBytes, false)
	if err != nil {
		return
	}
	reference, hasRef, err = validatedReference(args)
	if err != nil {
		return
	}
	if strings.TrimSpace(body) == "" && !hasRef {
		err = fmt.Errorf("a body or a typed reference is required")
		return
	}
	key, err = validatedText(args, "idempotency_key", maxKeyBytes, true)
	return
}

func validatedCursor(args map[string]interface{}) (string, error) {
	v, present := args["cursor"]
	if !present || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok || len([]byte(s)) > maxCursorBytes || noControl(s) != nil {
		return "", fmt.Errorf("cursor out of range")
	}
	return s, nil
}

const fixedActivationProjectID = "cpj-f2fe1ca0fc4475d6"

// fixedActivationProject returns the trusted fixed Omega project identity.
// Activation operations never accept a caller-supplied project identity and
// refuse to run under a config whose fixed identity is absent or drifted.
func fixedActivationProject(cfg *config.Config) (string, error) {
	if cfg == nil || cfg.Identity.AgentID != "omega" || cfg.Identity.Address != "omega" ||
		cfg.Identity.ProjectID != fixedActivationProjectID {
		return "", fmt.Errorf("activation requires the fixed trusted Omega/project identity")
	}
	return cfg.Identity.ProjectID, nil
}

func validatedActivationTarget(a map[string]interface{}, cfg *config.Config) (string, error) {
	v, _ := a["target"].(string)
	if !activationTargetPattern.MatchString(v) || noControl(v) != nil {
		return "", fmt.Errorf("target must be a bounded registered agent label")
	}
	if strings.EqualFold(v, "omega") {
		return "", fmt.Errorf("target omega is reserved and cannot be activated")
	}
	// Reuse the operator's existing correspondence recipient boundary: a
	// target outside the trusted allowlist can never be activated remotely.
	if cfg == nil {
		return "", fmt.Errorf("target is not in the trusted recipient allowlist")
	}
	approved := false
	for _, r := range cfg.Correspondence.AllowedRecipients {
		if r == v {
			approved = true
			break
		}
	}
	if !approved {
		return "", fmt.Errorf("target is not in the trusted recipient allowlist")
	}
	return v, nil
}

func validatedActivationPair(a map[string]interface{}) (model, variant string, supplied bool, err error) {
	mRaw, mPresent := a["model"]
	vRaw, vPresent := a["variant"]
	if !mPresent && !vPresent {
		return "", "", false, nil
	}
	if mPresent != vPresent || mRaw == nil || vRaw == nil {
		return "", "", false, fmt.Errorf("model and variant must be supplied together; omit both for the target default")
	}
	m, ok := mRaw.(string)
	if !ok || !activationModelPattern.MatchString(m) || noControl(m) != nil || strings.Contains(m, "#") {
		return "", "", false, fmt.Errorf("model must be a bounded provider/model without a variant suffix")
	}
	if i := strings.Index(m, "/"); i <= 0 || i >= len(m)-1 {
		return "", "", false, fmt.Errorf("model must be a provider/model reference")
	}
	v, ok := vRaw.(string)
	if !ok || !activationVariantPattern.MatchString(v) || noControl(v) != nil {
		return "", "", false, fmt.Errorf("variant must be a bounded native model variant token")
	}
	return m, v, true, nil
}

type workingContextCommissionDoc struct {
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

type workingContextContentDoc struct {
	Objective           string                        `json:"objective"`
	VerifiedBaseline    []string                      `json:"verified_baseline"`
	ActiveCommissions   []workingContextCommissionDoc `json:"active_commissions"`
	NextActions         []string                      `json:"next_actions"`
	AuthorityReferences []string                      `json:"authority_references"`
	Blockers            []string                      `json:"blockers"`
	EvidenceReferences  []string                      `json:"evidence_references"`
	Hypotheses          []string                      `json:"hypotheses"`
}

func workingContextTextValue(field string, raw interface{}, max int, required bool) (string, error) {
	if raw == nil {
		if required {
			return "", fmt.Errorf("%s is required", field)
		}
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", field)
	}
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%s must be valid UTF-8", field)
	}
	if required && strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%s must not be empty", field)
	}
	if len([]byte(s)) > max {
		return "", fmt.Errorf("%s exceeds %d bytes", field, max)
	}
	if err := noControl(s); err != nil {
		return "", fmt.Errorf("%s: %w", field, err)
	}
	return s, nil
}

func workingContextRefValue(field string, raw interface{}) (string, error) {
	s, err := workingContextTextValue(field, raw, maxWorkingContextRefBytes, true)
	if err != nil {
		return "", err
	}
	if !workingContextRefPattern.MatchString(s) && !httpsRefPattern.MatchString(s) {
		return "", fmt.Errorf("%s must be an allowlisted mpm:// pointer or https:// URL", field)
	}
	return s, nil
}

func validatedWorkingContextRevision(args map[string]interface{}) (int64, error) {
	raw, present := args["expected_revision"]
	if !present || raw == nil {
		return 0, fmt.Errorf("expected_revision is required")
	}
	var n int64
	switch v := raw.(type) {
	case float64:
		if v != float64(int64(v)) || v < 0 || v > float64(maxWorkingContextSafeInteger) {
			return 0, fmt.Errorf("expected_revision must be a non-negative integer within the safe integer range")
		}
		n = int64(v)
	case int:
		if v < 0 || int64(v) > maxWorkingContextSafeInteger {
			return 0, fmt.Errorf("expected_revision must be a non-negative integer within the safe integer range")
		}
		n = int64(v)
	case int64:
		if v < 0 || v > maxWorkingContextSafeInteger {
			return 0, fmt.Errorf("expected_revision must be a non-negative integer within the safe integer range")
		}
		n = v
	default:
		return 0, fmt.Errorf("expected_revision must be an integer")
	}
	return n, nil
}

func validatedWorkingContextStringArray(args map[string]interface{}, key string, maxItems int, refs bool) ([]string, error) {
	raw, present := args[key]
	if !present || raw == nil {
		return []string{}, nil
	}
	var items []interface{}
	switch v := raw.(type) {
	case []interface{}:
		items = v
	case []string:
		items = make([]interface{}, len(v))
		for i := range v {
			items[i] = v[i]
		}
	default:
		return nil, fmt.Errorf("%s must be an array of strings", key)
	}
	if len(items) > maxItems {
		return nil, fmt.Errorf("%s exceeds %d items", key, maxItems)
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		field := fmt.Sprintf("%s[%d]", key, i)
		var s string
		var err error
		if refs {
			s, err = workingContextRefValue(field, item)
		} else {
			s, err = workingContextTextValue(field, item, maxWorkingContextTextBytes, true)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func validatedWorkingContextCommissions(args map[string]interface{}) ([]workingContextCommissionDoc, error) {
	raw, present := args["active_commissions"]
	if !present || raw == nil {
		return []workingContextCommissionDoc{}, nil
	}
	var items []interface{}
	switch v := raw.(type) {
	case []interface{}:
		items = v
	case []map[string]interface{}:
		items = make([]interface{}, len(v))
		for i := range v {
			items[i] = v[i]
		}
	default:
		return nil, fmt.Errorf("active_commissions must be an array of objects")
	}
	if len(items) > maxWorkingContextCommissions {
		return nil, fmt.Errorf("active_commissions exceeds %d items", maxWorkingContextCommissions)
	}
	allowed := map[string]bool{
		"status": true, "message_id": true, "receipt": true, "idempotency_key": true,
		"target": true, "reply_to": true, "subject": true, "body": true, "reason": true,
		"reference": true, "model": true, "variant": true,
	}
	out := make([]workingContextCommissionDoc, 0, len(items))
	for i, item := range items {
		m, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("active_commissions[%d] must be an object", i)
		}
		for k := range m {
			if !allowed[k] {
				return nil, fmt.Errorf("active_commissions[%d] has unknown field %q", i, k)
			}
		}
		prefix := fmt.Sprintf("active_commissions[%d]", i)
		get := func(name string) interface{} { return m[name] }
		status, err := workingContextTextValue(prefix+".status", get("status"), workingContextStatusLimit(), true)
		if err != nil {
			return nil, err
		}
		if !workingContextStatusPattern.MatchString(status) {
			return nil, fmt.Errorf("%s.status must be a bounded lowercase status token", prefix)
		}
		c := workingContextCommissionDoc{Status: status}
		if c.MessageID, err = workingContextOptionalString(prefix+".message_id", get("message_id"), 128); err != nil {
			return nil, err
		}
		if c.MessageID != "" && !messageIDPattern.MatchString(c.MessageID) {
			return nil, fmt.Errorf("%s.message_id must be msg-<16 hex>", prefix)
		}
		if c.Receipt, err = workingContextOptionalString(prefix+".receipt", get("receipt"), 128); err != nil {
			return nil, err
		}
		if c.Receipt != "" && !activationRequestPattern.MatchString(c.Receipt) {
			return nil, fmt.Errorf("%s.receipt must be req-<16 hex>", prefix)
		}
		if c.ReplyTo, err = workingContextOptionalString(prefix+".reply_to", get("reply_to"), 128); err != nil {
			return nil, err
		}
		if c.ReplyTo != "" && !messageIDPattern.MatchString(c.ReplyTo) {
			return nil, fmt.Errorf("%s.reply_to must be msg-<16 hex>", prefix)
		}
		if c.IdempotencyKey, err = workingContextOptionalString(prefix+".idempotency_key", get("idempotency_key"), maxKeyBytes); err != nil {
			return nil, err
		}
		if c.IdempotencyKey != "" && strings.TrimSpace(c.IdempotencyKey) == "" {
			return nil, fmt.Errorf("%s.idempotency_key must not be whitespace-only", prefix)
		}
		if strings.HasPrefix(status, "pending_") && c.IdempotencyKey == "" {
			return nil, fmt.Errorf("%s.idempotency_key is required for pending_* recovery entries", prefix)
		}
		if c.Target, err = workingContextOptionalString(prefix+".target", get("target"), maxWorkingContextTargetBytes); err != nil {
			return nil, err
		}
		if c.Subject, err = workingContextOptionalString(prefix+".subject", get("subject"), maxWorkingContextSubjectBytes); err != nil {
			return nil, err
		}
		if c.Body, err = workingContextOptionalString(prefix+".body", get("body"), maxWorkingContextBodyBytes); err != nil {
			return nil, err
		}
		if c.Reason, err = workingContextOptionalString(prefix+".reason", get("reason"), maxWorkingContextReasonBytes); err != nil {
			return nil, err
		}
		if rawRef := get("reference"); rawRef != nil {
			if c.Reference, err = workingContextRefValue(prefix+".reference", rawRef); err != nil {
				return nil, err
			}
		}
		if c.Model, err = workingContextOptionalString(prefix+".model", get("model"), maxWorkingContextModelBytes); err != nil {
			return nil, err
		}
		if c.Variant, err = workingContextOptionalString(prefix+".variant", get("variant"), maxWorkingContextVariantBytes); err != nil {
			return nil, err
		}
		if c.Model != "" && (!activationModelPattern.MatchString(c.Model) || strings.Contains(c.Model, "#") || strings.Index(c.Model, "/") <= 0 || strings.Index(c.Model, "/") >= len(c.Model)-1) {
			return nil, fmt.Errorf("%s.model must be a bounded provider/model without a variant suffix", prefix)
		}
		if c.Variant != "" && !activationVariantPattern.MatchString(c.Variant) {
			return nil, fmt.Errorf("%s.variant must be a bounded native model variant token", prefix)
		}
		if (c.Model == "") != (c.Variant == "") {
			return nil, fmt.Errorf("%s.model and %s.variant must be supplied together", prefix, prefix)
		}
		// Pending recovery intents must be replayable exactly as stored:
		// require the operation's minimal sufficient envelope and refuse
		// fields belonging to a different operation.
		rejectForStatus := func(name, value string) error {
			if value != "" {
				return fmt.Errorf("%s.%s is not valid for %s recovery entries", prefix, name, status)
			}
			return nil
		}
		switch status {
		case "pending_send":
			if strings.TrimSpace(c.Target) == "" {
				return nil, fmt.Errorf("%s.target is required for pending_send recovery entries", prefix)
			}
			if strings.TrimSpace(c.Subject) == "" {
				return nil, fmt.Errorf("%s.subject is required for pending_send recovery entries", prefix)
			}
			if strings.TrimSpace(c.Body) == "" && c.Reference == "" {
				return nil, fmt.Errorf("%s requires a body or reference for pending_send recovery entries", prefix)
			}
			if c.Reference != "" && !typedRefPattern.MatchString(c.Reference) && !httpsRefPattern.MatchString(c.Reference) {
				return nil, fmt.Errorf("%s.reference must be an allowlisted mpm:// pointer or https:// URL", prefix)
			}
			for _, f := range []struct{ name, value string }{
				{"reply_to", c.ReplyTo}, {"message_id", c.MessageID}, {"receipt", c.Receipt},
				{"reason", c.Reason}, {"model", c.Model}, {"variant", c.Variant},
			} {
				if err := rejectForStatus(f.name, f.value); err != nil {
					return nil, err
				}
			}
		case "pending_reply":
			if c.ReplyTo == "" {
				return nil, fmt.Errorf("%s.reply_to is required for pending_reply recovery entries", prefix)
			}
			if strings.TrimSpace(c.Body) == "" && c.Reference == "" {
				return nil, fmt.Errorf("%s requires a body or reference for pending_reply recovery entries", prefix)
			}
			if c.Reference != "" && !typedRefPattern.MatchString(c.Reference) && !httpsRefPattern.MatchString(c.Reference) {
				return nil, fmt.Errorf("%s.reference must be an allowlisted mpm:// pointer or https:// URL", prefix)
			}
			for _, f := range []struct{ name, value string }{
				{"target", c.Target}, {"message_id", c.MessageID}, {"receipt", c.Receipt},
				{"reason", c.Reason}, {"model", c.Model}, {"variant", c.Variant},
			} {
				if err := rejectForStatus(f.name, f.value); err != nil {
					return nil, err
				}
			}
		case "pending_activation":
			if strings.TrimSpace(c.Target) == "" {
				return nil, fmt.Errorf("%s.target is required for pending_activation recovery entries", prefix)
			}
			if !activationTargetPattern.MatchString(c.Target) || noControl(c.Target) != nil {
				return nil, fmt.Errorf("%s.target must be a bounded registered agent label", prefix)
			}
			if strings.EqualFold(c.Target, "omega") {
				return nil, fmt.Errorf("%s.target omega is reserved and cannot be activated", prefix)
			}
			if c.MessageID == "" {
				return nil, fmt.Errorf("%s.message_id is required for pending_activation recovery entries", prefix)
			}
			if strings.TrimSpace(c.Reason) == "" {
				return nil, fmt.Errorf("%s.reason is required for pending_activation recovery entries", prefix)
			}
			for _, f := range []struct{ name, value string }{
				{"reply_to", c.ReplyTo}, {"receipt", c.Receipt}, {"subject", c.Subject},
				{"body", c.Body}, {"reference", c.Reference},
			} {
				if err := rejectForStatus(f.name, f.value); err != nil {
					return nil, err
				}
			}
		}
		if c.MessageID == "" && c.Receipt == "" && c.IdempotencyKey == "" {
			return nil, fmt.Errorf("%s requires message_id, receipt or idempotency_key", prefix)
		}
		out = append(out, c)
	}
	return out, nil
}

func workingContextStatusLimit() int {
	// Status is constrained by the regex below; keep the same 32-byte
	// bound as the backend so an oversized token is refused cheaply.
	return 32
}

func workingContextOptionalString(field string, raw interface{}, max int) (string, error) {
	if raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", field)
	}
	if s == "" {
		return "", fmt.Errorf("%s must not be empty when present", field)
	}
	if len([]byte(s)) > max {
		return "", fmt.Errorf("%s exceeds %d bytes", field, max)
	}
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%s must be valid UTF-8", field)
	}
	if strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%s must not be whitespace-only", field)
	}
	if err := noControl(s); err != nil {
		return "", fmt.Errorf("%s: %w", field, err)
	}
	return s, nil
}

func validatedWorkingContextContent(args map[string]interface{}) (workingContextContentDoc, error) {
	var doc workingContextContentDoc
	objective, err := workingContextTextValue("objective", args["objective"], maxWorkingContextObjectiveBytes, true)
	if err != nil {
		return doc, err
	}
	doc.Objective = objective
	if doc.VerifiedBaseline, err = validatedWorkingContextStringArray(args, "verified_baseline", maxWorkingContextListItems, false); err != nil {
		return doc, err
	}
	if doc.ActiveCommissions, err = validatedWorkingContextCommissions(args); err != nil {
		return doc, err
	}
	if doc.NextActions, err = validatedWorkingContextStringArray(args, "next_actions", maxWorkingContextListItems, false); err != nil {
		return doc, err
	}
	if doc.AuthorityReferences, err = validatedWorkingContextStringArray(args, "authority_references", maxWorkingContextListItems, true); err != nil {
		return doc, err
	}
	if doc.Blockers, err = validatedWorkingContextStringArray(args, "blockers", maxWorkingContextListItems, false); err != nil {
		return doc, err
	}
	if doc.EvidenceReferences, err = validatedWorkingContextStringArray(args, "evidence_references", maxWorkingContextListItems+4, true); err != nil {
		return doc, err
	}
	if doc.Hypotheses, err = validatedWorkingContextStringArray(args, "hypotheses", maxWorkingContextHypotheses, false); err != nil {
		return doc, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return doc, fmt.Errorf("working context content encode: %w", err)
	}
	if len(raw) > maxWorkingContextContentBytes {
		return doc, fmt.Errorf("compact context content exceeds %d bytes; narrow the state (no truncation is performed)", maxWorkingContextContentBytes)
	}
	return doc, nil
}

func rejectWorkingContextOverrides(args map[string]interface{}) error {
	for _, k := range []string{
		"project_id", "agent_id", "agent", "thread_id", "thread", "focus", "address",
		"sender", "recipient", "owner", "native_session_id", "epoch", "receipt",
		"workspace", "provider", "prompt", "state",
	} {
		if _, present := args[k]; present {
			return fmt.Errorf("%s is fixed by trusted configuration and cannot be supplied", k)
		}
	}
	return nil
}

// rejectCompactionOverrides refuses caller-supplied identity, force and
// scope controls for the fixed-Omega compaction-wake path before any
// backend call. The values come only from trusted gateway config / the
// backend's fixed policy.
func rejectCompactionOverrides(args map[string]interface{}) error {
	for _, k := range []string{
		"project_id", "agent_id", "project", "agent", "address", "sender",
		"recipient", "owner", "workspace", "provider", "prompt", "scope",
		"source", "identity", "force", "requested_force", "state",
	} {
		if _, present := args[k]; present {
			return fmt.Errorf("%s is fixed by trusted Omega/compaction policy and cannot be supplied", k)
		}
	}
	return nil
}

// ValidateAndTranslate checks args against the op schema and returns the
// single permitted backend call. Unknown operations and sibling actions are
// refused before any backend call.
func ValidateAndTranslate(op string, args map[string]interface{}, cfg *config.Config) (BackendCall, error) {
	o, known := opByName[op]
	if !known || cfg == nil {
		return BackendCall{}, fmt.Errorf("unknown operation %q (allowed: %s)", op, allowedNames())
	}
	if args == nil {
		args = map[string]interface{}{}
	}
	switch op {
	case "mpm_search_memories", "mpm_search_decisions", "mpm_search_lessons", "omega_search_references":
		a := takeOnly(args, "query", "limit")
		q, err := validatedQuery(a)
		if err != nil {
			return BackendCall{}, err
		}
		limit, err := validatedLimit(a, cfg, cfg.Limits.MaxLimit)
		if err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{"query": q, "limit": limit}
		switch op {
		case "mpm_search_memories":
			params["scope"], params["projection"] = "local", "summary"
		case "mpm_search_lessons":
			params["projection"] = "summary"
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: params}, nil
	case "mpm_get_memory":
		id, err := validatedID(takeOnly(args, "id"), "id")
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: "mpm_memory", Action: "show", Params: map[string]interface{}{"memory_id": id, "projection": "summary"}}, nil
	case "mpm_get_decision":
		id, err := validatedID(takeOnly(args, "id"), "id")
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: "mpm_decisions", Action: "show", Params: map[string]interface{}{"id": id}}, nil
	case "omega_get_context":
		a := takeOnly(args)
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: "mpm_context", Action: "read_directives", Params: map[string]interface{}{}}, nil
	case "omega_list_theories":
		a := takeOnly(args, "status")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		status, err := validatedEnum(a, "status", "pending", "all")
		if err != nil {
			return BackendCall{}, err
		}
		if status == "" {
			status = "pending"
		}
		return BackendCall{Tool: "mpm_theories", Action: "list", Params: map[string]interface{}{"status": status}}, nil
	case "omega_get_theory":
		id, err := validatedID(takeOnly(args, "id"), "id")
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: "mpm_theories", Action: "show", Params: map[string]interface{}{"id": id}}, nil
	case "omega_list_evidence":
		a := takeOnly(args, "artifact_id", "artifact_type")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		id, err := validatedID(map[string]interface{}{"id": a["artifact_id"]}, "id")
		if err != nil {
			return BackendCall{}, err
		}
		typ, err := validatedEnum(a, "artifact_type", "memory", "theory", "decision", "lesson", "work")
		if err != nil || typ == "" {
			return BackendCall{}, fmt.Errorf("artifact_type is required")
		}
		return BackendCall{Tool: "mpm_evidence", Action: "list", Params: map[string]interface{}{"artifact_id": id, "artifact_type": typ}}, nil
	case "omega_get_reference":
		id, err := validatedID(takeOnly(args, "id"), "id")
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: "mpm_references", Action: "read", Params: map[string]interface{}{"id": id}}, nil
	case "omega_list_work":
		a := takeOnly(args, "limit", "status", "visibility")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		limit, err := validatedLimit(a, cfg, 50)
		if err != nil {
			return BackendCall{}, err
		}
		status, err := validatedEnum(a, "status", "open", "done", "cancelled", "all")
		if err != nil {
			return BackendCall{}, err
		}
		if status == "" {
			status = "open"
		}
		vis, err := validatedEnum(a, "visibility", "active", "archived", "all")
		if err != nil {
			return BackendCall{}, err
		}
		if vis == "" {
			vis = "active"
		}
		return BackendCall{Tool: "mpm_work", Action: "list", Params: map[string]interface{}{"limit": limit, "status": status, "visibility": vis}}, nil
	case "omega_get_work", "omega_assignment_show":
		id, err := validatedID(takeOnly(args, "id"), "id")
		if err != nil {
			return BackendCall{}, err
		}
		key := "work_id"
		if op == "omega_assignment_show" {
			key = "id"
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{key: id}}, nil
	case "omega_assignment_inbox":
		a := takeOnly(args, "limit")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		limit, err := validatedLimit(a, cfg, 50)
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: "mpm_assignment", Action: "inbox", Params: map[string]interface{}{
			"recipient": cfg.Identity.Address, "project_id": cfg.Identity.ProjectID, "limit": limit,
		}}, nil
	case "omega_handoff_list":
		a := takeOnly(args, "limit", "unread")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		limit, err := validatedLimit(a, cfg, 50)
		if err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{"limit": limit}
		if v, ok := a["unread"]; ok {
			b, ok := v.(bool)
			if !ok {
				return BackendCall{}, fmt.Errorf("unread must be a boolean")
			}
			params["unread"] = b
		}
		return BackendCall{Tool: "mpm_handoff", Action: "list", Params: params}, nil
	case "omega_handoff_read":
		a := takeOnly(args, "id")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{"mark_read": false}
		if v, ok := a["id"]; ok && v != nil {
			id, ok := v.(string)
			if !ok || !idPattern.MatchString(id) {
				return BackendCall{}, fmt.Errorf("id must match [A-Za-z0-9_-]{1,128}")
			}
			params["handoff_id"] = id
		}
		return BackendCall{Tool: "mpm_handoff", Action: "read", Params: params}, nil
	case "omega_resolve_pointer":
		a := takeOnly(args, "uri", "max_bytes")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		uri, _ := a["uri"].(string)
		parts := strings.Split(strings.TrimPrefix(uri, "mpm://"), "/")
		kind := ""
		if strings.HasPrefix(uri, "mpm://") && len(parts) == 2 {
			kind = parts[0]
		}
		allowedKind := kind == "memory" || kind == "work" || kind == "lesson" || kind == "theory" || kind == "blob"
		if !allowedKind || !recordIDPattern.MatchString(parts[1]) {
			return BackendCall{}, fmt.Errorf("uri must be an allowlisted mpm:// pointer with a valid record id")
		}
		maxBytes := 32768
		if v, ok := a["max_bytes"]; ok && v != nil {
			f, ok := v.(float64)
			if !ok || f != float64(int(f)) || int(f) < 1 || int(f) > 65536 {
				return BackendCall{}, fmt.Errorf("max_bytes out of range (1..65536)")
			}
			maxBytes = int(f)
		}
		return BackendCall{Tool: "mpm_resolve", Action: "", Params: map[string]interface{}{"uri": uri, "max_bytes": maxBytes, "full": false}}, nil
	case "omega_pigeonhole_address":
		a := takeOnly(args)
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{
			"project_id": cfg.Identity.ProjectID, "address": cfg.Identity.Address,
		}}, nil
	case "omega_pigeonhole_check":
		a := takeOnly(args, "limit", "cursor", "state")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		maxLimit := cfg.Limits.MaxLimit
		if maxLimit <= 0 || maxLimit > 100 {
			maxLimit = 100
		}
		limit, err := validatedLimit(a, cfg, maxLimit)
		if err != nil {
			return BackendCall{}, err
		}
		cursor, err := validatedCursor(a)
		if err != nil {
			return BackendCall{}, err
		}
		state, err := validatedEnum(a, "state", "outstanding", "unread", "unread_unacknowledged", "read_unacknowledged", "unread_acknowledged", "read_acknowledged")
		if err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{"project_id": cfg.Identity.ProjectID, "address": cfg.Identity.Address, "limit": limit}
		if cursor != "" {
			params["cursor"] = cursor
		}
		if state != "" {
			params["state"] = state
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: params}, nil
	case "omega_pigeonhole_read":
		a := takeOnly(args, "message_id")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		id, err := validatedMessageID(a, "message_id")
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{
			"message_id": id, "address": cfg.Identity.Address,
		}}, nil
	case "omega_pigeonhole_ack":
		if !operationExplicitlyAllowed(cfg, "omega_pigeonhole_ack") {
			return BackendCall{}, fmt.Errorf("omega_pigeonhole_ack requires explicit operator opt-in in permitted_operations")
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, fmt.Errorf("omega_pigeonhole_ack requires the fixed trusted Omega/project identity")
		}
		a := takeOnly(args, "message_id", "sender", "project_id", "address", "recipient")
		for _, k := range []string{"sender", "project_id", "address", "recipient"} {
			if _, present := a[k]; present {
				return BackendCall{}, fmt.Errorf("%s is fixed by trusted configuration and cannot be supplied", k)
			}
		}
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		id, err := validatedMessageID(a, "message_id")
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{
			"message_id": id, "project_id": projectID, "address": cfg.Identity.Address,
		}}, nil
	case "omega_pigeonhole_send":
		a := takeOnly(args, "recipient", "subject", "body", "reference", "idempotency_key", "sender", "project_id", "address")
		// Caller-supplied routing fields are refused explicitly rather than
		// silently ignored: no impersonation or cross-project routing.
		for _, k := range []string{"sender", "project_id", "address"} {
			if _, present := a[k]; present {
				return BackendCall{}, fmt.Errorf("%s is fixed by trusted configuration and cannot be supplied", k)
			}
		}
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		recipient, err := validatedRecipient(a, cfg)
		if err != nil {
			return BackendCall{}, err
		}
		subject, body, reference, key, hasRef, err := validatedCorrespondenceParams(a, true)
		if err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{
			"project_id": cfg.Identity.ProjectID, "sender": cfg.Identity.AgentID,
			"recipient": recipient, "subject": subject, "idempotency_key": key,
		}
		if body != "" {
			params["body"] = body
		}
		if hasRef {
			params["reference"] = reference
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: params}, nil
	case "omega_pigeonhole_reply":
		a := takeOnly(args, "message_id", "subject", "body", "reference", "idempotency_key", "sender", "project_id", "address", "recipient")
		for _, k := range []string{"sender", "project_id", "address", "recipient"} {
			if _, present := a[k]; present {
				return BackendCall{}, fmt.Errorf("%s is fixed by trusted configuration or the original message and cannot be supplied", k)
			}
		}
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		id, err := validatedMessageID(a, "message_id")
		if err != nil {
			return BackendCall{}, err
		}
		subject, body, reference, key, hasRef, err := validatedCorrespondenceParams(a, false)
		if err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{
			"message_id": id, "sender": cfg.Identity.AgentID,
			"idempotency_key": key,
		}
		if subject != "" {
			params["subject"] = subject
		}
		if body != "" {
			params["body"] = body
		}
		if hasRef {
			params["reference"] = reference
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: params}, nil
	case "omega_activation_request":
		a := takeOnly(args, "message_id", "target", "reason", "idempotency_key", "model", "variant",
			"project_id", "sender", "address", "owner", "native_session_id", "epoch", "receipt", "workspace", "agent", "provider", "prompt")
		for _, k := range []string{"project_id", "sender", "address", "owner", "native_session_id", "epoch", "receipt", "workspace", "agent", "provider", "prompt"} {
			if _, present := a[k]; present {
				return BackendCall{}, fmt.Errorf("%s is fixed or controlled by trusted activation configuration/ledger and cannot be supplied", k)
			}
		}
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, err
		}
		messageID, err := validatedMessageID(a, "message_id")
		if err != nil {
			return BackendCall{}, err
		}
		target, err := validatedActivationTarget(a, cfg)
		if err != nil {
			return BackendCall{}, err
		}
		reason, err := validatedText(a, "reason", 128, true)
		if err != nil {
			return BackendCall{}, err
		}
		key, err := validatedText(a, "idempotency_key", maxKeyBytes, true)
		if err != nil {
			return BackendCall{}, err
		}
		model, variant, supplied, err := validatedActivationPair(a)
		if err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{
			"project_id": projectID, "target": target, "message_id": messageID,
			"reason": reason, "idempotency_key": key,
		}
		if supplied {
			params["model"] = model
			params["variant"] = variant
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: params}, nil
	case "omega_activation_status":
		a := takeOnly(args, "receipt", "project_id", "sender", "owner", "target", "message_id", "address")
		for _, k := range []string{"project_id", "sender", "owner", "target", "message_id", "address"} {
			if _, present := a[k]; present {
				return BackendCall{}, fmt.Errorf("%s is fixed or controlled by trusted activation configuration/ledger and cannot be supplied", k)
			}
		}
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{"project_id": projectID}
		if v, present := a["receipt"]; present && v != nil {
			s, ok := v.(string)
			if !ok {
				return BackendCall{}, fmt.Errorf("receipt must be a string")
			}
			if s != "" {
				if !activationRequestPattern.MatchString(s) {
					return BackendCall{}, fmt.Errorf("receipt must be a req-<16 hex> identifier")
				}
				params["receipt"] = s
			}
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: params}, nil
	case "omega_working_context_read":
		if err := rejectWorkingContextOverrides(args); err != nil {
			return BackendCall{}, err
		}
		a := takeOnly(args)
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, fmt.Errorf("working context requires the fixed trusted Omega/project identity")
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{
			"project_id": projectID, "agent_id": cfg.Identity.AgentID,
		}}, nil
	case "omega_working_context_replace":
		if err := rejectWorkingContextOverrides(args); err != nil {
			return BackendCall{}, err
		}
		a := takeOnly(args, "expected_revision", "idempotency_key", "objective",
			"verified_baseline", "active_commissions", "next_actions", "authority_references",
			"blockers", "evidence_references", "hypotheses")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, fmt.Errorf("working context requires the fixed trusted Omega/project identity")
		}
		expected, err := validatedWorkingContextRevision(args)
		if err != nil {
			return BackendCall{}, err
		}
		key, err := workingContextTextValue("idempotency_key", args["idempotency_key"], maxKeyBytes, true)
		if err != nil {
			return BackendCall{}, err
		}
		doc, err := validatedWorkingContextContent(args)
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{
			"project_id": projectID, "agent_id": cfg.Identity.AgentID,
			"expected_revision": expected, "idempotency_key": key,
			"objective": doc.Objective, "verified_baseline": doc.VerifiedBaseline,
			"active_commissions": doc.ActiveCommissions, "next_actions": doc.NextActions,
			"authority_references": doc.AuthorityReferences, "blockers": doc.Blockers,
			"evidence_references": doc.EvidenceReferences, "hypotheses": doc.Hypotheses,
		}}, nil
	case "omega_bash_run":
		a := takeOnly(args, "workspace", "command",
			"project_id", "sender", "address", "owner", "identity", "uid", "gid",
			"enabled", "enable", "disable", "policy", "permissions", "limits", "limit",
			"timeout", "timeout_seconds", "max_output", "max_output_bytes",
			"path", "workspace_path", "approved_workspaces")
		for _, k := range []string{"project_id", "sender", "address", "owner", "identity", "uid", "gid",
			"enabled", "enable", "disable", "policy", "permissions", "limits", "limit",
			"timeout", "timeout_seconds", "max_output", "max_output_bytes",
			"path", "workspace_path", "approved_workspaces"} {
			if _, present := a[k]; present {
				return BackendCall{}, fmt.Errorf("%s is controlled by trusted operator remote-bash policy and cannot be supplied", k)
			}
		}
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, fmt.Errorf("remote bash requires the fixed trusted Omega/project identity")
		}
		if cfg.RemoteBash == nil {
			return BackendCall{}, fmt.Errorf("remote bash is not configured by the operator")
		}
		ws, _ := a["workspace"].(string)
		if !remoteBashLabelPattern.MatchString(ws) || noControl(ws) != nil {
			return BackendCall{}, fmt.Errorf("workspace must be an operator-approved workspace label")
		}
		approved := false
		for _, w := range cfg.RemoteBash.ApprovedWorkspaces {
			if w.Name == ws {
				approved = true
				break
			}
		}
		if !approved {
			return BackendCall{}, fmt.Errorf("workspace is not in the operator-approved remote-bash workspace list")
		}
		cmd, err := validatedRemoteBashCommand(a)
		if err != nil {
			return BackendCall{}, err
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{
			"workspace": ws, "command": cmd, "project_id": projectID,
		}}, nil
	case "omega_compaction_status":
		if err := rejectCompactionOverrides(args); err != nil {
			return BackendCall{}, err
		}
		a := takeOnly(args)
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, fmt.Errorf("compaction status requires the fixed trusted Omega/project identity")
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{
			"project_id": projectID, "agent_id": cfg.Identity.AgentID,
		}}, nil
	case "omega_compaction_dispose":
		if err := rejectCompactionOverrides(args); err != nil {
			return BackendCall{}, err
		}
		a := takeOnly(args, "wake_id", "max_batches")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, fmt.Errorf("compaction disposition requires the fixed trusted Omega/project identity")
		}
		wakeID, _ := a["wake_id"].(string)
		if !compactionWakeIDPattern.MatchString(wakeID) {
			return BackendCall{}, fmt.Errorf("wake_id must be a durable wk-<32 hex> compaction wake id")
		}
		maxBatches := defaultCompactionWakeBatches
		if v, present := a["max_batches"]; present && v != nil {
			f, ok := v.(float64)
			if !ok || f != float64(int(f)) {
				return BackendCall{}, fmt.Errorf("max_batches must be an integer")
			}
			n := int(f)
			if n < 1 || n > maxCompactionWakeBatches {
				return BackendCall{}, fmt.Errorf("max_batches out of range (1..%d)", maxCompactionWakeBatches)
			}
			maxBatches = n
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: map[string]interface{}{
			"project_id": projectID, "agent_id": cfg.Identity.AgentID,
			"wake_id": wakeID, "max_batches": maxBatches,
		}}, nil
	case "omega_logs":
		if err := rejectLogsOverrides(args); err != nil {
			return BackendCall{}, err
		}
		a := takeOnly(args, "source", "severity", "since", "until", "session", "limit", "cursor")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		projectID, err := fixedActivationProject(cfg)
		if err != nil {
			return BackendCall{}, fmt.Errorf("logs requires the fixed trusted Omega/project identity")
		}
		source, err := validatedEnum(a, "source", "all", "audit", "watchdog", "invocations", "activation", "gateway", "coordination", "mirror", "update", "scheduler-journal", "gateway-journal", "monitor-journal", "bash-local", "bash-remote", "transcripts")
		if err != nil {
			return BackendCall{}, err
		}
		if source == "" {
			source = "all"
		}
		severity, err := validatedEnum(a, "severity", "debug", "info", "warn", "error", "critical")
		if err != nil {
			return BackendCall{}, err
		}
		since, err := validateLogsTime(a["since"])
		if err != nil {
			return BackendCall{}, fmt.Errorf("since: %w", err)
		}
		until, err := validateLogsTime(a["until"])
		if err != nil {
			return BackendCall{}, fmt.Errorf("until: %w", err)
		}
		if since > 0 && until > 0 && since > until {
			return BackendCall{}, fmt.Errorf("since must not be after until")
		}
		session := ""
		if v, ok := a["session"]; ok && v != nil {
			s, ok := v.(string)
			if !ok || !logsSessionPattern.MatchString(s) || noControl(s) != nil {
				return BackendCall{}, fmt.Errorf("session must be a bounded exact identifier")
			}
			session = s
		}
		limit, err := validatedLimit(a, cfg, maxLogsLimit)
		if err != nil {
			return BackendCall{}, err
		}
		if _, present := a["limit"]; !present || a["limit"] == nil {
			limit = defaultLogsLimit
		}
		cursor := ""
		if v, ok := a["cursor"]; ok && v != nil {
			s, ok := v.(string)
			if !ok || len([]byte(s)) > maxLogsCursorBytes || noControl(s) != nil {
				return BackendCall{}, fmt.Errorf("cursor out of range")
			}
			cursor = s
		}
		params := map[string]interface{}{
			"project_id": projectID, "agent_id": cfg.Identity.AgentID,
			"source": source, "limit": limit,
		}
		if severity != "" {
			params["severity"] = severity
		}
		if since > 0 {
			params["since"] = since
		}
		if until > 0 {
			params["until"] = until
		}
		if session != "" {
			params["session"] = session
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		return BackendCall{Tool: o.BackendTool, Action: o.BackendAction, Params: params}, nil
	default:
		return BackendCall{}, fmt.Errorf("unknown operation %q (allowed: %s)", op, allowedNames())
	}
}

// validatedRemoteBashCommand bounds the command text and refuses NUL/control
// characters other than ordinary whitespace (newline, carriage return, tab).
func validatedRemoteBashCommand(a map[string]interface{}) (string, error) {
	raw, present := a["command"]
	if !present || raw == nil {
		return "", fmt.Errorf("command is required")
	}
	cmd, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("command must be a string")
	}
	if strings.TrimSpace(cmd) == "" {
		return "", fmt.Errorf("command must not be empty")
	}
	if len([]byte(cmd)) > maxRemoteBashCommandBytes {
		return "", fmt.Errorf("command exceeds %d bytes", maxRemoteBashCommandBytes)
	}
	for _, r := range cmd {
		if r == 0 || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') || r == 0x7f {
			return "", fmt.Errorf("command contains disallowed control characters")
		}
	}
	return cmd, nil
}

// CheckQueryLength enforces the configured bound before translation.
func CheckQueryLength(args map[string]interface{}, max int) error {
	if q, ok := args["query"].(string); ok && len(q) > max {
		return fmt.Errorf("query exceeds %d chars", max)
	}
	return nil
}
