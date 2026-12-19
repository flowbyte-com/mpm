// cmd/mpm/tool_help.go — `mpm help <tool-name>` and `mpm call <tool> --help`.
//
// W-007 + W-009: the audit found that an agent had to invoke
// `mpm call mpm_foo` with a bogus payload just to learn the valid
// actions and required parameters. This file renders the registered
// tool contract for both surfaces:
//
//	mpm help <tool-name>
//	mpm call <tool-name> --help
//
// The schema for the tool is the same JSON Schema the registry
// publishes and `mpm_help show` returns. We never hand-write a second
// registry or a second param list — action branches, required fields,
// enums, defaults and examples are all read from the registered schema.
//
// Output for `mpm help mpm_handoff`:
//
//	mpm help mpm_handoff — Inter-session communication: ...
//
//	Usage:
//	  mpm call mpm_handoff --payload '<json>'
//	  mpm call mpm_handoff --help
//	  mpm help mpm_handoff
//	  mpm-mcp (stdio) → tool name "mpm_handoff"
//
//	Valid actions:
//	  - write [state-changing]
//	  ...
//
//	Action-specific input:
//
//	  write — state-changing
//	    State-changing: create or update ...
//	    params: required
//	    params fields:
//	      summary         string         required ...
//	      ...
//	    Required in params: summary
//	    Example:
//	      mpm call mpm_handoff --payload '{...}'
//
//	Full JSON schema (machine-readable):
//	{ ... }
//
// The format is designed to be greppable by an agent — `mpm help
// mpm_handoff | grep required` surfaces every required field in one
// pass, without searching implementation files or tests.
package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/flowbyte-com/mpm-core/tools"
)

// paramDoc describes a single property in the JSON Schema, flattened
// for human reading.
type paramDoc struct {
	Name        string
	Type        string // "string" | "integer" | "number" | "boolean" | "array<string>" | "object"
	Required    bool
	Default     string   // string form, "" if absent
	Description string   // schema description
	EnumValues  []string // populated when the property has an enum constraint
	Examples    []interface{}
	Nested      []paramDoc   // populated when the property is an object
	OneOf       [][]paramDoc // populated when the property declares oneOf alternatives
}

// actionDoc describes one action branch of a tool's registered schema.
// Aggregator tools (the {action, params} shape) declare per-action
// branches under oneOf; rendering them separately is what makes the
// discovery page actionable instead of merely printing a generic JSON
// params object.
type actionDoc struct {
	Name           string
	Effect         string // optional x-mpm-effect annotation
	Description    string
	ParamsRequired bool
	Params         []paramDoc
	RequiredNames  []string // branch-declared required params, in schema order
	Examples       []interface{}
}

// schemaProperty mirrors the JSON-Schema property fields this renderer
// reads. Unknown fields are ignored.
type schemaProperty struct {
	Type        interface{}               `json:"type"`
	Const       interface{}               `json:"const"`
	Description string                    `json:"description"`
	Default     interface{}               `json:"default"`
	Enum        []string                  `json:"enum"`
	Examples    []interface{}             `json:"examples"`
	Items       *schemaProperty           `json:"items"`
	Properties  map[string]schemaProperty `json:"properties"`
	Required    []string                  `json:"required"`
	OneOf       []schemaProperty          `json:"oneOf"`
}

// schemaActionBranch is one branch of a tool schema's oneOf list.
type schemaActionBranch struct {
	Description string                    `json:"description"`
	Effect      string                    `json:"x-mpm-effect"`
	Examples    []interface{}             `json:"examples"`
	Properties  map[string]schemaProperty `json:"properties"`
	Required    []string                  `json:"required"`
}

// printToolHelp handles `mpm help <tool-name>` where <tool-name> matches
// a registered MCP tool. Returns true when help was printed so the
// caller can suppress the "no help available" fallback.
//
// Derives the action list and parameter docs from tools.Registry — the
// same slice the `mpm call <name>` dispatcher iterates. There is
// intentionally no parallel registry here.
func printToolHelp(toolName string) bool {
	tool, ok := tools.ByName(toolName)
	if !ok {
		return false
	}
	fmt.Print(renderToolHelp(tool))
	return true
}

