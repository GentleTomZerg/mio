package overlay

import (
	"fmt"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Change outcomes.
const (
	OutcomeAdded    = "added"
	OutcomeReplaced = "replaced"
	OutcomeMerged   = "merged"
	OutcomeSkipped  = "skipped"
	OutcomeWarning  = "warning"
	OutcomeConflict = "conflict"
	OutcomeFailed   = "failed"
)

// Normalize deep-copies a YAML node, resolves aliases and YAML merge keys, and
// rejects cycles, duplicate keys and malformed user documents. The input is
// never mutated.
func Normalize(node *yaml.Node) (*yaml.Node, error) {
	return normalizeNode(node, make(map[*yaml.Node]bool))
}

func normalizeNode(node *yaml.Node, active map[*yaml.Node]bool) (*yaml.Node, error) {
	if node == nil {
		return nil, nil
	}
	if active[node] {
		return nil, syntaxError(node, "alias cycle detected")
	}
	active[node] = true
	defer delete(active, node)

	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return nil, nil
		}
		if len(node.Content) != 1 {
			return nil, syntaxError(node, "malformed document: expected one root node")
		}
		return normalizeNode(node.Content[0], active)
	case yaml.AliasNode:
		if node.Alias == nil {
			return nil, syntaxError(node, "alias has no target")
		}
		return normalizeNode(node.Alias, active)
	case yaml.ScalarNode:
		return cloneNode(node), nil
	case yaml.SequenceNode:
		copyNode := *node
		copyNode.Anchor = ""
		copyNode.Alias = nil
		copyNode.Style &^= yaml.FlowStyle
		copyNode.Content = make([]*yaml.Node, 0, len(node.Content))
		for _, item := range node.Content {
			normalized, err := normalizeNode(item, active)
			if err != nil {
				return nil, err
			}
			copyNode.Content = append(copyNode.Content, normalized)
		}
		return &copyNode, nil
	case yaml.MappingNode:
		if len(node.Content)%2 != 0 {
			return nil, syntaxError(node, "malformed mapping: odd number of nodes")
		}
		copyNode := *node
		copyNode.Anchor = ""
		copyNode.Alias = nil
		copyNode.Style &^= yaml.FlowStyle
		copyNode.Content = make([]*yaml.Node, 0, len(node.Content))

		seen := make(map[string]*yaml.Node)
		var mergedMaps []*yaml.Node
		seenMerge := false

		for i := 0; i < len(node.Content); i += 2 {
			key, err := normalizeNode(node.Content[i], active)
			if err != nil {
				return nil, err
			}
			if key.Kind != yaml.ScalarNode {
				return nil, syntaxError(node.Content[i], "mapping key must be a scalar string")
			}
			if key.Tag == "!!merge" {
				if seenMerge {
					return nil, syntaxError(node.Content[i], "duplicate merge key")
				}
				seenMerge = true
				value, err := normalizeNode(node.Content[i+1], active)
				if err != nil {
					return nil, err
				}
				switch value.Kind {
				case yaml.MappingNode:
					mergedMaps = append(mergedMaps, value)
				case yaml.SequenceNode:
					for _, item := range value.Content {
						if item.Kind != yaml.MappingNode {
							return nil, syntaxError(node.Content[i+1], "merge key value must contain mappings")
						}
						mergedMaps = append(mergedMaps, item)
					}
				default:
					return nil, syntaxError(node.Content[i+1], "merge key value must be a mapping or sequence of mappings")
				}
				continue
			}
			if key.Tag != "!!str" {
				return nil, syntaxError(node.Content[i], "mapping key must be a string")
			}
			if previous, ok := seen[key.Value]; ok {
				return nil, syntaxError(node.Content[i], "duplicate key %q in mapping (first declared at line %d)", key.Value, previous.Line)
			}
			value, err := normalizeNode(node.Content[i+1], active)
			if err != nil {
				return nil, err
			}
			seen[key.Value] = key
			copyNode.Content = append(copyNode.Content, key, value)
		}

		mergedSeen := make(map[string]bool)
		for _, merged := range mergedMaps {
			for i := 0; i+1 < len(merged.Content); i += 2 {
				key := merged.Content[i]
				if _, ok := seen[key.Value]; ok {
					continue
				}
				if mergedSeen[key.Value] {
					continue
				}
				mergedSeen[key.Value] = true
				copyNode.Content = append(copyNode.Content, cloneNode(key), cloneNode(merged.Content[i+1]))
			}
		}
		return &copyNode, nil
	default:
		return nil, syntaxError(node, "unsupported YAML node kind %d", node.Kind)
	}
}

func cloneNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}
	copyNode := *node
	copyNode.Anchor = ""
	copyNode.Alias = nil
	if copyNode.Kind == yaml.MappingNode || copyNode.Kind == yaml.SequenceNode {
		copyNode.Style &^= yaml.FlowStyle
	}
	if node.Content != nil {
		copyNode.Content = make([]*yaml.Node, 0, len(node.Content))
		for _, child := range node.Content {
			copyNode.Content = append(copyNode.Content, cloneNode(child))
		}
	}
	return &copyNode
}

// Apply returns a transformed copy of base with each rule applied in order.
// Base and source are never mutated. Partial diagnostics are returned even when
// a required import fails or an operation is rejected.
func Apply(base, source *yaml.Node, rules []Rule) (*yaml.Node, Report, error) {
	var report Report
	if err := validateRules(rules); err != nil {
		return nil, report, err
	}
	if base == nil {
		return nil, report, fmt.Errorf("base document is missing")
	}
	normalizedBase, err := Normalize(base)
	if err != nil {
		return nil, report, fmt.Errorf("base document: %w", err)
	}
	if normalizedBase == nil || normalizedBase.Kind != yaml.MappingNode {
		return nil, report, fmt.Errorf("base document must be a mapping")
	}

	var normalizedSource *yaml.Node
	if source != nil {
		normalizedSource, err = Normalize(source)
		if err != nil {
			return nil, report, fmt.Errorf("subscription document: %w", err)
		}
		if isNullNode(normalizedSource) {
			normalizedSource = nil
		}
		if normalizedSource != nil && normalizedSource.Kind != yaml.MappingNode {
			return nil, report, fmt.Errorf("subscription document must be a mapping")
		}
	}

	result := normalizedBase
	for _, currentRule := range rules {
		change, ruleErr := applyRule(result, normalizedSource, currentRule)
		report.Changes = append(report.Changes, change)
		if ruleErr != nil {
			finalizeReport(&report)
			return result, report, fmt.Errorf("%s: %w", FormatPath(currentRule.Path), ruleErr)
		}
	}
	finalizeReport(&report)

	failures := make([]string, 0, len(report.RequiredFailures))
	for _, change := range report.Changes {
		if change.Failed {
			failures = append(failures, fmt.Sprintf("%s: %s", change.Path, change.Reason))
		}
	}
	if len(failures) > 0 {
		return result, report, fmt.Errorf("required imports failed: %s", strings.Join(failures, "; "))
	}
	return result, report, nil
}

func validateRules(rules []Rule) error {
	type seenRule struct {
		path []string
	}
	var seen []seenRule
	for i, currentRule := range rules {
		if len(currentRule.Path) == 0 {
			return fmt.Errorf("rule %d has an empty path", i)
		}
		for _, segment := range currentRule.Path {
			if segment == "" {
				return fmt.Errorf("rule %q has an empty path segment", FormatPath(currentRule.Path))
			}
		}
		if currentRule.Mode != Merge && currentRule.Mode != Replace {
			return fmt.Errorf("rule %q has invalid mode %q", FormatPath(currentRule.Path), currentRule.Mode)
		}
		if reason, reserved := reservedPathReason(currentRule.Path); reserved {
			return fmt.Errorf("rule %q targets reserved %s", FormatPath(currentRule.Path), reason)
		}
		for _, earlier := range seen {
			if equalPath(earlier.path, currentRule.Path) {
				return fmt.Errorf("rule %q is a duplicate path", FormatPath(currentRule.Path))
			}
			if hasPrefix(earlier.path, currentRule.Path) || hasPrefix(currentRule.Path, earlier.path) {
				return fmt.Errorf("rule %q overlaps %q", FormatPath(currentRule.Path), FormatPath(earlier.path))
			}
		}
		seen = append(seen, seenRule{path: append([]string(nil), currentRule.Path...)})
	}
	return nil
}

