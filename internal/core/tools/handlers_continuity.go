// handlers_continuity.go — mpm_continuity: the narrow fixed-scope Omega
// working-context read/replace tool backed by Stage-1 continuity storage
// (issue #336).
//
// This tool is not a general continuity API. It accepts only the fixed
// institutional project and fixed Omega identity, operates on one fixed
// thread focus, never creates a project and exposes no delete, history
// enumeration, generic write or authority-granting action. Working context
// is informational state, never authority: commissions, activations,
// directives and scope checks remain authoritative in their own surfaces.
package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func handleMpmContinuity(dm mpminternal.CoreDB, ac mpminternal.ActiveContext, payload map[string]interface{}) (interface{}, error) {
	params, err := extractParamsOrFail("mpm_continuity", payload)
	if err != nil {
		return nil, err
	}
	action, _ := payload["action"].(string)
	switch action {
	case "read":
		return continuityRead(dm, params)
	case "replace":
		return continuityReplace(dm, ac, params)
	default:
		return nil, fmt.Errorf("unknown action %q for mpm_continuity. Valid actions include read, replace", action)
	}
}

func continuityRefusal(err error) (interface{}, error) {
	var we *mpminternal.WorkingContextError
	if !errors.As(err, &we) {
		return nil, err
	}
	out := map[string]interface{}{
		"success": false,
		"status":  we.Code,
		"reason":  we.Code,
		"detail":  we.Detail,
	}
	if we.Code == "revision_conflict" || we.Code == "idempotency_conflict" {
		out["current_revision"] = we.CurrentRevision
		out["current_checkpoint_id"] = we.CurrentCheckpointID
		out["current_age_seconds"] = we.CurrentAgeSeconds
	}
	return out, nil
}

func continuityRejectUnknown(params map[string]interface{}, allowed ...string) error {
	ok := make(map[string]bool, len(allowed))
	for _, k := range allowed {
		ok[k] = true
	}
	for k := range params {
		if !ok[k] {
			return fmt.Errorf("unknown field %q", k)
		}
	}
	return nil
}

func continuityIdentity(params map[string]interface{}) error {
	project, ok := params["project_id"].(string)
	if !ok || project != mpminternal.OmegaWorkingContextProjectID {
		return fmt.Errorf("project_id must be the fixed institutional project %s", mpminternal.OmegaWorkingContextProjectID)
	}
	agent, ok := params["agent_id"].(string)
	if !ok || agent != mpminternal.OmegaWorkingContextAgentID {
		return fmt.Errorf("agent_id must be the fixed Omega identity %s", mpminternal.OmegaWorkingContextAgentID)
	}
	return nil
}

func continuityRead(dm mpminternal.CoreDB, params map[string]interface{}) (interface{}, error) {
	if err := continuityRejectUnknown(params, "project_id", "agent_id"); err != nil {
		return nil, err
	}
	if err := continuityIdentity(params); err != nil {
		return nil, err
	}
	res, err := mpminternal.ReadOmegaWorkingContext(dm, time.Now())
	if err != nil {
		return continuityRefusal(err)
	}
	out := map[string]interface{}{
		"success":               true,
		"action":                "read",
		"project_id":            res.ProjectID,
		"agent_id":              res.AgentID,
		"thread_id":             res.ThreadID,
		"focus":                 res.Focus,
		"thread_state":          res.ThreadState,
		"exists":                res.Exists,
		"has_checkpoint":        res.HasCheckpoint,
		"revision":              res.Revision,
		"current_checkpoint_id": res.CurrentCheckpointID,
		"checkpoint":            nil,
	}
	if res.Checkpoint != nil {
		out["checkpoint"] = continuityCheckpointMap(res.Checkpoint)
	}
	return out, nil
}

