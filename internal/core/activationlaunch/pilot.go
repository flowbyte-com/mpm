// pilot.go — issue #317 local operator arming, lifetime budget and the
// sanitised approved-choice policy snapshot used by remote request/status
// readback.
//
// The operator launch config remains the file-based authority for workspace,
// agent, timeout and native launch choices. Arming captures its sanitised
// model/variant policy (targets, pairs, default) plus explicit bounded limits
// and a launch budget baseline into the existing system_config store inside
// one transaction together with a full-config digest. The scheduler handler
// still reads the live launch config each tick and fails closed if the
// approved policy or full config digest differs from the armed snapshot; the
// gateway-facing backend can read the sanitised armed policy even inside the
// confined gateway sandbox (the database is the only shared configuration
// visible there).
package activationlaunch

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

const (
	ConfigKeyEnabled            = "activation.enabled"
	ConfigKeyMaxInflight        = "activation.max_inflight"
	ConfigKeyMinIntervalSeconds = "activation.min_interval_seconds"
	ConfigKeyMaxQueue           = "activation.max_queue"
	ConfigKeyMaxTotalLaunches   = "activation.max_total_launches"
	ConfigKeyBudgetBaseRequests = "activation.budget_base_requests"
	ConfigKeyBudgetBaseLaunches = "activation.budget_base_launches"
	ConfigKeyArmedAt            = "activation.armed_at"
	ConfigKeyPolicy             = "activation.policy"
	ConfigKeyConfigDigest       = "activation.config_digest"

	DefaultMaxInflight        = 1
	DefaultMinIntervalSeconds = 60
	DefaultMaxQueue           = 50
	MaxPilotLaunches          = 1000
	MaxPilotInflight          = 32
	MaxPilotMinInterval       = 86400
	MaxPilotQueue             = 1000
)

// PilotSettings are the effective runtime limits read from system_config
// (with the same env fallback as the scheduler's existing GetConfigInt).
type PilotSettings struct {
	Enabled            bool  `json:"enabled"`
	MaxInflight        int   `json:"max_inflight"`
	MinIntervalSeconds int   `json:"min_interval_seconds"`
	MaxQueue           int   `json:"max_queue"`
	MaxTotalLaunches   int64 `json:"max_total_launches"`
	BudgetBaseRequests int64 `json:"budget_base_requests"`
	BudgetBaseLaunches int64 `json:"budget_base_launches"`
	ArmedAt            int64 `json:"armed_at"`
}

// BudgetStatus is the explicit lifetime launch budget for the armed pilot.
// RequestsAdmitted and LaunchesPerformed are measured relative to the
// baseline captured at arming; Used is the larger of the two so neither a
// coalesced queue nor a retry path can exceed the operator's cap.
type BudgetStatus struct {
	MaxTotalLaunches  int64 `json:"max_total_launches"`
	RequestsAdmitted  int64 `json:"requests_admitted"`
	LaunchesPerformed int64 `json:"launches_performed"`
	Used              int64 `json:"used"`
	Remaining         int64 `json:"remaining"`
	Exhausted         bool  `json:"exhausted"`
}

// PilotStatus is the operator/remote-safe status envelope for the armed
// pilot. It omits workspace paths, agent commands, prompts, binaries and
// environment; only limits, budget and approved choices are exposed.
type PilotStatus struct {
	Enabled            bool            `json:"enabled"`
	PolicySource       string          `json:"policy_source,omitempty"`
	PolicyValid        bool            `json:"policy_valid"`
	MaxInflight        int             `json:"max_inflight"`
	MinIntervalSeconds int             `json:"min_interval_seconds"`
	MaxQueue           int             `json:"max_queue"`
	MaxTotalLaunches   int64           `json:"max_total_launches"`
	ArmedAt            int64           `json:"armed_at,omitempty"`
	Budget             BudgetStatus    `json:"budget"`
	ApprovedChoices    *ApprovedPolicy `json:"approved_choices,omitempty"`
}

