// Package overlay parses mio import policies and transforms YAML values.
package overlay

import (
	"fmt"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Mode selects how a usable source value is combined with local data.
type Mode string

const (
	Merge   Mode = "merge"
	Replace Mode = "replace"
)

// Rule describes one path-targeted import.
type Rule struct {
	Path     []string
	Mode     Mode
	Required bool
}

// Change records the outcome of applying one rule.
type Change struct {
	Path       string
	Outcome    string
	Reason     string
	Mode       Mode
	Required   bool
	Additions  int
	Duplicates int
	Collisions int
	Conflicts  []string
	Failed     bool
}

// Summary aggregates change outcomes without exposing values.
type Summary struct {
	Additions  int
	Duplicates int
	Collisions int
	Skips      int
	Warnings   int
	Conflicts  int
	Failures   int
}

// Report collects changes from applying rules.
type Report struct {
	Changes          []Change
	Summary          Summary
	RequiredFailures []string
}

// SyntaxError reports invalid import policy syntax at a YAML source position.
type SyntaxError struct {
	Line    int
	Column  int
	Message string
}

func (e *SyntaxError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("line %d, column %d: %s", e.Line, e.Column, e.Message)
	}
	return e.Message
}

func syntaxError(node *yaml.Node, format string, args ...any) error {
	err := &SyntaxError{Message: fmt.Sprintf(format, args...)}
	if node != nil {
		err.Line = node.Line
		err.Column = node.Column
	}
	return err
}

// ParsePath splits an encoded policy path at unescaped dots. A backslash
// escapes only a literal dot or backslash. Empty segments, dangling escapes
// and unknown escapes are rejected.
func ParsePath(raw string) ([]string, error) {
	if raw == "" {
		return nil, fmt.Errorf("empty segment")
	}

	var segments []string
	var segment strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch c {
		case '\\':
			if i+1 >= len(raw) {
				return nil, fmt.Errorf("dangling escape")
			}
			next := raw[i+1]
			if next != '.' && next != '\\' {
				return nil, fmt.Errorf("unknown escape \\%c", next)
			}
			segment.WriteByte(next)
			i++
		case '.':
			if segment.Len() == 0 {
				return nil, fmt.Errorf("empty segment")
			}
			segments = append(segments, segment.String())
			segment.Reset()
		default:
			segment.WriteByte(c)
		}
	}
	if segment.Len() == 0 {
		return nil, fmt.Errorf("empty segment")
	}
	segments = append(segments, segment.String())
	return segments, nil
}