// renderToolHelp renders one registered tool's discovery page. It is a
// pure rendering of the tool metadata and its registered schema; it
// never opens a database or executes an action.
func renderToolHelp(tool tools.Tool) string {
	var b strings.Builder

	fmt.Fprintf(&b, "mpm help %s — %s\n\n", tool.Name, oneLine(tool.Description, 120))

	fmt.Fprintln(&b, "Usage:")
	fmt.Fprintf(&b, "  mpm call %s --payload '<json>'\n", tool.Name)
	fmt.Fprintf(&b, "  mpm call %s --help\n", tool.Name)
	fmt.Fprintf(&b, "  mpm help %s\n", tool.Name)
	fmt.Fprintf(&b, "  mpm-mcp (stdio) → tool name %q\n\n", tool.Name)

	actions := extractActionEnum(tool.Schema)
	branches := extractActionBranches(tool.Schema)
	effectByAction := make(map[string]string, len(branches))
	for _, br := range branches {
		effectByAction[br.Name] = br.Effect
	}

	fmt.Fprintln(&b, "Valid actions:")
	if len(actions) == 0 {
		fmt.Fprintln(&b, "  (no actions enum declared; check the schema)")
	} else {
		for _, a := range actions {
			if effect := effectByAction[a]; effect != "" {
				fmt.Fprintf(&b, "  - %s [%s]\n", a, effect)
			} else {
				fmt.Fprintf(&b, "  - %s\n", a)
			}
		}
	}
	if len(branches) == 0 && len(effectByAction) == 0 {
		fmt.Fprintln(&b, "  (action-specific requirements are not declared as oneOf branches; see top-level schema below)")
	}

	if len(branches) > 0 {
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "Action-specific input:")
		for _, br := range branches {
			writeActionDoc(&b, tool.Name, br)
		}
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "Common envelope:")
		fmt.Fprintln(&b, `  {"action":"<action>","params":{...}}`)
		fmt.Fprintln(&b, "  Top-level required: action. params is an object whose per-action shape is listed above.")
	} else {
		renderTopLevelProperties(&b, tool.Schema)
	}

	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Full JSON schema (machine-readable):")
	fmt.Fprintln(&b, prettyJSON(tool.Schema))

	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "Discovery and failure behavior:")
	fmt.Fprintln(&b, "  Discovery is read-only: no action is executed, no database is opened, and no handoff or wake state is consumed.")
	fmt.Fprintln(&b, "  This page documents the registered payload contract and grants no authority; handler validation and refusal rules apply at call time.")
	fmt.Fprintf(&b, "  Machine-readable schema: mpm call mpm_help --payload '{\"action\":\"show\",\"params\":{\"tool\":\"%s\"}}'\n", tool.Name)

	return b.String()
}

// renderTopLevelProperties renders the generic top-level parameter block
// for tools that do not declare action-specific oneOf branches.
func renderTopLevelProperties(b *strings.Builder, schema json.RawMessage) {
	props := extractProperties(schema)
	required := extractRequired(schema)
	fmt.Fprintln(b)
	fmt.Fprintln(b, "Top-level parameters:")
	if len(props) == 0 {
		fmt.Fprintln(b, "  (no top-level properties)")
		return
	}
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		writeParamDoc(b, props[n], "  ")
	}
	if len(required) > 0 {
		fmt.Fprintln(b)
		fmt.Fprintf(b, "Required: %s\n", strings.Join(required, ", "))
	}
}

// writeActionDoc renders one action branch.
func writeActionDoc(b *strings.Builder, toolName string, a actionDoc) {
	fmt.Fprintf(b, "\n  %s", a.Name)
	if a.Effect != "" {
		fmt.Fprintf(b, " — %s", a.Effect)
	}
	fmt.Fprintln(b)
	if a.Description != "" {
		fmt.Fprintf(b, "    %s\n", oneLine(a.Description, 400))
	}
	if a.ParamsRequired {
		fmt.Fprintln(b, "    params: required")
	} else {
		fmt.Fprintln(b, "    params: optional")
	}
	if len(a.Params) == 0 {
		fmt.Fprintln(b, "    (no action-specific params declared)")
	} else {
		fmt.Fprintln(b, "    params fields:")
		for _, p := range a.Params {
			writeParamDoc(b, p, "      ")
		}
	}
	required := a.RequiredNames
	if len(required) == 0 {
		for _, p := range a.Params {
			if p.Required {
				required = append(required, p.Name)
			}
		}
	}
	if len(a.Params) > 0 || len(required) > 0 {
		if len(required) > 0 {
			fmt.Fprintf(b, "    Required in params: %s\n", strings.Join(required, ", "))
		} else {
			fmt.Fprintln(b, "    Required in params: none")
		}
	}
	for _, ex := range a.Examples {
		payload, ok := marshalExample(ex)
		if !ok {
			continue
		}
		fmt.Fprintln(b, "    Example:")
		fmt.Fprintf(b, "      mpm call %s --payload %s\n", toolName, shellSingleQuote(payload))
	}
}

