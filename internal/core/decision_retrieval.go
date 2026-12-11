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
	Rows        []map[string]interface{}
	Boundedness map[string]interface{}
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

// c1Lifecycle derives status and status_source from persisted state only.
// Order: invalidated > superseded (metadata or legacy tag) > explicit status >
// legacy/absent. No authority is invented for absent status.
func c1Lifecycle(meta map[string]interface{}, tags string) (status, source, supersededBy string) {
	if _, ok := meta["invalidated"]; ok {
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
		}
	}
	return "legacy", "absent", ""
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
	var expires sql.NullString
	err := db.QueryRow(`SELECT collection, content, COALESCE(tags,''), COALESCE(metadata,''), created_at, CAST(expires_at AS TEXT) FROM memories WHERE id=? AND deleted_at IS NULL`, id).
		Scan(&coll, &content, &tags, &metadata, &createdAt, &expires)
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
		base: map[string]interface{}{
			"id": id, "collection": coll, "content": content, "tags": tags,
			"metadata": meta, "created_at": c1CreatedAt(createdAt),
		},
	}, "", nil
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
	for _, seed := range uniqueSeeds {
		project := c1Project(c1Metadata(seed.metadata))
		chain := []string{}
		current := seed.id
		visited := map[string]bool{current: true}
		terminal := ""
		blocked := ""
		for hop := 0; hop < c1MaxChainDepth; hop++ {
			row, state, err := c1FetchDecisionRow(db, current, project)
			if err != nil || row == nil {
				if state != "" {
					blocked = state
				}
				break
			}
			chain = append(chain, row.id)
			terminal = row.id
			if row.supersededBy == "" || row.status == "active" || row.status == "invalidated" {
				if row.status == "superseded" || row.status == "invalidated" {
					terminal = ""
				}
				break
			}
			next := row.supersededBy
			if visited[next] {
				blocked = "cyclic"
				bounded["depth_cap_applied"] = true
				break
			}
			visited[next] = true
			current = next
		}
		if len(chain) >= c1MaxChainDepth {
			bounded["depth_cap_applied"] = true
		}
		fid := terminal
		if fid == "" {
			fid = seed.id
		}
		familyOf[seed.id] = fid
		chainOf[seed.id] = chain
		if terminal != "" && !seen[terminal] && !expSeen[terminal] {
			expSeen[terminal] = true
			expansionIDs = append(expansionIDs, terminal)
		}
		seed.replacementState = blocked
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
		if r.status == "superseded" {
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
	if len(out) > c1MaxPaths {
		out = out[:c1MaxPaths]
	}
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
	paths := r.paths
	if len(paths) > c1MaxPaths {
		paths = paths[:c1MaxPaths]
	}
	serialized, _ := json.Marshal(paths)
	if len(serialized) > c1MaxPathsBytes {
		for len(serialized) > c1MaxPathsBytes && len(paths) > 0 {
			paths = paths[:len(paths)-1]
			serialized, _ = json.Marshal(paths)
		}
		out["truncated_paths"] = true
	}
	out["supersession_paths"] = paths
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
	seedRows, err := dm.SearchDecisionSeeds(query, seedCap)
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
	dst.C1Status = r.status
	dst.C1StatusSource = r.statusSource
	dst.C1SupersededBy = r.supersededBy
	dst.C1ReplacementState = r.replacementState
	dst.C1RelevanceSource = r.relevanceSource
	dst.C1SupersessionPaths = r.paths
	if r.replacement != "" {
		dst.C1CurrentReplacement = map[string]interface{}{"id": r.replacement, "status": "active"}
	}
	if len(r.paths) > c1MaxPaths {
		dst.C1SupersessionPaths = r.paths[:c1MaxPaths]
		dst.C1TruncatedPaths = true
	}
}

func c1HybridFromRow(r c1Row, cfg HybridConfig) HybridResult {
	out := HybridResult{
		ID: r.id, Content: r.content, Collection: "decisions", Tags: r.tags,
		Metadata: r.metadata, CreatedAt: r.createdAt,
		FTS5Score: 0, VectorSimilarity: 0, CombinedScore: r.raw,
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
