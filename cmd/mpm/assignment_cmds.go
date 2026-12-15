// cmd/mpm/assignment_cmds.go — the `mpm assignment` namespace.
//
// # ONE IMPLEMENTATION, TWO DOORS
//
// The CLI and the MCP/`mpm call` surface are two doors into the SAME
// business logic: internal/core/assignment. Every verb here calls the
// service directly, and the tool handler calls the same service. There
// is no second copy of the state machine, the fence, the delegation
// bounds or the review's independence check.
//
// # THREE OPERATOR-ONLY VERBS
//
//	`mpm assignment create-project`   — creates a project identity
//	`mpm assignment create-root`      — creates the top-level work order
//	`mpm assignment record-approval`  — records an externally verified approval
//
// None is an MCP action and none is reachable through
// `mpm call`. They are absent from the registry entirely, so no agent
// dispatch path can reach them: there is no action to dispatch TO.
//
// They are not hidden behind a confirmation flag either. A boolean the
// caller sets is not a credential — it cannot distinguish "the operator
// asked for this" from "the caller decided this". A DEDICATED VERB is
// the boundary: the capability exists, and it exists only in the
// operator's own front door.
//
// # WHAT NONE OF THESE VERBS DO
//
// None of them merges a pull request, deploys, or changes any state
// outside the assignment ledger. The operator's approval RECORDS that
// the operator authorised something; it does not perform it. The
// authority to merge or deploy stays where it was: with the operator,
// in whatever tool they already use.

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/flowbyte-com/mpm-core/assignment"
	"github.com/flowbyte-com/mpm-core/dispatch"
	"github.com/flowbyte-com/mpm-core/projectbinding"
	"github.com/flowbyte-com/mpm-core/usererror"
)

// assignmentFlags is the parsed flag set of one `mpm assignment` verb.
type assignmentFlags struct {
	// identity
	id        string
	rootID    string
	parentID  string
	projectID string

	// project bindings
	dir    string
	rebind bool

	// addressing
	recipient string
	actor     string
	actorKind string

	// content
	title          string
	objective      string
	role           string
	note           string
	verdict        string
	awaitingAction string

	// the claim
	epoch        int64
	owner        string
	leaseSeconds int64

	// creation
	idempotencyKey   string
	permitted        []string
	eligible         []string
	maxDepth         int64
	maxTasks         int64
	maxConcurrency   int64
	maxResourceUnits int64
	resourceUnits    int64

	// evidence
	issueRef       string
	prRef          string
	baseSHA        string
	headSHA        string
	reviewedSHA    string
	findingsSHA256 string
	evidenceRef    string

	// supersession (operator-only recovery; §A7 sealed scope)
	attemptID            string
	replacementTitle     string
	replacementObjective string
	replacementRecipient string
	replacementUnits     int64
	reviewerTitle        string
	reviewerObjective    string
	reviewerRecipient    string
	reviewerUnits        int64
	justification        string
	requireQuiescence    bool

	// query
	states []string
	limit  int

	// approval
	action   string
	revision string
	source   string
	evidence string

	// payload is the structured instruction the assignment carries —
	// a reviewer's target, for instance. It is set by the delegation
	// that creates the assignment, because that is the only place
	// that can fix it.
	payload string

	// PR 4's dispatcher flags. They are read only by the dispatch verbs.
	// dispatchConfig is the PATH of the dispatcher's configuration file:
	// the operator's explicit switch. A missing file means the dispatcher
	// is off, so an installed binary alone never dispatches.
	dispatchConfig string

	// PR 3's execution flags. They are read only by `execute`.
	agent       string
	workspace   string
	workspaceID string
	model       string
	brief       string
	references  []string

	// output
	jsonOutput bool
}

