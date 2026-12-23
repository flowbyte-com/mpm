// activationlaunch/config.go — RCN-003B3/issue #317 operator-controlled
// launch configuration.
//
// The config is a fixed, strict, operator-owned JSON file. It is not part
// of the activation request or correspondence: targets, workspaces, agent
// definitions, approved model+native-variant choices, timeouts and optional
// bootstrap prompts come only from this file (or the fixed minimal default
// prompt). A missing or invalid file fails closed: no activation is claimed
// or launched.
//
// Model selection vocabulary:
//   - A legacy target with a single `"model"` (and optional `"variant"`)
//     remains valid; it is normalised to one approved choice whose default
//     variant is the native model default ("default").
//   - New targets declare `"approved_choices"`: an explicit list of
//     model+variant pairs with exactly one marked `"default": true`.
//     Callers may select only an exact approved pair, or omit both fields
//     to receive the target default. Model and variant are never separate
//     unrestricted allowlists.
package activationlaunch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/config"
)

const (
	// EnvConfigPath names an operator-supplied launch configuration path.
	// It is read by the scheduler when the activation handler is enabled.
	EnvConfigPath = "MPM_ACTIVATION_LAUNCH_CONFIG"
	// DefaultConfigFileName is the canonical file inside the MPM data root.
	DefaultConfigFileName = "activation-launch.json"

	MaxAgentBytes           = 64
	MaxTargetBytes          = 64
	MaxModelBytes           = 256
	MaxVariantBytes         = 64
	MaxApprovedChoices      = 32
	MaxBootstrapPromptBytes = 4096
	MaxTimeoutSeconds       = 86400
)