// FormatPath encodes decoded path segments using the policy escape syntax.
func FormatPath(segments []string) string {
	var b strings.Builder
	for i, segment := range segments {
		if i > 0 {
			b.WriteByte('.')
		}
		for _, r := range segment {
			if r == '.' || r == '\\' {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ParsePolicy parses one provider's import policy node. An absent node or an
// empty mapping imports nothing.
func ParsePolicy(node *yaml.Node) ([]Rule, error) {
	if node == nil {
		return nil, nil
	}
	node = resolveAlias(node)
	if node.Kind != yaml.MappingNode {
		return nil, syntaxError(node, "import policy must be a mapping")
	}
	if len(node.Content) == 0 {
		return nil, nil
	}
	if len(node.Content)%2 != 0 {
		return nil, syntaxError(node, "import policy mapping is malformed")
	}

	type parsedRule struct {
		rule Rule
		raw  string
		node *yaml.Node
	}
	var parsed []parsedRule

	for i := 0; i < len(node.Content); i += 2 {
		keyNode := node.Content[i]
		valueNode := node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
			return nil, syntaxError(keyNode, "import path must be a string")
		}
		raw := keyNode.Value
		path, err := ParsePath(raw)
		if err != nil {
			return nil, syntaxError(keyNode, "invalid import path %q: %v", raw, err)
		}
		if reason, reserved := reservedPathReason(path); reserved {
			return nil, syntaxError(keyNode, "import path %q targets reserved %s", raw, reason)
		}

		mode, required, err := parseMode(valueNode, raw)
		if err != nil {
			return nil, err
		}

		for _, earlier := range parsed {
			if equalPath(earlier.rule.Path, path) {
				return nil, syntaxError(keyNode, "duplicate decoded import path %q (also declared at line %d as %q)", FormatPath(path), earlier.node.Line, earlier.raw)
			}
			if hasPrefix(earlier.rule.Path, path) || hasPrefix(path, earlier.rule.Path) {
				return nil, syntaxError(keyNode, "import path %q overlaps %q", raw, earlier.raw)
			}
		}

		parsed = append(parsed, parsedRule{
			rule: Rule{Path: append([]string(nil), path...), Mode: mode, Required: required},
			raw:  raw,
			node: keyNode,
		})
	}

	rules := make([]Rule, len(parsed))
	for i := range parsed {
		rules[i] = parsed[i].rule
	}
	return rules, nil
}

func parseMode(node *yaml.Node, rawPath string) (Mode, bool, error) {
	node = resolveAlias(node)
	switch node.Kind {
	case yaml.ScalarNode:
		mode, ok := scalarMode(node)
		if !ok {
			return "", false, syntaxError(node, "invalid import mode %q for %q; expected \"merge\" or \"replace\", or a mapping with mode and optional required", node.Value, rawPath)
		}
		return mode, false, nil
	case yaml.MappingNode:
		var mode Mode
		var modeSet bool
		var required bool
		seen := make(map[string]*yaml.Node)
		for i := 0; i < len(node.Content); i += 2 {
			keyNode := node.Content[i]
			valueNode := node.Content[i+1]
			if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
				return "", false, syntaxError(keyNode, "import rule %q has a non-string setting name", rawPath)
			}
			key := keyNode.Value
			if previous, ok := seen[key]; ok {
				return "", false, syntaxError(keyNode, "duplicate setting %q in import rule %q (first declared at line %d)", key, rawPath, previous.Line)
			}
			seen[key] = keyNode
			switch key {
			case "mode":
				valueNode = resolveAlias(valueNode)
				parsed, ok := scalarMode(valueNode)
				if !ok {
					return "", false, syntaxError(valueNode, "invalid import mode %q for %q; expected \"merge\" or \"replace\"", valueNode.Value, rawPath)
				}
				mode = parsed
				modeSet = true
			case "required":
				valueNode = resolveAlias(valueNode)
				if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!bool" {
					return "", false, syntaxError(valueNode, "required for %q must be a boolean", rawPath)
				}
				parsed, err := strconv.ParseBool(valueNode.Value)
				if err != nil {
					return "", false, syntaxError(valueNode, "required for %q must be a boolean", rawPath)
				}
				required = parsed
			default:
				return "", false, syntaxError(keyNode, "unknown setting %q in import rule %q", key, rawPath)
			}
		}
		if !modeSet {
			return "", false, syntaxError(node, "import rule %q requires \"mode\"", rawPath)
		}
		return mode, required, nil
	default:
		return "", false, syntaxError(node, "import rule %q must use \"merge\", \"replace\", or a mapping with mode and optional required", rawPath)
	}
}

func scalarMode(node *yaml.Node) (Mode, bool) {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", false
	}
	switch Mode(node.Value) {
	case Merge:
		return Merge, true
	case Replace:
		return Replace, true
	default:
		return "", false
	}
}

func reservedPathReason(path []string) (string, bool) {
	if len(path) > 0 && path[0] == "proxy-providers" {
		return `section "proxy-providers"`, true
	}
	for _, segment := range path {
		if segment == "x-mio" {
			return `metadata "x-mio"`, true
		}
	}
	return "", false
}

func resolveAlias(node *yaml.Node) *yaml.Node {
	seen := 0
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil && seen < 64 {
		node = node.Alias
		seen++
	}
	return node
}

func equalPath(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func hasPrefix(path, prefix []string) bool {
	if len(path) < len(prefix) {
		return false
	}
	for i := range prefix {
		if path[i] != prefix[i] {
			return false
		}
	}
	return true
}
