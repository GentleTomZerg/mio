package config

import (
	"fmt"
	"net"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	defaultTUNInet4Address = "198.18.0.1"
	defaultTUNInet6Address = "fdfe:dcba:9876::1"
)

// RuntimeRequirements describes runtime features that affect process
// privilege and health verification.
type RuntimeRequirements struct {
	TUN              bool
	TUNInterfaceName string
	TUNInet4Address  string
	TUNInet6Address  string
}

// LoadRequirements reads a runtime or base document and derives requirements.
func LoadRequirements(path string) (RuntimeRequirements, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return RuntimeRequirements{}, fmt.Errorf("read runtime requirements %s: %w", path, err)
	}
	requirements, err := DeriveRequirements(data)
	if err != nil {
		return RuntimeRequirements{}, fmt.Errorf("%s: %w", path, err)
	}
	return requirements, nil
}

// DeriveRequirements parses an assembled runtime and reports features that
// require elevated privileges or startup verification.
func DeriveRequirements(runtime []byte) (RuntimeRequirements, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(runtime, &doc); err != nil {
		return RuntimeRequirements{}, fmt.Errorf("parse runtime requirements: %w", err)
	}
	if doc.Kind == 0 {
		return RuntimeRequirements{}, nil
	}
	root := &doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return RuntimeRequirements{}, nil
		}
		root = doc.Content[0]
	}
	root = resolveAliasNode(root)
	if root == nil {
		return RuntimeRequirements{}, nil
	}
	if root.Kind != yaml.MappingNode {
		return RuntimeRequirements{}, fmt.Errorf("parse runtime requirements: runtime must be a mapping")
	}
	tun := lookupField(root, "tun")
	if tun == nil {
		return RuntimeRequirements{}, nil
	}
	tun = resolveAliasNode(tun)
	if tun.Kind == yaml.ScalarNode && tun.Tag == "!!null" {
		return RuntimeRequirements{}, nil
	}
	if tun.Kind != yaml.MappingNode {
		return RuntimeRequirements{}, fmt.Errorf("runtime tun must be a mapping")
	}
	enableNode := lookupField(tun, "enable")
	if enableNode == nil {
		return RuntimeRequirements{}, nil
	}
	enableNode = resolveAliasNode(enableNode)
	if enableNode.Kind == yaml.ScalarNode && enableNode.Tag == "!!null" {
		return RuntimeRequirements{}, nil
	}
	if enableNode.Kind != yaml.ScalarNode || enableNode.Tag != "!!bool" {
		return RuntimeRequirements{}, fmt.Errorf("runtime tun.enable must be a boolean")
	}
	if enableNode.Value != "true" {
		return RuntimeRequirements{}, nil
	}

	requirements := RuntimeRequirements{
		TUN:             true,
		TUNInet4Address: defaultTUNInet4Address,
		TUNInet6Address: defaultTUNInet6Address,
	}
	if nameNode := lookupField(tun, "interface-name"); nameNode != nil {
		nameNode = resolveAliasNode(nameNode)
		if nameNode.Kind != yaml.ScalarNode || nameNode.Tag != "!!str" {
			return RuntimeRequirements{}, fmt.Errorf("runtime tun.interface-name must be a string")
		}
		requirements.TUNInterfaceName = strings.TrimSpace(nameNode.Value)
	}
	for _, field := range []struct {
		name    string
		target  *string
		version string
	}{
		{"inet4-address", &requirements.TUNInet4Address, "4"},
		{"inet6-address", &requirements.TUNInet6Address, "6"},
	} {
		node := lookupField(tun, field.name)
		if node == nil {
			continue
		}
		node = resolveAliasNode(node)
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
			return RuntimeRequirements{}, fmt.Errorf("runtime tun.%s must be a string", field.name)
		}
		ip, err := parseTUNAddress(node.Value, field.version)
		if err != nil {
			return RuntimeRequirements{}, fmt.Errorf("runtime tun.%s: %w", field.name, err)
		}
		*field.target = ip
	}
	return requirements, nil
}

func parseTUNAddress(value, version string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("address must not be empty")
	}
	if strings.Contains(value, "/") {
		ip, _, err := net.ParseCIDR(value)
		if err != nil {
			return "", fmt.Errorf("invalid address %q", value)
		}
		return ip.String(), nil
	}
	ip := net.ParseIP(value)
	if ip == nil {
		return "", fmt.Errorf("invalid address %q", value)
	}
	if version == "4" {
		if ipv4 := ip.To4(); ipv4 != nil {
			return ipv4.String(), nil
		}
		return "", fmt.Errorf("address %q is not IPv4", value)
	}
	if ip.To4() != nil {
		return "", fmt.Errorf("address %q is not IPv6", value)
	}
	return ip.String(), nil
}
