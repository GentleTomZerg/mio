package config

import (
	"errors"
	"strings"
	"testing"
)

func catalogWithNames(names ...string) Catalog {
	providers := make([]Provider, len(names))
	for i, name := range names {
		providers[i] = Provider{Name: name}
	}
	return Catalog{Providers: providers}
}

func TestResolveProviderPrecedence(t *testing.T) {
	all := []string{"alpha", "beta", "work"}

	tests := []struct {
		name       string
		catalog    Catalog
		persisted  string
		defaultP   string
		explicit   string
		wantName   string
		wantSource SelectionSource
	}{
		{
			name:       "explicit wins",
			catalog:    catalogWithNames(all...),
			explicit:   "beta",
			persisted:  "work",
			defaultP:   "alpha",
			wantName:   "beta",
			wantSource: SourceExplicit,
		},
		{
			name:       "persisted wins over default and sole",
			catalog:    catalogWithNames(all...),
			persisted:  "work",
			defaultP:   "alpha",
			wantName:   "work",
			wantSource: SourcePersisted,
		},
		{
			name:       "default wins over sole",
			catalog:    catalogWithNames(all...),
			defaultP:   "alpha",
			wantName:   "alpha",
			wantSource: SourceDefault,
		},
		{
			name:       "sole provider selected without fallthrough",
			catalog:    catalogWithNames("only"),
			wantName:   "only",
			wantSource: SourceSole,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolution, err := ResolveProvider(ResolveInput{
				Catalog:     tt.catalog,
				Preferences: Preferences{DefaultProvider: tt.defaultP},
				Persisted:   tt.persisted,
				Explicit:    tt.explicit,
			})
			if err != nil {
				t.Fatalf("ResolveProvider() error = %v", err)
			}
			if resolution.Name != tt.wantName || resolution.Source != tt.wantSource {
				t.Errorf("resolution = %#v, want name=%q source=%q", resolution, tt.wantName, tt.wantSource)
			}
		})
	}
}

func TestResolveProviderMissingNamedProviderFailsWithoutFallthrough(t *testing.T) {
	tests := []struct {
		name      string
		catalog   Catalog
		persisted string
		defaultP  string
		explicit  string
		wantName  string
		wantFrom  string
	}{
		{
			name:      "missing explicit does not use persisted",
			catalog:   catalogWithNames("work", "travel"),
			persisted: "work",
			explicit:  "ghost",
			wantName:  "ghost",
			wantFrom:  "explicit",
		},
		{
			name:      "missing persisted does not use default",
			catalog:   catalogWithNames("work", "travel"),
			persisted: "ghost",
			defaultP:  "travel",
			wantName:  "ghost",
			wantFrom:  "persisted",
		},
		{
			name:     "missing default does not use sole provider",
			catalog:  catalogWithNames("only"),
			defaultP: "ghost",
			wantName: "ghost",
			wantFrom: "default-provider",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ResolveProvider(ResolveInput{
				Catalog:     tt.catalog,
				Preferences: Preferences{DefaultProvider: tt.defaultP},
				Persisted:   tt.persisted,
				Explicit:    tt.explicit,
			})
			if err == nil {
				t.Fatal("ResolveProvider() expected an error")
			}
			if !errors.Is(err, ErrProviderNotFound) {
				t.Errorf("errors.Is(err, ErrProviderNotFound) = false; err=%v", err)
			}
			for _, want := range []string{tt.wantName, tt.wantFrom, "does not exist", "travel"} {
				if tt.wantFrom == "default-provider" && want == "travel" {
					continue
				}
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want to contain %q", err.Error(), want)
				}
			}
		})
	}
}

func TestResolveProviderExactMatchIsCaseSensitive(t *testing.T) {
	_, err := ResolveProvider(ResolveInput{
		Catalog:  catalogWithNames("work"),
		Explicit: "Work",
	})
	if !errors.Is(err, ErrProviderNotFound) {
		t.Fatalf("error = %v, want ErrProviderNotFound", err)
	}
}

func TestResolveProviderAmbiguousListsSortedNamesAndGuidance(t *testing.T) {
	_, err := ResolveProvider(ResolveInput{
		Catalog: catalogWithNames("work", "alpha", "travel"),
	})
	if !errors.Is(err, ErrAmbiguousProvider) {
		t.Fatalf("errors.Is(err, ErrAmbiguousProvider) = false; err=%v", err)
	}
	for _, want := range []string{"alpha, travel, work", "mio provider switch NAME"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want to contain %q", err.Error(), want)
		}
	}
}

func TestResolveProviderEmptyDirectsToProvidersYAML(t *testing.T) {
	_, err := ResolveProvider(ResolveInput{Catalog: Catalog{}})
	if !errors.Is(err, ErrNoProvider) {
		t.Fatalf("errors.Is(err, ErrNoProvider) = false; err=%v", err)
	}
	if !strings.Contains(err.Error(), "providers.yaml") {
		t.Errorf("error = %q, want providers.yaml guidance", err.Error())
	}
}