// handleAssignment is the entry point for `mpm assignment <verb>`.
func handleAssignment(args []string) int {
	if len(args) == 0 {
		printAssignmentHelp()
		return 0
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "inbox":
		return assignmentVerb(rest, assignmentVerbInbox)
	case "show":
		return assignmentVerb(rest, assignmentVerbShow)
	case "history":
		return assignmentVerb(rest, assignmentVerbHistory)
	case "tree":
		return assignmentVerb(rest, assignmentVerbTree)
	case "deliver":
		return assignmentVerb(rest, assignmentVerbDeliver)
	case "acknowledge":
		return assignmentVerb(rest, assignmentVerbAcknowledge)
	case "accept":
		return assignmentVerb(rest, assignmentVerbAccept)
	case "refuse":
		return assignmentVerb(rest, assignmentVerbRefuse)
	case "claim":
		return assignmentVerb(rest, assignmentVerbClaim)
	case "renew":
		return assignmentVerb(rest, assignmentVerbRenew)
	case "start":
		return assignmentVerb(rest, assignmentVerbStart)
	case "complete":
		return assignmentVerb(rest, assignmentVerbComplete)
	case "delegate":
		return assignmentVerb(rest, assignmentVerbDelegate)
	case "cancel":
		return assignmentVerb(rest, assignmentVerbCancel)
	case "note":
		return assignmentVerb(rest, assignmentVerbNote)
	case "record-review":
		return assignmentVerb(rest, assignmentVerbRecordReview)
	case "handoff":
		return assignmentVerb(rest, assignmentVerbHandoff)
	case "create-project":
		return assignmentVerb(rest, assignmentVerbCreateProject)
	case "bind-project":
		return assignmentVerb(rest, assignmentVerbBindProject)
	case "unbind-project":
		return assignmentVerb(rest, assignmentVerbUnbindProject)
	case "list-bindings":
		return assignmentVerb(rest, assignmentVerbListBindings)
	case "resolve-binding":
		return assignmentVerb(rest, assignmentVerbResolveBinding)
	case "create-root":
		return assignmentVerb(rest, assignmentVerbCreateRoot)
	case "record-approval":
		return assignmentVerb(rest, assignmentVerbRecordApproval)
	case "supersede":
		return assignmentVerb(rest, assignmentVerbSupersede)
	case "execute":
		return assignmentVerb(rest, assignmentVerbExecute)
	case "capture-review-evidence":
		return assignmentVerb(rest, assignmentVerbCaptureReviewEvidence)
	case "execute-review":
		return assignmentVerb(rest, assignmentVerbExecuteReview)
	case "lineage":
		return assignmentVerb(rest, assignmentVerbLineage)
	case "dispatch":
		return assignmentVerb(rest, assignmentVerbDispatch)
	case "dispatch-status":
		return assignmentVerb(rest, assignmentVerbDispatchStatus)
	case "help", "-h", "--help":
		printAssignmentHelp()
		return 0
	default:
		usererror.Error("mpm assignment: unknown verb %q\n"+
			"available verbs: inbox, show, history, tree, lineage, deliver, acknowledge, accept,\n"+
			"  refuse, claim, renew, start, complete, delegate, cancel, note,\n"+
			"  record-review, handoff, create-project, bind-project, unbind-project,\n"+
			"  list-bindings, resolve-binding, create-root, record-approval,\n"+
			"  supersede,\n"+
			"  execute, execute-review, capture-review-evidence,\n"+
			"  dispatch, dispatch-status", sub)
		return 1
	}
}

// ── the flag parser ───────────────────────────────────────────────────────