// writeParamDoc renders one parameter line and its description/nested
// fields. indent is the line prefix (e.g. "  " or "      ").
func writeParamDoc(b *strings.Builder, p paramDoc, indent string) {
	marker := "optional"
	if p.Required {
		marker = "required"
	}
	extras := ""
	if p.Default != "" {
		extras += " default=" + p.Default
	}
	if len(p.EnumValues) > 0 {
		extras += " enum=" + strings.Join(p.EnumValues, "|")
	}
	fmt.Fprintf(b, "%s%-20s %-15s %s%s\n", indent, p.Name, p.Type, marker, extras)
	if p.Description != "" {
		fmt.Fprintf(b, "%s  %s\n", indent, oneLine(p.Description, 240))
	}
	for _, ex := range p.Examples {
		if s, ok := marshalExample(ex); ok {
			fmt.Fprintf(b, "%s  example: %s\n", indent, s)
		}
	}
	for _, nested := range p.Nested {
		writeParamDoc(b, nested, indent+"  ")
	}
	if len(p.OneOf) > 0 {
		for i, alt := range p.OneOf {
			fmt.Fprintf(b, "%s  oneOf[%d]:\n", indent, i+1)
			if len(alt) == 0 {
				fmt.Fprintf(b, "%s    (no fields declared)\n", indent)
				continue
			}
			required := make([]string, 0, len(alt))
			for _, field := range alt {
				if field.Required {
					required = append(required, field.Name)
				}
			}
			if len(required) > 0 {
				fmt.Fprintf(b, "%s    required: %s\n", indent, strings.Join(required, ", "))
			} else {
				fmt.Fprintf(b, "%s    required: none\n", indent)
			}
			for _, field := range alt {
				writeParamDoc(b, field, indent+"    ")
			}
		}
	}
}

// marshalExample renders a schema example as compact JSON. An example
// that cannot be marshalled is skipped rather than making help fail.
func marshalExample(v interface{}) (string, bool) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", false
	}
	return string(data), true
}

