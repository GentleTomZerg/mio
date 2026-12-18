package config

import (
	"fmt"
	"os"

	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/overlay"
)

// BuildInput supplies pure, parsed inputs for one offline runtime assembly.
type BuildInput struct {
	Base         *yaml.Node
	Subscription *yaml.Node
	Provider     Provider
}

// BuildResult contains the serialized runtime and the import report. Runtime
// is nil when Build fails; Report may still contain partial diagnostics.
type BuildResult struct {
	Runtime []byte
	Report  overlay.Report
}

// ImportWarnings returns value-free warnings for skipped or warned import rules.
func (r BuildResult) ImportWarnings() []string {
	var warnings []string
	for _, change := range r.Report.Changes {
		switch change.Outcome {
		case overlay.OutcomeSkipped, overlay.OutcomeWarning:
			warnings = append(warnings, fmt.Sprintf("imports: %s [%s] %s (%s)", change.Path, change.Mode, change.Outcome, change.Reason))
		}
	}
	return warnings
}

// LoadBase reads and parses base.yaml without validating or rewriting it.
func LoadBase(path string) (*yaml.Node, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read base %s: %w", path, err)
	}
	root, err := decodeRoot(path, data)
	if err != nil {
		return nil, err
	}
	return root, nil
}

// Build assembles exactly one selected provider into a runtime from parsed
// base, provider definition and optional subscription snapshot. It performs no
// I/O and never mutates its inputs.
func Build(in BuildInput) (BuildResult, error) {
	var result BuildResult
	if in.Provider.Name == "" {
		return result, fmt.Errorf("provider name must not be empty")
	}

	definition, err := overlay.Normalize(in.Provider.Definition)
	if err != nil {
		return result, fmt.Errorf("provider %q definition: %w", in.Provider.Name, err)
	}
	if definition == nil || definition.Kind != yaml.MappingNode {
		return result, fmt.Errorf("provider %q definition must be a mapping", in.Provider.Name)
	}
	stripPrivateMetadata(definition)

	applied, report, err := overlay.Apply(in.Base, in.Subscription, in.Provider.Imports)
	result.Report = report
	if err != nil {
		return result, err
	}

	stripPrivateMetadata(applied)
	installProvider(applied, in.Provider.Name, definition)

	if err := validateRuntimeNode(applied, in.Provider.Name); err != nil {
		return result, err
	}
	runtime, err := yaml.Marshal(applied)
	if err != nil {
		return result, fmt.Errorf("serialize runtime: %w", err)
	}
	result.Runtime = runtime
	return result, nil
}

// ValidateRuntime parses and checks an assembled runtime offline.
func ValidateRuntime(runtime []byte, providerName string) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(runtime, &doc); err != nil {
		return fmt.Errorf("parse runtime: %w", err)
	}
	if doc.Kind == 0 {
		return fmt.Errorf("runtime must be a mapping")
	}
	root := &doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return fmt.Errorf("runtime must be a mapping")
		}
		root = doc.Content[0]
	}
	normalized, err := overlay.Normalize(root)
	if err != nil {
		return fmt.Errorf("runtime: %w", err)
	}
	return validateRuntimeNode(normalized, providerName)
}

func validateRuntimeNode(runtime *yaml.Node, providerName string) error {
	if runtime == nil || runtime.Kind != yaml.MappingNode {
		return fmt.Errorf("runtime must be a mapping")
	}
	if privatePath := findPrivateMetadata(runtime, nil); privatePath != "" {
		return fmt.Errorf("runtime contains private x-mio metadata at %s", privatePath)
	}
	providers := lookupField(runtime, "proxy-providers")
	if providers == nil {
		return fmt.Errorf("runtime is missing proxy-providers")
	}
	if providers.Kind != yaml.MappingNode {
		return fmt.Errorf("runtime proxy-providers must be a mapping")
	}
	count := len(providers.Content) / 2
	if count != 1 {
		return fmt.Errorf("runtime must contain exactly one provider in proxy-providers, got %d", count)
	}
	key := providers.Content[0]
	definition := providers.Content[1]
	if key.Kind != yaml.ScalarNode || key.Value != providerName {
		return fmt.Errorf("runtime installs provider %q, want %q", key.Value, providerName)
	}
	if definition.Kind != yaml.MappingNode {
		return fmt.Errorf("runtime provider %q definition must be a mapping", providerName)
	}
	return nil
}

func installProvider(runtime *yaml.Node, name string, definition *yaml.Node) {
	providers := &yaml.Node{
		Kind: yaml.MappingNode,
		Tag:  "!!map",
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: name},
			definition,
		},
	}
	for i := 0; i+1 < len(runtime.Content); i += 2 {
		if runtime.Content[i].Kind == yaml.ScalarNode && runtime.Content[i].Value == "proxy-providers" {
			runtime.Content[i+1] = providers
			return
		}
	}
	runtime.Content = append(runtime.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "proxy-providers"},
		providers,
	)
}

func stripPrivateMetadata(node *yaml.Node) {
	if node == nil {
		return
	}
	switch node.Kind {
	case yaml.MappingNode:
		filtered := make([]*yaml.Node, 0, len(node.Content))
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			value := node.Content[i+1]
			if key.Kind == yaml.ScalarNode && key.Value == "x-mio" {
				continue
			}
			stripPrivateMetadata(value)
			filtered = append(filtered, key, value)
		}
		node.Content = filtered
	case yaml.SequenceNode:
		for _, child := range node.Content {
			stripPrivateMetadata(child)
		}
	}
}

func findPrivateMetadata(node *yaml.Node, path []string) string {
	if node == nil {
		return ""
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			value := node.Content[i+1]
			if key.Kind == yaml.ScalarNode && key.Value == "x-mio" {
				return overlay.FormatPath(append(append([]string(nil), path...), key.Value))
			}
			if found := findPrivateMetadata(value, append(append([]string(nil), path...), key.Value)); found != "" {
				return found
			}
		}
	case yaml.SequenceNode:
		for _, child := range node.Content {
			if found := findPrivateMetadata(child, path); found != "" {
				return found
			}
		}
	}
	return ""
}
