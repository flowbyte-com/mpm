package internal

// C1 decision retrieval: bounded supersession-aware seed expansion, family
// ranking and additive response metadata. Controlled by design revision 003
// (NORMATIVE-CONTRACT-INDEX.md); no schema change is required because all
// lifecycle state is already persisted in memories.tags / memories.metadata.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	c1SeedCapBase      = 4
	c1SeedCapMax       = 40
	c1ExpansionCapBase = 3
	c1ExpansionCapMax  = 64
	c1PoolCapBase      = 8
	c1PoolCapMax       = 128
	c1MaxChainDepth    = 8
	c1MaxFamilyFinal   = 2
	c1MaxPaths         = 3
	c1MaxPathsBytes    = 512
)

// DecisionQueryResult carries the boundedness diagnostics with the result rows.
type DecisionQueryResult struct {
	Rows          []map[string]interface{}
	Boundedness   map[string]interface{}
	SeedTruncated bool
}

type c1Row struct {
	id               string
	collection       string
	content          string
	tags             string
	metadata         string
	createdAt        int64
	raw              float64 // higher-is-better relevance in the row's own channel
	direct           bool
	source           string // lexical | vector | hybrid
	familyID         string
	status           string
	statusSource     string
	supersededBy     string
	replacement      string
	replacementState string
	relevanceSource  string
	paths            []string
	terminal         bool
	lead             bool
	base             map[string]interface{}
}

func c1Cap(base, factor, max int) int {
	n := base * factor
	if n > max {
		return max
	}
	return n
}

func c1StringSlice(raw string) []string {
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err == nil {
		return out
	}
	return nil
}

func c1Metadata(raw string) map[string]interface{} {
	m := map[string]interface{}{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	return m
}

func c1Project(meta map[string]interface{}) string {
	if v, ok := meta["project_id"].(string); ok {
		return v
	}
	return ""
}

// c1Lifecycle derives status and status_source from persisted state using the
// established canonical lifecycle semantics: RecordDecision writes no status
// key, and extractDecisionStatus / ListDecisions treat absent supersession and
// invalidation markers as ACTIVE. An explicitly unrecognised status is a
// genuine legacy/unknown state and is not promoted to authority.
func c1Lifecycle(meta map[string]interface{}, tags string) (status, source, supersededBy string) {
	if inv, ok := meta["invalidated"].(bool); ok && inv {
		return "invalidated", "metadata", ""
	}
	if v, ok := meta["superseded_by"].(string); ok && v != "" {
		return "superseded", "metadata", v
	}
	if sup, ok := meta["superseded"].(bool); ok && sup {
		v, _ := meta["superseded_by"].(string)
		return "superseded", "metadata", v
	}
	for _, tag := range c1StringSlice(tags) {
		if strings.HasPrefix(tag, "superseded-by:") {
			return "superseded", "tag", strings.TrimPrefix(tag, "superseded-by:")
		}
	}
	if v, ok := meta["status"].(string); ok && v != "" {
		switch v {
		case "active", "superseded", "invalidated":
			return v, "metadata", ""
		default:
			return "legacy", "metadata", ""
		}
	}
	// Absent persisted status is the normal active lifecycle for decisions
	// created through the supported public operations. status_source records
	// that the interpretation is derived from absence, not from a stored flag.
	return "active", "absent", ""
}

func c1CreatedAt(v interface{}) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

func c1Raw(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	}
	return 0
}

