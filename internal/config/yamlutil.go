package config

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

type sourceError struct {
	file    string
	line    int
	column  int
	message string
}

func (e *sourceError) Error() string {
	if e.line > 0 {
		return fmt.Sprintf("%s:%d:%d: %s", e.file, e.line, e.column, e.message)
	}
	return fmt.Sprintf("%s: %s", e.file, e.message)
}

func errorAt(file string, node *yaml.Node, format string, args ...any) error {
	err := &sourceError{file: file, message: fmt.Sprintf(format, args...)}
	if node != nil {
		err.line = node.Line
		err.column = node.Column
	}
	return err
}

func decodeRoot(file string, data []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: parse YAML: %w", file, err)
	}
	if doc.Kind == 0 {
		return nil, nil
	}
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return nil, nil
		}
		return doc.Content[0], nil
	}
	return &doc, nil
}

func resolveAliasNode(node *yaml.Node) *yaml.Node {
	for depth := 0; node != nil && node.Kind == yaml.AliasNode && node.Alias != nil && depth < 64; depth++ {
		node = node.Alias
	}
	return node
}

type mappingEntry struct {
	key   *yaml.Node
	value *yaml.Node
}

func strictMappingEntries(node *yaml.Node, file, what string) ([]mappingEntry, error) {
	node = resolveAliasNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, errorAt(file, node, "%s must be a mapping", what)
	}
	if len(node.Content)%2 != 0 {
		return nil, errorAt(file, node, "%s mapping is malformed", what)
	}
	entries := make([]mappingEntry, 0, len(node.Content)/2)
	seen := make(map[string]*yaml.Node)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		value := node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return nil, errorAt(file, key, "%s keys must be strings", what)
		}
		if previous, ok := seen[key.Value]; ok {
			return nil, errorAt(file, key, "duplicate key %q in %s (first declared at line %d)", key.Value, what, previous.Line)
		}
		seen[key.Value] = key
		entries = append(entries, mappingEntry{key: key, value: value})
	}
	return entries, nil
}

func scalarString(node *yaml.Node, file, context string) (string, error) {
	node = resolveAliasNode(node)
	if node == nil || node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", errorAt(file, node, "%s must be a string", context)
	}
	return node.Value, nil
}

func scalarBool(node *yaml.Node, file, context string) (bool, error) {
	node = resolveAliasNode(node)
	if node == nil || node.Kind != yaml.ScalarNode || node.Tag != "!!bool" {
		return false, errorAt(file, node, "%s must be a boolean", context)
	}
	switch node.Value {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, errorAt(file, node, "%s must be a boolean", context)
	}
}

func lookupField(node *yaml.Node, key string) *yaml.Node {
	node = resolveAliasNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func fieldString(node *yaml.Node, key string) string {
	value := lookupField(node, key)
	if value == nil {
		return ""
	}
	value = resolveAliasNode(value)
	if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
		return ""
	}
	return value.Value
}