type sourceStatus string

const (
	sourceFound      sourceStatus = "found"
	sourceMissing    sourceStatus = "missing"
	sourceNull       sourceStatus = "null"
	sourceNonMapping sourceStatus = "non_mapping"
)

type sourceLookup struct {
	status sourceStatus
	node   *yaml.Node
	at     []string
}

func lookupSource(source *yaml.Node, path []string) sourceLookup {
	if source == nil {
		return sourceLookup{status: sourceMissing}
	}
	current := source
	for i, segment := range path {
		if current.Kind != yaml.MappingNode {
			return sourceLookup{status: sourceNonMapping, at: append([]string(nil), path[:i]...)}
		}
		index, value := mappingIndex(current, segment)
		if index < 0 {
			return sourceLookup{status: sourceMissing}
		}
		if i == len(path)-1 {
			if isNullNode(value) {
				return sourceLookup{status: sourceNull, at: append([]string(nil), path[:i+1]...)}
			}
			return sourceLookup{status: sourceFound, node: value}
		}
		if isNullNode(value) {
			return sourceLookup{status: sourceNull, at: append([]string(nil), path[:i+1]...)}
		}
		if value.Kind != yaml.MappingNode {
			return sourceLookup{status: sourceNonMapping, at: append([]string(nil), path[:i+1]...)}
		}
		current = value
	}
	return sourceLookup{status: sourceMissing}
}

func applyRule(result, source *yaml.Node, currentRule Rule) (Change, error) {
	change := Change{
		Path:     FormatPath(currentRule.Path),
		Mode:     currentRule.Mode,
		Required: currentRule.Required,
	}

	if err := validateLocalPath(result, currentRule.Path); err != nil {
		change.Outcome = OutcomeFailed
		change.Reason = err.Error()
		change.Failed = true
		return change, err
	}

	found := lookupSource(source, currentRule.Path)
	switch found.status {
	case sourceMissing, sourceNull:
		if currentRule.Required {
			change.Outcome = OutcomeFailed
			change.Failed = true
			if found.status == sourceNull {
				change.Reason = "required import source is null"
			} else {
				change.Reason = "required import source is missing"
			}
			return change, nil
		}
		change.Outcome = OutcomeSkipped
		if found.status == sourceNull {
			change.Reason = "source value is null"
		} else {
			change.Reason = "source value is missing"
		}
		return change, nil
	case sourceNonMapping:
		reason := fmt.Sprintf("source parent at %s is not a mapping", FormatPath(found.at))
		if currentRule.Required {
			change.Outcome = OutcomeFailed
			change.Reason = reason
			change.Failed = true
			return change, nil
		}
		change.Outcome = OutcomeWarning
		change.Reason = reason + "; local data preserved"
		return change, nil
	}

	sourceValue := found.node
	if isEmptyCollection(sourceValue) {
		if currentRule.Required {
			change.Outcome = OutcomeFailed
			change.Reason = "required import source is an empty collection"
			change.Failed = true
			return change, nil
		}
		change.Outcome = OutcomeWarning
		change.Reason = "source collection is empty; local value preserved"
		return change, nil
	}

	if currentRule.Mode == Merge && sourceValue.Kind == yaml.ScalarNode {
		change.Outcome = OutcomeFailed
		change.Reason = "cannot apply merge to a scalar source value"
		change.Failed = true
		return change, fmt.Errorf("cannot apply merge to a scalar source value")
	}

	destination := lookupLocalValue(result, currentRule.Path)
	if destination == nil {
		setLocalValue(result, currentRule.Path, cloneNode(sourceValue))
		change.Outcome = OutcomeAdded
		change.Reason = "destination was absent; source value copied"
		change.Additions = 1
		return change, nil
	}

	switch currentRule.Mode {
	case Replace:
		change.Outcome = OutcomeReplaced
		if equalNodes(destination, sourceValue) {
			change.Reason = "local value already equals source value"
			change.Duplicates = 1
			return change, nil
		}
		setLocalValue(result, currentRule.Path, cloneNode(sourceValue))
		change.Reason = "local value replaced by source value"
		return change, nil
	case Merge:
		switch {
		case destination.Kind == yaml.MappingNode && sourceValue.Kind == yaml.MappingNode:
			mergeMapping(destination, sourceValue, currentRule.Path, &change)
		case destination.Kind == yaml.SequenceNode && sourceValue.Kind == yaml.SequenceNode:
			mergeSequence(destination, sourceValue, &change)
		default:
			change.Conflicts = append(change.Conflicts, FormatPath(currentRule.Path))
		}
		if len(change.Conflicts) > 0 {
			change.Outcome = OutcomeConflict
			change.Reason = "incompatible nested kinds at " + strings.Join(change.Conflicts, ", ") + "; local branches preserved"
			if currentRule.Required {
				change.Failed = true
			}
		} else {
			change.Outcome = OutcomeMerged
			change.Reason = "source merged into local data"
		}
		return change, nil
	default:
		change.Outcome = OutcomeFailed
		change.Reason = "invalid mode"
		change.Failed = true
		return change, fmt.Errorf("invalid mode %q", currentRule.Mode)
	}
}