func c1FetchDecisionRow(db *sql.DB, id string, project string) (*c1Row, string, error) {
	var content, tags, metadata, createdAt string
	var coll string
	var sessionID, sourceDB, sourceID *string
	var promotedAt *float64
	err := db.QueryRow(`SELECT collection, content, COALESCE(tags,''), COALESCE(metadata,''), created_at,
		session_id, source_db, source_id, promoted_at FROM memories WHERE id=? AND deleted_at IS NULL`+MemoryExpireClause, id).
		Scan(&coll, &content, &tags, &metadata, &createdAt, &sessionID, &sourceDB, &sourceID, &promotedAt)
	if err == sql.ErrNoRows {
		var exists int
		if e := db.QueryRow(`SELECT 1 FROM memories WHERE id=? AND deleted_at IS NULL AND (expires_at IS NOT NULL AND expires_at <= strftime('%s','now'))`, id).Scan(&exists); e == nil && exists == 1 {
			return nil, "expired", nil
		}
		return nil, "missing", nil
	}
	if err != nil {
		return nil, "", err
	}
	if coll != "decisions" {
		return nil, "out_of_scope", nil
	}
	meta := c1Metadata(metadata)
	if project != "" && c1Project(meta) != "" && c1Project(meta) != project {
		return nil, "out_of_scope", nil
	}
	status, source, sup := c1Lifecycle(meta, tags)
	return &c1Row{
		id: id, collection: coll, content: content, tags: tags, metadata: metadata,
		createdAt: c1CreatedAt(createdAt), status: status, statusSource: source,
		supersededBy: sup,
		base:         c1BaseRow(id, coll, content, tags, meta, createdAt, sessionID, sourceDB, sourceID, promotedAt),
	}, "", nil
}

// c1BaseRow preserves the existing field set and nullability of a memory row
// whether it was reached directly or through supersession expansion.
func c1BaseRow(id, coll, content, tags string, meta map[string]interface{}, createdAt string, sessionID, sourceDB, sourceID *string, promotedAt *float64) map[string]interface{} {
	out := map[string]interface{}{
		"id": id, "collection": coll, "content": content, "tags": tags,
		"metadata": meta, "created_at": c1CreatedAt(createdAt),
		"session_id": nil, "source_db": nil, "source_id": nil, "promoted_at": nil,
	}
	if sessionID != nil {
		out["session_id"] = *sessionID
	}
	if sourceDB != nil {
		out["source_db"] = *sourceDB
	}
	if sourceID != nil {
		out["source_id"] = *sourceID
	}
	if promotedAt != nil {
		out["promoted_at"] = *promotedAt
	}
	return out
}