func normalizePilotSettings(s PilotSettings) PilotSettings {
	if s.MaxInflight < 1 {
		s.MaxInflight = DefaultMaxInflight
	}
	if s.MinIntervalSeconds < 0 {
		s.MinIntervalSeconds = DefaultMinIntervalSeconds
	}
	if s.MaxQueue < 1 {
		s.MaxQueue = DefaultMaxQueue
	}
	return s
}

// LoadPilotSettings reads effective pilot limits/budget baseline.
func LoadPilotSettings(dm core.CoreDB) PilotSettings {
	if dm == nil {
		return PilotSettings{}
	}
	return normalizePilotSettings(PilotSettings{
		Enabled:            dm.GetConfigInt(ConfigKeyEnabled, 0) != 0,
		MaxInflight:        dm.GetConfigInt(ConfigKeyMaxInflight, DefaultMaxInflight),
		MinIntervalSeconds: dm.GetConfigInt(ConfigKeyMinIntervalSeconds, DefaultMinIntervalSeconds),
		MaxQueue:           dm.GetConfigInt(ConfigKeyMaxQueue, DefaultMaxQueue),
		MaxTotalLaunches:   dm.GetConfigInt64(ConfigKeyMaxTotalLaunches, 0),
		BudgetBaseRequests: dm.GetConfigInt64(ConfigKeyBudgetBaseRequests, 0),
		BudgetBaseLaunches: dm.GetConfigInt64(ConfigKeyBudgetBaseLaunches, 0),
		ArmedAt:            dm.GetConfigInt64(ConfigKeyArmedAt, 0),
	})
}

type activationConfigQuerier interface {
	QueryRowTracked(query string, args ...interface{}) *sql.Row
}

func activationConfigRaw(q activationConfigQuerier, key string) (string, bool, error) {
	var raw string
	err := q.QueryRowTracked(`SELECT raw_json FROM system_config WHERE key = ?`, key).Scan(&raw)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return raw, true, nil
}

func activationEnvInt(key string, defaultValue int) int {
	envKey := "MPM_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
	if v := os.Getenv(envKey); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed
		}
	}
	return defaultValue
}

func activationEnvInt64(key string, defaultValue int64) int64 {
	envKey := "MPM_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
	if v := os.Getenv(envKey); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			return parsed
		}
	}
	return defaultValue
}

func activationNodeInt(q activationConfigQuerier, key string, defaultValue int) (int, error) {
	raw, present, err := activationConfigRaw(q, key)
	if err != nil {
		return 0, err
	}
	if present && raw != "" {
		var val int
		if json.Unmarshal([]byte(raw), &val) == nil {
			return val, nil
		}
	}
	return activationEnvInt(key, defaultValue), nil
}

func activationNodeInt64(q activationConfigQuerier, key string, defaultValue int64) (int64, error) {
	raw, present, err := activationConfigRaw(q, key)
	if err != nil {
		return 0, err
	}
	if present && raw != "" {
		var val int64
		if json.Unmarshal([]byte(raw), &val) == nil {
			return val, nil
		}
	}
	return activationEnvInt64(key, defaultValue), nil
}