// assignmentSplitList splits a comma-separated flag value.
//
// Go's flag package has no repeatable flag, and three of this
// namespace's flags carry a list: the operations a root permits, the
// recipients a root allows, and the states an inbox is filtered by.
// The comma-separated form is the CLI's existing convention for a
// list-valued flag (`mpm handoff write --tag a,b,c`).
func assignmentSplitList(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// assignmentListFlag is a list-valued flag that ACCUMULATES.
//
// Go's flag package overwrites a string flag's value on every Set, so
// `--permitted-operation deliver --permitted-operation accept` would
// silently keep only `accept` — and `permitted-operation` is the flag
// that says what the root permits. The comma-separated form is the
// CLI's convention and is what the help names, but a REPEATED flag
// must not lose values either.
//
// The failure was in the safe direction — a lost value narrows what
// the root permits and never widens it — but a silent narrowing is
// still a defect: the operator asked for six permitted operations and
// got one, and the work order cannot be delivered.
//
// So the flag accumulates: the comma-separated form and the repeated
// form both work, and neither loses the other's values.
type assignmentListFlag struct{ values []string }

func (f *assignmentListFlag) String() string { return strings.Join(f.values, ",") }

func (f *assignmentListFlag) Set(raw string) error {
	f.values = append(f.values, assignmentSplitList(raw)...)
	return nil
}

// assignmentParseFlags parses the flags of one verb.
//
// Every verb accepts every flag and IGNORES the ones that do not apply
// to it, rather than each verb declaring its own set. A flag set that
// differs per verb is a flag set that surprises: the operator types
// `--json` on a verb that does not take it and gets an error about a
// flag they cannot see.
//
// The registrations below are the canonical vocabulary: the CLI's
// option registry derives its accepted names from them, so an option
// added here without being registered there is caught by the drift
// test rather than by an operator.
func assignmentParseFlags(args []string) (*assignmentFlags, error) {
	fs := flag.NewFlagSet("mpm assignment", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	// The registrations below are the canonical vocabulary: the CLI's
	// option registry derives its accepted names from them, so an
	// option added here without being registered there is caught by
	// the drift test rather than by an operator.
	id := fs.String("id", "", "the assignment id")
	rootID := fs.String("root-id", "", "the root of the delegation tree")
	parentID := fs.String("parent-id", "", "the assignment being delegated from")
	projectID := fs.String("project-id", "", "the project the work belongs to; for bind-project, the cpj being registered")
	dir := fs.String("dir", "", "project binding: a local project directory or repository path")
	rebind := fs.Bool("rebind", false, "project binding: explicitly move a registered key to another project")
	recipient := fs.String("recipient", "", "the address the work is addressed to")
	actor := fs.String("actor", "", "who is writing the row (attribution, not identity)")
	actorKind := fs.String("actor-kind", "", "the kind of the writer (agent, operator, runtime)")
	title := fs.String("title", "", "the title of the work")
	objective := fs.String("objective", "", "the objective of the work")
	role := fs.String("role", "", "implementer or reviewer")
	note := fs.String("note", "", "a note recorded on the ledger")
	verdict := fs.String("verdict", "", "passed or changes_requested")
	awaitingAction := fs.String("awaiting-action", "", "the EXACT action the operator is asked to authorise")
	epoch := fs.Int64("epoch", 0, "the claim epoch the caller holds (the fence)")
	owner := fs.String("owner", "", "the holder of the lease")
	leaseSeconds := fs.Int64("lease-seconds", 0, "the length of the lease")
	idempotencyKey := fs.String("idempotency-key", "", "the key that identifies the logical assignment")
	permitted := &assignmentListFlag{}
	fs.Var(permitted, "permitted-operation",
		"the operations the root permits (comma-separated, or repeated)")
	eligible := &assignmentListFlag{}
	fs.Var(eligible, "eligible-recipient",
		"the recipients the root allows (comma-separated, or repeated)")
	maxDepth := fs.Int64("max-depth", 0, "the root's depth budget")
	maxTasks := fs.Int64("max-tasks", 0, "the root's task budget")
	maxConcurrency := fs.Int64("max-concurrency", 0, "the root's concurrency budget")
	maxResourceUnits := fs.Int64("max-resource-units", 0, "the root's resource budget")
	resourceUnits := fs.Int64("resource-units", 0, "the resource units this assignment costs")
	issueRef := fs.String("issue-ref", "", "the issue this work answers")
	prRef := fs.String("pr-ref", "", "the pull request this work produces")
	baseSHA := fs.String("base-sha", "", "the base revision of the work")
	headSHA := fs.String("head-sha", "", "the head revision of the work")
	reviewedSHA := fs.String("reviewed-sha", "", "the revision that was reviewed")
	findingsSHA256 := fs.String("findings-sha256", "", "the digest of the review's findings")
	evidenceRef := fs.String("evidence-ref", "", "a pointer to the evidence")
	justification := fs.String("justification", "", "supersede: why the original cannot proceed")
	attemptID := fs.String("attempt", "", "supersede: the exact ambiguous attempt the lineage names")
	replacementTitle := fs.String("replacement-title", "", "supersede: the replacement's title")
	replacementObjective := fs.String("replacement-objective", "", "supersede: the replacement's objective")
	replacementRecipient := fs.String("replacement-recipient", "", "supersede: the replacement's recipient")
	replacementUnits := fs.Int64("replacement-units", 0, "supersede: the replacement's resource units")
	reviewerTitle := fs.String("reviewer-title", "", "supersede: the reviewer's title")
	reviewerObjective := fs.String("reviewer-objective", "", "supersede: the reviewer's objective")
	reviewerRecipient := fs.String("reviewer-recipient", "", "supersede: the reviewer's recipient")
	reviewerUnits := fs.Int64("reviewer-units", 0, "supersede: the reviewer's resource units")
	requireQuiescence := fs.Bool("require-quiescence", true, "supersede: refuse when live claims or attempts exist elsewhere in the tree")
	states := &assignmentListFlag{}
	fs.Var(states, "state",
		"the states to filter the inbox by (comma-separated, or repeated)")
	limit := fs.Int("limit", 0, "the row limit")
	action := fs.String("action", "", "the action that was authorised")
	revision := fs.String("revision", "", "the revision the authorisation names")
	source := fs.String("source", "", "where the authorisation came from")
	evidence := fs.String("evidence", "", "the evidence pointer behind the authorisation")
	payload := fs.String("payload", "", "a JSON object stored on the assignment (e.g. the reviewer's target)")
	agent := fs.String("agent", "", "execute: the allow-listed agent definition to run")
	workspace := fs.String("workspace", "", "execute: the authorised worktree (absolute)")
	workspaceID := fs.String("workspace-id", "", "execute: a stable label for the workspace")
	model := fs.String("model", "", "execute: the runtime model, provider/model")
	brief := fs.String("brief", "", "execute-review: the bounded review brief")
	references := &assignmentListFlag{}
	fs.Var(references, "reference",
		"execute: a bounded pointer appended to the objective (comma-separated, or repeated)")
	dispatchConfig := fs.String("dispatch-config", "",
		"dispatch: the dispatcher's configuration file (a missing file means the dispatcher is off)")
	jsonOutput := fs.Bool("json", false, "emit JSON")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	return &assignmentFlags{
		dispatchConfig:       *dispatchConfig,
		id:                   *id,
		rootID:               *rootID,
		parentID:             *parentID,
		projectID:            *projectID,
		dir:                  *dir,
		rebind:               *rebind,
		recipient:            *recipient,
		actor:                *actor,
		actorKind:            *actorKind,
		title:                *title,
		objective:            *objective,
		role:                 *role,
		note:                 *note,
		verdict:              *verdict,
		awaitingAction:       *awaitingAction,
		epoch:                *epoch,
		owner:                *owner,
		leaseSeconds:         *leaseSeconds,
		idempotencyKey:       *idempotencyKey,
		permitted:            permitted.values,
		eligible:             eligible.values,
		maxDepth:             *maxDepth,
		maxTasks:             *maxTasks,
		maxConcurrency:       *maxConcurrency,
		maxResourceUnits:     *maxResourceUnits,
		resourceUnits:        *resourceUnits,
		issueRef:             *issueRef,
		prRef:                *prRef,
		baseSHA:              *baseSHA,
		headSHA:              *headSHA,
		reviewedSHA:          *reviewedSHA,
		findingsSHA256:       *findingsSHA256,
		evidenceRef:          *evidenceRef,
		attemptID:            *attemptID,
		replacementTitle:     *replacementTitle,
		replacementObjective: *replacementObjective,
		replacementRecipient: *replacementRecipient,
		replacementUnits:     *replacementUnits,
		reviewerTitle:        *reviewerTitle,
		reviewerObjective:    *reviewerObjective,
		reviewerRecipient:    *reviewerRecipient,
		reviewerUnits:        *reviewerUnits,
		justification:        *justification,
		requireQuiescence:    *requireQuiescence,
		states:               states.values,
		limit:                *limit,
		action:               *action,
		revision:             *revision,
		source:               *source,
		evidence:             *evidence,
		payload:              *payload,
		agent:                *agent,
		workspace:            *workspace,
		workspaceID:          *workspaceID,
		model:                *model,
		brief:                *brief,
		references:           references.values,
		jsonOutput:           *jsonOutput,
	}, nil
}

// assignmentParsePayload reads the --payload flag.
//
// The payload is the one part of an assignment that carries a STRUCTURED
// instruction rather than a field: a reviewer's target, for instance, is
// fixed by the delegation that creates the reviewer, and the delegation
// is the only place that can name it.
//
// A malformed payload is an error, not a silent empty object: a caller
// that meant to name a review target and spelled it wrong must not end
// up with an assignment that reviews nothing.
func assignmentParsePayload(raw string) (map[string]interface{}, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("--payload must be a JSON object: %v", err)
	}
	if out == nil {
		return nil, fmt.Errorf("--payload must be a JSON object, not null")
	}
	return out, nil
}

// projectCreation is the create-project result.
//
// The project is embedded so the JSON shape is the project's own fields
// plus `created` — a machine consumer reads the same row the service
// returned, and the flag says whether this call wrote it.
type projectCreation struct {
	*assignment.Project
	Created bool `json:"created"`
}

// ── the verb runner ───────────────────────────────────────────────────────

// assignmentVerbFn is one verb.
type assignmentVerbFn func(store *assignment.Store, f *assignmentFlags) (interface{}, error)

// assignmentVerb parses the flags, opens the store and runs the verb.
func assignmentVerb(args []string, fn assignmentVerbFn) int {
	f, err := assignmentParseFlags(args)
	if err != nil {
		usererror.Error("mpm assignment: %v", err)
		return 1
	}
	dm := getDBConcrete()
	if dm == nil {
		usererror.Error("database unavailable")
		return 1
	}
	out, err := fn(assignment.NewStore(dm), f)
	if err != nil {
		usererror.Error("mpm assignment: %v", err)
		return 1
	}
	return assignmentRender(out, f.jsonOutput)
}

// assignmentRender prints the result.
//
// The JSON shape is the ASSIGNMENT itself, so a machine consumer reads
// the same fields the service produced. The human shape is a compact
// summary; the full row is one `--json` away.
func assignmentRender(out interface{}, asJSON bool) int {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			usererror.Error("json encode failed: %v", err)
			return 1
		}
		return 0
	}
	switch v := out.(type) {
	case *projectCreation:
		state := "already exists"
		if v.Created {
			state = "created"
		}
		fmt.Printf("%s  %s\n", v.ID, state)
		if v.CreatedBy != "" {
			fmt.Printf("  created_by : %s\n", v.CreatedBy)
		}
	case *assignment.Assignment:
		fmt.Printf("%s  %s\n", v.ID, v.State)
		fmt.Printf("  title     : %s\n", v.Title)
		fmt.Printf("  recipient : %s (%s)\n", v.Recipient, v.Role)
		fmt.Printf("  epoch     : %d", v.ClaimEpoch)
		if v.Owner != "" {
			fmt.Printf("  owner: %s", v.Owner)
		}
		fmt.Println()
		if v.AwaitingAction != "" {
			fmt.Printf("  awaiting  : %s\n", v.AwaitingAction)
		}
		if v.ApprovalAction != "" {
			fmt.Printf("  approved  : %s @ %s\n", v.ApprovalAction, v.ApprovalRevision)
		}
	case *assignment.AssignmentView:
		fmt.Printf("%s  %s (effective: %s)\n", v.ID, v.State, v.EffectiveState)
		fmt.Printf("  title     : %s\n", v.Title)
		fmt.Printf("  recipient : %s (%s)\n", v.Recipient, v.Role)
		fmt.Printf("  epoch     : %d", v.ClaimEpoch)
		if v.Owner != "" {
			fmt.Printf("  owner: %s", v.Owner)
		}
		fmt.Println()
		if v.AwaitingAction != "" {
			fmt.Printf("  awaiting  : %s\n", v.AwaitingAction)
		}
		if v.ApprovalAction != "" {
			fmt.Printf("  approved  : %s @ %s\n", v.ApprovalAction, v.ApprovalRevision)
		}
	case *assignment.TreeView:
		fmt.Printf("%s  tree: %s  recovery: %s\n", v.RootID, v.Tree, v.Recovery)
		for _, a := range v.Assignments {
			fmt.Printf("  %s  %-18s %-18s %s\n", a.ID, a.State, a.EffectiveState, a.Title)
		}
		fmt.Printf("\n%d assignment(s)  %d lineage(s)\n", len(v.Assignments), len(v.Lineages))
	case *projectBindingCreation:
		state := "already registered"
		if v.Created {
			state = "registered"
		}
		fmt.Printf("%s -> %s  %s\n", v.Binding.BindingKey, v.Binding.ProjectID, state)
	case *projectbinding.Resolved:
		fmt.Printf("%s  %s\n", v.Status, v.BindingKey)
		if v.ProjectID != "" {
			fmt.Printf("  project   : %s\n", v.ProjectID)
		}
		if len(v.Candidates) > 0 {
			fmt.Printf("  candidates: %s\n", strings.Join(v.Candidates, ", "))
		}
		if v.Reason != "" {
			fmt.Printf("  reason    : %s\n", v.Reason)
		}
	case *assignment.Supersession:
		fmt.Printf("%s\n", v.ID)
		fmt.Printf("  superseded : %s (attempt %s)\n", v.SupersededTaskID, v.AttemptID)
		fmt.Printf("  replacement: %s  reviewer: %s\n", v.ReplacementTaskID, v.ReviewerTaskID)
		fmt.Printf("  by         : %s (%s)  evidence: %s\n", v.AuthorisedBy, v.AuthorityKind, v.EvidenceRef)
	case assignment.Assignment:
		return assignmentRender(&v, asJSON)
	case *assignment.AssignmentList:
		for _, a := range v.Assignments {
			fmt.Printf("%s  %-18s %-12s %s\n", a.ID, a.State, a.Recipient, a.Title)
		}
		fmt.Printf("\n%d assignment(s)\n", len(v.Assignments))
	case *dispatch.Report:
		renderDispatchReport(v)
	case *dispatch.StatusReport:
		renderDispatchStatus(v)
	case *assignment.EventList:
		for _, e := range v.Events {
			to := e.ToState
			if to == "" {
				to = "-"
			}
			fmt.Printf("%3d  %-18s %-18s %s\n", e.EventIndex, e.EventType, to, e.Note)
		}
		fmt.Printf("\n%d event(s)\n", len(v.Events))
	default:
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			usererror.Error("json encode failed: %v", err)
			return 1
		}
	}
	return 0
}