// c1ExpandedRows performs stages 2–5 of the C1 pipeline: relationship
// resolution, deduplicated expansion, family construction and authority-aware
// ranking. It returns rows ordered by family allocation (before final caller
// truncation) plus compact boundedness diagnostics.
func c1ExpandedRows(db *sql.DB, seeds []c1Row, statusMode string, callerLimit int) ([]c1Row, map[string]interface{}) {
	bounded := map[string]interface{}{
		"seed_cap_applied": false, "expansion_cap_applied": false,
		"pool_cap_applied": false, "depth_cap_applied": false,
	}
	seedCap := c1Cap(c1SeedCapBase, callerLimit, c1SeedCapMax)
	expCap := c1Cap(c1ExpansionCapBase, callerLimit, c1ExpansionCapMax)
	poolCap := c1Cap(c1PoolCapBase, callerLimit, c1PoolCapMax)

	// Stage 1: deduplicate seeds before consuming the seed cap.
	seen := map[string]bool{}
	uniqueSeeds := make([]c1Row, 0, len(seeds))
	for _, r := range seeds {
		if r.id == "" || seen[r.id] {
			continue
		}
		seen[r.id] = true
		uniqueSeeds = append(uniqueSeeds, r)
	}
	if len(uniqueSeeds) > seedCap {
		uniqueSeeds = uniqueSeeds[:seedCap]
		bounded["seed_cap_applied"] = true
	}
	bounded["seed_count"] = len(uniqueSeeds)

	// Stages 2–3: resolve chains and deduplicate replacement IDs before
	// consuming the expansion cap.
	expansionIDs := []string{}
	expSeen := map[string]bool{}
	familyOf := map[string]string{}
	chainOf := map[string][]string{}
	resolution := map[string]string{}
	verifiedTerminal := map[string]bool{}
	terminalStatus := map[string]string{}
	for _, seed := range uniqueSeeds {
		project := c1Project(c1Metadata(seed.metadata))
		chain := []string{}
		current := seed.id
		visited := map[string]bool{current: true}
		terminal := ""
		tstatus := ""
		blocked := ""
		for hop := 0; hop < c1MaxChainDepth; hop++ {
			row, state, err := c1FetchDecisionRow(db, current, project)
			if err != nil || row == nil {
				if state != "" {
					blocked = state
				} else {
					blocked = "ineligible"
				}
				terminal = ""
				break
			}
			chain = append(chain, row.id)
			terminal = row.id
			if row.supersededBy == "" || row.status == "active" || row.status == "invalidated" {
				switch row.status {
				case "superseded":
					blocked = "ineligible"
					terminal = ""
				case "invalidated":
					blocked = "ineligible"
					terminal = ""
				case "legacy":
					blocked = "legacy_terminal"
				case "active":
					tstatus = "current"
				}
				break
			}
			next := row.supersededBy
			if visited[next] {
				blocked = "cyclic"
				bounded["cycle_detected"] = true
				terminal = ""
				break
			}
			visited[next] = true
			current = next
			if hop == c1MaxChainDepth-1 {
				blocked = "depth_limited"
				bounded["depth_cap_applied"] = true
				terminal = ""
			}
		}
		fid := terminal
		if fid == "" {
			fid = seed.id
		}
		familyOf[seed.id] = fid
		chainOf[seed.id] = chain
		resolution[seed.id] = blocked
		terminalStatus[seed.id] = tstatus
		verifiedTerminal[seed.id] = terminal != "" && blocked == "" && tstatus == "current"
		if verifiedTerminal[seed.id] && !seen[terminal] && !expSeen[terminal] {
			expSeen[terminal] = true
			expansionIDs = append(expansionIDs, terminal)
		}
	}
	if len(expansionIDs) > expCap {
		expansionIDs = expansionIDs[:expCap]
		bounded["expansion_cap_applied"] = true
	}
	bounded["expansion_count"] = len(expansionIDs)

	// Fetch expansion rows (primary-key lookups only).
	byID := map[string]*c1Row{}
	for _, r := range uniqueSeeds {
		cp := r
		cp.replacementState = resolution[cp.id]
		if redactRelationship(cp.replacementState) {
			cp.supersededBy = ""
			cp.replacement = ""
			cp.paths = nil
			cp.terminal = false
		}
		byID[cp.id] = &cp
	}
	projectFor := map[string]string{}
	for _, r := range uniqueSeeds {
		projectFor[r.id] = c1Project(c1Metadata(r.metadata))
	}
	for _, id := range expansionIDs {
		project := ""
		for _, sid := range chainOfSeedIDs(chainOf, id) {
			project = projectFor[sid]
			break
		}
		row, state, err := c1FetchDecisionRow(db, id, project)
		if err != nil || row == nil {
			continue
		}
		if state != "" {
			continue
		}
		if row.status != "active" {
			continue
		}
		row.direct = false
		row.source = "supersession_inherited"
		row.relevanceSource = "supersession_inherited"
		row.terminal = true
		row.paths = chainOfSeedIDs(chainOf, id)
		byID[id] = row
	}

	// Stage 4: pool dedup and cap.
	pool := make([]c1Row, 0, len(byID))
	for _, r := range byID {
		pool = append(pool, *r)
	}
	if len(pool) > poolCap {
		// Deterministic ordering before pool truncation.
		sort.Slice(pool, func(i, j int) bool { return pool[i].id < pool[j].id })
		pool = pool[:poolCap]
		bounded["pool_cap_applied"] = true
	}
	bounded["pool_count"] = len(pool)

	// Family relevance: max direct raw in the family; no summing.
	familyR := map[string]float64{}
	for i := range pool {
		r := &pool[i]
		fid := familyOf[r.id]
		if fid == "" {
			if r.supersededBy != "" {
				fid = r.supersededBy
			} else {
				fid = r.id
			}
		}
		r.familyID = fid
		if r.id == fid && r.status == "active" {
			r.terminal = true
		}
		if r.direct && r.raw > familyR[fid] {
			familyR[fid] = r.raw
		}
	}
	terminalID := map[string]string{}
	for fid := range familyR {
		terminalID[fid] = fid
	}
	for i := range pool {
		r := &pool[i]
		fid := r.familyID
		if r.terminal && terminalID[fid] == fid {
			// terminal replacement is the family key itself
		}
		if !r.direct {
			r.raw = familyR[fid]
		}
		// immediate successor and terminal replacement are distinct.
		if r.status == "superseded" && (r.replacementState == "" || r.replacementState == "current") {
			if term, ok := terminalID[fid]; ok && term != r.id && term != r.supersededBy {
				r.replacement = term
				r.replacementState = "current"
			} else if term != "" && term == r.supersededBy {
				r.replacement = ""
				r.replacementState = "current"
			} else if r.replacementState == "" {
				r.replacementState = "missing"
			}
		} else if r.terminal {
			r.replacement = ""
			r.replacementState = "none"
		}
		if r.relevanceSource == "" {
			r.relevanceSource = "lexical"
		}
	}

	// Within-family ordering.
	familyMembers := map[string][]c1Row{}
	for _, r := range pool {
		familyMembers[r.familyID] = append(familyMembers[r.familyID], r)
	}
	for fid := range familyMembers {
		sort.SliceStable(familyMembers[fid], func(i, j int) bool {
			a, b := familyMembers[fid][i], familyMembers[fid][j]
			if a.terminal != b.terminal {
				return a.terminal
			}
			if a.raw != b.raw {
				return a.raw > b.raw
			}
			if a.createdAt != b.createdAt {
				return a.createdAt > b.createdAt
			}
			return a.id < b.id
		})
	}

	// Between-family ordering and two-pass allocation.
	fids := make([]string, 0, len(familyMembers))
	for fid := range familyMembers {
		fids = append(fids, fid)
	}
	sort.Slice(fids, func(i, j int) bool {
		a, b := fids[i], fids[j]
		if familyR[a] != familyR[b] {
			return familyR[a] > familyR[b]
		}
		return terminalID[a] < terminalID[b]
	})

	selected := make([]c1Row, 0, callerLimit)
	for _, fid := range fids {
		if len(selected) >= callerLimit {
			break
		}
		lead := familyMembers[fid][0]
		if !responseEligible(lead, statusMode) {
			continue
		}
		lead.lead = true
		selected = append(selected, lead)
	}
	for _, fid := range fids {
		if len(selected) >= callerLimit {
			break
		}
		if len(familyMembers[fid]) < 2 {
			continue
		}
		cand := familyMembers[fid][1]
		if !responseEligible(cand, statusMode) {
			continue
		}
		selected = append(selected, cand)
	}
	if len(pool) >= poolCap {
		bounded["truncated"] = true
	}
	return selected, bounded
}