func mergeMapping(destination, source *yaml.Node, basePath []string, change *Change) {
	for i := 0; i+1 < len(source.Content); i += 2 {
		sourceKey := source.Content[i]
		sourceValue := source.Content[i+1]
		index, destinationValue := mappingIndex(destination, sourceKey.Value)
		pathHere := appendPath(basePath, sourceKey.Value)
		if index < 0 {
			destination.Content = append(destination.Content, cloneNode(sourceKey), cloneNode(sourceValue))
			change.Additions++
			continue
		}
		switch {
		case destinationValue.Kind == yaml.MappingNode && sourceValue.Kind == yaml.MappingNode:
			mergeMapping(destinationValue, sourceValue, pathHere, change)
		case destinationValue.Kind == yaml.SequenceNode && sourceValue.Kind == yaml.SequenceNode:
			mergeSequence(destinationValue, sourceValue, change)
		case destinationValue.Kind == yaml.ScalarNode && sourceValue.Kind == yaml.ScalarNode:
			if equalNodes(destinationValue, sourceValue) {
				change.Duplicates++
			} else {
				change.Collisions++
			}
		default:
			change.Conflicts = append(change.Conflicts, FormatPath(pathHere))
		}
	}
}

func mergeSequence(destination, source *yaml.Node, change *Change) {
	localItems := append([]*yaml.Node(nil), destination.Content...)
	var kept []*yaml.Node
	merged := make([]*yaml.Node, 0, len(localItems)+len(source.Content))

	for _, sourceItem := range source.Content {
		if containsNode(kept, sourceItem) {
			change.Duplicates++
			continue
		}
		kept = append(kept, sourceItem)
		merged = append(merged, cloneNode(sourceItem))
		if !containsNode(localItems, sourceItem) {
			change.Additions++
		}
	}
	for _, localItem := range localItems {
		if containsNode(kept, localItem) {
			change.Duplicates++
			continue
		}
		kept = append(kept, localItem)
		merged = append(merged, localItem)
	}
	destination.Content = merged
}

func containsNode(nodes []*yaml.Node, target *yaml.Node) bool {
	for _, node := range nodes {
		if equalNodes(node, target) {
			return true
		}
	}
	return false
}