// ── the verbs ─────────────────────────────────────────────────────────────

func assignmentVerbInbox(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	items, err := store.Inbox(assignment.InboxQuery{
		Recipient: f.recipient,
		ProjectID: f.projectID,
		States:    f.states,
		Limit:     f.limit,
	})
	if err != nil {
		return nil, err
	}
	return &assignment.AssignmentList{Assignments: items}, nil
}

func assignmentVerbShow(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.View(f.id)
}

func assignmentVerbHistory(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	events, err := store.History(f.id)
	if err != nil {
		return nil, err
	}
	return &assignment.EventList{Events: events}, nil
}

func assignmentVerbTree(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	rootID := f.rootID
	if rootID == "" {
		rootID = f.id
	}
	return store.Tree(rootID)
}

func assignmentVerbLineage(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	if f.attemptID != "" && f.id != "" {
		return store.LineageByAttempt(f.id, f.attemptID)
	}
	return store.Lineage(f.id)
}

func assignmentVerbDeliver(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Deliver(assignmentFenced(f))
}

func assignmentVerbAcknowledge(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Acknowledge(assignmentFenced(f))
}

func assignmentVerbAccept(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Accept(assignmentFenced(f))
}

func assignmentVerbRefuse(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Refuse(assignmentFenced(f))
}

