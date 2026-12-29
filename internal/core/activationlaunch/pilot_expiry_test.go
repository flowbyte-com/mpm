package activationlaunch

import (
	"path/filepath"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

func TestArmPilotTimeBoundBoundedAndUnlimitedWindows(t *testing.T) {
	dm, project := armTestDB(t)
	cfg := selectionConfig(t)
	now := time.Unix(1_800_000_000, 0).UTC()

	// Legacy finite-budget policy remains unchanged: no expiry, finite cap.
	legacy, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 2, MaxInflight: 1, MinIntervalSeconds: 0, MaxQueue: 3, Now: now,
	})
	if err != nil {
		t.Fatalf("legacy arm: %v", err)
	}
	if legacy.ExpiresAt != 0 || legacy.Expired || legacy.UnlimitedLaunches ||
		!legacy.EffectiveEnabled || legacy.TimeRemainingSeconds != 0 ||
		legacy.MaxTotalLaunches != 2 {
		t.Fatalf("legacy status = %+v", legacy)
	}
	legacySettings, err := LoadPilotSettingsChecked(dm)
	if err != nil {
		t.Fatalf("strict load legacy: %v", err)
	}
	if legacySettings.ExpiresAt != 0 || legacySettings.UnlimitedLaunches {
		t.Fatalf("legacy settings changed: %+v", legacySettings)
	}

	// Finite time-bound window with a bounded count ceiling.
	boundedExpiry := now.Add(12 * time.Hour).Unix()
	bounded, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 3, ExpiresAt: boundedExpiry,
		MaxInflight: 4, MinIntervalSeconds: 5, MaxQueue: 6, Now: now,
	})
	if err != nil {
		t.Fatalf("bounded window arm: %v", err)
	}
	if bounded.ExpiresAt != boundedExpiry || bounded.Expired || bounded.UnlimitedLaunches ||
		!bounded.EffectiveEnabled || bounded.TimeRemainingSeconds != int64((12*time.Hour)/time.Second) ||
		bounded.MaxTotalLaunches != 3 || bounded.Budget.Exhausted || bounded.Budget.Unlimited {
		t.Fatalf("bounded status = %+v", bounded)
	}
	settings, err := LoadPilotSettingsChecked(dm)
	if err != nil {
		t.Fatalf("strict load bounded: %v", err)
	}
	if settings.ExpiresAt != boundedExpiry || settings.UnlimitedLaunches || settings.MaxTotalLaunches != 3 ||
		settings.MaxInflight != 4 || settings.MaxQueue != 6 || settings.MinIntervalSeconds != 5 {
		t.Fatalf("bounded settings = %+v", settings)
	}

	// Time-bound window with explicit unlimited cumulative count. Counters
	// stay visible and truthful; the expiry is the only window bound.
	unlimitedExpiry := now.Add(24 * time.Hour).Unix()
	unlimited, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 0, ExpiresAt: unlimitedExpiry, UnlimitedLaunches: true,
		MaxInflight: 4, MinIntervalSeconds: 5, MaxQueue: 6, Now: now,
	})
	if err != nil {
		t.Fatalf("unlimited window arm: %v", err)
	}
	if unlimited.ExpiresAt != unlimitedExpiry || unlimited.Expired || !unlimited.UnlimitedLaunches ||
		!unlimited.EffectiveEnabled || unlimited.MaxTotalLaunches != 0 || !unlimited.Budget.Unlimited ||
		unlimited.Budget.Exhausted || unlimited.Budget.RequestsAdmitted != 0 ||
		unlimited.Budget.LaunchesPerformed != 0 || unlimited.Budget.Used != 0 {
		t.Fatalf("unlimited status = %+v", unlimited)
	}
	settings, err = LoadPilotSettingsChecked(dm)
	if err != nil {
		t.Fatalf("strict load unlimited: %v", err)
	}
	if !settings.UnlimitedLaunches || settings.MaxTotalLaunches != 0 || settings.ExpiresAt != unlimitedExpiry {
		t.Fatalf("unlimited settings = %+v", settings)
	}
	// Even far past any legacy finite cap, unlimited-window counters advance
	// without a count ceiling.
	for i, suffix := range []string{"0000000000000e01", "0000000000000e02", "0000000000000e03", "0000000000000e04"} {
		insertActivationBudgetRow(t, dm, project, "alpha", suffix)
		_ = i
	}
	budget, err := ReadPilotBudget(dm, settings)
	if err != nil {
		t.Fatalf("unlimited budget: %v", err)
	}
	if !budget.Unlimited || budget.Exhausted || budget.RequestsAdmitted != 4 || budget.Used != 4 || budget.Remaining != 0 {
		t.Fatalf("unlimited budget counters = %+v", budget)
	}

	// Expiry boundary is exact: one second before is active, at expiry is
	// expired, never admitted/dispatchable.
	oneBefore, err := BuildPilotStatusAt(dm, "", cfg.Policy(), "armed", time.Unix(unlimitedExpiry-1, 0))
	if err != nil {
		t.Fatalf("status before expiry: %v", err)
	}
	if oneBefore.Expired || !oneBefore.EffectiveEnabled || oneBefore.TimeRemainingSeconds != 1 {
		t.Fatalf("status one second before expiry = %+v", oneBefore)
	}
	atExpiry, err := BuildPilotStatusAt(dm, "", cfg.Policy(), "armed", time.Unix(unlimitedExpiry, 0))
	if err != nil {
		t.Fatalf("status at expiry: %v", err)
	}
	if !atExpiry.Expired || atExpiry.EffectiveEnabled || atExpiry.TimeRemainingSeconds != 0 {
		t.Fatalf("status at expiry = %+v", atExpiry)
	}

	// Invalid/ambiguous arm combinations fail closed and leave the armed
	// state unchanged.
	for _, p := range []ArmParams{
		{MaxTotalLaunches: 0, UnlimitedLaunches: true},
		{MaxTotalLaunches: 0, ExpiresAt: now.Add(time.Hour).Unix(), UnlimitedLaunches: false},
		{MaxTotalLaunches: 2, ExpiresAt: now.Add(time.Hour).Unix(), UnlimitedLaunches: true},
		{MaxTotalLaunches: 2, ExpiresAt: now.Unix(), Now: now},
		{MaxTotalLaunches: 2, ExpiresAt: now.Unix() - 1, Now: now},
		{MaxTotalLaunches: 2, ExpiresAt: -1, Now: now},
		{MaxTotalLaunches: 0, ExpiresAt: now.Add(time.Hour).Unix(), UnlimitedLaunches: false, Now: now},
		{MaxTotalLaunches: 2, ExpiresAt: now.Add(time.Hour).Unix(), UnlimitedLaunches: true, Now: now},
	} {
		if _, err := ArmPilot(dm, cfg, p); err == nil {
			t.Fatalf("invalid expiry/unlimited arm accepted: %+v", p)
		}
	}
	afterInvalid, err := LoadPilotSettingsChecked(dm)
	if err != nil {
		t.Fatalf("strict load after invalid arm: %v", err)
	}
	if !afterInvalid.UnlimitedLaunches || afterInvalid.ExpiresAt != unlimitedExpiry || !afterInvalid.Enabled {
		t.Fatalf("invalid arm mutated state: %+v", afterInvalid)
	}

	// Disarm preserves the armed time-bound policy and unlimited flag.
	disarmed, err := DisarmPilot(dm)
	if err != nil {
		t.Fatalf("disarm: %v", err)
	}
	if disarmed.Enabled || disarmed.ExpiresAt != unlimitedExpiry || !disarmed.UnlimitedLaunches {
		t.Fatalf("disarm dropped time-bound metadata: %+v", disarmed)
	}
}

