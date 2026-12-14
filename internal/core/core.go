// core.go — CoreDB interface: the contract between Runtime and Core.
//
// All Runtime code (cmd/mpm, internal/core/tools) depends on this interface
// rather than *DatabaseManager. DatabaseManager satisfies the interface.
//
// Phase 2 of the Architecture Split (2026-07-07):
// extract the interface, switch consumers, keep the concrete type internal.

package internal

import (
	"context"
	"database/sql"
	"time"

	"github.com/flowbyte-com/mpm-core/seed"
	"github.com/flowbyte-com/mpm-core/synth"
)

// MaxSemanticStagesPerInvocation is the per-invocation stage
// ceiling the runaway-execution safeguard enforces. Re-exported
// from the synth package so callers outside the core package
// (e.g. cmd/mpm/synthesize_cmds.go) can refer to the same
// constant by a stable import path.
//
// 2026-09-14 tightening pass: this constant was lowered from
// 50 to 8 (per-invocation budget), aligning with the
// bounded-execution philosophy that one top-level invocation
// must be small enough to never become a large provider-cost
// event. See internal/core/synth/safeguard.go for the
// invariant and rationale.
const MaxSemanticStagesPerInvocation = synth.MaxSemanticStagesPerInvocation

// CompactBatchSize is the per-request ceiling on raw memories offered
// to the model in one synthesis call, re-exported from the compact
// package for the same reason as MaxSemanticStagesPerInvocation.
//
// The operator-facing `mpm compact` commands use it as the default
// bound for both listing and requeueing deferred rows, so the help
// text cannot drift from the behaviour the core actually applies. A
// second hard-coded 50 in the CLI would be a second thing to update
// when the context limit changes.
const CompactBatchSize = compactBatchSize

// DecisionFilter narrows the result set for ListDecisions. The zero value
// returns all active (non-superseded, non-invalidated) decisions up to the
// default page size. alpha-4 D-005.
type DecisionFilter struct {
	Status string   // "active" (default), "all", "superseded", "invalidated"
	Tags   []string // empty = no tag filter
	Limit  int      // 0 means default (50)
}

// TheoryFilter narrows the result set for ListTheories. The zero value
// returns all pending (un-resolved) theories up to the default page size.
// alpha-4 audit D-006 (theory MCP read surface).
type TheoryFilter struct {
	Status string   // "pending" (default), "all", "proven", "disproven", "resolved"
	Tags   []string // empty = no tag filter
	Limit  int      // 0 means default (50)
}