func assignmentVerbStart(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Start(assignmentFenced(f))
}

func assignmentVerbComplete(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Complete(assignmentFenced(f))
}

func assignmentVerbCancel(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Cancel(assignment.CancelParams{
		ID:    f.id,
		Epoch: f.epoch,
		Actor: assignmentActorFrom(f),
		Note:  f.note,
	})
}

func assignmentVerbClaim(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Claim(assignment.ClaimParams{
		ID:            f.id,
		ExpectedEpoch: f.epoch,
		Owner:         f.owner,
		LeaseSeconds:  f.leaseSeconds,
		Actor:         assignmentActorFrom(f),
	})
}

func assignmentVerbRenew(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Renew(assignment.RenewParams{
		ID:            f.id,
		ExpectedEpoch: f.epoch,
		Owner:         f.owner,
		LeaseSeconds:  f.leaseSeconds,
		Actor:         assignmentActorFrom(f),
	})
}

func assignmentVerbDelegate(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	payload, err := assignmentParsePayload(f.payload)
	if err != nil {
		return nil, err
	}
	a, _, err := store.Delegate(assignment.DelegateParams{
		ParentID:       f.parentID,
		Title:          f.title,
		Objective:      f.objective,
		Recipient:      f.recipient,
		Role:           f.role,
		IdempotencyKey: f.idempotencyKey,
		Actor:          assignmentActorFrom(f),
		ResourceUnits:  f.resourceUnits,
		IssueRef:       f.issueRef,
		PRRef:          f.prRef,
		BaseSHA:        f.baseSHA,
		HeadSHA:        f.headSHA,
		ReviewedSHA:    f.reviewedSHA,
		FindingsSHA256: f.findingsSHA256,
		EvidenceRef:    f.evidenceRef,
		Payload:        payload,
	})
	if err != nil {
		return nil, err
	}
	return a, nil
}