// LoadPilotSettingsNode reads the effective pilot limits/budget baseline
// from inside a caller's transaction so admission uses the armed settings
// current at commit, not a pre-transaction snapshot that a concurrent
// re-arm may have superseded.
func LoadPilotSettingsNode(node core.DBNode) (PilotSettings, error) {
	if node == nil {
		return PilotSettings{}, errors.New("activation settings: transaction node unavailable")
	}
	enabled, err := activationNodeInt(node, ConfigKeyEnabled, 0)
	if err != nil {
		return PilotSettings{}, fmt.Errorf("activation settings: %w", err)
	}
	maxInflight, err := activationNodeInt(node, ConfigKeyMaxInflight, DefaultMaxInflight)
	if err != nil {
		return PilotSettings{}, fmt.Errorf("activation settings: %w", err)
	}
	minInterval, err := activationNodeInt(node, ConfigKeyMinIntervalSeconds, DefaultMinIntervalSeconds)
	if err != nil {
		return PilotSettings{}, fmt.Errorf("activation settings: %w", err)
	}
	maxQueue, err := activationNodeInt(node, ConfigKeyMaxQueue, DefaultMaxQueue)
	if err != nil {
		return PilotSettings{}, fmt.Errorf("activation settings: %w", err)
	}
	maxLaunches, err := activationNodeInt64(node, ConfigKeyMaxTotalLaunches, 0)
	if err != nil {
		return PilotSettings{}, fmt.Errorf("activation settings: %w", err)
	}
	baseRequests, err := activationNodeInt64(node, ConfigKeyBudgetBaseRequests, 0)
	if err != nil {
		return PilotSettings{}, fmt.Errorf("activation settings: %w", err)
	}
	baseLaunches, err := activationNodeInt64(node, ConfigKeyBudgetBaseLaunches, 0)
	if err != nil {
		return PilotSettings{}, fmt.Errorf("activation settings: %w", err)
	}
	armedAt, err := activationNodeInt64(node, ConfigKeyArmedAt, 0)
	if err != nil {
		return PilotSettings{}, fmt.Errorf("activation settings: %w", err)
	}
	return normalizePilotSettings(PilotSettings{
		Enabled: enabled != 0, MaxInflight: maxInflight, MinIntervalSeconds: minInterval,
		MaxQueue: maxQueue, MaxTotalLaunches: maxLaunches,
		BudgetBaseRequests: baseRequests, BudgetBaseLaunches: baseLaunches, ArmedAt: armedAt,
	}), nil
}

// ReadPilotBudget computes budget usage against the armed baseline.
func ReadPilotBudget(dm core.CoreDB, s PilotSettings) (BudgetStatus, error) {
	var totalRequests, totalLaunches int64
	if dm != nil {
		if err := dm.QueryRowTracked(
			`SELECT COUNT(*) FROM activation_requests`,
		).Scan(&totalRequests); err != nil {
			return BudgetStatus{}, fmt.Errorf("activation budget: count requests: %w", err)
		}
		if err := dm.QueryRowTracked(
			`SELECT COUNT(DISTINCT native_session_id) FROM activation_attempts WHERE owner = ?`,
			core.ActivationSchedulerOwner,
		).Scan(&totalLaunches); err != nil {
			return BudgetStatus{}, fmt.Errorf("activation budget: count launches: %w", err)
		}
	}
	reqUsed := totalRequests - s.BudgetBaseRequests
	if reqUsed < 0 {
		reqUsed = 0
	}
	launchUsed := totalLaunches - s.BudgetBaseLaunches
	if launchUsed < 0 {
		launchUsed = 0
	}
	used := reqUsed
	if launchUsed > used {
		used = launchUsed
	}
	out := BudgetStatus{
		MaxTotalLaunches:  s.MaxTotalLaunches,
		RequestsAdmitted:  reqUsed,
		LaunchesPerformed: launchUsed,
	}
	if s.MaxTotalLaunches > 0 {
		out.Used = used
		out.Exhausted = used >= s.MaxTotalLaunches
		out.Remaining = s.MaxTotalLaunches - used
		if out.Remaining < 0 {
			out.Remaining = 0
		}
	}
	return out, nil
}

// LoadArmedPolicy returns the sanitised policy snapshot saved by arming.
// present is false when no arm snapshot exists; malformed stored policy is
// a hard error (fail closed).
func decodeArmedPolicyRaw(raw string) (ApprovedPolicy, error) {
	if strings.TrimSpace(raw) == "" {
		return ApprovedPolicy{}, errors.New("activation policy: stored snapshot is empty")
	}
	var p ApprovedPolicy
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return ApprovedPolicy{}, fmt.Errorf("activation policy: stored snapshot is invalid: %w", err)
	}
	if err := p.Validate(); err != nil {
		return ApprovedPolicy{}, fmt.Errorf("activation policy: stored snapshot refused: %w", err)
	}
	return p, nil
}

