package activationmonitor

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm/internal/activationmonitor/testbus"
)

func TestCheckSessionNotificationServiceTracksLaterOwnerWithoutEnvChange(t *testing.T) {
	bus := testbus.Start(t, false)
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+bus.Path)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Dir(bus.Path))

	status := CheckSessionNotificationService(context.Background())
	if status.Available || !strings.Contains(status.Reason, "not available on the user session bus") {
		t.Fatalf("headless bus-only status = %+v", status)
	}

	// Desktop login later registers the notification service on the same
	// user bus. The monitor process environment is unchanged.
	bus.SetOwned(true)
	status = CheckSessionNotificationService(context.Background())
	if !status.Available || status.Reason != "" {
		t.Fatalf("status after service appeared = %+v", status)
	}

	// Falling back to $XDG_RUNTIME_DIR/bus works without DBUS env.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	status = CheckSessionNotificationService(context.Background())
	if !status.Available {
		t.Fatalf("runtime-dir bus status = %+v", status)
	}

	// Disconnect makes the bus unreachable again; recovery must re-detect.
	bus.SetOwned(false)
	status = CheckSessionNotificationService(context.Background())
	if status.Available || !strings.Contains(status.Reason, "not available on the user session bus") {
		t.Fatalf("status after owner removal = %+v", status)
	}
	bus.Close()
	status = CheckSessionNotificationService(context.Background())
	if status.Available || !strings.Contains(status.Reason, "not reachable") {
		t.Fatalf("status after bus disconnect = %+v", status)
	}
}

func TestCheckSessionNotificationServiceHonorsExplicitEnvBus(t *testing.T) {
	runtimeBus := testbus.Start(t, true)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Dir(runtimeBus.Path))

	// An explicit env bus without the notification owner must not be masked
	// by a runtime-dir bus that has the owner: notify-send uses the env bus.
	envBus := testbus.Start(t, false)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+envBus.Path)
	status := CheckSessionNotificationService(context.Background())
	if status.Available || !strings.Contains(status.Reason, "not available on the user session bus") {
		t.Fatalf("env bus without owner while runtime bus owned = %+v, want unavailable", status)
	}

	// An unreachable explicit env bus must not fall back to the runtime bus.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "missing-bus"))
	status = CheckSessionNotificationService(context.Background())
	if status.Available || !strings.Contains(status.Reason, "not reachable") {
		t.Fatalf("unreachable env bus while runtime bus owned = %+v, want unreachable", status)
	}

	// A non-Unix explicit env address has no supported candidates; the
	// runtime bus must not be consulted.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "tcp:host=127.0.0.1,port=1234")
	status = CheckSessionNotificationService(context.Background())
	if status.Available || !strings.Contains(status.Reason, "no user session bus is configured") {
		t.Fatalf("non-unix env bus while runtime bus owned = %+v, want no bus", status)
	}

	// Only an unset or empty env address allows the runtime-dir fallback.
	for _, empty := range []string{"", "   "} {
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", empty)
		status = CheckSessionNotificationService(context.Background())
		if !status.Available || status.Reason != "" {
			t.Fatalf("runtime-dir fallback with env %q = %+v, want available", empty, status)
		}
	}
}

func TestParseUnixBusAddress(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	cases := map[string]string{
		"unix:path=/run/user/1000/bus":                  "/run/user/1000/bus",
		"unix:guid=abc,path=%2Frun%2Fuser%2F1000%2Fbus": "/run/user/1000/bus",
		"unix:abstract=dbus-abc":                        "@dbus-abc",
		"unix:runtime=yes":                              "/run/user/1000/bus",
		"tcp:host=127.0.0.1,port=1234":                  "",
		"unix:dir=/tmp":                                 "",
	}
	for raw, want := range cases {
		if got := parseUnixBusAddress(raw); got != want {
			t.Errorf("parseUnixBusAddress(%q) = %q, want %q", raw, got, want)
		}
	}
}