func assignmentVerbNote(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Note(assignment.NoteParams{
		ID:    f.id,
		Actor: assignmentActorFrom(f),
		Note:  f.note,
	})
}

func assignmentVerbRecordReview(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.RecordReviewResult(assignment.ReviewResultParams{
		ReviewerID: f.id,
		Verdict:    f.verdict,
		Epoch:      f.epoch,
		Actor:      assignmentActorFrom(f),
		Note:       f.note,
	})
}

func assignmentVerbHandoff(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.HandoffToOperator(assignment.HandoffParams{
		ID:             f.id,
		Epoch:          f.epoch,
		AwaitingAction: f.awaitingAction,
		Actor:          assignmentActorFrom(f),
		Note:           f.note,
	})
}

// assignmentVerbCreateProject is the OPERATOR's verb.
//
// It is here and not in the registry: no agent-facing action reaches it,
// so no dispatch path can create a project either.
func assignmentVerbCreateProject(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	project, created, err := store.CreateProject(
		assignment.NewLocalOperatorAuthority(assignmentOperatorName(f)),
		assignment.ProjectParams{ID: f.id})
	if err != nil {
		return nil, err
	}
	return &projectCreation{Project: project, Created: created}, nil
}

// projectBindingCreation is the operator-visible result of a binding
// registration. Created=false means the same key was already registered
// to the same project (idempotent).
type projectBindingCreation struct {
	Binding *projectbinding.Binding `json:"binding"`
	Created bool                    `json:"created"`
}

func bindingStore() (*projectbinding.Store, error) {
	dm := getDBConcrete()
	if dm == nil {
		return nil, fmt.Errorf("database unavailable")
	}
	return projectbinding.NewStore(dm), nil
}