func validateLocalPath(root *yaml.Node, path []string) error {
	current := root
	for i := 0; i < len(path)-1; i++ {
		if current.Kind != yaml.MappingNode {
			return fmt.Errorf("local parent %q is not a mapping", FormatPath(path[:i]))
		}
		index, value := mappingIndex(current, path[i])
		if index < 0 {
			return nil
		}
		if value.Kind != yaml.MappingNode {
			return fmt.Errorf("local parent %q is not a mapping", FormatPath(path[:i+1]))
		}
		current = value
	}
	if current.Kind != yaml.MappingNode {
		return fmt.Errorf("local parent %q is not a mapping", FormatPath(path[:len(path)-1]))
	}
	return nil
}

func lookupLocalValue(root *yaml.Node, path []string) *yaml.Node {
	current := root
	for i, segment := range path {
		if current == nil || current.Kind != yaml.MappingNode {
			return nil
		}
		index, value := mappingIndex(current, segment)
		if index < 0 {
			return nil
		}
		if i == len(path)-1 {
			return value
		}
		current = value
	}
	return nil
}

func setLocalValue(root *yaml.Node, path []string, value *yaml.Node) {
	current := root
	for i := 0; i < len(path)-1; i++ {
		index, next := mappingIndex(current, path[i])
		if index < 0 {
			next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			current.Content = append(current.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: path[i]},
				next,
			)
		}
		current = next
	}
	last := path[len(path)-1]
	index, _ := mappingIndex(current, last)
	if index < 0 {
		current.Content = append(current.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: last},
			value,
		)
		return
	}
	current.Content[index+1] = value
}

func mappingIndex(mapping *yaml.Node, key string) (int, *yaml.Node) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return -1, nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return i, mapping.Content[i+1]
		}
	}
	return -1, nil
}

func isNullNode(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode && node.Tag == "!!null"
}

func isEmptyCollection(node *yaml.Node) bool {
	return node != nil && (node.Kind == yaml.MappingNode || node.Kind == yaml.SequenceNode) && len(node.Content) == 0
}

func appendPath(base []string, segments ...string) []string {
	out := make([]string, 0, len(base)+len(segments))
	out = append(out, base...)
	out = append(out, segments...)
	return out
}

func equalNodes(a, b *yaml.Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Kind == yaml.DocumentNode && len(a.Content) == 1 {
		return equalNodes(a.Content[0], b)
	}
	if b.Kind == yaml.DocumentNode && len(b.Content) == 1 {
		return equalNodes(a, b.Content[0])
	}
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case yaml.ScalarNode:
		if a.Tag != b.Tag {
			return false
		}
		if a.Tag == "!!null" {
			return true
		}
		var aValue, bValue any
		if err := a.Decode(&aValue); err != nil {
			return a.Value == b.Value
		}
		if err := b.Decode(&bValue); err != nil {
			return a.Value == b.Value
		}
		return reflect.DeepEqual(aValue, bValue)
	case yaml.SequenceNode:
		if len(a.Content) != len(b.Content) {
			return false
		}
		for i := range a.Content {
			if !equalNodes(a.Content[i], b.Content[i]) {
				return false
			}
		}
		return true
	case yaml.MappingNode:
		if len(a.Content) != len(b.Content) {
			return false
		}
		matched := make([]bool, len(b.Content)/2)
		for i := 0; i+1 < len(a.Content); i += 2 {
			found := false
			for j := 0; j+1 < len(b.Content); j += 2 {
				if matched[j/2] {
					continue
				}
				if equalNodes(a.Content[i], b.Content[j]) && equalNodes(a.Content[i+1], b.Content[j+1]) {
					matched[j/2] = true
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func finalizeReport(report *Report) {
	var summary Summary
	var failures []string
	for _, change := range report.Changes {
		summary.Additions += change.Additions
		summary.Duplicates += change.Duplicates
		summary.Collisions += change.Collisions
		switch change.Outcome {
		case OutcomeSkipped:
			summary.Skips++
		case OutcomeWarning:
			summary.Warnings++
		}
		summary.Conflicts += len(change.Conflicts)
		if change.Failed {
			summary.Failures++
			if change.Required {
				failures = append(failures, change.Path)
			}
		}
	}
	report.Summary = summary
	report.RequiredFailures = failures
}