func LoadArmedPolicy(dm core.CoreDB) (ApprovedPolicy, bool, error) {
	if dm == nil {
		return ApprovedPolicy{}, false, errors.New("activation policy: database unavailable")
	}
	cfg, err := dm.GetSystemConfig(ConfigKeyPolicy)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ApprovedPolicy{}, false, nil
		}
		return ApprovedPolicy{}, false, fmt.Errorf("activation policy: read snapshot: %w", err)
	}
	raw, _ := cfg["raw_json"].(string)
	p, derr := decodeArmedPolicyRaw(raw)
	if derr != nil {
		return ApprovedPolicy{}, false, derr
	}
	return p, true, nil
}

// LoadArmedPolicyNode reads the sanitised armed policy snapshot from inside
// the caller's transaction so request admission never selects under a policy
// superseded by a concurrent re-arm.
func LoadArmedPolicyNode(node core.DBNode) (ApprovedPolicy, bool, error) {
	if node == nil {
		return ApprovedPolicy{}, false, errors.New("activation policy: transaction node unavailable")
	}
	raw, present, err := activationConfigRaw(node, ConfigKeyPolicy)
	if err != nil {
		return ApprovedPolicy{}, false, fmt.Errorf("activation policy: read snapshot: %w", err)
	}
	if !present {
		return ApprovedPolicy{}, false, nil
	}
	p, derr := decodeArmedPolicyRaw(raw)
	if derr != nil {
		return ApprovedPolicy{}, false, derr
	}
	return p, true, nil
}