// shellSingleQuote wraps s in a shell single-quoted literal, escaping
// embedded single quotes so the printed invocation can be copied as-is.
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// extractActionBranches returns the action-specific branches declared in
// a schema's oneOf list. Branches without an action const/enum are left
// for the generic renderer.
func extractActionBranches(schema json.RawMessage) []actionDoc {
	var doc struct {
		OneOf      []schemaActionBranch `json:"oneOf"`
		Properties struct {
			Params struct {
				Properties map[string]schemaProperty `json:"properties"`
			} `json:"params"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil
	}
	// Some tools declare the shared params field definitions once at the
	// top level and let each action branch restrict required names only
	// (mpm_evidence add/list). Merge those base definitions into every
	// branch that has no inline properties, with branch properties taking
	// precedence when both exist.
	baseParamsProps := doc.Properties.Params.Properties
	out := make([]actionDoc, 0, len(doc.OneOf))
	for _, br := range doc.OneOf {
		name := actionNameFromBranch(br.Properties)
		if name == "" {
			continue
		}
		ad := actionDoc{
			Name:        name,
			Effect:      br.Effect,
			Description: br.Description,
			Examples:    br.Examples,
		}
		for _, r := range br.Required {
			if r == "params" {
				ad.ParamsRequired = true
			}
		}
		if p, ok := br.Properties["params"]; ok {
			merged := make(map[string]schemaProperty, len(baseParamsProps)+len(p.Properties))
			for n, prop := range baseParamsProps {
				merged[n] = prop
			}
			for n, prop := range p.Properties {
				merged[n] = prop
			}
			ad.Params = extractPropertyDocs(merged, p.Required)
			ad.RequiredNames = append(ad.RequiredNames, p.Required...)
		}
		out = append(out, ad)
	}
	return out
}

// actionNameFromBranch extracts the action value a branch binds. A
// branch normally uses {"properties":{"action":{"const":"write"}}};
// enum-of-one is accepted as the equivalent form.
func actionNameFromBranch(props map[string]schemaProperty) string {
	action, ok := props["action"]
	if !ok {
		return ""
	}
	if s, ok := action.Const.(string); ok && s != "" {
		return s
	}
	if len(action.Enum) == 1 {
		return action.Enum[0]
	}
	return ""
}

// extractPropertyDocs converts a schema property map plus its required
// list into stable-order paramDoc entries.
func extractPropertyDocs(props map[string]schemaProperty, required []string) []paramDoc {
	if len(props) == 0 && len(required) == 0 {
		return nil
	}
	reqSet := make(map[string]bool, len(required))
	for _, r := range required {
		reqSet[r] = true
	}
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]paramDoc, 0, len(names)+len(required))
	for _, n := range names {
		out = append(out, propertyToDoc(n, props[n], reqSet[n]))
		delete(reqSet, n)
	}
	// A branch may declare required names without repeating their property
	// definitions. Preserve those names rather than dropping them.
	for _, r := range required {
		if reqSet[r] {
			out = append(out, paramDoc{Name: r, Type: "any", Required: true})
		}
	}
	return out
}

// propertyToDoc builds a paramDoc from one schema property.
func propertyToDoc(name string, p schemaProperty, required bool) paramDoc {
	typ := schemaType(p.Type)
	if typ == "array" && p.Items != nil {
		if itemType := schemaType(p.Items.Type); itemType != "any" {
			typ = "array<" + itemType + ">"
		}
	}
	d := paramDoc{
		Name:        name,
		Type:        typ,
		Required:    required,
		Default:     formatDefault(p.Default),
		Description: p.Description,
		EnumValues:  p.Enum,
		Examples:    p.Examples,
	}
	if len(p.Properties) > 0 {
		d.Nested = extractPropertyDocs(p.Properties, p.Required)
	}
	if len(p.OneOf) > 0 {
		for _, alt := range p.OneOf {
			d.OneOf = append(d.OneOf, extractPropertyDocs(alt.Properties, alt.Required))
		}
	}
	return d
}

// extractActionEnum returns the `enum` array from the top-level
// `action` property of a JSON Schema document. Returns nil if absent.
func extractActionEnum(schema json.RawMessage) []string {
	var doc struct {
		Properties struct {
			Action struct {
				Enum []string `json:"enum"`
			} `json:"action"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil
	}
	return doc.Properties.Action.Enum
}

// extractRequired returns the top-level `required` array from the
// schema. These are the property names that must be present in every
// payload, regardless of action.
func extractRequired(schema json.RawMessage) []string {
	var doc struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil
	}
	return doc.Required
}

// extractProperties flattens the schema's top-level properties into a
// map keyed by name. Each value carries the human-readable summary we
// emit in printToolHelp.
func extractProperties(schema json.RawMessage) map[string]paramDoc {
	var doc struct {
		Properties map[string]schemaProperty `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(schema, &doc); err != nil {
		return nil
	}
	if len(doc.Properties) == 0 {
		return nil
	}
	docs := extractPropertyDocs(doc.Properties, doc.Required)
	out := make(map[string]paramDoc, len(docs))
	for _, d := range docs {
		out[d.Name] = d
	}
	return out
}

// schemaType normalises the JSON Schema `type` field into a short
// human-readable form. JSON Schema permits either a string ("string")
// or a list (["string","null"]); we collapse to the first concrete type.
func schemaType(v interface{}) string {
	switch t := v.(type) {
	case string:
		return t
	case []interface{}:
		for _, x := range t {
			if s, ok := x.(string); ok && s != "null" {
				return s
			}
		}
		return "any"
	default:
		return "any"
	}
}

// formatDefault renders a JSON Schema default value as a one-line
// string. Returns "" when no default is set so callers can suppress
// the field entirely.
func formatDefault(v interface{}) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		if x == "" {
			return ""
		}
		return x
	case bool, float64:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

// prettyJSON reformats raw JSON with 2-space indent. Falls back to the
// raw bytes on marshal error (shouldn't happen for well-formed input).
func prettyJSON(raw json.RawMessage) string {
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(out)
}

// oneLine collapses a multi-line description into a single-line
// summary suitable for a header line. Truncates at maxLen runes.
func oneLine(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxLen {
		s = s[:maxLen] + "..."
	}
	return s
}