func TestArmPilotReArmAfterExpiryTerminatesStaleQueuedRequests(t *testing.T) {
	dm, project := armTestDB(t)
	cfg := selectionConfig(t)
	now := time.Unix(1_800_000_000, 0).UTC()
	if _, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 5, ExpiresAt: now.Add(time.Hour).Unix(),
		MaxInflight: 1, MinIntervalSeconds: 0, MaxQueue: 5, Now: now,
	}); err != nil {
		t.Fatalf("initial arm: %v", err)
	}
	insertActivationBudgetRow(t, dm, project, "alpha", "0000000000000f01")
	insertActivationBudgetRow(t, dm, project, "alpha", "0000000000000f02")

	// Re-arm while the existing window is still active preserves queued
	// work (no authority expiry occurred).
	if _, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 5, ExpiresAt: now.Add(2 * time.Hour).Unix(),
		MaxInflight: 1, MinIntervalSeconds: 0, MaxQueue: 5, Now: now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("active-window re-arm: %v", err)
	}
	var queued int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests WHERE state = 'queued'`).Scan(&queued); err != nil || queued != 2 {
		t.Fatalf("active re-arm expired queued rows: queued=%d err=%v", queued, err)
	}

	// Re-arm after the window expired terminates the stale queued work so it
	// cannot be silently replayed under the new window.
	afterExpiry := now.Add(3 * time.Hour)
	if _, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 0, ExpiresAt: afterExpiry.Add(24 * time.Hour).Unix(), UnlimitedLaunches: true,
		MaxInflight: 1, MinIntervalSeconds: 0, MaxQueue: 5, Now: afterExpiry,
	}); err != nil {
		t.Fatalf("post-expiry re-arm: %v", err)
	}
	var stale int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(*) FROM activation_requests WHERE state = 'unavailable' AND failure_code = 'expired'`,
	).Scan(&stale); err != nil || stale != 2 {
		t.Fatalf("expired queued rows not terminated: stale=%d err=%v", stale, err)
	}
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests WHERE state = 'queued'`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued rows remained after post-expiry re-arm: queued=%d err=%v", queued, err)
	}
	// Budget baseline re-baselines over existing rows; they are terminal, not
	// replayable.
	settings, err := LoadPilotSettingsChecked(dm)
	if err != nil {
		t.Fatal(err)
	}
	if settings.BudgetBaseRequests != 2 {
		t.Fatalf("baseline after re-arm = %d, want 2", settings.BudgetBaseRequests)
	}
}

func TestPilotSettingsMalformedExpiryFailsClosed(t *testing.T) {
	for name, kv := range map[string]map[string]string{
		"malformed_expiry":         {"activation.expires_at": `"not-a-number"`},
		"negative_expiry":          {"activation.expires_at": "-1"},
		"null_expiry":              {"activation.expires_at": "null"},
		"empty_expiry":             {"activation.expires_at": ""},
		"string_expiry":            {"activation.expires_at": `"1900000000"`},
		"float_expiry":             {"activation.expires_at": "1900000000.5"},
		"bool_expiry":              {"activation.expires_at": "true"},
		"null_unlimited":           {"activation.unlimited_launches": "null"},
		"empty_unlimited":          {"activation.unlimited_launches": ""},
		"malformed_unlimited":      {"activation.unlimited_launches": `"yes"`},
		"out_of_range_unlimited":   {"activation.unlimited_launches": "2"},
		"unlimited_without_expiry": {"activation.unlimited_launches": "1"},
		"unlimited_with_max": {
			"activation.unlimited_launches": "1",
			"activation.expires_at":         "1900000000",
			"activation.max_total_launches": "2",
		},
		"enabled_finite_window_without_budget": {
			"activation.enabled":            "1",
			"activation.expires_at":         "1900000000",
			"activation.max_total_launches": "0",
			"activation.unlimited_launches": "0",
		},
		"enabled_finite_window_missing_budget": {
			"activation.enabled":    "1",
			"activation.expires_at": "1900000000",
		},
		"enabled_zero_budget_no_expiry": {
			"activation.enabled":            "1",
			"activation.max_total_launches": "0",
			"activation.unlimited_launches": "0",
		},
		"enabled_zero_budget_missing_expiry": {
			"activation.enabled":            "1",
			"activation.max_total_launches": "0",
		},
		"enabled_zero_budget_zero_expiry": {
			"activation.enabled":            "1",
			"activation.expires_at":         "0",
			"activation.max_total_launches": "0",
			"activation.unlimited_launches": "0",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dm := core.NewTestDM(t)
			for k, v := range kv {
				if _, err := dm.SQLDB().Exec(
					`INSERT INTO system_config (key, raw_json, content_hash) VALUES (?, ?, '')
					 ON CONFLICT(key) DO UPDATE SET raw_json = excluded.raw_json`, k, v); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := LoadPilotSettingsChecked(dm); err == nil {
				t.Fatalf("malformed settings %v loaded successfully", kv)
			}
			if _, err := BuildPilotStatus(dm, "", ApprovedPolicy{}, ""); err == nil {
				t.Fatalf("malformed settings %v built status", kv)
			}
		})
	}
}

func TestValidatePilotSettingsRejectsAmbiguousFiniteWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	for name, s := range map[string]PilotSettings{
		"enabled_finite_zero_count": {
			Enabled: true, ExpiresAt: now.Add(time.Hour).Unix(),
			MaxTotalLaunches: 0, UnlimitedLaunches: false,
		},
		"enabled_finite_negative_count": {
			Enabled: true, ExpiresAt: now.Add(time.Hour).Unix(),
			MaxTotalLaunches: -1, UnlimitedLaunches: false,
		},
		"enabled_no_expiry_zero_count": {
			Enabled: true, MaxTotalLaunches: 0, UnlimitedLaunches: false,
		},
		"enabled_zero_expiry_zero_count": {
			Enabled: true, ExpiresAt: 0, MaxTotalLaunches: 0, UnlimitedLaunches: false,
		},
		"enabled_no_expiry_negative_count": {
			Enabled: true, MaxTotalLaunches: -1, UnlimitedLaunches: false,
		},
	} {
		if err := ValidatePilotSettings(s); err == nil {
			t.Fatalf("%s accepted: %+v", name, s)
		}
	}
	// Legacy unarmed fixtures remain loadable; valid legacy finite, bounded
	// time-bound and explicit unlimited time-bound policies remain valid.
	for name, s := range map[string]PilotSettings{
		"unarmed_legacy_zero": {
			Enabled: false, MaxTotalLaunches: 0,
		},
		"legacy_finite": {
			Enabled: true, MaxTotalLaunches: 2,
		},
		"bounded_time_window": {
			Enabled: true, ExpiresAt: now.Add(time.Hour).Unix(), MaxTotalLaunches: 2,
		},
		"unlimited_time_window": {
			Enabled: true, ExpiresAt: now.Add(time.Hour).Unix(),
			MaxTotalLaunches: 0, UnlimitedLaunches: true,
		},
		"disabled_finite_zero_count": {
			Enabled: false, ExpiresAt: now.Add(time.Hour).Unix(),
			MaxTotalLaunches: 0, UnlimitedLaunches: false,
		},
	} {
		if err := ValidatePilotSettings(s); err != nil {
			t.Fatalf("%s rejected: %v", name, err)
		}
	}
}

func TestStrictSettingsMalformedEnvFallbackFailsClosed(t *testing.T) {
	for name, envVal := range map[string]string{
		"malformed": "not-a-number",
		"empty":     "",
		"float":     "1.5",
		"overflow":  "999999999999999999999999999999",
	} {
		t.Run(name, func(t *testing.T) {
			dm := core.NewTestDM(t)
			t.Setenv("MPM_ACTIVATION_EXPIRES_AT", envVal)
			if _, err := LoadPilotSettingsChecked(dm); err == nil {
				t.Fatalf("malformed env expiry %q loaded successfully", envVal)
			}
			if _, err := BuildPilotStatus(dm, "", ApprovedPolicy{}, ""); err == nil {
				t.Fatalf("malformed env expiry %q built status", envVal)
			}
		})
	}
}

func TestArmPilotTimeBoundSettingsPersistAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activation-persist.db")
	dm, err := core.NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := dm.InitSchema(); err != nil {
		t.Fatal(err)
	}
	cfg := selectionConfig(t)
	now := time.Now().UTC()
	expiresAt := now.Add(12 * time.Hour).Unix()
	if _, err := ArmPilot(dm, cfg, ArmParams{
		MaxTotalLaunches: 0, ExpiresAt: expiresAt, UnlimitedLaunches: true,
		MaxInflight: 4, MinIntervalSeconds: 0, MaxQueue: 6, Now: now,
	}); err != nil {
		dm.Close()
		t.Fatalf("arm before restart: %v", err)
	}
	if err := dm.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := core.NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.InitSchema(); err != nil {
		t.Fatal(err)
	}
	settings, err := LoadPilotSettingsChecked(reopened)
	if err != nil {
		t.Fatalf("load after restart: %v", err)
	}
	if settings.ExpiresAt != expiresAt || !settings.UnlimitedLaunches || settings.MaxTotalLaunches != 0 ||
		settings.MaxInflight != 4 || settings.MaxQueue != 6 {
		t.Fatalf("settings after restart = %+v", settings)
	}
	// Reopening does not reset the deadline to a restart-relative timer: the
	// same absolute expiry reports expired when queried after that instant.
	status, err := BuildPilotStatusAt(reopened, "", cfg.Policy(), "armed", time.Unix(expiresAt+1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !status.Expired || status.ExpiresAt != expiresAt || status.TimeRemainingSeconds != 0 {
		t.Fatalf("post-restart expiry status = %+v", status)
	}
}
