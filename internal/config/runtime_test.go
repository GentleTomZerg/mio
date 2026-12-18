package config

import (
	"testing"
	"time"
)

func TestDeriveEndpoints(t *testing.T) {
	tests := []struct {
		name           string
		runtime        string
		wantProxyHost  string
		wantProxyPort  int
		wantController string
		wantSecret     string
		wantDashboard  bool
		wantErr        bool
	}{
		{
			name: "base endpoints",
			runtime: `
mixed-port: 7890
bind-address: '*'
external-controller: 127.0.0.1:9090
secret: controller-secret
external-ui: ui
`,
			wantProxyHost:  "127.0.0.1",
			wantProxyPort:  7890,
			wantController: "http://127.0.0.1:9090",
			wantSecret:     "controller-secret",
			wantDashboard:  true,
		},
		{
			name: "wildcard controller and port fallback",
			runtime: `
port: 8080
bind-address: 0.0.0.0
external-controller: 0.0.0.0:9091
`,
			wantProxyHost:  "127.0.0.1",
			wantProxyPort:  8080,
			wantController: "http://127.0.0.1:9091",
		},
		{
			name: "mixed port takes precedence and ipv6 loopback",
			runtime: `
mixed-port: 7890
port: 8080
bind-address: ::1
external-controller: '[::1]:9092'
`,
			wantProxyHost:  "::1",
			wantProxyPort:  7890,
			wantController: "http://[::1]:9092",
		},
		{
			name: "absent endpoints",
			runtime: `
proxies: []
`,
			wantProxyHost: "127.0.0.1",
		},
		{
			name: "invalid port",
			runtime: `
mixed-port: not-a-port
`,
			wantErr: true,
		},
		{
			name: "invalid controller",
			runtime: `
external-controller: no-port
`,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DeriveEndpoints([]byte(tt.runtime))
			if tt.wantErr {
				if err == nil {
					t.Fatal("DeriveEndpoints() expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("DeriveEndpoints() error = %v", err)
			}
			if got.ProxyHost != tt.wantProxyHost || got.ProxyPort != tt.wantProxyPort {
				t.Errorf("proxy = %s:%d, want %s:%d", got.ProxyHost, got.ProxyPort, tt.wantProxyHost, tt.wantProxyPort)
			}
			if got.ControllerURL() != tt.wantController {
				t.Errorf("controller = %q, want %q", got.ControllerURL(), tt.wantController)
			}
			if got.ControllerSecret != tt.wantSecret {
				t.Errorf("secret = %q, want %q", got.ControllerSecret, tt.wantSecret)
			}
			if got.Dashboard != tt.wantDashboard {
				t.Errorf("dashboard = %v, want %v", got.Dashboard, tt.wantDashboard)
			}
			proxy := got.ProxyURL()
			if tt.wantProxyPort == 0 {
				if proxy != nil {
					t.Errorf("ProxyURL() = %v, want nil", proxy)
				}
			} else if proxy == nil || proxy.Scheme != "http" {
				t.Errorf("ProxyURL() = %v", proxy)
			}
		})
	}
}

func TestProviderInterval(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "providers.yaml", `
proxy-providers:
  work:
    type: http
    interval: 3600
  local:
    type: file
`)
	catalog, err := LoadProviders(path)
	if err != nil {
		t.Fatal(err)
	}
	work, _ := catalog.Find("work")
	interval, ok := work.Interval()
	if !ok || interval != time.Hour {
		t.Errorf("work.Interval() = %v, %v, want 1h, true", interval, ok)
	}
	local, _ := catalog.Find("local")
	if interval, ok := local.Interval(); ok || interval != 0 {
		t.Errorf("local.Interval() = %v, %v, want 0, false", interval, ok)
	}
}