// assignmentVerbBindProject registers a canonical directory / repository
// identity to an existing live project. It is an OPERATOR verb and is
// absent from the agent-facing tool registry.
func assignmentVerbBindProject(_ *assignment.Store, f *assignmentFlags) (interface{}, error) {
	store, err := bindingStore()
	if err != nil {
		return nil, err
	}
	binding, created, err := store.Bind(
		assignment.NewLocalOperatorAuthority(assignmentOperatorName(f)),
		f.projectID, f.dir, f.rebind)
	if err != nil {
		return nil, err
	}
	return &projectBindingCreation{Binding: binding, Created: created}, nil
}

// assignmentVerbUnbindProject withdraws the exact live registration for
// a directory. Withdrawn rows are retained, so the change is visible.
func assignmentVerbUnbindProject(_ *assignment.Store, f *assignmentFlags) (interface{}, error) {
	store, err := bindingStore()
	if err != nil {
		return nil, err
	}
	withdrawn, err := store.Unbind(
		assignment.NewLocalOperatorAuthority(assignmentOperatorName(f)), f.dir)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{"withdrawn": withdrawn, "directory": f.dir}, nil
}

// assignmentVerbListBindings lists registrations including withdrawn
// rows, so a rebind can be audited.
func assignmentVerbListBindings(_ *assignment.Store, f *assignmentFlags) (interface{}, error) {
	store, err := bindingStore()
	if err != nil {
		return nil, err
	}
	bindings, err := store.List(f.projectID)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{"bindings": bindings}, nil
}

// assignmentVerbResolveBinding is a read-only lookup, not a project
// selector: it never creates a project or an orientation.
func assignmentVerbResolveBinding(_ *assignment.Store, f *assignmentFlags) (interface{}, error) {
	store, err := bindingStore()
	if err != nil {
		return nil, err
	}
	return store.Resolve(f.dir)
}

// assignmentVerbCreateRoot is the OPERATOR's verb.
//
// It is here and not in the registry: the agent-facing surface has no
// action that reaches it, so no dispatch path can reach it either.
func assignmentVerbCreateRoot(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	payload, err := assignmentParsePayload(f.payload)
	if err != nil {
		return nil, err
	}
	a, _, err := store.CreateRoot(
		assignment.NewLocalOperatorAuthority(assignmentOperatorName(f)),
		assignment.CreateRootParams{
			ProjectID:           f.projectID,
			Title:               f.title,
			Objective:           f.objective,
			Recipient:           f.recipient,
			Role:                f.role,
			IdempotencyKey:      f.idempotencyKey,
			PermittedOperations: f.permitted,
			EligibleRecipients:  f.eligible,
			MaxDepth:            f.maxDepth,
			MaxTasks:            f.maxTasks,
			MaxConcurrency:      f.maxConcurrency,
			MaxResourceUnits:    f.maxResourceUnits,
			ResourceUnits:       f.resourceUnits,
			IssueRef:            f.issueRef,
			PRRef:               f.prRef,
			BaseSHA:             f.baseSHA,
			HeadSHA:             f.headSHA,
			ReviewedSHA:         f.reviewedSHA,
			FindingsSHA256:      f.findingsSHA256,
			EvidenceRef:         f.evidenceRef,
			Payload:             payload,
		})
	if err != nil {
		return nil, err
	}
	return a, nil
}

// assignmentVerbRecordApproval is the OPERATOR's verb.
//
// It RECORDS an approval that the operator obtained elsewhere. It does
// not authenticate it, and it does not perform whatever was approved:
// merging a pull request and deploying stay where they were.
func assignmentVerbRecordApproval(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.RecordApproval(
		assignment.NewLocalOperatorAuthority(assignmentOperatorName(f)),
		assignment.ApprovalParams{
			ID:       f.id,
			Action:   f.action,
			Revision: f.revision,
			Source:   f.source,
			Evidence: f.evidence,
			Epoch:    f.epoch,
		})
}

// assignmentVerbSupersede is the OPERATOR's recovery verb.
//
// It records an operator-authorised recovery lineage and creates the
// replacement implementer and independent reviewer that continue the
// work. The original is never rewritten: its state, epoch, owner, lease
// and ledger stay exactly as they are. Like the other operator verbs it
// is absent from the agent tool registry, so no agent-facing action can
// reach it.
func assignmentVerbSupersede(store *assignment.Store, f *assignmentFlags) (interface{}, error) {
	return store.Supersede(
		assignment.NewLocalOperatorAuthority(assignmentOperatorName(f)),
		assignment.SupersedeParams{
			SupersededID: f.id,
			AttemptID:    f.attemptID,
			Epoch:        f.epoch,
			Replacement: assignment.SupersedeTaskParams{
				Title: f.replacementTitle, Objective: f.replacementObjective,
				Recipient: f.replacementRecipient, ResourceUnits: f.replacementUnits,
				BaseSHA: f.baseSHA,
			},
			Reviewer: assignment.SupersedeTaskParams{
				Title: f.reviewerTitle, Objective: f.reviewerObjective,
				Recipient: f.reviewerRecipient, ResourceUnits: f.reviewerUnits,
			},
			EvidenceRef:       f.evidenceRef,
			Justification:     f.justification,
			RequireQuiescence: f.requireQuiescence,
		})
}

