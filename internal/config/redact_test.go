package config

import (
	"strings"
	"testing"
)

func TestRedactURLStripsCredentialsPathQueryAndFragment(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantHost string
		secrets  []string
	}{
		{
			name:     "userinfo and token query",
			raw:      "https://user:pass@example.invalid/subscribe?token=SECRET-TOKEN",
			wantHost: "example.invalid",
			secrets:  []string{"user", "pass", "SECRET-TOKEN", "subscribe"},
		},
		{
			name:     "token in path and fragment",
			raw:      "https://example.invalid/api/v1/client/sub/SUPER-SECRET#fragment-secret",
			wantHost: "example.invalid",
			secrets:  []string{"SUPER-SECRET", "fragment-secret", "/api/"},
		},
		{
			name:     "malformed value is completely redacted",
			raw:      "://not a url?token=SECRET",
			wantHost: "",
			secrets:  []string{"SECRET", "not a url"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			redacted := RedactURL(tt.raw)
			if tt.wantHost != "" && !strings.Contains(redacted, tt.wantHost) {
				t.Errorf("RedactURL(%q) = %q, want host %q", tt.raw, redacted, tt.wantHost)
			}
			for _, secret := range tt.secrets {
				if strings.Contains(redacted, secret) {
					t.Errorf("RedactURL(%q) = %q leaked %q", tt.raw, redacted, secret)
				}
			}
		})
	}
}
