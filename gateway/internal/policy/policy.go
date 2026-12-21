// Package policy is the gateway capability boundary.
//
// Exactly the approved read operations exist. Validation is strict: unknown
// tools, unknown fields, wrong types, and out-of-range values are refused
// before anything reaches the backend. Translation maps each gateway
// operation to one explicit (tool, action, params) backend call.
package policy

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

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

func queryProps() map[string]interface{} {
	return map[string]interface{}{
		"query": strProp("Bounded free-text query (1..N chars)."),
		"limit": intProp("Maximum results (1..25).", 1, 25),
	}
}

var (
	idPattern                = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	recordIDPattern          = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	messageIDPattern         = regexp.MustCompile(`^msg-[0-9a-f]{16}$`)
	typedRefPattern          = regexp.MustCompile(`^mpm://(memory|work|lesson|theory|blob|assignment|handoff)/[A-Za-z0-9_-]{1,128}$`)
	httpsRefPattern          = regexp.MustCompile(`^https://[^\s<>]+$`)
	activationProjectPattern = regexp.MustCompile(`^cpj-[0-9a-f]{16}$`)
	activationRequestPattern = regexp.MustCompile(`^req-[0-9a-f]{16}$`)
	activationTargetPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	activationModelPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/+=@~-]{0,255}$`)
	activationVariantPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	remoteBashLabelPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

const maxRemoteBashCommandBytes = 4096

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
	{Name: "omega_pigeonhole_check", Description: "List Omega's own durable inbox envelopes (non-destructive).", BackendTool: "mpm_pigeonhole", BackendAction: "check", Props: map[string]interface{}{"limit": intProp("Page size (1..100).", 1, 100), "cursor": strProp("Opaque operation-scoped cursor.")}, Required: []string{}},
	{Name: "omega_pigeonhole_read", Description: "Read one message addressed to Omega (first-read attribution).", BackendTool: "mpm_pigeonhole", BackendAction: "read", Props: map[string]interface{}{"message_id": strProp("Durable msg-<16 hex> identifier.")}, Required: []string{"message_id"}},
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
		"target":          strProp("Operator-registered logical target (alpha/bravo/charlie/delta when configured; omega is reserved and refused)."),
		"reason":          strProp("Bounded request reason (1..128 bytes)."),
		"idempotency_key": strProp("Stable retry key (1..128 bytes); conflicting reuse is refused."),
		"model":           strProp("Optional operator-approved provider/model from status readback; must be supplied with variant."),
		"variant":         strProp("Optional operator-approved native OpenCode model variant (e.g. default, low, high, max); must be supplied with model."),
	}, Required: []string{"message_id", "target", "reason", "idempotency_key"}},
	{Name: "omega_activation_status", Description: "Read-only bounded activation status: armed pilot limits/budget and approved model+variant choices/defaults, or the exact request/attempt identity, receipt and truthful queued barriers for a req- receipt.", BackendTool: "mpm_activation", BackendAction: "status", Props: map[string]interface{}{
		"receipt": strProp("Optional exact req-<16 hex> receipt; omit to read armed pilot policy, approved choices/defaults and budget."),
	}, Required: []string{}},
	// Issue #327 restricted remote Bash. Fixed Omega/project identity comes
	// from trusted config; the operator owns identity, approved workspace
	// labels, limits and enablement. Remote callers only run a bounded command
	// in one approved workspace and can never change policy or controls.
	{Name: "omega_bash_run", Description: "Run one bounded bash command in an operator-approved workspace under restricted remote-bash isolation (fixed Omega identity; no enable/disable, policy, limit or identity control).", BackendTool: "mpm_remote_bash", BackendAction: "run", Props: map[string]interface{}{
		"workspace": strProp("Operator-approved workspace label (not a path)."),
		"command":   strProp("Bounded bash command string."),
	}, Required: []string{"workspace", "command"}},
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
		a := takeOnly(args, "limit", "cursor")
		if err := rejectUnknown(a); err != nil {
			return BackendCall{}, err
		}
		limit, err := validatedLimit(a, cfg, 100)
		if err != nil {
			return BackendCall{}, err
		}
		cursor, err := validatedCursor(a)
		if err != nil {
			return BackendCall{}, err
		}
		params := map[string]interface{}{"project_id": cfg.Identity.ProjectID, "address": cfg.Identity.Address, "limit": limit}
		if cursor != "" {
			params["cursor"] = cursor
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