func continuityCheckpointMap(c *mpminternal.WorkingContextCheckpoint) map[string]interface{} {
	commissions := make([]interface{}, 0, len(c.ActiveCommissions))
	for _, cc := range c.ActiveCommissions {
		m := map[string]interface{}{"status": cc.Status}
		if cc.MessageID != "" {
			m["message_id"] = cc.MessageID
		}
		if cc.Receipt != "" {
			m["receipt"] = cc.Receipt
		}
		if cc.IdempotencyKey != "" {
			m["idempotency_key"] = cc.IdempotencyKey
		}
		if cc.Target != "" {
			m["target"] = cc.Target
		}
		if cc.ReplyTo != "" {
			m["reply_to"] = cc.ReplyTo
		}
		if cc.Subject != "" {
			m["subject"] = cc.Subject
		}
		if cc.Body != "" {
			m["body"] = cc.Body
		}
		if cc.Reason != "" {
			m["reason"] = cc.Reason
		}
		if cc.Reference != "" {
			m["reference"] = cc.Reference
		}
		if cc.Model != "" {
			m["model"] = cc.Model
		}
		if cc.Variant != "" {
			m["variant"] = cc.Variant
		}
		commissions = append(commissions, m)
	}
	m := map[string]interface{}{
		"id":                   c.ID,
		"thread_id":            c.ThreadID,
		"project_id":           c.ProjectID,
		"recorded_revision":    c.RecordedRevision,
		"objective":            c.Objective,
		"verified_baseline":    c.VerifiedBaseline,
		"active_commissions":   commissions,
		"next_actions":         c.NextActions,
		"authority_references": c.AuthorityReferences,
		"blockers":             c.Blockers,
		"evidence_references":  c.EvidenceReferences,
		"hypotheses":           c.Hypotheses,
		"created_at":           c.CreatedAt,
		"age_seconds":          c.AgeSeconds,
		"size_bytes":           c.SizeBytes,
		"writer": map[string]interface{}{
			"mpm_session_id":       c.Writer.MPMSessionID,
			"framework_session_id": c.Writer.FrameworkSessionID,
			"actor_kind":           c.Writer.ActorKind,
			"framework_name":       c.Writer.FrameworkName,
			"model_name":           c.Writer.ModelName,
		},
	}
	if c.Supersedes != "" {
		m["supersedes"] = c.Supersedes
	}
	return m
}

func continuityReplace(dm mpminternal.CoreDB, ac mpminternal.ActiveContext, params map[string]interface{}) (interface{}, error) {
	if err := continuityRejectUnknown(params,
		"project_id", "agent_id", "expected_revision", "idempotency_key",
		"objective", "verified_baseline", "active_commissions", "next_actions",
		"authority_references", "blockers", "evidence_references", "hypotheses",
	); err != nil {
		return nil, err
	}
	if err := continuityIdentity(params); err != nil {
		return nil, err
	}
	expected, err := continuityInt64(params, "expected_revision")
	if err != nil {
		return nil, err
	}
	if expected < 0 {
		return nil, fmt.Errorf("expected_revision must be >= 0")
	}
	key, err := continuityRequiredString(params, "idempotency_key")
	if err != nil {
		return nil, err
	}
	objective, err := continuityRequiredString(params, "objective")
	if err != nil {
		return nil, err
	}
	verified, err := continuityStringSlice(params, "verified_baseline")
	if err != nil {
		return nil, err
	}
	nextActions, err := continuityStringSlice(params, "next_actions")
	if err != nil {
		return nil, err
	}
	authority, err := continuityStringSlice(params, "authority_references")
	if err != nil {
		return nil, err
	}
	blockers, err := continuityStringSlice(params, "blockers")
	if err != nil {
		return nil, err
	}
	evidence, err := continuityStringSlice(params, "evidence_references")
	if err != nil {
		return nil, err
	}
	hypotheses, err := continuityStringSlice(params, "hypotheses")
	if err != nil {
		return nil, err
	}
	commissions, err := continuityCommissions(params, "active_commissions")
	if err != nil {
		return nil, err
	}
	content := mpminternal.WorkingContextContent{
		Objective:           objective,
		VerifiedBaseline:    verified,
		ActiveCommissions:   commissions,
		NextActions:         nextActions,
		AuthorityReferences: authority,
		Blockers:            blockers,
		EvidenceReferences:  evidence,
		Hypotheses:          hypotheses,
	}
	res, err := mpminternal.ReplaceOmegaWorkingContext(dm, mpminternal.WorkingContextReplaceParams{
		ProjectID:        mpminternal.OmegaWorkingContextProjectID,
		AgentID:          mpminternal.OmegaWorkingContextAgentID,
		ExpectedRevision: expected,
		IdempotencyKey:   key,
		Content:          content,
		Writer: mpminternal.WorkingContextWriter{
			MPMSessionID:       ac.MPMSessionID,
			FrameworkSessionID: ac.FrameworkSessionID,
			ActorKind:          "agent",
			FrameworkName:      ac.FrameworkName,
			ModelName:          ac.Model,
		},
		Now: time.Now(),
	})
	if err != nil {
		return continuityRefusal(err)
	}
	return map[string]interface{}{
		"success":               true,
		"action":                "replace",
		"project_id":            res.ProjectID,
		"agent_id":              res.AgentID,
		"thread_id":             res.ThreadID,
		"focus":                 res.Focus,
		"duplicate":             res.Duplicate,
		"checkpoint_id":         res.CheckpointID,
		"revision":              res.Revision,
		"current_revision":      res.CurrentRevision,
		"current_checkpoint_id": res.CurrentCheckpointID,
		"created_at":            res.CreatedAt,
		"age_seconds":           res.AgeSeconds,
		"size_bytes":            res.SizeBytes,
	}, nil
}

