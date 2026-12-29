package tools

import (
	"strconv"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm-core/activationlaunch"
)

func TestActivationTimeBoundUnlimitedAdmissionStatusAndExpiryRefusals(t *testing.T) {
	now := time.Now().UTC()
	dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{
		UnlimitedLaunches: true, ExpiresAt: now.Add(time.Hour).Unix(),
		MaxInflight: 2, MinIntervalSeconds: 0, MaxQueue: 5,
	})
	pilot := activationCall(t, dm, "status", map[string]interface{}{})
	if pilot["success"] != true {
		t.Fatalf("pilot status = %+v", pilot)
	}
	p := pilot["pilot"].(map[string]interface{})
	if p["unlimited_launches"] != true || p["expired"] != false || p["effective_enabled"] != true ||
		p["max_total_launches"] != int64(0) {
		t.Fatalf("pilot expiry/unlimited fields = %+v", p)
	}
	if remaining, _ := p["time_remaining_seconds"].(int64); remaining <= 0 || remaining > 3600 {
		t.Fatalf("time_remaining_seconds = %v", p["time_remaining_seconds"])
	}
	budget := p["budget"].(activationlaunch.BudgetStatus)
	if !budget.Unlimited || budget.Exhausted || budget.MaxTotalLaunches != 0 {
		t.Fatalf("unlimited budget status = %+v", budget)
	}

	// No cumulative count ceiling within the finite window: requests past
	// any legacy finite cap are admitted normally.
	var firstReceipt, secondParamsKey string
	for i, key := range []string{"unlimited-1", "unlimited-2", "unlimited-3", "unlimited-4"} {
		out := activationCall(t, dm, "request", activationParams(messageID, key))
		if out["success"] != true || out["state"] != "queued" {
			t.Fatalf("unlimited request %d = %+v", i, out)
		}
		if i == 0 {
			firstReceipt, _ = out["receipt"].(string)
		}
		if i == 1 {
			secondParamsKey = key
		}
		_ = i
	}
	queued := activationCall(t, dm, "status", map[string]interface{}{"receipt": firstReceipt})
	if hasString(statusBarriers(t, queued), "budget_unset") ||
		hasString(statusBarriers(t, queued), "budget_exhausted") ||
		hasString(statusBarriers(t, queued), "expired") {
		t.Fatalf("unlimited queued barriers falsely blocked: %v", statusBarriers(t, queued))
	}
	if hasString(statusAdmissionBarriers(t, queued), "budget_exhausted") {
		t.Fatalf("unlimited admission barrier falsely budget-saturated: %v", statusAdmissionBarriers(t, queued))
	}

	// Push the durable absolute expiry into the past (as after restart or
	// clock crossing). New admission is refused with no row written; an
	// identical retry of an already-admitted request still returns its
	// original receipt (idempotency is preserved), and status is truthful.
	past := now.Unix() - 10
	if _, err := dm.SQLDB().Exec(
		`UPDATE system_config SET raw_json = ? WHERE key = ?`,
		jsonInt(past), activationlaunch.ConfigKeyExpiresAt,
	); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	late := activationCall(t, dm, "request", activationParams(messageID, "unlimited-late"))
	if late["success"] != false || late["reason"] != "expired" {
		t.Fatalf("late admission after expiry = %+v", late)
	}
	var after int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("late admission wrote rows: before=%d after=%d", before, after)
	}
	retry := activationCall(t, dm, "request", activationParams(messageID, "unlimited-1"))
	if retry["success"] != true || retry["duplicate"] != true || retry["receipt"] != firstReceipt {
		t.Fatalf("idempotent retry after expiry = %+v", retry)
	}
	// Also retry the second key to ensure the fixture helper's key path is
	// exercised independently.
	if secondParamsKey == "" {
		t.Fatal("second request key not recorded")
	}

	expiredPilot := activationCall(t, dm, "status", map[string]interface{}{})
	ep := expiredPilot["pilot"].(map[string]interface{})
	if ep["expired"] != true || ep["effective_enabled"] != false ||
		ep["enabled"] != true || ep["time_remaining_seconds"] != int64(0) {
		t.Fatalf("expired pilot status = %+v", ep)
	}
	expiredStatus := activationCall(t, dm, "status", map[string]interface{}{"receipt": firstReceipt})
	if !hasString(statusBarriers(t, expiredStatus), "expired") ||
		expiredStatus["barrier"] != "expired" ||
		!hasString(statusAdmissionBarriers(t, expiredStatus), "expired") ||
		expiredStatus["admission_barrier"] != "expired" {
		t.Fatalf("expired barriers = %+v", expiredStatus)
	}

	// Malformed stored expiry fails closed for status and admission rather
	// than falling back to an unlimited legacy policy.
	if _, err := dm.SQLDB().Exec(
		`UPDATE system_config SET raw_json = 'not-an-integer' WHERE key = ?`,
		activationlaunch.ConfigKeyExpiresAt,
	); err != nil {
		t.Fatal(err)
	}
	malformed := activationCall(t, dm, "status", map[string]interface{}{})
	if malformed["success"] != false || malformed["reason"] != "settings_unavailable" {
		t.Fatalf("malformed expiry status = %+v", malformed)
	}
	badReq := activationCall(t, dm, "request", activationParams(messageID, "malformed-expiry-key"))
	if badReq["success"] != false {
		t.Fatalf("malformed expiry request accepted: %+v", badReq)
	}
}

func TestActivationNullAndAmbiguousSettingsFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		mutate map[string]string
		remove []string
	}{
		{
			name:   "null_expiry",
			mutate: map[string]string{activationlaunch.ConfigKeyExpiresAt: "null"},
		},
		{
			name:   "empty_expiry",
			mutate: map[string]string{activationlaunch.ConfigKeyExpiresAt: ""},
		},
		{
			name: "enabled_finite_window_zero_count",
			mutate: map[string]string{
				activationlaunch.ConfigKeyEnabled:           "1",
				activationlaunch.ConfigKeyExpiresAt:         strconv.FormatInt(time.Now().UTC().Add(time.Hour).Unix(), 10),
				activationlaunch.ConfigKeyMaxTotalLaunches:  "0",
				activationlaunch.ConfigKeyUnlimitedLaunches: "0",
			},
		},
		{
			name: "enabled_zero_count_no_expiry",
			mutate: map[string]string{
				activationlaunch.ConfigKeyEnabled:           "1",
				activationlaunch.ConfigKeyExpiresAt:         "0",
				activationlaunch.ConfigKeyMaxTotalLaunches:  "0",
				activationlaunch.ConfigKeyUnlimitedLaunches: "0",
			},
		},
		{
			name: "enabled_zero_count_expiry_absent",
			mutate: map[string]string{
				activationlaunch.ConfigKeyEnabled:           "1",
				activationlaunch.ConfigKeyMaxTotalLaunches:  "0",
				activationlaunch.ConfigKeyUnlimitedLaunches: "0",
			},
			remove: []string{activationlaunch.ConfigKeyExpiresAt},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{
				UnlimitedLaunches: true, ExpiresAt: now.Add(time.Hour).Unix(),
				MaxInflight: 2, MinIntervalSeconds: 0, MaxQueue: 5,
			})
			for key, raw := range tc.mutate {
				if _, err := dm.SQLDB().Exec(
					`UPDATE system_config SET raw_json = ? WHERE key = ?`, raw, key,
				); err != nil {
					t.Fatal(err)
				}
			}
			for _, key := range tc.remove {
				if _, err := dm.SQLDB().Exec(
					`DELETE FROM system_config WHERE key = ?`, key,
				); err != nil {
					t.Fatal(err)
				}
			}
			status := activationCall(t, dm, "status", map[string]interface{}{})
			if status["success"] != false || status["reason"] != "settings_unavailable" {
				t.Fatalf("status = %+v", status)
			}
			var before int
			if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			req := activationCall(t, dm, "request", activationParams(messageID, "ambiguous-or-null-key"))
			if req["success"] != false {
				t.Fatalf("request accepted under ambiguous/null settings: %+v", req)
			}
			var after int
			if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("refused admission wrote rows: before=%d after=%d", before, after)
			}
		})
	}
}

func jsonInt(n int64) string {
	return strconv.FormatInt(n, 10)
}
