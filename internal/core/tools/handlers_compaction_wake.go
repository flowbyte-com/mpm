// handlers_compaction_wake.go — mpm_system actions backing the fixed-Omega
// remote epistemic-compaction wake disposition path (issue #347).
//
// These two actions are the narrow backend facility behind the gateway
// operations `omega_compaction_status` and `omega_compaction_dispose`.
// They take only the fixed institutional project / Omega identity plus
// (for dispose) one exact compaction wake id and an optional bounded
// semantic-stage budget. Every identity/force/scope override is refused.
package tools

import (
	"errors"
	"fmt"
	"regexp"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

var compactionWakeIDPattern = regexp.MustCompile(`^wk-[0-9a-f]{32}$`)

func compactionWakeRefusal(err error) (interface{}, error) {
	var cr *mpminternal.CompactionWakeRefusal
	if !errors.As(err, &cr) {
		return nil, err
	}
	return map[string]interface{}{
		"success": false,
		"status":  cr.Code,
		"reason":  cr.Code,
		"detail":  cr.Detail,
	}, nil
}

func compactionWakeRejectUnknown(params map[string]interface{}, allowed ...string) error {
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

func compactionWakeIdentity(params map[string]interface{}) error {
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

func handleCompactionWakeStatus(dm mpminternal.CoreDB, ac mpminternal.ActiveContext, params map[string]interface{}) (interface{}, error) {
	if err := compactionWakeRejectUnknown(params, "project_id", "agent_id"); err != nil {
		return nil, err
	}
	if err := compactionWakeIdentity(params); err != nil {
		return nil, err
	}
	res, err := mpminternal.CompactionWakeStatus(dm, time.Now(), mpminternal.RemoteCompactionStatusWakeLimit)
	if err != nil {
		return nil, err
	}
	res["success"] = true
	res["action"] = "compaction_wake_status"
	res["project_id"] = mpminternal.OmegaWorkingContextProjectID
	res["agent_id"] = mpminternal.OmegaWorkingContextAgentID
	return res, nil
}

func compactionWakeInt(params map[string]interface{}, key string) (int, bool, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return 0, false, nil
	}
	var n int64
	switch v := raw.(type) {
	case float64:
		if v != float64(int64(v)) {
			return 0, true, fmt.Errorf("%s must be an integer", key)
		}
		n = int64(v)
	case int:
		n = int64(v)
	case int64:
		n = v
	default:
		return 0, true, fmt.Errorf("%s must be an integer", key)
	}
	if n < 1 || n > int64(mpminternal.RemoteCompactionMaxBatches) {
		return 0, true, fmt.Errorf("%s must be between 1 and %d", key, mpminternal.RemoteCompactionMaxBatches)
	}
	return int(n), true, nil
}

func handleCompactionWakeDispose(dm mpminternal.CoreDB, ac mpminternal.ActiveContext, params map[string]interface{}) (interface{}, error) {
	if err := compactionWakeRejectUnknown(params, "project_id", "agent_id", "wake_id", "max_batches"); err != nil {
		return nil, err
	}
	if err := compactionWakeIdentity(params); err != nil {
		return nil, err
	}
	wakeID, _ := params["wake_id"].(string)
	if !compactionWakeIDPattern.MatchString(wakeID) {
		return nil, fmt.Errorf("wake_id must be a durable wk-<32 hex> compaction wake id")
	}
	maxBatches := mpminternal.RemoteCompactionDefaultMaxBatches
	if v, present, err := compactionWakeInt(params, "max_batches"); err != nil {
		return nil, err
	} else if present {
		maxBatches = v
	}
	res, err := mpminternal.DisposeCompactionWake(dm, wakeID, maxBatches, ac)
	if err != nil {
		return compactionWakeRefusal(err)
	}
	res["action"] = "compaction_wake_dispose"
	res["project_id"] = mpminternal.OmegaWorkingContextProjectID
	res["agent_id"] = mpminternal.OmegaWorkingContextAgentID
	return res, nil
}