func continuityRequiredString(params map[string]interface{}, key string) (string, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return "", fmt.Errorf("%s is required", key)
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	return s, nil
}

func continuityInt64(params map[string]interface{}, key string) (int64, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return 0, fmt.Errorf("%s is required", key)
	}
	switch v := raw.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) || v > float64(1<<53-1) || v < -float64(1<<53-1) {
			return 0, fmt.Errorf("%s must be an integer", key)
		}
		return int64(v), nil
	case int:
		return int64(v), nil
	case int64:
		return v, nil
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer", key)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("%s must be an integer", key)
	}
}

func continuityStringSlice(params map[string]interface{}, key string) ([]string, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return []string{}, nil
	}
	switch list := raw.(type) {
	case []string:
		out := make([]string, len(list))
		copy(out, list)
		return out, nil
	case []interface{}:
		out := make([]string, 0, len(list))
		for i, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s[%d] must be a string", key, i)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s must be an array of strings", key)
	}
}

func continuityCommissions(params map[string]interface{}, key string) ([]mpminternal.WorkingContextCommission, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return []mpminternal.WorkingContextCommission{}, nil
	}
	var items []interface{}
	switch list := raw.(type) {
	case []interface{}:
		items = list
	case []map[string]interface{}:
		items = make([]interface{}, len(list))
		for i := range list {
			items[i] = list[i]
		}
	default:
		return nil, fmt.Errorf("%s must be an array of objects", key)
	}
	allowed := map[string]bool{
		"status": true, "message_id": true, "receipt": true, "idempotency_key": true,
		"target": true, "reply_to": true, "subject": true, "body": true, "reason": true,
		"reference": true, "model": true, "variant": true,
	}
	out := make([]mpminternal.WorkingContextCommission, 0, len(items))
	for i, item := range items {
		m, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("%s[%d] must be an object", key, i)
		}
		for k := range m {
			if !allowed[k] {
				return nil, fmt.Errorf("%s[%d] has unknown field %q", key, i, k)
			}
		}
		field := func(name string) (string, error) {
			v, exists := m[name]
			if !exists || v == nil {
				return "", nil
			}
			s, ok := v.(string)
			if !ok {
				return "", fmt.Errorf("%s[%d].%s must be a string", key, i, name)
			}
			return s, nil
		}
		status, err := field("status")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(status) == "" {
			return nil, fmt.Errorf("%s[%d].status is required", key, i)
		}
		c := mpminternal.WorkingContextCommission{Status: status}
		for _, pair := range []struct {
			name string
			dst  *string
		}{
			{"message_id", &c.MessageID}, {"receipt", &c.Receipt}, {"idempotency_key", &c.IdempotencyKey},
			{"target", &c.Target}, {"reply_to", &c.ReplyTo}, {"subject", &c.Subject},
			{"body", &c.Body}, {"reason", &c.Reason}, {"reference", &c.Reference},
			{"model", &c.Model}, {"variant", &c.Variant},
		} {
			v, err := field(pair.name)
			if err != nil {
				return nil, err
			}
			*pair.dst = v
		}
		out = append(out, c)
	}
	return out, nil
}
