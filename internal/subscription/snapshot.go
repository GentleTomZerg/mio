// Package subscription reads provider cache snapshots and coordinates
// isolated preparation through mihomo when activation needs usable data.
package subscription

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/config"
)

var (
	// ErrCacheUnreadable reports a cache path that cannot be inspected or read.
	ErrCacheUnreadable = errors.New("provider cache is unreadable")
	// ErrCacheMalformed reports a cache document that is not a valid mapping.
	ErrCacheMalformed = errors.New("provider cache is malformed")
)

// Snapshot describes one read-only provider cache read. A missing cache has
// Exists=false and a nil Node. Path is empty when no cache path is configured
// on the provider.
type Snapshot struct {
	Path     string
	Exists   bool
	ModTime  time.Time
	Node     *yaml.Node
	Prepared bool
	Warning  string
}

// CachePath resolves the provider's native cache path relative to the upstream
// home. Relative paths remain relative to the upstream home.
func CachePath(provider config.Provider, upstreamHome string) (string, bool) {
	raw, ok := provider.CachePath()
	if !ok || raw == "" {
		return "", false
	}
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(upstreamHome, path)
	}
	return filepath.Clean(path), true
}

// LoadSnapshot reads a provider cache snapshot once without modifying it.
// Missing cache files are reported as an absent snapshot rather than an error.
func LoadSnapshot(provider config.Provider, upstreamHome string) (Snapshot, error) {
	path, ok := CachePath(provider, upstreamHome)
	if !ok {
		return Snapshot{}, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Snapshot{Path: path, Exists: false}, nil
		}
		return Snapshot{}, fmt.Errorf("%w: stat cache %s: %w", ErrCacheUnreadable, path, err)
	}
	if info.IsDir() {
		return Snapshot{}, fmt.Errorf("%w: cache %s is a directory", ErrCacheMalformed, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: read cache %s: %w", ErrCacheUnreadable, path, err)
	}
	root, err := decodeCacheDocument(path, data)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{
		Path:    path,
		Exists:  true,
		ModTime: info.ModTime(),
		Node:    root,
	}, nil
}

func decodeCacheDocument(file string, data []byte) (*yaml.Node, error) {
	root, err := decodeRoot(file, data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCacheMalformed, err)
	}
	if root == nil {
		return nil, fmt.Errorf("%w: cache %s is empty", ErrCacheMalformed, file)
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: cache %s must be a mapping", ErrCacheMalformed, file)
	}
	return root, nil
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
