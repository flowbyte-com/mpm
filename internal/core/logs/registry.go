package logs

import "sort"

var sourceRegistry = []SourceInfo{
	{Name: SourceAudit, Scope: "host", LocalAccess: "allowed", GatewayAccess: "allowed", Description: "system_audit_log metadata: level, component, event code and sanitized message; no stack or raw context."},
	{Name: SourceWatchdog, Scope: "host", LocalAccess: "allowed", GatewayAccess: "allowed", Description: "watchdog.jsonl active/rotated metadata and sanitized error/detail; no previews or bound SQL values."},
	{Name: SourceInvocations, Scope: "host", LocalAccess: "allowed", GatewayAccess: "scoped", Description: "tool_invocations dispatch status/outcome/timing metadata; gateway scope is gateway and fixed-project activation sessions only."},
	{Name: SourceActivation, Scope: "project", LocalAccess: "allowed", GatewayAccess: "scoped", Description: "activation ledger request/attempt/occupancy metadata; gateway scope is the fixed Omega project only; missing timeout evidence is reported unavailable."},
	{Name: SourceGateway, Scope: "project", LocalAccess: "allowed", GatewayAccess: "allowed", Description: "gateway metadata-only audit JSONL; no request/response payloads."},
	{Name: SourceCoordination, Scope: "project", LocalAccess: "allowed", GatewayAccess: "scoped", Description: "rolling coordination outcome metadata records; gateway scope is the fixed Omega project only."},
	{Name: SourceMirror, Scope: "local", LocalAccess: "allowed", GatewayAccess: "denied", Description: "mirror.jsonl journal metadata only (op/id/collection/digest/reason); previews are never returned. Local only."},
	{Name: SourceUpdate, Scope: "local", LocalAccess: "allowed", GatewayAccess: "denied", Description: "update-history.jsonl metadata only; paths and fingerprints are omitted. Local only."},
	{Name: SourceSchedulerLog, Scope: "local", LocalAccess: "local_journal", GatewayAccess: "denied", Description: "bounded redacted user journal tail for the fixed mpm-scheduler.service unit. Local CLI only."},
	{Name: SourceGatewayLog, Scope: "local", LocalAccess: "local_journal", GatewayAccess: "denied", Description: "bounded redacted user journal tail for the fixed mpm-gateway.service unit. Local CLI only."},
	{Name: SourceMonitorLog, Scope: "local", LocalAccess: "local_journal", GatewayAccess: "denied", Description: "bounded redacted user journal tail for the fixed mpm-activation-monitor.service unit. Local CLI only."},
	{Name: SourceBashLocal, Scope: "local", LocalAccess: "denied", GatewayAccess: "denied", Description: "Command content is excluded; use the existing mpm bash history surface."},
	{Name: SourceBashRemote, Scope: "local", LocalAccess: "denied", GatewayAccess: "denied", Description: "Privileged helper raw history is never exposed here; use the existing root-operator helper history surface."},
	{Name: SourceTranscripts, Scope: "local", LocalAccess: "denied", GatewayAccess: "denied", Description: "Conversation/session transcripts are external and are never exposed."},
}

func registryIndex() map[string]SourceInfo {
	m := make(map[string]SourceInfo, len(sourceRegistry))
	for _, s := range sourceRegistry {
		m[s.Name] = s
	}
	return m
}

// Registry returns the fixed source catalogue in stable order.
func Registry() []SourceInfo {
	out := make([]SourceInfo, len(sourceRegistry))
	copy(out, sourceRegistry)
	return out
}

// IsKnownSource reports whether name is in the fixed registry.
func IsKnownSource(name string) bool {
	_, ok := registryIndex()[name]
	return ok
}

// SourceScope returns the fixed scope label (host/project/local) or "".
func SourceScope(name string) string {
	if s, ok := registryIndex()[name]; ok {
		return s.Scope
	}
	return ""
}

// DefaultSourcesFor returns the default source set for the configured caller.
// Denied and local-only sources are not included unless explicitly requested.
func DefaultSourcesFor(opts Options) []string {
	out := make([]string, 0, len(sourceRegistry))
	for _, s := range sourceRegistry {
		allowed, _ := AccessFor(s.Name, opts)
		if allowed {
			out = append(out, s.Name)
		}
	}
	return out
}

// AccessFor returns whether source is readable in the configured scope and a
// stable denial reason when it is not.
func AccessFor(source string, opts Options) (bool, string) {
	info, ok := registryIndex()[source]
	if !ok {
		return false, "unknown_source"
	}
	if opts.GatewayScope {
		switch source {
		case SourceMirror, SourceUpdate:
			return false, "operator_only"
		case SourceSchedulerLog, SourceGatewayLog, SourceMonitorLog:
			return false, "journal_local_only"
		case SourceBashLocal:
			return false, "command_content_excluded"
		case SourceBashRemote:
			return false, "requires_root_operator"
		case SourceTranscripts:
			return false, "transcripts_excluded"
		case SourceAudit, SourceWatchdog, SourceInvocations, SourceActivation, SourceGateway, SourceCoordination:
			return true, ""
		}
	}
	switch source {
	case SourceBashLocal:
		return false, "command_content_excluded"
	case SourceBashRemote:
		return false, "requires_root_operator"
	case SourceTranscripts:
		return false, "transcripts_excluded"
	case SourceMirror, SourceUpdate:
		if !opts.OperatorLocal {
			return false, "operator_only"
		}
		return true, ""
	case SourceSchedulerLog, SourceGatewayLog, SourceMonitorLog:
		if !opts.AllowJournals {
			return false, "journal_local_cli_only"
		}
		return true, ""
	}
	_ = info
	return true, ""
}

// CanonicalSourceOrder sorts source names into fixed registry order.
func CanonicalSourceOrder(names []string) []string {
	idx := registryIndex()
	out := append([]string(nil), names...)
	sort.SliceStable(out, func(i, j int) bool {
		// Unknown names sort last deterministically; validation runs earlier.
		oi, iok := idx[out[i]]
		oj, jok := idx[out[j]]
		if iok && jok {
			for k, s := range sourceRegistry {
				if s.Name == oi.Name {
					oiRank := k
					for m, t := range sourceRegistry {
						if t.Name == oj.Name {
							return oiRank < m
						}
					}
				}
			}
		}
		if iok != jok {
			return iok
		}
		return out[i] < out[j]
	})
	return out
}
