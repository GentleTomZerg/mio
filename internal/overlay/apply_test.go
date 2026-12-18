package overlay

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func parseYAMLNode(t *testing.T, document string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(document), &doc); err != nil {
		t.Fatalf("unmarshal fixture: %v\n%s", err, document)
	}
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return nil
		}
		return doc.Content[0]
	}
	return &doc
}

func marshalNode(t *testing.T, node *yaml.Node) string {
	t.Helper()
	data, err := yaml.Marshal(node)
	if err != nil {
		t.Fatalf("marshal node: %v", err)
	}
	return string(data)
}

func rule(t *testing.T, raw string) Rule {
	t.Helper()
	rules, err := parsePolicyYAML(t, raw+": merge\n")
	if err != nil {
		t.Fatalf("parse rule %q: %v", raw, err)
	}
	return rules[0]
}

func rulesYAML(t *testing.T, document string) []Rule {
	t.Helper()
	rules, err := parsePolicyYAML(t, document)
	if err != nil {
		t.Fatalf("parse policy: %v", err)
	}
	return rules
}

func TestApplyWorkedExample(t *testing.T) {
	base := parseYAMLNode(t, `
dns:
  nameserver-policy: {"+.ts.net": 100.100.100.100}
  fake-ip-filter: ["+.lan", "+.local"]
  listen: "127.0.0.1:7874"
`)
	source := parseYAMLNode(t, `
dns:
  nameserver-policy: {"+.ts.net": 8.8.8.8, "+.work": 1.1.1.1}
  fake-ip-filter: ["+.local", "+.work"]
`)
	rules := rulesYAML(t, "dns: merge\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	want := `dns:
    nameserver-policy:
        "+.ts.net": 100.100.100.100
        "+.work": 1.1.1.1
    fake-ip-filter:
        - "+.local"
        - "+.work"
        - "+.lan"
    listen: "127.0.0.1:7874"
`
	if gotYAML := marshalNode(t, got); gotYAML != want {
		t.Errorf("result =\n%s\nwant:\n%s", gotYAML, want)
	}
	if len(report.Changes) != 1 {
		t.Fatalf("changes = %#v, want 1", report.Changes)
	}
	change := report.Changes[0]
	if change.Path != "dns" || change.Mode != Merge || change.Outcome != OutcomeMerged || change.Failed {
		t.Errorf("change = %#v", change)
	}
	if change.Additions != 2 || change.Duplicates != 1 || change.Collisions != 1 || len(change.Conflicts) != 0 {
		t.Errorf("counts = additions:%d duplicates:%d collisions:%d conflicts:%v", change.Additions, change.Duplicates, change.Collisions, change.Conflicts)
	}
	summary := report.Summary
	if summary.Additions != 2 || summary.Duplicates != 1 || summary.Collisions != 1 || summary.Failures != 0 {
		t.Errorf("summary = %#v", summary)
	}
}

func TestApplyMergeMappingsRecursiveAndLocalWins(t *testing.T) {
	base := parseYAMLNode(t, `
hosts:
  keep.local: 10.0.0.1
  nested:
    local-only: true
    shared: local
sniffer:
  enable: true
`)
	source := parseYAMLNode(t, `
hosts:
  new.local: 10.0.0.2
  nested:
    remote-only: true
    shared: remote
  empty-map: {}
sniffer:
  enable: true
  mode: fake
`)
	rules := rulesYAML(t, "hosts: merge\nsniffer: merge\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	want := `hosts:
    keep.local: 10.0.0.1
    nested:
        local-only: true
        shared: local
        remote-only: true
    new.local: 10.0.0.2
    empty-map: {}
sniffer:
    enable: true
    mode: fake
`
	if gotYAML := marshalNode(t, got); gotYAML != want {
		t.Errorf("result =\n%s\nwant:\n%s", gotYAML, want)
	}
	if len(report.Changes) != 2 {
		t.Fatalf("changes = %#v", report.Changes)
	}
	hosts := report.Changes[0]
	if hosts.Outcome != OutcomeMerged || hosts.Additions != 3 || hosts.Collisions != 1 || hosts.Duplicates != 0 {
		t.Errorf("hosts change = %#v", hosts)
	}
	sniffer := report.Changes[1]
	if sniffer.Outcome != OutcomeMerged || sniffer.Additions != 1 || sniffer.Duplicates != 1 {
		t.Errorf("sniffer change = %#v", sniffer)
	}
}

func TestApplyReplaceCopiesWholeUsableValue(t *testing.T) {
	base := parseYAMLNode(t, `
dns:
  listen: 127.0.0.1:7874
  nameserver:
    - 1.1.1.1
    - 8.8.8.8
`)
	source := parseYAMLNode(t, `
dns:
  nameserver:
    - 9.9.9.9
`)
	rules := rulesYAML(t, "dns: replace\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	want := `dns:
    nameserver:
        - 9.9.9.9
`
	if gotYAML := marshalNode(t, got); gotYAML != want {
		t.Errorf("result =\n%s\nwant:\n%s", gotYAML, want)
	}
	if report.Changes[0].Outcome != OutcomeReplaced {
		t.Errorf("change = %#v", report.Changes[0])
	}
}

func TestApplyReplaceEqualAndDifferentCounts(t *testing.T) {
	base := parseYAMLNode(t, "hosts:\n  a: 1\nkeep: true\n")
	source := parseYAMLNode(t, "hosts:\n  a: 1\nnew: 2\n")
	rules := rulesYAML(t, "hosts: replace\nnew: replace\n")

	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if gotYAML := marshalNode(t, got); gotYAML != "hosts:\n    a: 1\nkeep: true\nnew: 2\n" {
		t.Errorf("result = %q", gotYAML)
	}
	if len(report.Changes) != 2 {
		t.Fatalf("changes = %#v", report.Changes)
	}
	if report.Changes[0].Duplicates != 1 || report.Changes[0].Additions != 0 {
		t.Errorf("equal replace change = %#v", report.Changes[0])
	}
	if report.Changes[1].Outcome != OutcomeAdded || report.Changes[1].Additions != 1 {
		t.Errorf("absent replace change = %#v", report.Changes[1])
	}
}

func TestApplySkipsMissingAndNullAndWarnsEmptyOptional(t *testing.T) {
	base := parseYAMLNode(t, "hosts:\n  local: 1\nsniffer:\n  enable: true\ndns:\n  listen: x\n")
	source := parseYAMLNode(t, "hosts: null\ndns: {}\n")
	rules := rulesYAML(t, "hosts: merge\nsniffer: merge\ndns: replace\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if gotYAML := marshalNode(t, got); gotYAML != "hosts:\n    local: 1\nsniffer:\n    enable: true\ndns:\n    listen: x\n" {
		t.Errorf("result mutated on skips: %q", gotYAML)
	}
	if len(report.Changes) != 3 {
		t.Fatalf("changes = %#v", report.Changes)
	}
	if report.Changes[0].Outcome != OutcomeSkipped || report.Changes[0].Reason != "source value is null" {
		t.Errorf("hosts change = %#v", report.Changes[0])
	}
	if report.Changes[1].Outcome != OutcomeSkipped || report.Changes[1].Reason != "source value is missing" {
		t.Errorf("sniffer change = %#v", report.Changes[1])
	}
	if report.Changes[2].Outcome != OutcomeWarning || !strings.Contains(report.Changes[2].Reason, "empty") {
		t.Errorf("dns change = %#v", report.Changes[2])
	}
	if report.Summary.Skips != 2 || report.Summary.Warnings != 1 || report.Summary.Failures != 0 {
		t.Errorf("summary = %#v", report.Summary)
	}
}

func TestApplyRequiredFailuresForMissingNullAndEmpty(t *testing.T) {
	base := parseYAMLNode(t, "hosts:\n  local: 1\n")
	source := parseYAMLNode(t, "null-hosts: null\nempty-hosts: {}\nempty-list: []\n")
	rules := []Rule{
		{Path: []string{"missing-hosts"}, Mode: Merge, Required: true},
		{Path: []string{"null-hosts"}, Mode: Replace, Required: true},
		{Path: []string{"empty-hosts"}, Mode: Merge, Required: true},
		{Path: []string{"empty-list"}, Mode: Merge, Required: true},
	}
	got, report, err := Apply(base, source, rules)
	if err == nil {
		t.Fatal("Apply() expected required import error")
	}
	for _, field := range []string{"missing-hosts", "null-hosts", "empty-hosts", "empty-list", "required"} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error = %q, want to contain %q", err.Error(), field)
		}
	}
	if gotYAML := marshalNode(t, got); gotYAML != "hosts:\n    local: 1\n" {
		t.Errorf("result mutated on failed required imports: %q", gotYAML)
	}
	if len(report.Changes) != 4 {
		t.Fatalf("changes = %#v, want 4 partial diagnostics", report.Changes)
	}
	for i, change := range report.Changes {
		if !change.Failed || change.Outcome != OutcomeFailed {
			t.Errorf("change %d = %#v, want failed", i, change)
		}
	}
	if report.Summary.Failures != 4 || len(report.RequiredFailures) != 4 {
		t.Errorf("summary = %#v requiredFailures = %#v", report.Summary, report.RequiredFailures)
	}
}

func TestApplyRequiredMergeWithNoNewEntriesSucceeds(t *testing.T) {
	base := parseYAMLNode(t, "hosts:\n  a: 1\n")
	source := parseYAMLNode(t, "hosts:\n  a: 1\n")
	rules := rulesYAML(t, "hosts:\n  mode: merge\n  required: true\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if gotYAML := marshalNode(t, got); gotYAML != "hosts:\n    a: 1\n" {
		t.Errorf("result = %q", gotYAML)
	}
	if report.Changes[0].Failed || report.Changes[0].Duplicates != 1 || report.Changes[0].Outcome != OutcomeMerged {
		t.Errorf("change = %#v", report.Changes[0])
	}
}

func TestApplyIncompatibleNestedKindsConflicts(t *testing.T) {
	base := parseYAMLNode(t, `
dns:
  nameserver: ["local"]
  fake-ip-filter: {"local": true}
`)
	source := parseYAMLNode(t, `
dns:
  nameserver: {"remote": true}
  fake-ip-filter: ["remote"]
`)
	t.Run("optional preserves local branch and reports conflicts", func(t *testing.T) {
		rules := rulesYAML(t, "dns: merge\n")
		got, report, err := Apply(base, source, rules)
		if err != nil {
			t.Fatalf("Apply() error = %v", err)
		}
		if gotYAML := marshalNode(t, got); gotYAML != `dns:
    nameserver:
        - "local"
    fake-ip-filter:
        "local": true
` {
			t.Errorf("result =\n%s", gotYAML)
		}
		change := report.Changes[0]
		if change.Outcome != OutcomeConflict || change.Failed {
			t.Errorf("change = %#v", change)
		}
		wantConflicts := []string{"dns.nameserver", "dns.fake-ip-filter"}
		if len(change.Conflicts) != len(wantConflicts) {
			t.Fatalf("conflicts = %#v, want %#v", change.Conflicts, wantConflicts)
		}
		for i := range wantConflicts {
			if change.Conflicts[i] != wantConflicts[i] {
				t.Errorf("conflict[%d] = %q, want %q", i, change.Conflicts[i], wantConflicts[i])
			}
		}
		if report.Summary.Conflicts != 2 || report.Summary.Failures != 0 {
			t.Errorf("summary = %#v", report.Summary)
		}
	})

	t.Run("required conflict fails", func(t *testing.T) {
		rules := rulesYAML(t, "dns:\n  mode: merge\n  required: true\n")
		_, report, err := Apply(base, source, rules)
		if err == nil || !strings.Contains(err.Error(), "dns") || !strings.Contains(err.Error(), "dns.nameserver") {
			t.Fatalf("Apply() error = %v, want conflict path in error", err)
		}
		change := report.Changes[0]
		if change.Outcome != OutcomeConflict || !change.Failed {
			t.Errorf("change = %#v", change)
		}
		if report.Summary.Failures != 1 {
			t.Errorf("summary = %#v", report.Summary)
		}
	})
}

func TestApplySourceNonMappingIntermediate(t *testing.T) {
	base := parseYAMLNode(t, "dns:\n  nameserver: [local]\nhosts:\n  local: 1\n")
	source := parseYAMLNode(t, "dns: not-a-mapping\n")
	rules := rulesYAML(t, "dns.nameserver: replace\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("optional Apply() error = %v", err)
	}
	if gotYAML := marshalNode(t, got); gotYAML != "dns:\n    nameserver:\n        - local\nhosts:\n    local: 1\n" {
		t.Errorf("result mutated: %q", gotYAML)
	}
	change := report.Changes[0]
	if change.Outcome != OutcomeWarning || !strings.Contains(change.Reason, "dns") {
		t.Errorf("change = %#v", change)
	}

	required := []Rule{{Path: []string{"dns", "nameserver"}, Mode: Replace, Required: true}}
	_, report, err = Apply(base, source, required)
	if err == nil || !strings.Contains(err.Error(), "dns.nameserver") {
		t.Fatalf("required Apply() error = %v", err)
	}
	if !report.Changes[0].Failed {
		t.Errorf("required change = %#v", report.Changes[0])
	}
}

func TestApplyRejectsScalarMergeAndNonMappingLocalParent(t *testing.T) {
	t.Run("scalar merge", func(t *testing.T) {
		base := parseYAMLNode(t, "sniffer:\n  enable: true\n")
		source := parseYAMLNode(t, "sniffer: true\n")
		rules := rulesYAML(t, "sniffer: merge\n")
		_, report, err := Apply(base, source, rules)
		if err == nil || !strings.Contains(err.Error(), "scalar") {
			t.Fatalf("Apply() error = %v, want scalar merge rejection", err)
		}
		if report.Changes[0].Failed != true {
			t.Errorf("change = %#v", report.Changes[0])
		}
	})

	t.Run("non-mapping local parent", func(t *testing.T) {
		base := parseYAMLNode(t, "dns: 127.0.0.1:7874\n")
		source := parseYAMLNode(t, "dns:\n  nameserver: [1.1.1.1]\n")
		rules := rulesYAML(t, "dns.nameserver: replace\n")
		got, _, err := Apply(base, source, rules)
		if err == nil || !strings.Contains(err.Error(), "dns") || !strings.Contains(err.Error(), "mapping") {
			t.Fatalf("Apply() error = %v, want non-mapping local parent rejection", err)
		}
		if gotYAML := marshalNode(t, got); gotYAML != "dns: 127.0.0.1:7874\n" {
			t.Errorf("result mutated: %q", gotYAML)
		}
	})

	t.Run("null local parent", func(t *testing.T) {
		base := parseYAMLNode(t, "dns: null\n")
		source := parseYAMLNode(t, "dns:\n  nameserver: [1.1.1.1]\n")
		rules := rulesYAML(t, "dns.nameserver: replace\n")
		if _, _, err := Apply(base, source, rules); err == nil {
			t.Fatal("Apply() expected error for null local parent")
		}
	})
}

func TestApplyDestinationAbsentCreatesParents(t *testing.T) {
	base := parseYAMLNode(t, "hosts:\n  local: 1\n")
	source := parseYAMLNode(t, "dns:\n  nameserver:\n    - 1.1.1.1\n")
	rules := rulesYAML(t, "dns: merge\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if gotYAML := marshalNode(t, got); gotYAML != "hosts:\n    local: 1\ndns:\n    nameserver:\n        - 1.1.1.1\n" {
		t.Errorf("result =\n%s", gotYAML)
	}
	change := report.Changes[0]
	if change.Outcome != OutcomeAdded || change.Additions != 1 {
		t.Errorf("change = %#v", change)
	}
}

func TestApplyEscapedPathTraversesLiteralKeys(t *testing.T) {
	base := parseYAMLNode(t, "hosts:\n  'a.b': local\ndns:\n  nameserver-policy:\n    '+.example.com': 100.100.100.100\n")
	source := parseYAMLNode(t, "hosts:\n  'a.b': remote\n  other: remote2\ndns:\n  nameserver-policy:\n    '+.example.com': 8.8.8.8\n")
	rules := rulesYAML(t, "'hosts.a\\.b': replace\n'dns.nameserver-policy.+\\.example\\.com': replace\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	want := "hosts:\n    'a.b': remote\ndns:\n    nameserver-policy:\n        '+.example.com': 8.8.8.8\n"
	if gotYAML := marshalNode(t, got); gotYAML != want {
		t.Errorf("result =\n%s\nwant:\n%s", gotYAML, want)
	}
	if len(report.Changes) != 2 {
		t.Fatalf("changes = %#v", report.Changes)
	}
	if report.Changes[0].Path != `hosts.a\.b` || report.Changes[1].Path != `dns.nameserver-policy.+\.example\.com` {
		t.Errorf("paths = %q, %q", report.Changes[0].Path, report.Changes[1].Path)
	}
}

func TestApplyListMergeSubscriptionFirstStableDedup(t *testing.T) {
	base := parseYAMLNode(t, `
items:
  - {name: local-first, v: 1}
  - {name: shared, v: 2}
  - {name: shared, v: 3}
  - {name: local-dup, v: 9}
  - {name: local-dup, v: 9}
  - "1"
`)
	source := parseYAMLNode(t, `
items:
  - {name: remote-first, v: 1}
  - {name: shared, v: 2}
  - {v: 2, name: shared}
  - 1
  - {name: shared, v: 999}
`)
	rules := rulesYAML(t, "items: merge\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	want := `items:
    - name: remote-first
      v: 1
    - name: shared
      v: 2
    - 1
    - name: shared
      v: 999
    - name: local-first
      v: 1
    - name: shared
      v: 3
    - name: local-dup
      v: 9
    - "1"
`
	if gotYAML := marshalNode(t, got); gotYAML != want {
		t.Errorf("result =\n%s\nwant:\n%s", gotYAML, want)
	}
	change := report.Changes[0]
	if change.Outcome != OutcomeMerged {
		t.Errorf("change = %#v", change)
	}
	// Additions: remote-first, 1, shared-v999 (shared-v2 exists locally).
	if change.Additions != 3 {
		t.Errorf("Additions = %d, want 3: %#v", change.Additions, change)
	}
	// Duplicates dropped: remote duplicate mapping/order swap, local shared-v2, local-dup duplicate.
	if change.Duplicates != 3 {
		t.Errorf("Duplicates = %d, want 3: %#v", change.Duplicates, change)
	}
	if change.Collisions != 0 || len(change.Conflicts) != 0 {
		t.Errorf("unexpected collisions/conflicts: %#v", change)
	}
}

func TestApplyAliasResolutionAndMergeKeys(t *testing.T) {
	base := parseYAMLNode(t, `
anchor-template: &tpl
  type: http
  interval: 3600
providers:
  a:
    !!merge <<: *tpl
    url: https://example.invalid/a
hosts: &h
  local: 1
`)
	source := parseYAMLNode(t, `
ref: &src
  remote: 1
hosts: *src
`)
	rules := rulesYAML(t, "hosts: merge\n")
	got, _, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	gotYAML := marshalNode(t, got)
	for _, want := range []string{"type: http", "interval: 3600", "url: https://example.invalid/a", "remote: 1"} {
		if !strings.Contains(gotYAML, want) {
			t.Errorf("result missing %q:\n%s", want, gotYAML)
		}
	}
	if strings.Contains(gotYAML, "&") || strings.Contains(gotYAML, "*") {
		t.Errorf("result still contains anchors or aliases:\n%s", gotYAML)
	}
}

func TestApplyRejectsCyclesDuplicatesAndMalformedDocuments(t *testing.T) {
	t.Run("alias cycle", func(t *testing.T) {
		var mapping yaml.Node
		mapping.Kind = yaml.MappingNode
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "self"}
		alias := &yaml.Node{Kind: yaml.AliasNode}
		mapping.Content = []*yaml.Node{key, alias}
		alias.Alias = &mapping
		_, _, err := Apply(&mapping, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "cycle") {
			t.Fatalf("Apply() error = %v, want alias cycle", err)
		}
	})

	t.Run("duplicate base keys", func(t *testing.T) {
		base := parseYAMLNode(t, "dns:\n  nameserver: [1.1.1.1]\ndns:\n  listen: x\n")
		_, _, err := Apply(base, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("Apply() error = %v, want duplicate key rejection", err)
		}
	})

	t.Run("duplicate source keys", func(t *testing.T) {
		base := parseYAMLNode(t, "hosts: {}\n")
		source := parseYAMLNode(t, "hosts:\n  a: 1\n  a: 2\n")
		rules := rulesYAML(t, "hosts: merge\n")
		_, _, err := Apply(base, source, rules)
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("Apply() error = %v, want duplicate source key rejection", err)
		}
	})

	t.Run("malformed merge key", func(t *testing.T) {
		base := parseYAMLNode(t, "!!merge <<: scalar\n")
		_, _, err := Apply(base, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "merge") {
			t.Fatalf("Apply() error = %v, want malformed merge rejection", err)
		}
	})

	t.Run("non-string mapping key", func(t *testing.T) {
		base := parseYAMLNode(t, "123: value\n")
		_, _, err := Apply(base, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "key") {
			t.Fatalf("Apply() error = %v, want malformed key rejection", err)
		}
	})

	t.Run("nil base", func(t *testing.T) {
		if _, _, err := Apply(nil, nil, nil); err == nil {
			t.Fatal("Apply(nil) expected error")
		}
	})

	t.Run("non-mapping base", func(t *testing.T) {
		if _, _, err := Apply(parseYAMLNode(t, "- one\n"), nil, nil); err == nil {
			t.Fatal("Apply(list base) expected error")
		}
	})

	t.Run("null source document behaves as missing", func(t *testing.T) {
		base := parseYAMLNode(t, "hosts:\n  local: 1\n")
		source := parseYAMLNode(t, "null\n")
		got, report, err := Apply(base, source, rulesYAML(t, "hosts: merge\n"))
		if err != nil {
			t.Fatalf("Apply() error = %v", err)
		}
		if gotYAML := marshalNode(t, got); gotYAML != "hosts:\n    local: 1\n" {
			t.Errorf("result = %q", gotYAML)
		}
		if report.Changes[0].Outcome != OutcomeSkipped {
			t.Errorf("change = %#v", report.Changes[0])
		}
	})
}

func TestApplyRejectsReservedRulesAndInvalidRules(t *testing.T) {
	base := parseYAMLNode(t, "hosts: {}\n")
	for _, tt := range []struct {
		name  string
		rules []Rule
		want  string
	}{
		{name: "proxy-providers", rules: []Rule{{Path: []string{"proxy-providers", "x"}, Mode: Replace}}, want: "reserved"},
		{name: "x-mio", rules: []Rule{{Path: []string{"x-mio", "import"}, Mode: Merge}}, want: "reserved"},
		{name: "nested x-mio", rules: []Rule{{Path: []string{"dns", "x-mio"}, Mode: Merge}}, want: "reserved"},
		{name: "empty path", rules: []Rule{{Path: nil, Mode: Merge}}, want: "path"},
		{name: "empty segment", rules: []Rule{{Path: []string{"dns", ""}, Mode: Merge}}, want: "segment"},
		{name: "bad mode", rules: []Rule{{Path: []string{"dns"}, Mode: "union"}}, want: "mode"},
		{name: "duplicate", rules: []Rule{{Path: []string{"dns"}, Mode: Merge}, {Path: []string{"dns"}, Mode: Replace}}, want: "duplicate"},
		{name: "overlap", rules: []Rule{{Path: []string{"dns"}, Mode: Merge}, {Path: []string{"dns", "nameserver"}, Mode: Replace}}, want: "overlap"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Apply(base, nil, tt.rules)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tt.want) {
				t.Fatalf("Apply() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestApplyDoesNotMutateInputs(t *testing.T) {
	base := parseYAMLNode(t, `
hosts:
  local: 1
items: [local]
dns:
  nameserver: [local]
`)
	source := parseYAMLNode(t, `
hosts:
  remote: 2
items: [remote]
dns:
  nameserver: [remote]
`)
	rules := rulesYAML(t, "hosts: merge\nitems: merge\ndns: merge\n")
	baseBefore := marshalNode(t, base)
	sourceBefore := marshalNode(t, source)

	got, _, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if got == base || got == source {
		t.Fatal("Apply() returned an input node pointer")
	}
	if after := marshalNode(t, base); after != baseBefore {
		t.Errorf("base mutated:\nbefore:\n%s\nafter:\n%s", baseBefore, after)
	}
	if after := marshalNode(t, source); after != sourceBefore {
		t.Errorf("source mutated:\nbefore:\n%s\nafter:\n%s", sourceBefore, after)
	}

	// Mutating the result must not change the inputs.
	destHosts := lookupMapping(got, "hosts")
	if destHosts == nil {
		t.Fatal("result missing hosts")
	}
	destHosts.Content[1].Value = "mutated"
	if after := marshalNode(t, source); after != sourceBefore {
		t.Errorf("source changed through result alias:\n%s", after)
	}
	if after := marshalNode(t, base); after != baseBefore {
		t.Errorf("base changed through result alias:\n%s", after)
	}
}

func TestApplyRepeatedReportsAreStable(t *testing.T) {
	baseYAML := "hosts:\n  local: 1\nitems: [local]\n"
	sourceYAML := "hosts:\n  remote: 2\nitems: [remote]\n"
	rules := rulesYAML(t, "hosts: merge\nitems: merge\n")
	base := parseYAMLNode(t, baseYAML)
	source := parseYAMLNode(t, sourceYAML)

	got1, report1, err1 := Apply(base, source, rules)
	got2, report2, err2 := Apply(base, source, rules)
	if err1 != nil || err2 != nil {
		t.Fatalf("Apply errors = %v, %v", err1, err2)
	}
	if marshalNode(t, got1) != marshalNode(t, got2) {
		t.Error("repeated Apply produced different runtime")
	}
	if len(report1.Changes) != len(report2.Changes) {
		t.Fatalf("changes lengths differ: %#v vs %#v", report1, report2)
	}
	for i := range report1.Changes {
		a, b := report1.Changes[i], report2.Changes[i]
		if a.Outcome != b.Outcome || a.Reason != b.Reason || a.Additions != b.Additions || a.Duplicates != b.Duplicates || a.Collisions != b.Collisions || len(a.Conflicts) != len(b.Conflicts) {
			t.Errorf("change %d differs: %#v vs %#v", i, a, b)
		}
	}
	if report1.Summary != report2.Summary {
		t.Errorf("summaries differ: %#v vs %#v", report1.Summary, report2.Summary)
	}
}

func TestNormalizePreservesScalarTypesForEquality(t *testing.T) {
	base := parseYAMLNode(t, "items: [1, true, \"1\", 1.0]\n")
	source := parseYAMLNode(t, "items: [1, \"1\", true, 1.0, 1]\n")
	rules := rulesYAML(t, "items: merge\n")
	got, report, err := Apply(base, source, rules)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if gotYAML := marshalNode(t, got); gotYAML != "items: [1, \"1\", true, 1.0]\n" && gotYAML != "items:\n    - 1\n    - \"1\"\n    - true\n    - 1.0\n" {
		t.Errorf("result = %q", gotYAML)
	}
	// The scalar types distinguish 1 from "1"; one source duplicate of 1 dropped.
	if report.Changes[0].Duplicates != 5 {
		t.Errorf("change = %#v", report.Changes[0])
	}
	if report.Changes[0].Additions != 0 {
		t.Errorf("change = %#v", report.Changes[0])
	}
}

func lookupMapping(node *yaml.Node, key string) *yaml.Node {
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
