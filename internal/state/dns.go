package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DNSValue records automatic or explicit ordered resolver settings.
type DNSValue struct {
	Mode    string   `json:"mode"`
	Servers []string `json:"servers,omitempty"`
}

// DNSRecord is the durable ownership evidence persisted in dns.json before
// system DNS changes are applied.
type DNSRecord struct {
	Version  int      `json:"version"`
	Service  string   `json:"service"`
	Original DNSValue `json:"original"`
	Applied  DNSValue `json:"applied"`
}

// LoadDNS reads dns.json from stateDir. The bool reports whether the file
// exists.
func LoadDNS(stateDir string) (DNSRecord, bool, error) {
	if stateDir == "" {
		return DNSRecord{}, false, nil
	}
	path := filepath.Join(stateDir, "dns.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return DNSRecord{}, false, nil
		}
		return DNSRecord{}, false, fmt.Errorf("read DNS state %s: %w", path, err)
	}
	var record DNSRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return DNSRecord{}, false, fmt.Errorf("parse DNS state %s: %w", path, err)
	}
	if strings.TrimSpace(record.Service) == "" {
		return DNSRecord{}, false, fmt.Errorf("parse DNS state %s: service identity is missing", path)
	}
	if err := validateDNSValue("original", record.Original); err != nil {
		return DNSRecord{}, false, fmt.Errorf("parse DNS state %s: %w", path, err)
	}
	if err := validateDNSValue("applied", record.Applied); err != nil {
		return DNSRecord{}, false, fmt.Errorf("parse DNS state %s: %w", path, err)
	}
	return record, true, nil
}

func validateDNSValue(field string, value DNSValue) error {
	switch value.Mode {
	case "automatic":
		return nil
	case "explicit":
		if len(value.Servers) == 0 {
			return fmt.Errorf("%s DNS mode is explicit without servers", field)
		}
		for _, server := range value.Servers {
			if strings.TrimSpace(server) == "" {
				return fmt.Errorf("%s DNS server list contains an empty entry", field)
			}
		}
		return nil
	default:
		return fmt.Errorf("%s DNS mode %q is invalid", field, value.Mode)
	}
}

// SaveDNS atomically replaces dns.json with record.
func SaveDNS(stateDir string, record DNSRecord) error {
	if stateDir == "" {
		return fmt.Errorf("save DNS state: state directory is empty")
	}
	if record.Version == 0 {
		record.Version = Version
	}
	data, err := marshalRecord(record)
	if err != nil {
		return fmt.Errorf("encode DNS state: %w", err)
	}
	if err := EnsurePrivateDir(stateDir); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(stateDir, "dns.json"), data)
}

// ClearDNS removes dns.json. A missing file is already clear.
func ClearDNS(stateDir string) error {
	if stateDir == "" {
		return nil
	}
	path := filepath.Join(stateDir, "dns.json")
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("clear DNS state %s: %w", path, err)
	}
	syncDir(stateDir)
	return nil
}
