package scheduler

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

func TestActivationTickHandlerJournalsActualDispatchDeferralReasonAndAge(t *testing.T) {
	dm := core.NewTestDM(t)
	_, reqID := seedSchedulerActivationFixture(t, dm)
	enableSchedulerActivation(t, dm, 10)
	project := "cpj-aaaaaaaaaaaaaaaa"
	if _, err := core.RegisterActivationOccupancy(dm, map[string]interface{}{
		"project_id": project, "target": "charlie", "owner": "manual",
		"native_session_id": "ses_manual_active_log", "idempotency_key": "manual-log-active",
	}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	h := NewActivationTickHandler(dm, logger)
	h.now = func() time.Time { return time.Unix(2_000_000_000, 0) }
	h.probe = func(string, string, string) (core.OccupancySessionState, error) {
		return core.OccupancySessionActive, nil
	}
	h.launcher = core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
		t.Fatal("deferred handler invoked launcher")
		return core.ActivationLaunchResult{}, nil
	})
	if err := h.TickHandler()(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "activation dispatch deferred") {
		t.Fatalf("journal lacks dispatch deferral entry:\n%s", out)
	}
	if !strings.Contains(out, "reason=occupancy_active") ||
		!strings.Contains(out, "target=charlie") ||
		!strings.Contains(out, "age_seconds=") {
		t.Fatalf("journal entry lacks actual reason/age:\n%s", out)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateQueued {
		t.Fatalf("deferred request state = %q, want queued", state)
	}
}
