package config

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/overlay"
)

// Provider is one native provider definition with its parsed import policy.
type Provider struct {
	Name       string
	Definition *yaml.Node
	Imports    []overlay.Rule
}

// Catalog holds the providers defined in providers.yaml.
type Catalog struct {
	Providers []Provider
}

// Names returns defined provider names in sorted order.
func (c Catalog) Names() []string {
	names := make([]string, len(c.Providers))
	for i, provider := range c.Providers {
		names[i] = provider.Name
	}
	sort.Strings(names)
	return names
}

// Len returns the number of defined providers.
func (c Catalog) Len() int {
	return len(c.Providers)
}

// Find resolves a provider by exact name.
func (c Catalog) Find(name string) (Provider, bool) {
	for _, provider := range c.Providers {
		if provider.Name == name {
			return provider, true
		}
	}
	return Provider{}, false
}

// LoadProviders loads native provider definitions and validates import policy
// syntax while preserving all other upstream fields.
func LoadProviders(path string) (Catalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Catalog{}, fmt.Errorf("read providers %s: %w", path, err)
	}
	root, err := decodeRoot(path, data)
	if err != nil {
		return Catalog{}, err
	}
	if root == nil {
		return Catalog{}, nil
	}
	top, err := strictMappingEntries(root, path, "providers file")
	if err != nil {
		return Catalog{}, err
	}

	var providersNode *yaml.Node
	for _, entry := range top {
		if entry.key.Value != "proxy-providers" {
			return Catalog{}, errorAt(path, entry.key, "unknown providers setting %q", entry.key.Value)
		}
		providersNode = entry.value
	}
	if providersNode == nil {
		return Catalog{}, nil
	}
	providerEntries, err := strictMappingEntries(providersNode, path, "proxy-providers")
	if err != nil {
		return Catalog{}, err
	}

	catalog := Catalog{Providers: make([]Provider, 0, len(providerEntries))}
	for _, entry := range providerEntries {
		name := entry.key.Value
		if name == "" {
			return Catalog{}, errorAt(path, entry.key, "provider name must not be empty")
		}
		definition := resolveAliasNode(entry.value)
		if definition == nil || definition.Kind != yaml.MappingNode {
			return Catalog{}, errorAt(path, entry.value, "provider %q definition must be a mapping", name)
		}

		cleanDefinition, imports, err := parseProviderExtension(definition, name, path)
		if err != nil {
			return Catalog{}, err
		}
		catalog.Providers = append(catalog.Providers, Provider{
			Name:       name,
			Definition: cleanDefinition,
			Imports:    imports,
		})
	}
	return catalog, nil
}

func parseProviderExtension(definition *yaml.Node, name, file string) (*yaml.Node, []overlay.Rule, error) {
	var imports []overlay.Rule
	var xMioNode *yaml.Node
	xMioKeyIndex := -1
	seenXMio := false

	for i := 0; i+1 < len(definition.Content); i += 2 {
		key := definition.Content[i]
		if key.Kind != yaml.ScalarNode || key.Value != "x-mio" {
			continue
		}
		if seenXMio {
			return nil, nil, errorAt(file, key, "duplicate extension %q in provider %q", "x-mio", name)
		}
		seenXMio = true
		xMioKeyIndex = i
		xMioNode = definition.Content[i+1]
	}

	if xMioKeyIndex >= 0 {
		entries, err := strictMappingEntries(xMioNode, file, fmt.Sprintf("x-mio for provider %q", name))
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range entries {
			switch entry.key.Value {
			case "import":
				rules, err := overlay.ParsePolicy(entry.value)
				if err != nil {
					return nil, nil, wrapPolicyError(file, err)
				}
				imports = rules
			default:
				return nil, nil, errorAt(file, entry.key, "unknown x-mio setting %q in provider %q", entry.key.Value, name)
			}
		}
	}

	clean := *definition
	clean.Content = make([]*yaml.Node, 0, len(definition.Content))
	for i := 0; i+1 < len(definition.Content); i += 2 {
		if i == xMioKeyIndex {
			continue
		}
		clean.Content = append(clean.Content, definition.Content[i], definition.Content[i+1])
	}
	return &clean, imports, nil
}

func wrapPolicyError(file string, err error) error {
	var syntaxErr *overlay.SyntaxError
	if errors.As(err, &syntaxErr) {
		return &sourceError{
			file:    file,
			line:    syntaxErr.Line,
			column:  syntaxErr.Column,
			message: syntaxErr.Message,
		}
	}
	return fmt.Errorf("%s: %w", file, err)
}

// Type returns the native provider type field.
func (p Provider) Type() string {
	return fieldString(p.Definition, "type")
}

// URL returns the provider URL field when present.
func (p Provider) URL() (string, bool) {
	node := lookupField(p.Definition, "url")
	if node == nil {
		return "", false
	}
	node = resolveAliasNode(node)
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", false
	}
	return node.Value, true
}

// CachePath returns the native provider path field when present.
func (p Provider) CachePath() (string, bool) {
	node := lookupField(p.Definition, "path")
	if node == nil {
		return "", false
	}
	node = resolveAliasNode(node)
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", false
	}
	return node.Value, true
}

// Interval returns the native provider refresh interval when configured.
func (p Provider) Interval() (time.Duration, bool) {
	node := resolveAliasNode(lookupField(p.Definition, "interval"))
	if node == nil || node.Kind != yaml.ScalarNode {
		return 0, false
	}
	seconds, err := strconv.Atoi(node.Value)
	if err != nil || seconds <= 0 {
		return 0, false
	}
	return time.Duration(seconds) * time.Second, true
}

// RequiredImportNames returns required import paths in declaration order.
func (p Provider) RequiredImportNames() []string {
	var names []string
	for _, rule := range p.Imports {
		if rule.Required {
			names = append(names, overlay.FormatPath(rule.Path))
		}
	}
	return names
}

// HeaderKeys returns configured header names in sorted order without values.
func (p Provider) HeaderKeys() []string {
	node := resolveAliasNode(lookupField(p.Definition, "header"))
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	keys := make([]string, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind == yaml.ScalarNode && key.Tag == "!!str" {
			keys = append(keys, key.Value)
		}
	}
	sort.Strings(keys)
	return keys
}