// ConfigDigest returns a deterministic digest of the complete strict
// operator launch configuration (targets, workspace/agent/timeout/prompt,
// choices/defaults and optional runtime binary). The digest is stored by
// arm only as a hash so any later live config edit — including a path,
// agent, timeout, prompt or binary change that does not alter the remote
// sanitised policy — fails closed until the operator re-arms. It contains
// no operator path or prompt text.
func ConfigDigest(cfg Config) string {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// LoadArmedConfigDigest returns the full-config digest captured by arm.
// present=false means no digest exists (a legacy snapshot without one must
// be re-armed and fails closed in the scheduler handler).
func LoadArmedConfigDigest(dm core.CoreDB) (digest string, present bool, err error) {
	if dm == nil {
		return "", false, errors.New("activation config digest: database unavailable")
	}
	cfg, gerr := dm.GetSystemConfig(ConfigKeyConfigDigest)
	if gerr != nil {
		if errors.Is(gerr, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("activation config digest: read: %w", gerr)
	}
	raw, _ := cfg["raw_json"].(string)
	raw = strings.TrimSpace(raw)
	if len(raw) != 64 {
		return "", false, errors.New("activation config digest: stored snapshot is missing or invalid")
	}
	for _, r := range raw {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return "", false, errors.New("activation config digest: stored snapshot is invalid")
		}
	}
	return raw, true, nil
}

// ConfigMatchesArmed requires both the sanitised approved policy and the
// full operator config digest to equal the armed snapshot. This is the
// scheduler's fail-closed live-config gate.
func ConfigMatchesArmed(dm core.CoreDB, cfg Config, armed ApprovedPolicy) (bool, error) {
	if !PolicyMatches(cfg, armed) {
		return false, nil
	}
	digest, present, err := LoadArmedConfigDigest(dm)
	if err != nil {
		return false, err
	}
	if !present {
		return false, nil
	}
	return digest == ConfigDigest(cfg), nil
}

// PolicyMatches reports whether the live config's sanitised approved policy
// equals an armed snapshot (remote-visible choice/default subset only). Use
// ConfigMatchesArmed for the full scheduler live-config gate.
func PolicyMatches(cfg Config, armed ApprovedPolicy) bool {
	a := cfg.Policy()
	b := canonicalPolicy(armed)
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(ab) == string(bb)
}

func canonicalPolicy(p ApprovedPolicy) ApprovedPolicy {
	out := ApprovedPolicy{Version: p.Version, Targets: map[string]ApprovedTarget{}}
	for name, t := range p.Targets {
		choices := append([]ModelChoice(nil), t.ApprovedChoices...)
		sortModelChoices(choices)
		out.Targets[name] = ApprovedTarget{
			Default:         ModelChoice{Model: t.Default.Model, Variant: NormalizedVariant(t.Default.Variant)},
			ApprovedChoices: choices,
		}
	}
	return out
}

func sortModelChoices(choices []ModelChoice) {
	for i := 1; i < len(choices); i++ {
		for j := i; j > 0; j-- {
			if choices[j-1].Model < choices[j].Model ||
				(choices[j-1].Model == choices[j].Model && choices[j-1].Variant <= choices[j].Variant) {
				break
			}
			choices[j-1], choices[j] = choices[j], choices[j-1]
		}
	}
}

// ResolvePolicyForRemote resolves the policy used by request/status
// handlers: the armed snapshot when present (readable inside the confined
// gateway sandbox from the DB), else the current launch config file when
// readable. The returned source is "armed" or "config_file".
func ResolvePolicyForRemote(dm core.CoreDB, configPath string) (ApprovedPolicy, string, error) {
	if p, present, err := LoadArmedPolicy(dm); err != nil {
		return ApprovedPolicy{}, "invalid", err
	} else if present {
		return p, "armed", nil
	}
	if strings.TrimSpace(configPath) == "" {
		configPath = DefaultConfigPath()
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return ApprovedPolicy{}, "unavailable", err
	}
	return cfg.Policy(), "config_file", nil
}

// ResolvePolicyForRemoteNode is the transaction-scoped sibling of
// ResolvePolicyForRemote used by request admission. The armed snapshot is
// read through the caller's tx node; if no armed snapshot exists it falls
// back to the strict live config file.
func ResolvePolicyForRemoteNode(node core.DBNode, configPath string) (ApprovedPolicy, string, error) {
	if p, present, err := LoadArmedPolicyNode(node); err != nil {
		return ApprovedPolicy{}, "invalid", err
	} else if present {
		return p, "armed", nil
	}
	if strings.TrimSpace(configPath) == "" {
		configPath = DefaultConfigPath()
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return ApprovedPolicy{}, "unavailable", err
	}
	return cfg.Policy(), "config_file", nil
}

// ArmParams are the explicit operator limits captured by `mpm activation arm`.
type ArmParams struct {
	MaxTotalLaunches   int64
	MaxInflight        int
	MinIntervalSeconds int
	MaxQueue           int
	Now                time.Time
}

// ArmPilot validates the config, captures the sanitised approved policy and
// writes enabled/limits/budget baseline atomically to system_config with
// read-back assertions. It is operator-only; no agent tool calls it.
func ArmPilot(dm core.CoreDB, cfg Config, p ArmParams) (PilotStatus, error) {
	if dm == nil {
		return PilotStatus{}, errors.New("activation arm: database unavailable")
	}
	if err := cfg.Validate(); err != nil {
		return PilotStatus{}, fmt.Errorf("activation arm: launch config invalid: %w", err)
	}
	if p.MaxTotalLaunches < 1 || p.MaxTotalLaunches > MaxPilotLaunches {
		return PilotStatus{}, fmt.Errorf("activation arm: max_launches must be 1..%d", MaxPilotLaunches)
	}
	if p.MaxInflight == 0 {
		p.MaxInflight = DefaultMaxInflight
	}
	if p.MaxInflight < 1 || p.MaxInflight > MaxPilotInflight {
		return PilotStatus{}, fmt.Errorf("activation arm: max_inflight must be 1..%d", MaxPilotInflight)
	}
	if p.MinIntervalSeconds < 0 || p.MinIntervalSeconds > MaxPilotMinInterval {
		return PilotStatus{}, fmt.Errorf("activation arm: min_interval_seconds must be 0..%d", MaxPilotMinInterval)
	}
	if p.MaxQueue == 0 {
		p.MaxQueue = DefaultMaxQueue
	}
	if p.MaxQueue < 1 || p.MaxQueue > MaxPilotQueue {
		return PilotStatus{}, fmt.Errorf("activation arm: max_queue must be 1..%d", MaxPilotQueue)
	}
	if p.Now.IsZero() {
		p.Now = time.Now()
	}
	policy := canonicalPolicy(cfg.Policy())
	if err := policy.Validate(); err != nil {
		return PilotStatus{}, fmt.Errorf("activation arm: approved policy invalid: %w", err)
	}
	policyRaw, err := json.Marshal(policy)
	if err != nil {
		return PilotStatus{}, fmt.Errorf("activation arm: marshal policy: %w", err)
	}

	err = dm.WithTx(func(node core.DBNode) error {
		var totalRequests, totalLaunches int64
		if err := node.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&totalRequests); err != nil {
			return fmt.Errorf("activation arm: count requests: %w", err)
		}
		if err := node.QueryRowTracked(
			`SELECT COUNT(DISTINCT native_session_id) FROM activation_attempts WHERE owner = ?`,
			core.ActivationSchedulerOwner,
		).Scan(&totalLaunches); err != nil {
			return fmt.Errorf("activation arm: count launches: %w", err)
		}
		writes := []struct {
			key string
			raw string
		}{
			{ConfigKeyEnabled, "1"},
			{ConfigKeyMaxInflight, strconv.Itoa(p.MaxInflight)},
			{ConfigKeyMinIntervalSeconds, strconv.Itoa(p.MinIntervalSeconds)},
			{ConfigKeyMaxQueue, strconv.Itoa(p.MaxQueue)},
			{ConfigKeyMaxTotalLaunches, strconv.FormatInt(p.MaxTotalLaunches, 10)},
			{ConfigKeyBudgetBaseRequests, strconv.FormatInt(totalRequests, 10)},
			{ConfigKeyBudgetBaseLaunches, strconv.FormatInt(totalLaunches, 10)},
			{ConfigKeyArmedAt, strconv.FormatInt(p.Now.Unix(), 10)},
			{ConfigKeyPolicy, string(policyRaw)},
			{ConfigKeyConfigDigest, ConfigDigest(cfg)},
		}
		for _, w := range writes {
			if err := writeActivationConfigTx(node, w.key, w.raw); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return PilotStatus{}, err
	}
	status, err := BuildPilotStatus(dm, "", policy, "armed")
	if err != nil {
		return PilotStatus{}, err
	}
	return status, nil
}

// DisarmPilot writes the local safe kill switch: activation.enabled=0.
// It preserves limits, budget history and the armed policy snapshot; it does
// not reset budgets or mutate the activation ledger/occupancy. New claims
// stop on the next scheduler tick while the flag remains 0.
func DisarmPilot(dm core.CoreDB) (PilotStatus, error) {
	if dm == nil {
		return PilotStatus{}, errors.New("activation disarm: database unavailable")
	}
	if err := dm.WithTx(func(node core.DBNode) error {
		return writeActivationConfigTx(node, ConfigKeyEnabled, "0")
	}); err != nil {
		return PilotStatus{}, err
	}
	policy, present, _ := LoadArmedPolicy(dm)
	source := ""
	if present {
		source = "armed"
	}
	return BuildPilotStatus(dm, "", policy, source)
}

// BuildPilotStatus assembles the bounded, remote-safe pilot status.
func BuildPilotStatus(dm core.CoreDB, configPath string, policy ApprovedPolicy, source string) (PilotStatus, error) {
	s := LoadPilotSettings(dm)
	budget, err := ReadPilotBudget(dm, s)
	if err != nil {
		return PilotStatus{}, err
	}
	if source == "" {
		// Resolve policy source lazily for read paths without erroring the
		// whole status if the config file is unavailable.
		p, src, perr := ResolvePolicyForRemote(dm, configPath)
		if perr == nil {
			policy, source = p, src
		} else {
			source = "unavailable"
		}
	}
	out := PilotStatus{
		Enabled:            s.Enabled,
		PolicySource:       source,
		PolicyValid:        false,
		MaxInflight:        s.MaxInflight,
		MinIntervalSeconds: s.MinIntervalSeconds,
		MaxQueue:           s.MaxQueue,
		MaxTotalLaunches:   s.MaxTotalLaunches,
		ArmedAt:            s.ArmedAt,
		Budget:             budget,
	}
	if policy.Version == 1 && len(policy.Targets) > 0 && policy.Validate() == nil {
		cp := canonicalPolicy(policy)
		out.PolicyValid = true
		out.ApprovedChoices = &cp
	}
	return out, nil
}

// ReadPilotStatusForOperator builds status and also reports whether an
// armed snapshot is present and whether the live config file matches it.
func ReadPilotStatusForOperator(dm core.CoreDB, configPath string) (PilotStatus, bool, error) {
	if dm == nil {
		return PilotStatus{}, false, errors.New("activation status: database unavailable")
	}
	if strings.TrimSpace(configPath) == "" {
		configPath = DefaultConfigPath()
	}
	// The local operator status path shares the strict launch-config object
	// refusal: an invalid/missing/non-regular/symlink/loose config cannot be
	// presented as a validated status. Remote readback uses the armed DB
	// snapshot via BuildPilotStatus and is intentionally independent of the
	// host launch-config file inside the confined gateway.
	cfg, cerr := LoadConfig(configPath)
	if cerr != nil {
		return PilotStatus{}, false, fmt.Errorf("activation status: %w", cerr)
	}
	armed, present, aerr := LoadArmedPolicy(dm)
	if aerr != nil {
		return PilotStatus{}, false, fmt.Errorf("activation status: armed operator policy: %w", aerr)
	}
	status, err := BuildPilotStatus(dm, configPath, ApprovedPolicy{}, "")
	if err != nil {
		return PilotStatus{}, false, err
	}
	matches := false
	if present {
		matches, _ = ConfigMatchesArmed(dm, cfg, armed)
	}
	return status, matches, nil
}

func writeActivationConfigTx(node core.DBNode, key, rawJSON string) error {
	sum := sha256.Sum256([]byte(key + "\x00" + rawJSON))
	hash := hex.EncodeToString(sum[:])
	if _, err := node.ExecTracked(
		`INSERT INTO system_config (key, raw_json, content_hash, updated_at, config_snapshot)
		 VALUES (?, ?, ?, CAST(strftime('%s','now') AS INTEGER), NULL)
		 ON CONFLICT(key) DO UPDATE SET
		   raw_json = excluded.raw_json,
		   content_hash = excluded.content_hash,
		   updated_at = excluded.updated_at,
		   config_snapshot = NULL`,
		5, key, rawJSON, hash,
	); err != nil {
		return fmt.Errorf("activation config write %s: %w", key, err)
	}
	var readRaw string
	if err := node.QueryRowTracked(`SELECT raw_json FROM system_config WHERE key = ?`, key).Scan(&readRaw); err != nil {
		return fmt.Errorf("activation config read-back %s: %w", key, err)
	}
	if readRaw != rawJSON {
		return fmt.Errorf("activation config read-back mismatch for %s", key)
	}
	return nil
}