// redactRelationship reports whether a resolution state must hide relationship
// identities from a public response. Out-of-scope, cyclic, malformed, expired
// and depth-limited chains were never verified to a current replacement.
func redactRelationship(state string) bool {
	switch state {
	case "out_of_scope", "cross_collection", "cyclic", "malformed", "ineligible", "expired", "depth_limited":
		return true
	}
	return false
}

func chainOfSeedIDs(chain map[string][]string, replacementID string) []string {
	out := []string{}
	for seed, ids := range chain {
		for _, id := range ids {
			if id == replacementID {
				out = append(out, seed)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

func responseEligible(r c1Row, statusMode string) bool {
	switch statusMode {
	case "active":
		return r.status == "active"
	case "superseded":
		return r.status == "superseded"
	case "invalidated":
		return r.status == "invalidated"
	default:
		return true
	}
}

func c1ProjectRow(r c1Row) map[string]interface{} {
	out := map[string]interface{}{}
	for k, v := range r.base {
		out[k] = v
	}
	status := r.status
	if status == "" {
		status = "legacy"
	}
	source := r.statusSource
	if source == "" {
		source = "absent"
	}
	out["status"] = status
	out["status_source"] = source
	if r.supersededBy != "" {
		out["superseded_by"] = r.supersededBy
	} else {
		out["superseded_by"] = nil
	}
	if r.replacement != "" {
		out["current_replacement"] = map[string]interface{}{"id": r.replacement, "status": "active"}
	} else {
		out["current_replacement"] = nil
	}
	if r.replacementState == "" {
		out["replacement_state"] = "none"
	} else {
		out["replacement_state"] = r.replacementState
	}
	rel := r.relevanceSource
	if rel == "" {
		rel = "lexical"
	}
	out["relevance_source"] = rel
	paths, pathTruncated := c1BoundPaths(r.paths, false)
	out["supersession_paths"] = paths
	if pathTruncated {
		out["truncated_paths"] = true
	}
	if redactRelationship(r.replacementState) {
		// Work on response-only copies; persisted metadata is never mutated.
		if tags, ok := out["tags"].(string); ok {
			kept := []string{}
			for _, tag := range c1StringSlice(tags) {
				if strings.HasPrefix(tag, "superseded-by:") {
					continue
				}
				kept = append(kept, tag)
			}
			b, _ := json.Marshal(kept)
			out["tags"] = string(b)
		}
		if meta, ok := out["metadata"].(map[string]interface{}); ok {
			clone := map[string]interface{}{}
			for k, v := range meta {
				if k == "superseded_by" {
					continue
				}
				clone[k] = v
			}
			out["metadata"] = clone
		}
		out["superseded_by"] = nil
		out["current_replacement"] = nil
		out["supersession_paths"] = []string{}
	}
	return out
}

// QueryDecisionsWithStatus is the C1 decision-query entry point. Status
// filters apply to final response eligibility; historical rows remain eligible
// as seeds so a non-lexical current replacement can be discovered.
func (dm *DatabaseManager) QueryDecisionsWithStatus(query, statusMode string, limit int) (DecisionQueryResult, error) {
	if strings.TrimSpace(query) == "" {
		return DecisionQueryResult{}, fmt.Errorf("query decisions: query is required")
	}
	switch statusMode {
	case "", "all", "active", "superseded", "invalidated":
	default:
		return DecisionQueryResult{}, fmt.Errorf("query decisions: unsupported status %q (use active|superseded|invalidated|all)", statusMode)
	}
	if statusMode == "" {
		statusMode = "all"
	}
	seedCap := c1Cap(c1SeedCapBase, limit, c1SeedCapMax)
	seedRows, seedTruncated, err := dm.SearchDecisionSeeds(query, seedCap)
	if err != nil {
		return DecisionQueryResult{}, fmt.Errorf("query decisions: %w", err)
	}

	seeds := make([]c1Row, 0, len(seedRows))
	for _, row := range seedRows {
		id, _ := row["id"].(string)
		tags, _ := row["tags"].(string)
		metadata, _ := row["metadata"].(string)
		content, _ := row["content"].(string)
		status, source, sup := c1Lifecycle(c1Metadata(metadata), tags)
		raw := normalizeBM25(c1Raw(row["_raw_fts"]))
		seeds = append(seeds, c1Row{
			id: id, collection: "decisions", content: content, tags: tags,
			metadata: metadata, createdAt: c1CreatedAt(row["created_at"]),
			raw: raw, direct: true, source: "lexical", relevanceSource: "lexical",
			status: status, statusSource: source, supersededBy: sup, base: row,
		})
	}
	selected, bounded := c1ExpandedRows(dm.db, seeds, statusMode, limit)
	if seedTruncated {
		bounded["seed_cap_applied"] = true
	}
	rows := make([]map[string]interface{}, 0, len(selected))
	for _, r := range selected {
		rows = append(rows, c1ProjectRow(r))
	}
	return DecisionQueryResult{Rows: rows, Boundedness: bounded}, nil
}

// c1HybridSource maps a HybridResult's search method to the controlled
// relevance_source enum (design correction 3: explicit enum, no shorthand).
func c1HybridSource(source string) string {
	switch source {
	case "vector":
		return "vector"
	case "hybrid":
		return "hybrid"
	default:
		return "lexical"
	}
}

func c1HybridRelevance(r HybridResult) float64 {
	switch r.Source {
	case "vector":
		return r.VectorSimilarity
	case "hybrid":
		return r.CombinedScore
	default:
		return normalizeBM25(r.FTS5Score)
	}
}

func c1HybridSeed(r HybridResult) c1Row {
	status, source, sup := c1Lifecycle(c1Metadata(r.Metadata), r.Tags)
	rel := c1HybridSource(r.Source)
	if r.C1Rank >= 0 && r.C1RelevanceSource != "" {
		rel = r.C1RelevanceSource // preserve inherited relevance across passes
	}
	return c1Row{
		id: r.ID, collection: r.Collection, content: r.Content, tags: r.Tags,
		metadata: r.Metadata, createdAt: r.CreatedAt, raw: c1HybridRelevance(r),
		direct: true, source: rel, relevanceSource: rel,
		status: status, statusSource: source, supersededBy: sup,
		base: map[string]interface{}{
			"id": r.ID, "collection": r.Collection, "content": r.Content,
			"tags": r.Tags, "metadata": c1Metadata(r.Metadata), "created_at": r.CreatedAt,
		},
	}
}

func c1ApplyHybridFields(dst *HybridResult, r c1Row) {
	dst.C1Rank = -1
	dst.C1Effective = r.raw
	dst.C1Inherited = r.relevanceSource == "supersession_inherited"
	dst.C1FamilyLead = r.lead
	dst.C1Status = r.status
	dst.C1StatusSource = r.statusSource
	dst.C1SupersededBy = r.supersededBy
	dst.C1ReplacementState = r.replacementState
	dst.C1RelevanceSource = r.relevanceSource
	dst.C1FamilyID = r.familyID
	paths, pathTruncated := c1BoundPaths(r.paths, dst.C1TruncatedPaths)
	dst.C1SupersessionPaths = paths
	dst.C1TruncatedPaths = pathTruncated
	if r.replacement != "" {
		dst.C1CurrentReplacement = map[string]interface{}{"id": r.replacement, "status": "active"}
	}
}

func c1HybridFromRow(r c1Row, cfg HybridConfig) HybridResult {
	out := HybridResult{
		ID: r.id, Content: r.content, Collection: "decisions", Tags: r.tags,
		Metadata: r.metadata, CreatedAt: r.createdAt,
		FTS5Score: 0, VectorSimilarity: 0, CombinedScore: 0,
		Source: "fts5", Origin: cfg.Origin,
	}
	c1ApplyHybridFields(&out, r)
	return out
}

// c1ApplyHybridDecisionAuthority expands decision replacements and applies
// family authority before HybridSearch's final sort/truncation. Non-decision
// rows keep their raw scores and relative order; mixed-source ordering remains
// owned by sourceRank in the existing comparator.
func c1ApplyHybridDecisionAuthority(dm *DatabaseManager, rows []HybridResult, cfg HybridConfig) ([]HybridResult, map[string]interface{}) {
	if cfg.Origin != "" && cfg.Origin != "local" {
		return rows, nil // shared-origin scope is not expanded by C1
	}
	seeds := make([]c1Row, 0, len(rows))
	byID := map[string]HybridResult{}
	decisionCount := 0
	for _, r := range rows {
		if r.Collection != "decisions" {
			continue
		}
		byID[r.ID] = r
		seeds = append(seeds, c1HybridSeed(r))
		decisionCount++
	}
	if decisionCount == 0 {
		return rows, nil
	}
	ordered, bounded := c1ExpandedRows(dm.db, seeds, "all", decisionCount+cfg.Limit)
	decisionRows := make([]HybridResult, 0, len(ordered))
	for rank, r := range ordered {
		if existing, ok := byID[r.id]; ok {
			c1ApplyHybridFields(&existing, r)
			existing.C1Rank = rank
			decisionRows = append(decisionRows, existing)
		} else {
			hr := c1HybridFromRow(r, cfg)
			hr.C1Rank = rank
			decisionRows = append(decisionRows, hr)
		}
	}
	out := make([]HybridResult, 0, len(rows)+len(decisionRows))
	used := 0
	for _, r := range rows {
		if r.Collection == "decisions" {
			if used < len(decisionRows) {
				out = append(out, decisionRows[used])
				used++
			}
			continue
		}
		out = append(out, r)
	}
	for ; used < len(decisionRows); used++ {
		out = append(out, decisionRows[used])
	}
	return out, bounded
}

// c1EnsureDecisionLeads is retained only for the Correction 001 unit
// regressions that exercise the former allocation helper. Correction 002
// removes it from both production sort boundaries: an unconditional family-lead
// reservation is a cross-type bonus and is not part of the approved contract.
func c1EnsureDecisionLeads(rows []HybridResult, limit int) []HybridResult {
	if limit <= 0 {
		return nil
	}
	out := make([]HybridResult, 0, limit)
	used := map[string]bool{}
	for _, r := range rows {
		if len(out) >= limit {
			break
		}
		if r.Collection == "decisions" && r.C1Rank >= 0 && r.C1FamilyLead {
			out = append(out, r)
			used[r.ID] = true
		}
	}
	for _, r := range rows {
		if len(out) >= limit {
			break
		}
		if used[r.ID] {
			continue
		}
		out = append(out, r)
		used[r.ID] = true
	}
	return out
}

// c1BoundPaths is the single bounded supersession-path serializer shared by
// the decision-query and generic-hybrid projections. It enforces both the
// canonical ID cap and the serialized JSON byte cap, never truncates an ID
// into a partial identifier, and never mutates the caller's slice. An upstream
// truncation indication is preserved by OR-ing it into the result.
func c1BoundPaths(paths []string, upstreamTruncated bool) ([]string, bool) {
	if paths == nil {
		return nil, upstreamTruncated
	}
	out := make([]string, len(paths))
	copy(out, paths)
	truncated := upstreamTruncated
	if len(out) > c1MaxPaths {
		out = out[:c1MaxPaths]
		truncated = true
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		// A string slice always marshals; fail closed on the bound.
		return []string{}, true
	}
	for len(encoded) > c1MaxPathsBytes && len(out) > 0 {
		out = out[:len(out)-1]
		encoded, err = json.Marshal(out)
		if err != nil {
			return []string{}, true
		}
		truncated = true
	}
	return out, truncated
}

// c1AllocateDecisionSlots reorders decision rows among the slots they already
// occupy in a base-ordered result slice. The C1 rank encodes the contract's
// two-pass allocation (family leads in R(F) order, then one additional member
// per family), so this applies authority within and between verified decision
// families while leaving every non-decision slot untouched. It is allocation,
// not a pairwise comparison: no row moves into a slot held by an ordinary
// memory, so decision authority cannot create a cross-type bonus and cannot
// make the sort relation non-transitive.
func c1AllocateDecisionSlots(rows []HybridResult) []HybridResult {
	slots := []int{}
	for i, r := range rows {
		if r.Collection == "decisions" && r.C1Rank >= 0 {
			slots = append(slots, i)
		}
	}
	if len(slots) < 2 {
		return rows
	}
	members := make([]HybridResult, 0, len(slots))
	for _, i := range slots {
		members = append(members, rows[i])
	}
	sort.Slice(members, func(i, j int) bool {
		a, b := members[i], members[j]
		if a.C1Rank != b.C1Rank {
			return a.C1Rank < b.C1Rank
		}
		return a.ID < b.ID
	})
	for k, i := range slots {
		rows[i] = members[k]
	}
	return rows
}

// c1HybridBaseLess is the canonical hybrid_search ordering relation. It is the
// exact pre-C1 comparator (mixed sources by sourceRank; same source by its raw
// score) with the contract's deterministic ID tie-break added for exact ties.
func c1HybridBaseLess(a, b HybridResult) bool {
	if a.Source != b.Source {
		return sourceRank(a.Source) > sourceRank(b.Source)
	}
	switch a.Source {
	case "fts5":
		if a.FTS5Score != b.FTS5Score {
			return a.FTS5Score < b.FTS5Score
		}
	case "vector":
		if a.VectorSimilarity != b.VectorSimilarity {
			return a.VectorSimilarity > b.VectorSimilarity
		}
	case "hybrid":
		if a.CombinedScore != b.CombinedScore {
			return a.CombinedScore > b.CombinedScore
		}
	}
	return a.ID < b.ID
}

// c1FederatedBaseLess is the canonical applySharedPremium ordering relation:
// same-source FTS5 raw BM25 first, then the blended/premium score, then weight,
// then collection. The ID tie-break only resolves otherwise identical rows.
func c1FederatedBaseLess(a, b HybridResult) bool {
	if a.Source == "fts5" && b.Source == "fts5" && a.FTS5Score != b.FTS5Score {
		return a.FTS5Score < b.FTS5Score
	}
	if a.CombinedScore != b.CombinedScore {
		return a.CombinedScore > b.CombinedScore
	}
	if a.Weight != b.Weight {
		return a.Weight > b.Weight
	}
	if a.Collection != b.Collection {
		return a.Collection < b.Collection
	}
	return a.ID < b.ID
}

// c1FinalizeHybridOrder sorts with the single coherent hybrid relation, applies
// within-family authority, then truncates. There is no global reservation for
// decision family leaders.
func c1FinalizeHybridOrder(rows []HybridResult, limit int) []HybridResult {
	sort.Slice(rows, func(i, j int) bool { return c1HybridBaseLess(rows[i], rows[j]) })
	rows = c1AllocateDecisionSlots(rows)
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows
}

// c1FinalizeFederatedOrder is the equivalent boundary for applySharedPremium.
func c1FinalizeFederatedOrder(rows []HybridResult, limit int) []HybridResult {
	sort.Slice(rows, func(i, j int) bool { return c1FederatedBaseLess(rows[i], rows[j]) })
	rows = c1AllocateDecisionSlots(rows)
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows
}

// c1HybridEffective is the deterministic total-order key. For decision rows it
// is the family relevance from the C1 ranking contract; for all other rows it
// is the row's own channel score mapped to higher-is-better.
func c1HybridEffective(r HybridResult) float64 {
	if r.Collection == "decisions" && r.C1Rank >= 0 {
		return r.C1Effective
	}
	switch r.Source {
	case "fts5":
		return normalizeBM25(r.FTS5Score)
	case "vector":
		return r.VectorSimilarity
	default:
		return r.CombinedScore
	}
}

// c1HybridLess is the single transitive total-order comparator used by every
// result construction path. It is a lexicographic tuple comparison, so it
// cannot form an ordering cycle.
func c1HybridLess(a, b HybridResult) bool {
	ae, be := c1HybridEffective(a), c1HybridEffective(b)
	if ae != be {
		return ae > be
	}
	if sourceRank(a.Source) != sourceRank(b.Source) {
		return sourceRank(a.Source) > sourceRank(b.Source)
	}
	if a.Collection == "decisions" && b.Collection == "decisions" && a.C1Rank >= 0 && b.C1Rank >= 0 && a.C1Rank != b.C1Rank {
		return a.C1Rank < b.C1Rank
	}
	return a.ID < b.ID
}
