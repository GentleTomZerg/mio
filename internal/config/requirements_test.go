package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeriveRequirementsTUN(t *testing.T) {
	tests := []struct {
		name      string
		runtime   string
		want      RuntimeRequirements
		wantError bool
	}{
		{
			name:    "no tun section",
			runtime: "mixed-port: 7890\n",
			want:    RuntimeRequirements{},
		},
		{
			name: "disabled tun",
			runtime: `tun:
  enable: false
  interface-name: Meta
`,
			want: RuntimeRequirements{},
		},
		{
			name: "enabled tun with defaults",
			runtime: `tun:
  enable: true
`,
			want: RuntimeRequirements{
				TUN:             true,
				TUNInet4Address: "198.18.0.1",
				TUNInet6Address: "fdfe:dcba:9876::1",
			},
		},
		{
			name: "enabled tun with explicit fields",
			runtime: `tun:
  enable: true
  interface-name: utun-mio
  inet4-address: 172.19.0.1/30
  inet6-address: 'fd00::1/126'
`,
			want: RuntimeRequirements{
				TUN:              true,
				TUNInterfaceName: "utun-mio",
				TUNInet4Address:  "172.19.0.1",
				TUNInet6Address:  "fd00::1",
			},
		},
		{
			name: "alias resolved",
			runtime: `base: &tun
  enable: true
tun: *tun
`,
			want: RuntimeRequirements{
				TUN:             true,
				TUNInet4Address: "198.18.0.1",
				TUNInet6Address: "fdfe:dcba:9876::1",
			},
		},
		{
			name:      "invalid enable type",
			runtime:   "tun:\n  enable: maybe\n",
			wantError: true,
		},
		{
			name:      "invalid tun type",
			runtime:   "tun: true\n",
			wantError: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DeriveRequirements([]byte(tt.runtime))
			if tt.wantError {
				if err == nil {
					t.Fatal("DeriveRequirements() expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("DeriveRequirements() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("DeriveRequirements() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestLoadRequirements(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.yaml")
	if err := os.WriteFile(path, []byte("tun:\n  enable: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadRequirements(path)
	if err != nil {
		t.Fatalf("LoadRequirements() error = %v", err)
	}
	if !got.TUN || got.TUNInet4Address != "198.18.0.1" {
		t.Errorf("LoadRequirements() = %#v", got)
	}
	if _, err := LoadRequirements(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("LoadRequirements(missing) expected error")
	}
}
