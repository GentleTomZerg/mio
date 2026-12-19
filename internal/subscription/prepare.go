package subscription

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/GentleTomZerg/mio/internal/config"
	"github.com/GentleTomZerg/mio/internal/mihomo"
)

const (
	defaultPrepareTimeout = 20 * time.Second
	cleanupTimeout        = 10 * time.Second
	maxPreparedCacheBytes = 64 << 20
	isolatedProviderPath  = "./proxy_providers/provider.yaml"
)

var (
	unauthorizedPattern = statusPattern("401")
	forbiddenPattern    = statusPattern("403")
)

func statusPattern(code string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\berror:\s*` + code + `\b|\bhttp(?:/[0-9.]+)?\s+` + code + `\b|\bstatus(?:\s+code)?\s*[:=]?\s*` + code + `\b|\b` + code + `\s+(?:unauthorized|forbidden)\b`)
}

// ActivationError reports a provider authorization or activation gate failure.
type ActivationError struct {
	StatusCode int
}

func (e *ActivationError) Error() string {
	status := "Unauthorized"
	if e.StatusCode == 403 {
		status = "Forbidden"
	}
	return fmt.Sprintf("provider activation required (HTTP %d %s): enable the subscription on the provider's official website and retry", e.StatusCode, status)
}

type processAdapter interface {
	Validate(context.Context, string) error
	Launch(context.Context, string, mihomo.LaunchOptions) (mihomo.Instance, error)
	Stop(context.Context, mihomo.Instance) error
}

type readyRequest struct {
	Instance         mihomo.Instance
	ControllerURL    string
	ControllerSecret string
	Provider         string
	LogPath          string
	CachePath        string
}

// Manager reads provider caches and prepares missing or malformed remote
// caches through a bounded, isolated mihomo instance.
type Manager struct {
	Binary       string
	UpstreamHome string
	Timeout      time.Duration

	processFor  func(home string) processAdapter
	waitReady   func(context.Context, readyRequest) error
	makeTempDir func() (string, error)
}

// NewManager constructs a subscription manager for one upstream home.
func NewManager(binary, upstreamHome string, timeout time.Duration) *Manager {
	if timeout <= 0 {
		timeout = defaultPrepareTimeout
	}
	return &Manager{
		Binary:       binary,
		UpstreamHome: upstreamHome,
		Timeout:      timeout,
	}
}

// Ensure returns a usable snapshot. A valid cache is reused immediately,
// regardless of age. A missing remote cache is prepared only when imports need
// it; malformed or unreadable remote caches are replaced only after isolated
// preparation succeeds.
func (m *Manager) Ensure(ctx context.Context, provider config.Provider) (Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m == nil {
		return Snapshot{}, fmt.Errorf("subscription manager is nil")
	}
	snapshot, loadErr := LoadSnapshot(provider, m.UpstreamHome)
	if loadErr == nil && snapshot.Exists && snapshot.Node != nil {
		return snapshot, nil
	}

	cachePath, hasPath := CachePath(provider, m.UpstreamHome)
	if strings.EqualFold(strings.TrimSpace(provider.Type()), "file") {
		if loadErr != nil {
			return Snapshot{}, withRequiredImports(fmt.Errorf("provider %q local file cache unavailable: %w", provider.Name, loadErr), provider)
		}
		if !hasPath {
			return Snapshot{}, withRequiredImports(fmt.Errorf("provider %q has no local file path configured", provider.Name), provider)
		}
		return Snapshot{}, withRequiredImports(fmt.Errorf("provider %q local file cache is missing at %s", provider.Name, cachePath), provider)
	}

	if loadErr == nil && !snapshot.Exists && len(provider.Imports) == 0 {
		return snapshot, nil
	}

	if !hasPath {
		if loadErr != nil {
			return Snapshot{}, withRequiredImports(fmt.Errorf("provider %q cache is unavailable: %w", provider.Name, loadErr), provider)
		}
		if len(provider.RequiredImportNames()) > 0 {
			return Snapshot{}, withRequiredImports(fmt.Errorf("provider %q has no cache path configured", provider.Name), provider)
		}
		return Snapshot{Warning: "no cache path configured; optional imports skipped"}, nil
	}

	prepared, prepErr := m.prepare(ctx, provider, cachePath)
	if prepErr != nil {
		if loadErr != nil {
			return Snapshot{}, withRequiredImports(fmt.Errorf("prepare provider %q after unusable cache: %w (cache error: %w)", provider.Name, prepErr, loadErr), provider)
		}
		if required := provider.RequiredImportNames(); len(required) > 0 {
			return Snapshot{}, withRequiredImports(fmt.Errorf("prepare provider %q: %w", provider.Name, prepErr), provider)
		}
		var activationErr *ActivationError
		if errors.Is(prepErr, ErrCacheUnreadable) || errors.Is(prepErr, ErrCacheMalformed) || errors.As(prepErr, &activationErr) {
			return Snapshot{}, fmt.Errorf("prepare provider %q: %w", provider.Name, prepErr)
		}
		return Snapshot{
			Path:    cachePath,
			Warning: fmt.Sprintf("preparation failed: %v; optional imports skipped", prepErr),
		}, nil
	}
	return prepared, nil
}

func withRequiredImports(err error, provider config.Provider) error {
	required := provider.RequiredImportNames()
	if len(required) == 0 {
		return err
	}
	return fmt.Errorf("%w; required imports have no usable cache: %s", err, strings.Join(required, ", "))
}

func (m *Manager) prepare(ctx context.Context, provider config.Provider, targetPath string) (snapshot Snapshot, err error) {
	timeout := m.Timeout
	if timeout <= 0 {
		timeout = defaultPrepareTimeout
	}
	prepareCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	makeTempDir := m.makeTempDir
	if makeTempDir == nil {
		makeTempDir = func() (string, error) {
			return os.MkdirTemp("", "mio-prepare-*")
		}
	}
	tempRoot, err := makeTempDir()
	if err != nil {
		return Snapshot{}, fmt.Errorf("create isolated preparation directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(tempRoot); removeErr != nil && err == nil {
			err = fmt.Errorf("remove isolated preparation directory %s: %w", tempRoot, removeErr)
		}
	}()

	tempHome := filepath.Join(tempRoot, "home")
	if err := os.Mkdir(tempHome, 0o700); err != nil {
		return Snapshot{}, fmt.Errorf("create isolated mihomo home: %w", err)
	}
	runtimePath := filepath.Join(tempRoot, "config.yaml")
	isolatedCachePath := filepath.Join(tempHome, "proxy_providers", "provider.yaml")

	proxyPort, err := allocateLoopbackPort()
	if err != nil {
		return Snapshot{}, err
	}
	controllerPort, err := allocateLoopbackPort()
	for err == nil && controllerPort == proxyPort {
		controllerPort, err = allocateLoopbackPort()
	}
	if err != nil {
		return Snapshot{}, err
	}
	secret, err := generateSecret()
	if err != nil {
		return Snapshot{}, err
	}

	definition, err := cloneYAMLNode(provider.Definition, make(map[*yaml.Node]*yaml.Node))
	if err != nil {
		return Snapshot{}, fmt.Errorf("copy provider definition: %w", err)
	}
	if err := rewriteProviderPath(definition, isolatedProviderPath); err != nil {
		return Snapshot{}, fmt.Errorf("prepare isolated provider definition: %w", err)
	}
	base, err := isolatedBase(proxyPort, controllerPort, secret)
	if err != nil {
		return Snapshot{}, fmt.Errorf("build isolated preparation config: %w", err)
	}
	built, err := config.Build(config.BuildInput{
		Base:     base,
		Provider: config.Provider{Name: provider.Name, Definition: definition},
	})
	if err != nil {
		return Snapshot{}, fmt.Errorf("build isolated preparation config: %w", err)
	}
	if err := writePrivateFile(runtimePath, built.Runtime); err != nil {
		return Snapshot{}, fmt.Errorf("write isolated preparation config: %w", err)
	}

	processFor := m.processFor
	if processFor == nil {
		processFor = func(home string) processAdapter {
			return mihomo.NewProcess(m.Binary, home, filepath.Join(home, "logs"))
		}
	}
	proc := processFor(tempHome)
	if err := proc.Validate(prepareCtx, runtimePath); err != nil {
		return Snapshot{}, fmt.Errorf("validate isolated preparation config: %w", err)
	}
	inst, err := proc.Launch(prepareCtx, runtimePath, mihomo.LaunchOptions{})
	if err != nil {
		return Snapshot{}, fmt.Errorf("launch isolated preparation: %w", err)
	}
	running := true
	stopChild := func() error {
		if !running {
			return nil
		}
		stopCtx, stopCancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer stopCancel()
		stopErr := proc.Stop(stopCtx, inst)
		if stopErr == nil || errors.Is(stopErr, mihomo.ErrProcessExited) {
			running = false
			return nil
		}
		return stopErr
	}
	defer func() {
		if running {
			_ = stopChild()
		}
	}()
	fail := func(cause error) (Snapshot, error) {
		if stopErr := stopChild(); stopErr != nil {
			return Snapshot{}, fmt.Errorf("%w; cleanup failed: %v", cause, stopErr)
		}
		return Snapshot{}, cause
	}

	logPath := filepath.Join(tempHome, "logs", "mihomo.log")
	waitReady := m.waitReady
	if waitReady == nil {
		waitReady = m.waitForProviderReady
	}
	waitErr := waitReady(prepareCtx, readyRequest{
		Instance:         inst,
		ControllerURL:    fmt.Sprintf("http://127.0.0.1:%d", controllerPort),
		ControllerSecret: secret,
		Provider:         provider.Name,
		LogPath:          logPath,
		CachePath:        isolatedCachePath,
	})
	if waitErr != nil {
		if errors.Is(prepareCtx.Err(), context.DeadlineExceeded) {
			waitErr = fmt.Errorf("preparation timed out after %s: %w", timeout, waitErr)
		}
		return fail(waitErr)
	}
	if stopErr := stopChild(); stopErr != nil {
		return Snapshot{}, fmt.Errorf("stop isolated preparation: %w", stopErr)
	}

	data, err := readAccessibleCache(isolatedCachePath)
	if err != nil {
		return Snapshot{}, fmt.Errorf("verify prepared cache: %w", err)
	}
	if err := installCacheFile(targetPath, data); err != nil {
		return Snapshot{}, fmt.Errorf("install prepared cache at %s: %w", targetPath, err)
	}
	installed, err := LoadSnapshot(provider, m.UpstreamHome)
	if err != nil {
		return Snapshot{}, fmt.Errorf("load installed cache: %w", err)
	}
	installed.Prepared = true
	return installed, nil
}

func allocateLoopbackPort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("allocate isolated loopback port: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return 0, fmt.Errorf("release isolated loopback port: %w", err)
	}
	return port, nil
}

func generateSecret() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate isolated controller secret: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func isolatedBase(proxyPort, controllerPort int, secret string) (*yaml.Node, error) {
	document := fmt.Sprintf(`mixed-port: %d
bind-address: 127.0.0.1
allow-lan: false
mode: rule
log-level: warning
external-controller: 127.0.0.1:%d
secret: %q
tun:
  enable: false
dns:
  enable: false
rules:
  - MATCH,DIRECT
proxy-providers: {}
`, proxyPort, controllerPort, secret)
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(document), &doc); err != nil {
		return nil, err
	}
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		return doc.Content[0], nil
	}
	return &doc, nil
}

func cloneYAMLNode(node *yaml.Node, seen map[*yaml.Node]*yaml.Node) (*yaml.Node, error) {
	if node == nil {
		return nil, nil
	}
	if existing, ok := seen[node]; ok {
		return existing, nil
	}
	clone := *node
	clone.Anchor = ""
	clone.Alias = nil
	seen[node] = &clone
	if node.Alias != nil {
		alias, err := cloneYAMLNode(node.Alias, seen)
		if err != nil {
			return nil, err
		}
		clone.Alias = alias
	}
	if node.Content != nil {
		clone.Content = make([]*yaml.Node, 0, len(node.Content))
		for _, child := range node.Content {
			cloned, err := cloneYAMLNode(child, seen)
			if err != nil {
				return nil, err
			}
			clone.Content = append(clone.Content, cloned)
		}
	}
	return &clone, nil
}

func rewriteProviderPath(definition *yaml.Node, relative string) error {
	if definition == nil || definition.Kind != yaml.MappingNode {
		return fmt.Errorf("provider definition must be a mapping")
	}
	pathNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: relative}
	for i := 0; i+1 < len(definition.Content); i += 2 {
		if definition.Content[i].Kind == yaml.ScalarNode && definition.Content[i].Value == "path" {
			definition.Content[i+1] = pathNode
			return nil
		}
	}
	definition.Content = append(definition.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "path"},
		pathNode,
	)
	return nil
}

func (m *Manager) waitForProviderReady(ctx context.Context, req readyRequest) error {
	controller := mihomo.NewController(req.ControllerURL, req.ControllerSecret)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := req.Instance.Verify(); err != nil {
			if gateErr := activationGateFromLog(req.LogPath); gateErr != nil {
				return gateErr
			}
			return fmt.Errorf("isolated mihomo process stopped: %w", err)
		}

		attemptTimeout := time.Second
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return context.DeadlineExceeded
			}
			if remaining < attemptTimeout {
				attemptTimeout = remaining
			}
		}
		attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		found, count, err := controller.ProviderLoaded(attemptCtx, req.Provider)
		cancel()
		if err == nil && found && count > 0 {
			if _, cacheErr := readAccessibleCache(req.CachePath); cacheErr == nil {
				return nil
			}
		}

		if gateErr := activationGateFromLog(req.LogPath); gateErr != nil {
			return gateErr
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func activationGateFromLog(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 128<<10))
	if err != nil || len(data) == 0 {
		return nil
	}
	text := string(data)
	if unauthorizedPattern.MatchString(text) {
		return &ActivationError{StatusCode: 401}
	}
	if forbiddenPattern.MatchString(text) {
		return &ActivationError{StatusCode: 403}
	}
	return nil
}

func readAccessibleCache(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: stat prepared cache %s: %w", ErrCacheUnreadable, path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: prepared cache %s is not a regular file", ErrCacheMalformed, path)
	}
	if !ordinaryUserCanRead(info) {
		return nil, fmt.Errorf("%w: prepared cache %s is not readable by the ordinary user (mode %o)", ErrCacheUnreadable, path, info.Mode().Perm())
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: open prepared cache %s as ordinary user: %w", ErrCacheUnreadable, path, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxPreparedCacheBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read prepared cache %s: %w", ErrCacheUnreadable, path, err)
	}
	if len(data) > maxPreparedCacheBytes {
		return nil, fmt.Errorf("prepared cache %s exceeds %d bytes", path, maxPreparedCacheBytes)
	}
	if _, err := decodeCacheDocument(path, data); err != nil {
		return nil, err
	}
	return data, nil
}

func ordinaryUserCanRead(info os.FileInfo) bool {
	perm := info.Mode().Perm()
	if perm&0o444 == 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	uid := uint32(os.Getuid())
	if uint32(stat.Uid) == uid {
		return perm&0o400 != 0
	}
	gid := uint32(os.Getgid())
	if uint32(stat.Gid) == gid {
		return perm&0o040 != 0
	}
	groups, _ := os.Getgroups()
	for _, group := range groups {
		if uint32(group) == uint32(stat.Gid) {
			return perm&0o040 != 0
		}
	}
	return perm&0o004 != 0
}

func writePrivateFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func installCacheFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create cache directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".mio-cache-*")
	if err != nil {
		return fmt.Errorf("create temporary cache file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set cache file permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary cache file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temporary cache file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary cache file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace cache %s: %w", path, err)
	}
	cleanup = false
	syncDir(dir)
	return nil
}

func syncDir(dir string) {
	file, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = file.Sync()
	_ = file.Close()
}