var (
	safeAgentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	// Native OpenCode model refs are provider/modelID (model IDs may carry
	// further slashes, colons, tildes and tag punctuation). A variant is
	// appended only by the trusted launcher as #variant; callers/operators
	// never embed '#' in either field.
	safeModelRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/+=@~-]*$`)
	safeVariantRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// Config is the complete operator-controlled activation launch configuration.
type Config struct {
	OpenCodeBin string            `json:"opencode_bin,omitempty"`
	Targets     map[string]Target `json:"targets"`
}

// ModelChoice is one explicitly approved model + native variant pair.
// Variant "default" means the native model default (argv omits #variant);
// any other variant is passed verbatim as provider/model#variant.
type ModelChoice struct {
	Model   string `json:"model"`
	Variant string `json:"variant,omitempty"`
	Default bool   `json:"default,omitempty"`
}

// Target is one configured logical target's fixed launch definition.
type Target struct {
	Workspace       string        `json:"workspace"`
	Agent           string        `json:"agent"`
	Model           string        `json:"model,omitempty"`
	Variant         string        `json:"variant,omitempty"`
	ApprovedChoices []ModelChoice `json:"approved_choices,omitempty"`
	TimeoutSeconds  int64         `json:"timeout_seconds"`
	BootstrapPrompt string        `json:"bootstrap_prompt,omitempty"`
}

// NormalizedVariant returns the canonical variant identifier. Empty means
// the native model default, represented durably as "default".
func NormalizedVariant(variant string) string {
	if variant == "" {
		return "default"
	}
	return variant
}

// ValidModelRef validates a provider/model identifier without a #variant
// suffix or control characters. OpenCode's native parser splits provider and
// model itself; the shape requires a non-empty provider/model pair.
func ValidModelRef(model string) bool {
	if len(model) < 3 || len(model) > MaxModelBytes || !safeModelRE.MatchString(model) {
		return false
	}
	i := strings.Index(model, "/")
	return i > 0 && i < len(model)-1
}

// ValidVariant validates a native variant token. Values are not hard-coded
// to a universal list: the operator approves concrete native variants and
// the launcher verifies the runtime's exact readback.
func ValidVariant(variant string) bool {
	if len(variant) < 1 || len(variant) > MaxVariantBytes || !safeVariantRE.MatchString(variant) {
		return false
	}
	return true
}

// NormalizedChoices returns the target's approved choices after legacy
// normalisation. It does not validate; callers validate first.
func (t Target) NormalizedChoices() []ModelChoice {
	if len(t.ApprovedChoices) == 0 {
		if t.Model == "" {
			return nil
		}
		return []ModelChoice{{
			Model:   t.Model,
			Variant: NormalizedVariant(t.Variant),
			Default: true,
		}}
	}
	out := make([]ModelChoice, 0, len(t.ApprovedChoices))
	for _, c := range t.ApprovedChoices {
		c.Variant = NormalizedVariant(c.Variant)
		out = append(out, c)
	}
	return out
}

// DefaultConfigPath resolves the operator configuration path: the explicit
// environment override wins, else <MPM data root>/activation-launch.json.
func DefaultConfigPath() string {
	if p := os.Getenv(EnvConfigPath); p != "" {
		return p
	}
	return filepath.Join(config.GetMPMDir(), DefaultConfigFileName)
}

// LoadConfig opens, validates and strictly parses a launch configuration.
//
// The operator launch config is a strict local file: it must be the exact
// regular non-symlink object opened here with permission mode 0600. The
// open uses O_NOFOLLOW|O_NONBLOCK and all validation is performed on the
// opened descriptor (fstat), never on a path checked before a separate
// read: a symlink swap cannot redirect the read, and a FIFO/device/
// directory is rejected without hanging or reading. Any open/stat/read
// error fails closed. Every arm/request/status/scheduler/pre-spawn caller
// uses this loader so the same refusal applies everywhere.
func LoadConfig(path string) (Config, error) {
	if strings.TrimSpace(path) == "" {
		return Config{}, errors.New("activation launcher config path is empty")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return Config{}, fmt.Errorf("activation launcher config %s must be a regular non-symlink file with mode 0600", path)
		}
		return Config{}, fmt.Errorf("activation launcher config %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Config{}, fmt.Errorf("activation launcher config %s: stat: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return Config{}, fmt.Errorf("activation launcher config %s must be a regular non-symlink file with mode 0600", path)
	}
	if info.Mode().Perm() != 0o600 {
		return Config{}, fmt.Errorf("activation launcher config %s must have mode 0600 (got %04o)", path, info.Mode().Perm())
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return Config{}, fmt.Errorf("activation launcher config %s: read: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("activation launcher config %s is not valid: %w", path, err)
	}
	var trailing interface{}
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("activation launcher config %s has trailing data", path)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("activation launcher config %s is invalid: %w", path, err)
	}
	return cfg, nil
}

// ValidTargetLabel reports whether target is a syntactically valid bounded
// activation target label matching the gateway activation target grammar:
// 1..64 bytes, starting with an ASCII letter or digit and continuing with
// ASCII letters, digits, underscore, dot or hyphen. "omega" is the reserved
// coordinator identity in every case and is never a valid target label.
// Valid syntax alone grants no authority: exact live orientation, explicit
// recipient permission, the armed approved policy and target-local model
// choices remain separate necessary gates.
func ValidTargetLabel(target string) bool {
	if len(target) < 1 || len(target) > MaxTargetBytes || !safeAgentRE.MatchString(target) {
		return false
	}
	return !strings.EqualFold(target, "omega")
}

// validateTargetLabels rejects reserved, malformed and ambiguous case-only
// alias target labels over the caller's sorted name list, so refusal is
// deterministic and no fixed code-level target count or name list exists.
func validateTargetLabels(names []string, prefix string) error {
	seen := make(map[string]string, len(names))
	for _, name := range names {
		if strings.EqualFold(name, "omega") {
			return fmt.Errorf("%starget %q is the reserved coordinator identity and cannot be activated", prefix, name)
		}
		if !ValidTargetLabel(name) {
			return fmt.Errorf("%starget %q is not a valid bounded agent label (1..%d bytes matching [A-Za-z0-9][A-Za-z0-9_.-]*)", prefix, name, MaxTargetBytes)
		}
		key := strings.ToLower(name)
		if prior, ok := seen[key]; ok {
			return fmt.Errorf("%stargets %q and %q are ambiguous case-only aliases; target labels must be distinct case-insensitively", prefix, prior, name)
		}
		seen[key] = name
	}
	return nil
}

// Validate applies the bounded operator target-label grammar, disjoint
// worktree and strict bounds.
func (c Config) Validate() error {
	if len(c.Targets) == 0 {
		return errors.New("targets must not be empty")
	}
	if len(c.OpenCodeBin) > 4096 || hasControl(c.OpenCodeBin) {
		return errors.New("opencode_bin is invalid")
	}
	names := c.TargetNames()
	if err := validateTargetLabels(names, ""); err != nil {
		return err
	}
	for _, target := range names {
		t := c.Targets[target]
		if t.Workspace == "" {
			return fmt.Errorf("target %q workspace is required", target)
		}
		if !filepath.IsAbs(t.Workspace) || filepath.Clean(t.Workspace) != t.Workspace {
			return fmt.Errorf("target %q workspace must be an exact cleaned absolute path", target)
		}
		canonical, err := core.CanonicalizeLocalPath(t.Workspace)
		if err != nil || canonical != t.Workspace {
			return fmt.Errorf("target %q workspace must be the exact canonical directory (no symlinks)", target)
		}
		info, err := os.Stat(t.Workspace)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("target %q workspace must be an existing directory", target)
		}
		if len(t.Agent) < 1 || len(t.Agent) > MaxAgentBytes || !safeAgentRE.MatchString(t.Agent) {
			return fmt.Errorf("target %q agent is invalid", target)
		}
		if len(t.ApprovedChoices) > 0 {
			if t.Model != "" || t.Variant != "" {
				return fmt.Errorf("target %q cannot combine legacy model/variant with approved_choices", target)
			}
			if len(t.ApprovedChoices) > MaxApprovedChoices {
				return fmt.Errorf("target %q has more than %d approved choices", target, MaxApprovedChoices)
			}
		} else {
			if t.Model == "" {
				return fmt.Errorf("target %q requires model or approved_choices with an operator default", target)
			}
			if t.Variant != "" && !ValidVariant(t.Variant) {
				return fmt.Errorf("target %q variant is invalid", target)
			}
		}
		if t.TimeoutSeconds < 1 || t.TimeoutSeconds > MaxTimeoutSeconds {
			return fmt.Errorf("target %q timeout_seconds must be 1..%d", target, MaxTimeoutSeconds)
		}
		if t.BootstrapPrompt != "" {
			if len([]byte(t.BootstrapPrompt)) > MaxBootstrapPromptBytes {
				return fmt.Errorf("target %q bootstrap_prompt exceeds %d bytes", target, MaxBootstrapPromptBytes)
			}
			if strings.TrimSpace(t.BootstrapPrompt) == "" || hasPromptControl(t.BootstrapPrompt) {
				return fmt.Errorf("target %q bootstrap_prompt is empty or has control characters", target)
			}
		}
		choices := t.NormalizedChoices()
		if len(choices) == 0 {
			return fmt.Errorf("target %q has no approved model choices", target)
		}
		seen := map[string]bool{}
		defaults := 0
		for _, ch := range choices {
			if !ValidModelRef(ch.Model) {
				return fmt.Errorf("target %q model choice %q is invalid", target, ch.Model)
			}
			if !ValidVariant(ch.Variant) {
				return fmt.Errorf("target %q model %q variant %q is invalid", target, ch.Model, ch.Variant)
			}
			key := ch.Model + "#" + ch.Variant
			if seen[key] {
				return fmt.Errorf("target %q has duplicate approved choice %s", target, key)
			}
			seen[key] = true
			if ch.Default {
				defaults++
			}
		}
		if defaults != 1 {
			return fmt.Errorf("target %q must mark exactly one approved choice default", target)
		}
	}
	// Strict separate worktrees: every configured target owns one distinct
	// canonical directory. Equal or ancestor/descendant paths could let two
	// sessions share writable checkout state, so they fail closed here as
	// well as serializing at the worker barrier.
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if worktreePathsOverlap(c.Targets[names[i]].Workspace, c.Targets[names[j]].Workspace) {
				return fmt.Errorf("targets %q and %q must use separate worktree paths (equal or overlapping canonical paths are refused)", names[i], names[j])
			}
		}
	}
	return nil
}

// worktreePathsOverlap reports whether two already-validated canonical
// absolute directories are equal or one contains the other.
func worktreePathsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	rel, err := filepath.Rel(a, b)
	if err != nil {
		return true
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	rel, err = filepath.Rel(b, a)
	if err != nil {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// hasControl refuses every C0/DEL control character (including newlines)
// for identifiers and paths.
func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// hasPromptControl allows ordinary line/tab whitespace in the operator
// bootstrap prompt but refuses other control characters.
func hasPromptControl(s string) bool {
	for _, r := range s {
		if r == 0 || r == 0x7f || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') {
			return true
		}
	}
	return false
}

// TargetNames returns the sorted configured target names.
func (c Config) TargetNames() []string {
	out := make([]string, 0, len(c.Targets))
	for name := range c.Targets {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ApprovedPolicy is the sanitised, remotely read-back property of the
// operator's launch configuration: only target names and approved
// model+variant pairs/defaults. It never contains workspace paths, agent
// commands, prompts, binaries or environment.
type ApprovedPolicy struct {
	Version int                       `json:"version"`
	Targets map[string]ApprovedTarget `json:"targets"`
}

// ApprovedTarget is one target's approved choices and default.
type ApprovedTarget struct {
	Default         ModelChoice   `json:"default"`
	ApprovedChoices []ModelChoice `json:"approved_choices"`
}

// Policy returns the canonical, sorted, sanitised approved policy derived
// from the configuration. Config validation still applies to workspaces and
// other operator-only fields; callers needing remote-safe metadata use this.
func (c Config) Policy() ApprovedPolicy {
	out := ApprovedPolicy{Version: 1, Targets: map[string]ApprovedTarget{}}
	names := c.TargetNames()
	for _, name := range names {
		choices := c.Targets[name].NormalizedChoices()
		sort.Slice(choices, func(i, j int) bool {
			if choices[i].Model != choices[j].Model {
				return choices[i].Model < choices[j].Model
			}
			return choices[i].Variant < choices[j].Variant
		})
		var def ModelChoice
		approved := make([]ModelChoice, 0, len(choices))
		for _, ch := range choices {
			if ch.Default {
				def = ModelChoice{Model: ch.Model, Variant: ch.Variant}
			}
			approved = append(approved, ModelChoice{Model: ch.Model, Variant: ch.Variant})
		}
		out.Targets[name] = ApprovedTarget{Default: def, ApprovedChoices: approved}
	}
	return out
}

// Validate checks the approved-policy snapshot shape without filesystem
// paths. It is used when loading an armed policy from system_config.
func (p ApprovedPolicy) Validate() error {
	if p.Version != 1 || len(p.Targets) == 0 {
		return errors.New("approved policy version/targets are invalid")
	}
	names := make([]string, 0, len(p.Targets))
	for target := range p.Targets {
		names = append(names, target)
	}
	sort.Strings(names)
	if err := validateTargetLabels(names, "approved policy "); err != nil {
		return err
	}
	for _, target := range names {
		t := p.Targets[target]
		if len(t.ApprovedChoices) == 0 || len(t.ApprovedChoices) > MaxApprovedChoices {
			return fmt.Errorf("approved policy target %q has invalid choice count", target)
		}
		if !ValidModelRef(t.Default.Model) || !ValidVariant(t.Default.Variant) {
			return fmt.Errorf("approved policy target %q default is invalid", target)
		}
		seen := map[string]bool{}
		defaultMatches := 0
		for _, ch := range t.ApprovedChoices {
			if !ValidModelRef(ch.Model) || !ValidVariant(ch.Variant) {
				return fmt.Errorf("approved policy target %q contains an invalid choice", target)
			}
			key := ch.Model + "#" + ch.Variant
			if seen[key] {
				return fmt.Errorf("approved policy target %q contains a duplicate choice", target)
			}
			seen[key] = true
			if ch.Model == t.Default.Model && ch.Variant == t.Default.Variant {
				defaultMatches++
			}
		}
		if defaultMatches != 1 {
			return fmt.Errorf("approved policy target %q default is not one of its approved choices", target)
		}
	}
	return nil
}

// ResolveSelection resolves optional requested model/variant fields against
// the policy's exact approved combinations. Omitted pair -> target default.
// One field alone or an unapproved pair fails closed.
func (p ApprovedPolicy) ResolveSelection(target, requestedModel, requestedVariant string) (ModelChoice, error) {
	t, ok := p.Targets[target]
	if !ok {
		return ModelChoice{}, fmt.Errorf("target %q is not in the operator approved target list", target)
	}
	if requestedModel == "" && requestedVariant == "" {
		return t.Default, nil
	}
	if requestedModel == "" || requestedVariant == "" {
		return ModelChoice{}, errors.New("model and variant must be supplied together; omit both for the target default")
	}
	if !ValidModelRef(requestedModel) || !ValidVariant(requestedVariant) {
		return ModelChoice{}, errors.New("model or variant has invalid syntax")
	}
	for _, ch := range t.ApprovedChoices {
		if ch.Model == requestedModel && ch.Variant == requestedVariant {
			return ch, nil
		}
	}
	return ModelChoice{}, fmt.Errorf("model/variant combination is not approved for target %q", target)
}

// ResolveSelection resolves optional requested model/variant fields against
// the config's normalised choices.
func (c Config) ResolveSelection(target, requestedModel, requestedVariant string) (ModelChoice, error) {
	return c.Policy().ResolveSelection(target, requestedModel, requestedVariant)
}

// RevalidateSelection checks that an already-persisted selected pair is
// still an exact approved choice for target in the current policy. Empty
// selected values are not accepted here (the scheduler resolves legacy
// rows through ResolveSelection before this check).
func (p ApprovedPolicy) RevalidateSelection(target, selectedModel, selectedVariant string) (ModelChoice, error) {
	if selectedModel == "" || selectedVariant == "" {
		return ModelChoice{}, errors.New("selected model/variant pair is missing")
	}
	return p.ResolveSelection(target, selectedModel, selectedVariant)
}

// ModelArg renders the native OpenCode --model argument for a choice:
// default selects provider/model; any other approved native variant is
// passed explicitly as provider/model#variant.
func ModelArg(choice ModelChoice) string {
	if choice.Variant == "" || choice.Variant == "default" {
		return choice.Model
	}
	return choice.Model + "#" + choice.Variant
}

// DefaultBootstrapPrompt is the fixed minimal bootstrap used when the
// operator configuration does not provide a target-specific prompt. It is
// derived only from the configured target label, never from message
// content or request reason, and confers no privilege or authority.
func DefaultBootstrapPrompt(target string) string {
	if target == "" {
		return "You are an MPM agent. Check MPM."
	}
	return "You are " + strings.ToUpper(target[:1]) + target[1:] + ". Check MPM."
}

// Prompt returns the configured prompt or the fixed minimal default.
func (t Target) Prompt(targetName string) string {
	if t.BootstrapPrompt != "" {
		return t.BootstrapPrompt
	}
	return DefaultBootstrapPrompt(targetName)
}

// Timeout converts the bounded timeout seconds to a duration.
func (t Target) Timeout() time.Duration {
	return time.Duration(t.TimeoutSeconds) * time.Second
}
