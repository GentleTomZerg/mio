package overlay

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func parsePolicyYAML(t *testing.T, document string) ([]Rule, error) {
	t.Helper()
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(document), &node); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		return ParsePolicy(node.Content[0])
	}
	return ParsePolicy(&node)
}

func TestParsePolicySupportsShortAndLongForms(t *testing.T) {
	rules, err := parsePolicyYAML(t, `
'dns.nameserver-policy.+\.example\.com': replace
sniffer: merge
hosts:
  mode: merge
  required: true
dns.nameserver: replace
`)
	if err != nil {
		t.Fatalf("ParsePolicy() error = %v", err)
	}
	want := []Rule{
		{Path: []string{"dns", "nameserver-policy", "+.example.com"}, Mode: Replace},
		{Path: []string{"sniffer"}, Mode: Merge},
		{Path: []string{"hosts"}, Mode: Merge, Required: true},
		{Path: []string{"dns", "nameserver"}, Mode: Replace},
	}
	if len(rules) != len(want) {
		t.Fatalf("got %d rules, want %d: %#v", len(rules), len(want), rules)
	}
	for i := range want {
		if !equalSegments(rules[i].Path, want[i].Path) {
			t.Errorf("rule %d path = %#v, want %#v", i, rules[i].Path, want[i].Path)
		}
		if rules[i].Mode != want[i].Mode {
			t.Errorf("rule %d mode = %q, want %q", i, rules[i].Mode, want[i].Mode)
		}
		if rules[i].Required != want[i].Required {
			t.Errorf("rule %d required = %v, want %v", i, rules[i].Required, want[i].Required)
		}
	}
}

func TestParsePolicyEmptyImportsNothing(t *testing.T) {
	for _, document := range []string{"{}", "null", ""} {
		t.Run(document, func(t *testing.T) {
			if document == "null" || document == "" {
				rules, err := ParsePolicy(nil)
				if err != nil || len(rules) != 0 {
					t.Fatalf("ParsePolicy(nil) = %#v, %v; want empty, nil", rules, err)
				}
				return
			}
			rules, err := parsePolicyYAML(t, document)
			if err != nil || len(rules) != 0 {
				t.Fatalf("ParsePolicy() = %#v, %v; want empty, nil", rules, err)
			}
		})
	}
}

func TestParsePolicyBackslashEscapes(t *testing.T) {
	rules, err := parsePolicyYAML(t, `'a\\b': merge`+"\n"+`'\.': replace`+"\n")
	if err != nil {
		t.Fatalf("ParsePolicy() error = %v", err)
	}
	if got, want := rules[0].Path, []string{`a\b`}; !equalSegments(got, want) {
		t.Errorf("escaped backslash path = %#v, want %#v", got, want)
	}
	if got, want := rules[1].Path, []string{"."}; !equalSegments(got, want) {
		t.Errorf("escaped dot path = %#v, want %#v", got, want)
	}
}

func TestParsePolicyRejectsInvalidPaths(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     string
	}{
		{name: "unknown escape", document: `'dns\q': merge`, want: "unknown escape"},
		{name: "dangling escape", document: `'dns\': merge`, want: "dangling escape"},
		{name: "leading empty segment", document: `'.dns': merge`, want: "empty segment"},
		{name: "trailing empty segment", document: `'dns.': merge`, want: "empty segment"},
		{name: "middle empty segment", document: `'dns..servers': merge`, want: "empty segment"},
		{name: "empty path", document: `'': merge`, want: "empty segment"},
		{name: "reserved proxy-providers", document: `proxy-providers: merge`, want: "reserved"},
		{name: "reserved x-mio", document: `x-mio.import: merge`, want: "reserved"},
		{name: "reserved nested x-mio", document: `dns.x-mio: merge`, want: "reserved"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parsePolicyYAML(t, tt.document)
			if err == nil {
				t.Fatal("ParsePolicy() expected an error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want to contain %q", err.Error(), tt.want)
			}
		})
	}
}

func TestParsePolicyRejectsDuplicatesAndOverlaps(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     string
	}{
		{
			name:     "decoded duplicate",
			document: "'dns': merge\n\"dns\": replace\n",
			want:     "duplicate",
		},
		{
			name:     "exact duplicate",
			document: "dns: merge\ndns: replace\n",
			want:     "duplicate",
		},
		{
			name:     "ancestor then descendant",
			document: "dns: merge\ndns.nameserver: replace\n",
			want:     "overlap",
		},
		{
			name:     "descendant then ancestor",
			document: "dns.nameserver: replace\ndns: merge\n",
			want:     "overlap",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parsePolicyYAML(t, tt.document)
			if err == nil {
				t.Fatal("ParsePolicy() expected an error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want to contain %q", err.Error(), tt.want)
			}
		})
	}
}

func TestParsePolicyAllowsSiblingPrefixes(t *testing.T) {
	rules, err := parsePolicyYAML(t, "dns: merge\ndns2: replace\n")
	if err != nil {
		t.Fatalf("ParsePolicy() error = %v", err)
	}
	if len(rules) != 2 {
		t.Fatalf("got %d rules, want 2", len(rules))
	}
}

func TestParsePolicyRejectsInvalidModes(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     string
	}{
		{name: "unknown scalar mode", document: "dns: keep", want: `invalid import mode`},
		{name: "union mode", document: "dns: union", want: `invalid import mode`},
		{name: "null value", document: "dns:", want: "mode"},
		{name: "scalar wrong type", document: "dns: true", want: "mode"},
		{name: "empty mapping", document: "dns: {}", want: `requires "mode"`},
		{name: "unknown mapping key", document: "dns: {mode: merge, to: x}", want: "unknown"},
		{name: "required not bool", document: "dns: {mode: merge, required: 'true'}", want: "required"},
		{name: "missing mode with required", document: "dns: {required: true}", want: `requires "mode"`},
		{name: "duplicate mapping key", document: "dns: {mode: merge, mode: replace}", want: "duplicate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parsePolicyYAML(t, tt.document)
			if err == nil {
				t.Fatal("ParsePolicy() expected an error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want to contain %q", err.Error(), tt.want)
			}
		})
	}
}

func TestParsePolicyReportsLineAndColumn(t *testing.T) {
	_, err := parsePolicyYAML(t, "\n\ndns: bogus\n")
	if err == nil {
		t.Fatal("ParsePolicy() expected an error")
	}
	var syntaxErr *SyntaxError
	if !asSyntaxError(err, &syntaxErr) {
		t.Fatalf("error type = %T, want *SyntaxError", err)
	}
	if syntaxErr.Line != 3 {
		t.Errorf("Line = %d, want 3", syntaxErr.Line)
	}
	if syntaxErr.Column == 0 {
		t.Errorf("Column = 0, want non-zero")
	}
}

func TestFormatPathRoundTrips(t *testing.T) {
	segs := []string{"dns", "nameserver-policy", "+.example.com", `a\b`}
	encoded := FormatPath(segs)
	decoded, err := ParsePath(encoded)
	if err != nil {
		t.Fatalf("ParsePath(%q) error = %v", encoded, err)
	}
	if !equalSegments(decoded, segs) {
		t.Errorf("round trip = %#v, want %#v (encoded %q)", decoded, segs, encoded)
	}
}

func equalSegments(a, b []string) bool {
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

func asSyntaxError(err error, target **SyntaxError) bool {
	if e, ok := err.(*SyntaxError); ok {
		*target = e
		return true
	}
	return false
}