// assignmentFenced builds the fenced parameters of a transition.
func assignmentFenced(f *assignmentFlags) assignment.FencedParams {
	return assignment.FencedParams{
		ID:    f.id,
		Epoch: f.epoch,
		Actor: assignmentActorFrom(f),
		Note:  f.note,
	}
}

// assignmentActorFrom reads the attribution from the flags.
//
// The address is RECORDED, never verified. It grants nothing.
func assignmentActorFrom(f *assignmentFlags) assignment.Actor {
	kind := f.actorKind
	if kind == "" {
		kind = "agent"
	}
	return assignment.Actor{Address: f.actor, Kind: kind}
}

// assignmentOperatorName is the attribution of the operator's own verb.
//
// It is the operator's own name when they give one, and the name of the
// account the process runs as otherwise. It is RECORDED — it is not a
// credential, and it is not treated as one.
func assignmentOperatorName(f *assignmentFlags) string {
	if f.actor != "" {
		return f.actor
	}
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	return "operator"
}

// ── the help page ─────────────────────────────────────────────────────────

// printAssignmentHelp renders `mpm assignment --help`.
func printAssignmentHelp() int {
	fmt.Println(`mpm assignment — durable multi-agent assignment coordination

READ
  inbox             list the work addressed to a recipient
  show              show one assignment with its effective state
  history           show an assignment's ledger
  tree              show a delegation tree with its tree and recovery status
  lineage           show one immutable recovery lineage (by --id, or by
                    --id superseded plus --attempt)

THE WORK
  deliver           hand the work to a runtime
  acknowledge       record that the recipient has taken the work
  accept            commit to the work
  refuse            decline the work
  claim             take the fenced lease
  renew             extend the lease
  start             record that the work is under way
  complete          record that the work is finished
  delegate          create a bounded child inside the root's budgets
  cancel            withdraw the work
  note              append a ledger note
  record-review     record an independent review verdict
  handoff           hand the work to the operator's gate

EXECUTION (PR 3, explicit invocation only)
  execute           run an assignment in a contained OpenCode session
  execute-review    run an assignment's REVIEWER in its isolated sandbox
                    and capture the findings (requires --reviewed-sha)
  capture-review-evidence
                    record the reviewed revision and the findings digest a
                    HOST captured

OPERATOR ONLY
  create-project    create a project identity (cpj- + 16 lowercase hex)
  bind-project      register a local directory / repository identity to an
                    existing live project (--project-id <cpj> --dir <path>,
                    [--rebind]); several directories/repos may bind to one
                    project; a git worktree shares its repository's binding
  unbind-project    withdraw the exact registration for --dir (retained,
                    visible in list-bindings)
  list-bindings     list registrations, including withdrawn ones
  resolve-binding   read-only: bound | unbound_workspace | ambiguous_binding
                    for --dir
  create-root       create the top-level work order
  record-approval   record an externally verified approval
  supersede         record an operator-authorised recovery lineage and
                    create the replacement implementer plus reviewer;
                    the original is never rewritten

DISPATCH (PR 4, OFF unless the operator enables it)
  dispatch          perform ONE bounded dispatch pass
  dispatch-status   show what is pending, blocked and recoverable
                    --dispatch-config names the configuration file; a
                    MISSING file means the dispatcher is off

Common flags:
  --id, --root-id, --parent-id, --project-id, --recipient, --actor
  --epoch, --owner, --lease-seconds, --note, --json

Project-addressing flags:
  --dir, --rebind, --project-id
  ` + "`mpm orientation resolve --project-dir <dir>`" + ` uses the registration
  made by bind-project to supply the exact cpj id to the orientation
  resolver. A git remote, a .mpm-project-id file, a path basename and an
  unregistered cwd never select a project.

List-valued flags:
  --permitted-operation, --eligible-recipient, --state
  These accept a COMMA-SEPARATED list or the flag REPEATED, and both
  forms accumulate: no value is lost either way.

The operator-only verbs are not reachable from ` + "`mpm call`" + ` or from any
MCP tool: they are absent from the tool registry, not hidden behind a
flag. Recording an approval records that the operator authorised
something; it does not merge, deploy, or change anything else.`)
	return 0
}