// CoreDB is the persistent-storage interface that the Agent Runtime consumes.
// DatabaseManager implements every method.
type CoreDB interface {
	// ─── Lifecycle & Connection ──────────────────────────────────────
	Close() error
	SQLDB() *sql.DB
	DBPath() string
	IsOpen() bool
	BusyRetryCount() uint64
	HealthCheck() (map[string]interface{}, error)
	InitSchema() error
	ExecTracked(query string, retries int, args ...interface{}) (sql.Result, error)
	QueryTracked(query string, args ...interface{}) (*sql.Rows, error)
	QueryRowTracked(query string, args ...interface{}) *sql.Row
	WithTx(fn func(DBNode) error) error
	WatchdogPath() string
	PoisonPhrasesPath() string
	SharedAttached() string
	RecentWatchdogOps(n int, opPrefix string) ([]WatchdogOp, error)
	NewSession() (CoreDB, error)

	// ─── Cascade Materializer ─────────────────────────────────────────
	MaterializeCascadeIntents(ctx context.Context, limit int) (MaterializationReport, error)

	// ─── Memory CRUD ─────────────────────────────────────────────────
	SaveMemory(collection, content, sessionID string, tags []string, metadata map[string]interface{}, embedding []float32, isLongTerm bool, weight float64, expiresAt ...time.Time) (string, error)
	SaveMemoryWithExtras(collection, content, sessionID string, tags []string, metadata map[string]interface{}, embedding []float32, isLongTerm bool, weight float64, referenceID, retrievalPriority, importance, createdAt string, expiresAt ...time.Time) (string, error)
	GetMemory(id string) (map[string]interface{}, error)
	GetMemoryByExternalID(sourceDB, sourceID string) (map[string]interface{}, error)
	UpdateMemory(id, content string, tags map[string]interface{}, metadata map[string]interface{}) error
	UpdateMemoryMetadata(id string, patchJSON string) error
	ShredMemory(id string) error
	ShredMemoryWithCascade(memoryID string) (map[string]interface{}, error)
	SaveMemoryWithContext(fact, collection string, tags []string, weight float64, ttl string, ac ActiveContext) (map[string]interface{}, *Memory, error)
	SaveMemoryWithContextAndSnapshot(fact, collection string, tags []string, weight float64, ttl string, ac ActiveContext, wc *WrapperContext) (map[string]interface{}, *Memory, error)
	SaveMemoryNode(node DBNode, collection, content, sessionID string, tags []string, metadata map[string]interface{}, embedding []float32, isLongTerm bool, weight float64, referenceID, retrievalPriority, importance, createdAt string, expiresAt ...time.Time) (string, error)
	// SaveMemoryNodeForInvocation is the tool-originated sibling of
	// SaveMemoryNode. Routes through the same security scanner but
	// threads ActiveContext into the audit emission so the resulting
	// system_audit_log row carries typed invocation_id / mpm_session_id
	// / framework_*_id columns. Background callers continue to use
	// SaveMemoryNode (NULL correlation, brief §17 background policy).
	SaveMemoryNodeForInvocation(collection, content, sessionID string, tags []string, metadata map[string]interface{}, embedding []float32, isLongTerm bool, weight float64, referenceID, retrievalPriority, importance, createdAt string, ac ActiveContext, expiresAt ...time.Time) (string, error)
	// SaveMemoryNodeWithInvocation is the TRANSACTION-AWARE,
	// identity-carrying form of SaveMemoryNode. It is what the recording
	// paths that write inside a WithTx block use (decision, theory
	// proposal, changelog entry, promoted scratchpad), so the artifact's
	// artifact_provenance row carries the invocation that produced it
	// (D6). SaveMemoryNode is tx-aware but carries no identity;
	// SaveMemoryNodeForInvocation carries identity but is not tx-aware.
	SaveMemoryNodeWithInvocation(node DBNode, collection, content, sessionID string, tags []string, metadata map[string]interface{}, embedding []float32, isLongTerm bool, weight float64, referenceID, retrievalPriority, importance, createdAt string, ac ActiveContext, expiresAt ...time.Time) (string, error)

	// ─── Memory Search & Query ───────────────────────────────────────
	QueryMemories(collection string, primeOnly bool, limit, offset int) ([]map[string]interface{}, error)
	SearchMemories(q, collection string, primeOnly bool, limit, offset int) ([]map[string]interface{}, error)
	HybridSearchMemories(query, collection string, limit int, scope string) ([]map[string]interface{}, error)
	HybridSearchMemoriesOutcome(query, collection string, limit int, scope string) (MemorySearchOutcome, error)
	GetMemoryStats() (map[string]interface{}, error)
	GetMemoriesForExport(collection, since, until string) ([]map[string]interface{}, error)
	GetNegativeWeightMemories() ([]map[string]interface{}, error)
	// ListChallengedMemories returns the read-only projection used
	// by `mpm challenge list` and the observational doctor check
	// (issue #20). Ordered by challenged_at ASC, id ASC. Reads
	// both local and shared tables when the shared DB is
	// attached. No write path; safe to call with a read-only
	// database handle.
	ListChallengedMemories() ([]ChallengedMemory, error)
	GetProvenTheoryForMemory(memoryID string) (map[string]interface{}, error)
	GetMemoryRevisions(memoryID string) ([]MemoryRevision, error)
	GetMemoryRevisionAtTime(memoryID string, asOf time.Time) (*MemoryRevision, error)
	GetMemoriesByRelevance(collection string, limit int) ([]map[string]interface{}, error)
	GetContextualMemories(contextTags []string, sessionContext string, limit int) ([]map[string]interface{}, error)
	VectorSearch(tier string, queryEmbedding []float32, limit int) ([]map[string]interface{}, error)
	GetSpacedReinforcementReview(daysSinceAccess, limit int) ([]map[string]interface{}, error)

	// ─── Review (spaced repetition) ───────────────────────────────────
	//
	// MemoriesDueForReview is THE review-eligibility query. The
	// operator-facing surfaces (doctor's backlog check, the dashboard's
	// readiness row, `mpm ops review`) all use it, so they cannot
	// disagree about what "due" means. CountMemoriesDueForReview is the
	// TOTAL, not a sample. RecordMemoryReview is the only way a review
	// is created — never a read, a display or a sweep.
	MemoriesDueForReview(days int, limit int) ([]ReviewCandidate, error)
	CountMemoriesDueForReview(days int) (int, error)
	RecordMemoryReview(memoryID string, decision string, note string) error
	// RecordMemoryReviewsAndApply records the review of a BATCH and
	// applies the weight change a "weaken" decision asks for, in ONE
	// transaction. The decision and the mutation are one operator act:
	// recording one without the other leaves the operator's intent
	// half applied. The batch is atomic as a unit.
	RecordMemoryReviewsAndApply(memoryIDs []string, decision string, note string) error
	MemoryReview(memoryID string) (*MemoryReviewRecord, error)

	// ─── Memory Mutations ────────────────────────────────────────────
	ReinforceMemory(id string, delta int) error
	ReinforceMemoryTool(memoryID string, delta int) (map[string]interface{}, error)
	WeakenMemory(id string, delta int) error
	WeakenMemoryTool(memoryID string, delta int) (map[string]interface{}, error)
	AdjustMemoryWeight(id string, delta int) error
	SetMemoryWeight(memoryID string, weight float64) (map[string]interface{}, error)
	SoftDeleteMemory(memoryID string) (map[string]interface{}, error)
	RestoreMemory(memoryID string) (map[string]interface{}, error)
	ChallengeMemory(memoryID string, slashAmount int, evidence string) error
	ChallengeMemoryAsync(memoryID string, evidence string)
	ChallengeAndReinforce(id string, delta int) error
	SetMemoryTTL(id string, expiresAt time.Time) error
	SnoozeMemory(memoryID string, days int) (map[string]interface{}, error)
	PromoteMemory(memoryID string) (map[string]interface{}, error)
	PatchMemoryMetadata(memoryID string, patchJSON string) (map[string]interface{}, error)
	SynthesizeMemoryFor(ctx context.Context, memoryID string) (map[string]interface{}, error)
	CompactEpistemology(ctx context.Context, force bool, ac ...ActiveContext) (*CompactEpistemologyResult, error)
	CompactEpistemologyDrain(ctx context.Context, force bool, maxBatches int, ac ...ActiveContext) (*CompactEpistemologyDrainResult, error)

	// RequeueDeferred and ListDeferred are the operator half of the
	// deferral lifecycle (compact-refusal design §3.3 R1–R5). They
	// are on the interface but deliberately NOT reachable from the
	// mpm_system compact MCP action: R1 requires an operator action,
	// and an agent able to requeue could undo a refusal on its own
	// judgement, which is the loop the design exists to close. The
	// only production caller is the operator CLI command.
	RequeueDeferred(ctx context.Context, limit int) (*RequeueResult, error)
	ListDeferred(ctx context.Context, limit int) ([]DeferredRow, error)
	PruneExpired() (int, error)
	PruneOlderThan(beforeUnixSec int64) (int, error)
	PruneNeverAccessed() (int, error)
	DecayWeights(policies map[string]DecayPolicy, intervalDays int) (int, error)
	RunSelfMaintenance(approvedIDs ...string) (map[string]interface{}, error)

	// ─── Topics ──────────────────────────────────────────────────────
	CreateTopic(name, description, fromDate, toDate string) (string, error)
	GetOrCreateTopic(name string) (string, error)
	GetTopicByName(name string) (string, error)
	GetTopic(id string) (map[string]interface{}, error)
	ListTopics() ([]map[string]interface{}, error)
	SearchTopics(q string, limit int) ([]map[string]interface{}, error)
	SearchTopicsByQuery(query string, limit int) ([]map[string]interface{}, error)
	GetTopicMemories(topicID string) ([]map[string]interface{}, error)
	GetTopicTopMemories(topicID string, limit int) ([]MemoryRef, int, error)
	AddMemoryToTopic(memoryID, topicID, role string) error
	RemoveMemoryFromTopic(memoryID, topicID string) (bool, error)
	DeleteTopic(topicID string) error
	CreateTopicWithDescription(name, description string) (string, error)
	GetMemoryTopics(memoryID string) ([]TopicRef, error)
	GetRecentUserTopics(limit int) ([]string, error)

	// ─── Lessons ─────────────────────────────────────────────────────
	// AddLesson and SaveLesson take an OPTIONAL trailing ActiveContext
	// carrying the invocation identity of the call that produced the
	// lesson. Supplied, the lesson's artifact_provenance row joins to the
	// tool_invocations row of that invocation; omitted, the row records
	// invocation_id NULL (D6).
	AddLesson(content string, lessonType LessonType, tags []string, sourceSessionID string, ac ...ActiveContext) (*Lesson, error)
	GetLesson(id string) (*Lesson, error)
	ListLessons(lessonType string) ([]*Lesson, error)
	SearchLessons(query string, limit int) ([]*Lesson, error)
	DeleteLesson(id string) error
	RestoreLesson(id string) error
	ShredLesson(id string) error
	GetLessonStats() (map[string]interface{}, error)
	SaveLesson(fact, lessonType string, tags []string, ac ...ActiveContext) (map[string]interface{}, *Lesson, error)
	SearchLessonsLimited(query string) ([]map[string]interface{}, error)
	ListLessonsFiltered(lessonType string) ([]map[string]interface{}, error)

	// ─── Lesson proposals ───────────────────────────────────────────
	// The PENDING surface for a lesson an agent has proposed and an
	// operator has not yet accepted. A proposal is NOT a lesson: it
	// lives in its own table, so it is outside every trusted retrieval
	// path until an operator promotes it. See lesson_proposals.go.
	//
	// AddLessonProposal creates a pending proposal; PromoteLessonProposal
	// and RejectLessonProposal are the OPERATOR transitions. They are
	// not reachable from the agent tool surface.
	AddLessonProposal(content string, lessonType string, tags []string, sourceIDs []string, ac ...ActiveContext) (*LessonProposal, error)
	GetLessonProposal(id string) (*LessonProposal, error)
	ListLessonProposals(status string, limit int) ([]*LessonProposal, error)
	// PromoteLessonProposal returns the lesson, the updated proposal and
	// the number of cited source nodes that were credited.
	PromoteLessonProposal(id string, ac ...ActiveContext) (*Lesson, *LessonProposal, int, error)
	RejectLessonProposal(id string) (*LessonProposal, error)

	// ─── Sessions ────────────────────────────────────────────────────
	GetLastSession() (map[string]interface{}, error)
	GetSessionMemories(sessionID string, limit int) ([]map[string]interface{}, error)
	UpdateSessionSummary(sessionID, summary string) error
	GetRecentInteractions(limit int) ([]map[string]interface{}, error)

	// ─── System Config ───────────────────────────────────────────────
	SaveSystemConfig(key, rawJSON, contentHash string, snapshotJSON string) (bool, error)
	GetSystemConfig(key string) (map[string]interface{}, error)
	DeleteSystemConfig(key string) error
	GetAllSystemConfigs() ([]map[string]interface{}, error)

	// ─── Config Helpers ────────────────────────────────────────────
	// GetConfigInt reads an integer config from system_config with env fallback.
	GetConfigInt(key string, defaultValue int) int
	GetConfigInt64(key string, defaultValue int64) int64
	GetConfigFloat64(key string, defaultValue float64) float64
	GetConfigString(key string, defaultValue string) string

	// ─── References ──────────────────────────────────────────────────
	AddReference(doc *ReferenceDoc, chunks []ReferenceChunk) error
	DeleteReference(id string) error
	GetReference(refID string) (map[string]interface{}, error)
	ListReferences(limit, offset int) ([]map[string]interface{}, error)
	SearchReferences(q string, limit int) ([]map[string]interface{}, error)
	SearchReferenceChunks(q string, limit int) ([]map[string]interface{}, error)
	SearchReferenceChunksHybrid(query string, limit int) ([]map[string]interface{}, error)
	AddReferenceFromFile(filepath, title string) (map[string]interface{}, error)
	AddReferenceFromFileWith(filepath, title string, tags []string, reason string, chunkSize int) (map[string]interface{}, error)
	// IngestReference is the single ingestion pipeline behind every
	// reference-writing surface (CLI add/import, MCP add/import).
	IngestReference(ctx context.Context, req ReferenceIngestRequest) (*ReferenceIngestResult, error)
	EmbedReferenceChunks(ctx context.Context, docID string) (embedded int, failed int, err error)
	GetReferenceDoc(docID string) (*ReferenceDocRef, error)
	GetInteractionsForDoc(docID string, limit int) ([]map[string]interface{}, error)
	GetMostUsedReferences(limit int) ([]map[string]interface{}, error)

	// ─── Changelog ──────────────────────────────────────────────
	// The changelog writers take an OPTIONAL trailing ActiveContext
	// carrying the invocation identity of the call that produced the
	// entry, so the entry's artifact_provenance row joins to the
	// tool_invocations row of that invocation (D6).
	LogChangelogEntry(fact, commitHash string, extraTags []string, ac ...ActiveContext) (string, error)
	LogChangelogEntryWithConfirmations(fact, commitHash string, extraTags []string, confirmations []ConfirmationSpec, ac ...ActiveContext) (string, error)
	LogChangelogEntryWithAssertions(fact, commitHash string, extraTags []string, confirmations []ConfirmationSpec, contradictions []ContradictionSpec, ac ...ActiveContext) (string, error)

	// ─── Cluster Proposals ───────────────────────────────────────────
	ActiveClusters() (known, unknown []ClusterProposal, err error)
	SetClusterStatus(clusterKey, status, snoozeUntil, reason string) error
	AnnotateCluster(clusterKey, annotation, reason string) error

	// ─── Evidence & Confidence ───────────────────────────────────────
	AddEvidence(in EvidenceInput) (map[string]interface{}, error)
	ListEvidence(artifactID, artifactType string) (map[string]interface{}, error)
	QueryConfidenceHistory(artifactID, artifactType string, limit int) (map[string]interface{}, error)
	QueryConfidenceChanges(filter ConfidenceChangesFilter) (map[string]interface{}, error)
	QueryConfidenceTrend(artifactID, artifactType string, windowDays int) (map[string]interface{}, error)
	QueryMemoryQuality() (map[string]interface{}, error)
	ShowConfidence(artifactID, artifactType string) (map[string]interface{}, error)
	RecomputeConfidence(artifactID, artifactType string) (map[string]interface{}, error)
	ExplainConfidence(artifactID, artifactType string) (map[string]interface{}, error)

	// ─── Audit ───────────────────────────────────────────────────────
	LogAudit(level AuditLevel, component, message, stack string, ctx AuditContext)
	QueryAuditLog(level AuditLevel, component, artifactID string, days, limit int, includeStack bool) ([]map[string]interface{}, error)
	AuditSummary() string
	PruneAuditLog(retentionDays int) (int64, error)

	// ─── Recent Activity (Stage 2 surface) ───────────────────────────
	// RecentActivity returns the bounded semantic recent-activity
	// stream (tool_invocations filtered through the canonical
	// classifiers). Read-only. See activity_classifier.go and
	// recent_activity.go for the contract.
	RecentActivity(p RecentActivityQueryParams) ([]RecentActivityEvent, error)
	// RecentActivityWithMeta is the canonical implementation. It
	// returns scan metadata (Truncated, HistoryExhausted, ScannedRows,
	// ScanLimit) alongside the events so callers can distinguish a
	// true short history from a scan-budget-truncated result. See
	// recent_activity.go for the bounded-pagination contract.
	RecentActivityWithMeta(p RecentActivityQueryParams) (RecentActivityResult, error)

	// ─── Contextual Candidates (Stage 2D surface) ─────────────────
	// GenerateContextualCandidates produces a deterministic bounded
	// candidate set answering "what from the shared cognitive state
	// might matter to the current agent". Read-only, no LLM, no
	// embeddings. The result carries structural reasons per
	// candidate. See contextual_candidates.go.
	GenerateContextualCandidates(q ContextQuery) (CandidateGenerationResult, error)

	// ─── Ingest ──────────────────────────────────────────────────────
	IngestOpenClaw(sourcePath string, batchSize int, importBatch string, dryRun bool) (*IngestStats, error)
	IngestFromAdapter(dbPath string, adapter SchemaAdapter, batchSize int, importBatch string, dryRun bool) (*IngestStats, error)
	IngestFromMarkdownFile(sourcePath, importBatch string, dryRun bool) (*MigrateStats, error)
	IngestFromJsonFile(sourcePath, importBatch string, dryRun bool) (*MigrateStats, error)
	PromoteRawMemoryBatch(importBatch string, dryRun bool) (int, error)
	GetRawMemoriesByStatus(status string, limit int) ([]*RawMemory, error)
	ResetStaleReviewing() (int, error)
	GetIngestStatus() (map[string]int, error)
	ListIngestBatches() ([]map[string]interface{}, error)
	GetExternalDBCursor(label string) (string, error)

	// ─── Epistemology ────────────────────────────────────────────────
	// The proposal writers take an OPTIONAL trailing ActiveContext
	// carrying the invocation identity of the call that produced the
	// proposal, so the proposal's artifact_provenance row joins to the
	// tool_invocations row of that invocation (D6).
	ProposeTheory(hypothesis, validationCriteria string, dependencies []string, sourceIDs []string, tags []string, ac ...ActiveContext) (map[string]interface{}, error)
	ProposeTheoryWithExtras(hypothesis, validationCriteria string, dependencies []string, sourceIDs []string, tags []string, cascadeFields map[string]interface{}, ac ...ActiveContext) (map[string]interface{}, error)
	// ProposeTheoryWithCitations is the TYPED proposal entry point: each
	// citation carries a source type, and a citation that does not
	// resolve AS THAT TYPE rejects the proposal. ProposeTheory and
	// ProposeTheoryWithExtras remain the LEGACY untyped path and are
	// unchanged.
	ProposeTheoryWithCitations(hypothesis, validationCriteria string, dependencies []string, citations []Citation, tags []string, ac ...ActiveContext) (map[string]interface{}, error)
	ResolveTheory(theoryID, conclusion, newStatus string) (map[string]interface{}, error)
	ResolveArbitrationTheory(theoryID, winnerID, conclusion string) (map[string]interface{}, error)
	ChallengeMemoryWithTheory(memoryID, evidence string) (map[string]interface{}, error)
	// Theory read symmetry (alpha-4 audit D-006): expose read paths that
	// mirror the existing decision read surface. The CLI has always been
	// able to `mpm theories` list, but the `mpm call mpm_theories`
	// machine surface only had propose/resolve — agents reading via MCP
	// could not enumerate or look up theories. contract mirrors
	// GetDecision / ListDecisions / QueryDecisions.
	GetTheory(id string) (map[string]interface{}, error)
	ListTheories(filter TheoryFilter) ([]map[string]interface{}, error)
	QueryTheories(query string, limit int) ([]map[string]interface{}, error)
	// RestoreMemoryFromChallenge resolves the challenged-theory record
	// against memoryID and clears the memory's challenged status.
	// F7-1 surface parity: previously CLI-only; now reachable through
	// the canonical agent path (mpm_memory.challenge action).
	//
	// The returned map reports the two halves separately (issue #11): the
	// memory half always succeeds, the theory half succeeds only if the
	// recorded reference matches a live theory row that challenged THIS
	// memory. `theory_resolved` / `complete` are false when it does not,
	// and `theory_status` is empty rather than asserting "disproven".
	// Callers must branch on those fields, not on a nil error. See
	// challenge_restore.go for the full contract.
	//
	// Issue #24 broadened the surface and the result map:
	//   - `memory_store` ("local" | "shared") says which memories table the
	//     challenge actually wrote, so the two Arc 1 writers (which slash
	//     `shared.memories`) and the challenge surfaces (local) restore
	//     through one entry point.
	//   - `challenge_via` echoes the writer that produced the challenge.
	//   - `weight_restored`, `retrieval_priority_restored` and
	//     `confidence_reset` say which columns were put back. A restore
	//     touches only what the challenge recorded, so these are false for
	//     a column that challenge never moved.
	//   - `theory_resolution` is one of "resolved", "not_found" or
	//     "not_applicable". The last is a COMPLETE restore for a challenge
	//     that carried no theory reference; it must not be rendered as a
	//     partial success.
	// A challenged row with no recorded baseline (the shape left by the two
	// Arc 1 writers before #24) returns an error distinct from "is not
	// challenged"; it is never reconstructed.
	RestoreMemoryFromChallenge(memoryID string) (map[string]interface{}, error)
	RecordDecision(contextText, choice, rationale, outcome string, tags []string, sourceIDs []string, ac ActiveContext) (map[string]interface{}, error)
	// SupersedeDecision records a replacement decision and marks the
	// original superseded (F9). InvalidateDecision retires a decision
	// without a replacement.
	SupersedeDecision(originalID, contextText, choice, rationale, outcome string, tags []string, sourceIDs []string, ac ActiveContext) (map[string]interface{}, error)
	InvalidateDecision(decisionID, reason string) (map[string]interface{}, error)
	// Decision read symmetry (alpha-4 D-005): expose read paths that
	// mirror the write surface so an agent that wrote a decision can
	// retrieve, list, or query it without dropping to SQL. All return
	// generic map[string]interface{} rows so they round-trip through
	// the existing tool/CLI JSON marshallers without struct-tag coupling.
	GetDecision(id string) (map[string]interface{}, error)
	ListDecisions(filter DecisionFilter) ([]map[string]interface{}, error)
	QueryDecisions(query string, limit int) ([]map[string]interface{}, error)
	QueryDecisionsWithStatus(query, statusMode string, limit int) (DecisionQueryResult, error)
	ReviewMemories(daysSinceAccess, limit int) (map[string]interface{}, error)

	// ─── Cascade provenance (Task 2) ──────────────────────────────────
	// Typed citation log so the cascade materializer can walk the
	// dependency graph for a dead source without having to scan
	// retrieval_metadata (which is observability-only and not
	// type-filtered). Empty sourceType on RecordProvenance triggers
	// resolution against the local memories/lessons tables so legacy
	// untyped IDs land with the correct type column. polarity is the
	// explicit opt-in for the positive-direction cascade feature —
	// empty string means "no polarity", which is the safe default
	// (NULL storage, discovery-skipped).
	RecordProvenance(sourceID, sourceType, downstreamID, downstreamType, eventID, polarity string) error
	ListDownstreamCitations(sourceID string, allowedTypes []string) ([]ProvenanceCitation, error)

	// ─── Cascade outbox (Task 3) ──────────────────────────────────────
	// Transactional capture of invalidation events and per-target
	// cascade intents. The outbox dedupes on (dead, downstream,
	// event) so a noisy recall turn cannot produce redundant intents
	// for the same invalidation. ListPendingCascadeIntents is the
	// materializer's working-set read; only status='pending' rows
	// surface so already-handled intents are not re-claimed.
	CreateInvalidationEvent(tx *sql.Tx, deadArtifactID, deadArtifactType, triggerEvidenceID, reason string, depth int) (string, error)
	EnqueueCascadeIntents(tx *sql.Tx, event CascadeInvalidation, targets []ProvenanceTarget) (int, error)
	ListPendingCascadeIntents(limit int) ([]CascadeIntent, error)

	// ─── Cascade invalidation hook (Task 4) ──────────────────────────
	// Transaction-aware helper that captures the evidence snapshot,
	// mints the event, discovers downstream targets, and enqueues
	// intents — all inside the supplied *sql.Tx so the root mutation
	// (theory disprove, memory shred, confidence cross) and the
	// cascade intents commit atomically. The three explicit
	// invalidation paths in Task 4 route through this single
	// integration point so a partial failure rolls back the root
	// mutation rather than diverging.
	EnqueueCascadeInvalidation(tx *sql.Tx, deadArtifactID, deadArtifactType, reason, triggerEvidenceID string, depth int) (int, error)

	// ─── Handoffs ────────────────────────────────────────────────────
	// EndSession takes an OPTIONAL trailing ActiveContext carrying the
	// invocation identity of the call that wrote the handoff, so the
	// handoff's artifact_provenance row joins to the tool_invocations row
	// of that invocation (D6).
	EndSession(sessionID, summary, endedState string, commitments, openQuestions []string, ac ...ActiveContext) (*Handoff, error)
	GetLatestHandoff() (*Handoff, error)
	GetLatestUnreadHandoff() (*Handoff, error)
	GetHandoffByID(id string) (*Handoff, error)
	GetHandoffBySessionID(sessionID string) (*Handoff, error)
	MarkHandoffRead(id, readBy string) error
	MarkLatestHandoffRead(readBy string) (*Handoff, error)
	ListHandoffs(limit int, unreadOnly bool) ([]*Handoff, error)
	PruneHandoffs(retentionDays int) (int64, error)
	DeleteHandoff(id string) (int64, error)

	// ─── Cascade Outbox ──────────────────────────────────────────────
	PruneCascadeOutbox(retentionDays int) (int64, error)

	// ─── Wakes ───────────────────────────────────────────────────────
	ScheduleWake(reason, targetTime, theoryID, createdBy string, metadata map[string]interface{}) (map[string]interface{}, error)
	CheckPendingWakes(now time.Time, kinds []string) ([]map[string]interface{}, error)
	ListScheduledWakes(includeFired, overdueOnly bool, limit int) ([]map[string]interface{}, error)
	DigestScheduledWakes(topN int) (map[string]interface{}, error)
	FireStaleFoundationWakes(deletedArtifactID string) (int, error)
	ResolveWake(wakeID, reason, resultReference string) (resolved bool, status string, err error)

	// ─── Scheduled Tasks (Agentic Cron) ─────────────────────────────
	// Recurring agentic workflows. The mpm-scheduler daemon's 60s tick
	// loop polls these via ProcessScheduledTasks, injects a standard
	// scheduled_wakes row at each fire, and rolls over next_run_at.
	UpsertScheduledTask(task ScheduledTask) error
	ListScheduledTasks() ([]ScheduledTask, error)
	DeleteScheduledTask(id string) error
	// SeedBaselineScheduledTasks is the public wrapper around the
	// Baseline Cognitive Bootstrap for scheduled tasks (registry in
	// internal/core/seed/scheduled_tasks.go, apply logic in db.go).
	// Idempotent: existing rows with the canonical stable id are
	// preserved verbatim; only the canonical rows that are absent
	// are inserted. Called by `mpm ops init tasks` and by
	// NewDatabaseManager at every production boot.
	SeedBaselineScheduledTasks() (seed.SeedTaskSummary, error)

	// ─── Arc 2: Active Dissemination ────────────────────────────────
	BroadcastMemory(memoryID string, opts BroadcastOpts) (*BroadcastReport, error)
	CheckPendingEventWakes(sessionID string) ([]EventWake, error)
	Heartbeat(sessionID, agentID, hostname string, metadata map[string]interface{}) error
	DiscoverActiveSessions() ([]ActiveSession, error)

	// ─── Directives ──────────────────────────────────────────────────
	ReadDirectives() ([]map[string]interface{}, error)
	ReadDirectivesForFramework(fw string) ([]map[string]interface{}, error)
	ProactiveRecallHint(conversationText string, maxHints int, minScore float64) ([]map[string]interface{}, error)

	// ─── GC ──────────────────────────────────────────────────────────
	RunGC(opts GCOptions) (*GCRunResult, error)

	// ─── Wake Context ────────────────────────────────────────────────
	GatherWakeContext() (WakeContextData, error)
	// GatherWakeContextReadOnly assembles wake context without consuming
	// the unread handoff — for presentation-only callers.
	GatherWakeContextReadOnly() (WakeContextData, error)
	ReadWakeContext() (string, error)
	ScratchpadOrphansSummary() (string, error)

	// ─── Global / Shared ─────────────────────────────────────────────
	QueryGlobalRules(query string, limit int, includeRetired bool) ([]map[string]interface{}, error)
	RecordGlobalRule(content string, tags []string, weight float64, provenance string) (string, error)
	RetireGlobalRule(ruleID, reason string, confirm bool) (map[string]interface{}, error)
	PromoteToGlobal(localID string) (string, error)

	// ─── Admission ───────────────────────────────────────────────────
	FindAdmissionCandidates(limit int) ([]*AdmissionCandidate, error)
	RecordAdmissionOutcome(candidate *AdmissionCandidate, result *AdmitResult, admissionModel string) error

	// ─── Misc ────────────────────────────────────────────────────────
	WipeRecord(tier, id string) error

	// ─── Skills (procedural memory) ─────────────────────────────────
	ReadSkill(nameOrID, version string) (*Skill, error)
	ListSkills(scope string) ([]SkillSummary, error)
	// SaveSkill takes no identity: it is the background/CLI path, and the
	// seed package (which cannot import internal/core) declares an
	// interface with this exact signature.
	SaveSkill(name, version, content, authorAgent string, force bool) (string, error)
	// SaveSkillWithInvocation is the identity-carrying sibling of
	// SaveSkill. The caller's ActiveContext carries the invocation
	// identity of the call that wrote the skill, so the skill's
	// artifact_provenance row joins to the tool_invocations row of that
	// invocation (D6).
	SaveSkillWithInvocation(name, version, content, authorAgent string, force bool, ac ActiveContext) (string, error)
	PromoteSkillToGlobal(skillID string, confirm bool) error
	ShredSkill(skillID string) error
	// PermanentlyShredSkill is the destructive complement of ShredSkill:
	// hard DELETE plus cascade cleanup. Not recoverable. Idempotent.
	PermanentlyShredSkill(skillID string) error
	// SkillPackageProvenance returns the package provenance object for a
	// skill (PR #222 §8.2.1, R6/T40).
	//
	// It returns (nil, nil) for a skill that owns NO package: the object
	// is absent for an ordinary single-document skill, and its absence is
	// not an error. For a packaged skill the object is MANDATORY — the
	// caller must not be able to receive package content without the
	// entrypoint's hash and scan status beside it.
	//
	// The entrypoint hash it carries is the hash of the ORIGINAL
	// entrypoint bytes, not of the derived projection.
	SkillPackageProvenance(ctx context.Context, skillID string) (*SkillPackageProvenance, error)

	// ReadSkillWithPackageProvenance reads a skill AND its package
	// provenance from ONE consistent database snapshot (PR A).
	//
	// The `read` action returns both, and they must agree: a packaged
	// skill's provenance is MANDATORY beside its body. Two independent
	// statements left a window in which a concurrent deletion could let
	// the body return with no provenance; one snapshot closes it.
	//
	// The provenance is nil for an ordinary skill — the same
	// "absent, not an error" contract SkillPackageProvenance has.
	ReadSkillWithPackageProvenance(ctx context.Context, nameOrID, version string) (*Skill, *SkillPackageProvenance, error)

	// PackageFiles lists a package's stored files — METADATA ONLY, never
	// content (PR #222 §8.5 `files`).
	//
	// The package is named by its canonical skill id, or by a name AND a
	// version; a name alone does not identify one package and is refused
	// with `selector_invalid`.
	PackageFiles(ctx context.Context, sel PackageSelector) (*PackageFileListing, error)

	// PackageReadFile reads ONE file of a package by its canonical
	// package-relative path, optionally bounded (PR #222 §8.5
	// `read_file`, §8.6).
	//
	// The bytes are re-hashed on the way out, so a stored file whose
	// bytes were mutated is refused with `content_hash_mismatch` rather
	// than returned.
	PackageReadFile(ctx context.Context, sel PackageSelector, path string, bounds PackageReadBounds) (*PackageFileContent, error)

	// PackageVerify re-hashes every stored file and reports the package's
	// integrity (PR #222 §8.5 `verify`).
	//
	// Damage is a RESULT, not an error: the caller asked whether the
	// package is sound, and the answer is a structured list of what is
	// not. Only "there is no such package", an unusable selector and a
	// substrate failure are errors.
	PackageVerify(ctx context.Context, sel PackageSelector) (*PackageVerificationResult, error)

	// ─── Retrieval metadata (Observability Layer, 2026-07-26) ─────
	// Fire-and-forget telemetry for adaptive retrieval. Called from
	// MCP read handlers and wake_context after a successful retrieval.
	// Implementations must be cheap (single-row UPSERT) and must not
	// fail the user-facing path.
	RecordRetrieval(nodeID, nodeType string) error
	RecordRetrievalSuccess(nodeID, nodeType string) error
	MarkMemoryAccessed(id string, now time.Time) error
	// RecordRetrievalDeferred records the retrieval WITHOUT blocking the
	// caller.
	//
	// It returns true when the obligation was accepted by the deferred
	// durable-write queue and false when it was not (the queue is full
	// or closed). A false return means the write was NOT queued and will
	// not happen at all — the caller owns that outcome.
	//
	// The obligation is pending until the worker lands it, so a caller
	// must not report the retrieval as recorded before the queue
	// accepts it.
	RecordRetrievalDeferred(nodeID, nodeType string) bool
	IncrementSuccess(nodeID, nodeType string) error
	GetRetrievalMetadata(nodeID string) (RetrievalMetadata, error)

	// ─── Work (Durable Intended Actions) ──────────────────────────
	AddWork(title, content, sessionID string) (*Work, error)
	GetWork(id string) (*Work, error)
	ListWorks() ([]*Work, error)
	ListAllWorks() ([]*Work, error)
	ListWorksByStatus(status string) ([]*Work, error)
	// ListWorksByStatusAndVisibility applies both query axes
	// independently: status (lifecycle) and visibility (operational
	// view). Neither is derived from the other.
	// Design: docs/library/2026-09-30-work-archive-and-purge.md §2
	ListWorksByStatusAndVisibility(status, visibility string) ([]*Work, error)
	// ResolveFrameworkModelForInvocations batch-loads framework/model
	// provenance for work history display (F16).
	ResolveFrameworkModelForInvocations(workID string, invocationIDs []string) map[string]WorkFrameworkModel
	UpdateWork(id string, status WorkStatus) (*Work, error)
	CompleteWork(id string) (*Work, error)
	CancelWork(id string) (*Work, error)
	// Thin-handler delegation targets (event-sourced, atomic projection)
	CreateWorkWithContext(title, content, sessionID string, ac ActiveContext) (*Work, error)
	CompleteWorkWithContext(workID, note string, ac ActiveContext) (*Work, error)
	CancelWorkWithContext(workID, note string, ac ActiveContext) (*Work, error)
	AddWorkNoteWithContext(workID, note string, ac ActiveContext) (*WorkEvent, error)
	ReopenWorkWithContext(workID string, ac ActiveContext) (*Work, error)
	// Archive lifecycle. ArchiveWorkWithContext is idempotent and
	// terminal-only (alreadyArchived=true, no event, when the item is
	// already archived); UnarchiveWorkWithContext is not idempotent and
	// never changes status.
	ArchiveWorkWithContext(workID, note string, ac ActiveContext) (*Work, bool, error)
	UnarchiveWorkWithContext(workID, note string, ac ActiveContext) (*Work, error)
	UpdateWorkWithContext(workID, title, content, statusStr string, ac ActiveContext) (*Work, error)
	GetActiveDirectiveIDs(framework string) []string
	// NOTE: there is deliberately no RecordGitEvidenceForWork here. It was an
	// intentionally non-operative method retained for compatibility, and it
	// has been removed: it could only ever record nothing, because the work
	// model carries no repository identity for it to name. Keeping it on an
	// agent-reachable interface advertised a capability MPM does not have.
	// Git evidence reaches a work item through the explicit observation route
	// (AddEvidence / `mpm_evidence action=add source_group=git`), which states
	// the observation as the caller's own knowledge. See docs/SPEC.md,
	// "Git evidence requires an explicitly named repository", and the
	// rationale preserved above recordGitEvidenceForWork in db.go.
	DeriveWorkVerification(workID string) (WorkVerification, error)
	// ResolveWorkContradiction is the F6-1 / T20-1 agent-facing recovery
	// path: withdraw unsubstantiated dispute evidence from a work item so
	// the verification state can re-derive to its true value. Evidence
	// rows are neutralized (expires_at set) but never deleted; the audit
	// trail remains intact.
	ResolveWorkContradiction(workID, reason string) error

	// ─── Work Events (Event-Sourced History) ────────────────────
	AppendWorkEvent(workID string, event WorkEvent, ep *EffectiveProvenance, node DBNode) (*WorkEvent, error)
	GetWorkEvents(workID string) ([]*WorkEvent, error)
	GetLatestWorkEvent(workID string) (*WorkEvent, error)
	RecomputeWorkProjection(workID string) error
}

// Compile-time assertion that *DatabaseManager satisfies CoreDB.
var _ CoreDB = (*DatabaseManager)(nil)
