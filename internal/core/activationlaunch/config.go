// activationlaunch/config.go — RCN-003B3 operator-controlled launch config.
//
// The config is a fixed, strict, operator-owned JSON file. It is not part
// of the activation request or correspondence: targets, workspaces, agent
// definitions, models, timeouts and optional bootstrap prompts come only
// from this file (or the fixed minimal default prompt). A missing or
// invalid file fails closed: no activation is claimed or launched.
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
	MaxModelBytes           = 256
	MaxBootstrapPromptBytes = 4096
	MaxTimeoutSeconds       = 86400
)

var (
	allowedTargets = map[string]bool{"alpha": true, "charlie": true}
	safeAgentRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	safeModelRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/+=@-]*$`)
)

// Config is the complete operator-controlled activation launch configuration.
type Config struct {
	OpenCodeBin string            `json:"opencode_bin,omitempty"`
	Targets     map[string]Target `json:"targets"`
}

// Target is one allowlisted logical target's fixed launch definition.
type Target struct {
	Workspace       string `json:"workspace"`
	Agent           string `json:"agent"`
	Model           string `json:"model,omitempty"`
	TimeoutSeconds  int64  `json:"timeout_seconds"`
	BootstrapPrompt string `json:"bootstrap_prompt,omitempty"`
}

// DefaultConfigPath resolves the operator configuration path: the explicit
// environment override wins, else <MPM data root>/activation-launch.json.
func DefaultConfigPath() string {
	if p := os.Getenv(EnvConfigPath); p != "" {
		return p
	}
	return filepath.Join(config.GetMPMDir(), DefaultConfigFileName)
}

// LoadConfig reads and strictly validates a launch configuration.
func LoadConfig(path string) (Config, error) {
	if strings.TrimSpace(path) == "" {
		return Config{}, errors.New("activation launcher config path is empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("activation launcher config %s: %w", path, err)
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

// Validate applies the narrow operator allowlist and strict bounds.
func (c Config) Validate() error {
	if len(c.Targets) == 0 {
		return errors.New("targets must not be empty")
	}
	if len(c.OpenCodeBin) > 4096 || hasControl(c.OpenCodeBin) {
		return errors.New("opencode_bin is invalid")
	}
	for target, t := range c.Targets {
		if !allowedTargets[target] {
			return fmt.Errorf("target %q is outside the narrow activation allowlist (alpha, charlie)", target)
		}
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
		if t.Model != "" && (len(t.Model) > MaxModelBytes || !safeModelRE.MatchString(t.Model)) {
			return fmt.Errorf("target %q model is invalid", target)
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
	}
	return nil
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

// TargetNames returns the sorted configured allowlist.
func (c Config) TargetNames() []string {
	out := make([]string, 0, len(c.Targets))
	for name := range c.Targets {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// DefaultBootstrapPrompt is the fixed minimal bootstrap used when the
// operator configuration does not provide a target-specific prompt. It is
// derived only from the canonical allowlisted target, never from message
// content or request reason.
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
