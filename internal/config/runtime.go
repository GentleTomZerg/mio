package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Endpoints holds the effective local endpoints derived from an assembled
// runtime. A zero port means the endpoint is not configured.
type Endpoints struct {
	ProxyHost        string
	ProxyPort        int
	ControllerHost   string
	ControllerPort   int
	ControllerSecret string
	Dashboard        bool
}

// ProxyURL returns the HTTP proxy endpoint for local forwarding checks, or nil
// when no mixed/HTTP proxy port is configured.
func (e Endpoints) ProxyURL() *url.URL {
	if e.ProxyPort <= 0 {
		return nil
	}
	host := e.ProxyHost
	if host == "" {
		host = "127.0.0.1"
	}
	return &url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(e.ProxyPort))}
}

// ControllerURL returns the local controller base URL, or empty when no
// controller is configured.
func (e Endpoints) ControllerURL() string {
	if e.ControllerPort <= 0 {
		return ""
	}
	host := e.ControllerHost
	if host == "" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(e.ControllerPort))
}

// DeriveEndpoints parses an assembled runtime and derives local proxy and
// controller endpoints. Wildcard listeners resolve to loopback.
func DeriveEndpoints(runtime []byte) (Endpoints, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(runtime, &doc); err != nil {
		return Endpoints{}, fmt.Errorf("parse runtime endpoints: %w", err)
	}
	if doc.Kind == 0 {
		return Endpoints{}, fmt.Errorf("parse runtime endpoints: empty runtime")
	}
	root := &doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			return Endpoints{}, fmt.Errorf("parse runtime endpoints: empty runtime")
		}
		root = doc.Content[0]
	}
	root = resolveAliasNode(root)
	if root == nil || root.Kind != yaml.MappingNode {
		return Endpoints{}, fmt.Errorf("parse runtime endpoints: runtime must be a mapping")
	}

	var endpoints Endpoints
	bindHost := "127.0.0.1"
	if node := lookupField(root, "bind-address"); node != nil {
		if value, ok := scalarText(node); ok && value != "" {
			bindHost = localHost(value)
		}
	}
	endpoints.ProxyHost = bindHost

	proxyPort, err := firstPositivePort(root, "mixed-port", "port")
	if err != nil {
		return Endpoints{}, err
	}
	endpoints.ProxyPort = proxyPort

	if node := lookupField(root, "external-controller"); node != nil {
		value, ok := scalarText(node)
		if !ok {
			return Endpoints{}, fmt.Errorf("runtime external-controller must be a string")
		}
		value = strings.TrimSpace(value)
		if value != "" {
			host, port, err := parseController(value)
			if err != nil {
				return Endpoints{}, err
			}
			endpoints.ControllerHost = host
			endpoints.ControllerPort = port
		}
	}
	if node := lookupField(root, "secret"); node != nil {
		if value, ok := scalarText(node); ok {
			endpoints.ControllerSecret = value
		}
	}
	if node := lookupField(root, "external-ui"); node != nil {
		if value, ok := scalarText(node); ok && strings.TrimSpace(value) != "" {
			endpoints.Dashboard = true
		}
	}
	return endpoints, nil
}

func firstPositivePort(root *yaml.Node, keys ...string) (int, error) {
	for _, key := range keys {
		node := lookupField(root, key)
		if node == nil {
			continue
		}
		value, ok := scalarText(node)
		if !ok {
			return 0, fmt.Errorf("runtime %s must be an integer", key)
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		port, err := strconv.Atoi(value)
		if err != nil {
			return 0, fmt.Errorf("runtime %s must be an integer", key)
		}
		if port < 0 || port > 65535 {
			return 0, fmt.Errorf("runtime %s port %d is out of range", key, port)
		}
		if port > 0 {
			return port, nil
		}
	}
	return 0, nil
}

func parseController(value string) (string, int, error) {
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" {
			return "", 0, fmt.Errorf("runtime external-controller %q is invalid", value)
		}
		value = parsed.Host
	}
	host, portText, err := net.SplitHostPort(value)
	if err != nil {
		return "", 0, fmt.Errorf("runtime external-controller %q is invalid", value)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("runtime external-controller %q has an invalid port", value)
	}
	return localHost(host), port, nil
}

func localHost(host string) string {
	host = strings.TrimSpace(host)
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	switch host {
	case "", "*", "0.0.0.0", "::":
		return "127.0.0.1"
	default:
		return host
	}
}

func scalarText(node *yaml.Node) (string, bool) {
	node = resolveAliasNode(node)
	if node == nil || node.Kind != yaml.ScalarNode {
		return "", false
	}
	if node.Tag != "!!str" && node.Tag != "!!int" && node.Tag != "!!bool" {
		return "", false
	}
	return node.Value, true
}
