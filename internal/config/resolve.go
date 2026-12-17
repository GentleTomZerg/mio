package config

import (
	"errors"
	"fmt"
	"strings"
)

// SelectionSource identifies which resolution rule chose a provider.
type SelectionSource string

const (
	SourceExplicit  SelectionSource = "explicit"
	SourcePersisted SelectionSource = "persisted_selection"
	SourceDefault   SelectionSource = "default_provider"
	SourceSole      SelectionSource = "sole_provider"
)

var (
	ErrProviderNotFound  = errors.New("provider not found")
	ErrAmbiguousProvider = errors.New("provider ambiguous")
	ErrNoProvider        = errors.New("no provider configured")
)

// ResolveInput supplies the ordered provider selection inputs.
type ResolveInput struct {
	Catalog     Catalog
	Preferences Preferences
	Persisted   string
	Explicit    string
}

// Resolution is the provider name chosen for the next start and its source.
type Resolution struct {
	Name   string
	Source SelectionSource
}

// ResolveProvider applies explicit, persisted, default-provider, then sole
// provider resolution. A named provider that no longer exists fails without
// falling through to another subscription.
func ResolveProvider(in ResolveInput) (Resolution, error) {
	if in.Explicit != "" {
		if _, ok := in.Catalog.Find(in.Explicit); ok {
			return Resolution{Name: in.Explicit, Source: SourceExplicit}, nil
		}
		return Resolution{}, missingProviderError(in.Explicit, "explicit provider", in.Catalog)
	}
	if in.Persisted != "" {
		if _, ok := in.Catalog.Find(in.Persisted); ok {
			return Resolution{Name: in.Persisted, Source: SourcePersisted}, nil
		}
		return Resolution{}, missingProviderError(in.Persisted, "persisted selection", in.Catalog)
	}
	if in.Preferences.DefaultProvider != "" {
		if _, ok := in.Catalog.Find(in.Preferences.DefaultProvider); ok {
			return Resolution{Name: in.Preferences.DefaultProvider, Source: SourceDefault}, nil
		}
		return Resolution{}, missingProviderError(in.Preferences.DefaultProvider, "default-provider", in.Catalog)
	}
	switch in.Catalog.Len() {
	case 0:
		return Resolution{}, fmt.Errorf("%w: no providers are defined in providers.yaml", ErrNoProvider)
	case 1:
		return Resolution{Name: in.Catalog.Providers[0].Name, Source: SourceSole}, nil
	default:
		names := in.Catalog.Names()
		return Resolution{}, fmt.Errorf("%w: multiple providers are available (%s); run 'mio provider switch NAME' to choose one", ErrAmbiguousProvider, strings.Join(names, ", "))
	}
}

func missingProviderError(name, source string, catalog Catalog) error {
	if names := catalog.Names(); len(names) > 0 {
		return fmt.Errorf("%w: provider %q from %s does not exist; available providers: %s", ErrProviderNotFound, name, source, strings.Join(names, ", "))
	}
	return fmt.Errorf("%w: provider %q from %s does not exist", ErrProviderNotFound, name, source)
}
