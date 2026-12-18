// Package health performs bounded readiness and forwarding checks.
package health

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/GentleTomZerg/mio/internal/mihomo"
)

const (
	StatusPass    = "pass"
	StatusWarning = "warning"
	StatusFail    = "fail"
	StatusInfo    = "info"
)

// Check is one named observation with a stable identifier.
type CheckResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Target supplies endpoints and bounds for one health inspection.
type Target struct {
	ControllerURL    string
	ControllerSecret string
	Provider         string
	ProxyURL         *url.URL
	Probes           []string
	ProbeTimeout     time.Duration
	Deadline         time.Time
	Dashboard        bool
	ProcessCheck     func(context.Context) error
}

// Result holds checks in stable order.
type Result struct {
	Checks []CheckResult
}

// Healthy reports whether no critical check failed.
func (r Result) Healthy() bool {
	for _, check := range r.Checks {
		if check.Status == StatusFail {
			return false
		}
	}
	return true
}

// FailedChecks returns all critical failures.
func (r Result) FailedChecks() []CheckResult {
	var failed []CheckResult
	for _, check := range r.Checks {
		if check.Status == StatusFail {
			failed = append(failed, check)
		}
	}
	return failed
}

// Warnings returns formatted warning checks.
func (r Result) Warnings() []string {
	var warnings []string
	for _, check := range r.Checks {
		if check.Status == StatusWarning {
			if check.Detail != "" {
				warnings = append(warnings, check.Name+": "+check.Detail)
			} else {
				warnings = append(warnings, check.Name)
			}
		}
	}
	return warnings
}

// Check performs bounded readiness checks and returns stable check ids.
func Check(ctx context.Context, target Target) Result {
	if ctx == nil {
		ctx = context.Background()
	}
	if target.ProbeTimeout <= 0 {
		target.ProbeTimeout = 5 * time.Second
	}
	deadline := target.Deadline
	if deadline.IsZero() {
		deadline = time.Now().Add(20 * time.Second)
	}

	process := runProcessCheck(ctx, target.ProcessCheck)
	controller := CheckResult{Name: "controller", Status: StatusInfo}
	provider := CheckResult{Name: "provider", Status: StatusInfo}
	proxy := CheckResult{Name: "proxy", Status: StatusInfo}
	dashboard := CheckResult{Name: "dashboard", Status: StatusInfo}

	if process.Status == StatusFail {
		controller = skipped("controller", "not checked (process unavailable)")
		provider = skipped("provider", "not checked (process unavailable)")
		proxy = skipped("proxy", "not checked (process unavailable)")
		dashboard = skipped("dashboard", "not checked (process unavailable)")
		return assemble(process, controller, provider, proxy, dashboard)
	}

	if strings.TrimSpace(target.ControllerURL) == "" {
		controller = CheckResult{Name: "controller", Status: StatusInfo, Detail: "not configured"}
		provider = skipped("provider", "not checked (controller not configured)")
		dashboard = skipped("dashboard", "not checked (controller not configured)")
		proxy = checkProxy(ctx, deadline, target)
	} else {
		client := mihomo.NewController(target.ControllerURL, target.ControllerSecret)
		if err := waitController(ctx, deadline, client, target.ProcessCheck); err != nil {
			if errors.Is(err, errProcessFailed) || processFailed(process) {
				process = runProcessCheck(ctx, target.ProcessCheck)
				controller = skipped("controller", "not checked (process unavailable)")
				provider = skipped("provider", "not checked (process unavailable)")
				proxy = skipped("proxy", "not checked (process unavailable)")
				dashboard = skipped("dashboard", "not checked (process unavailable)")
				return assemble(process, controller, provider, proxy, dashboard)
			}
			controller = CheckResult{Name: "controller", Status: StatusFail, Detail: sanitizeControllerError(err)}
			provider = skipped("provider", "not checked (controller unavailable)")
			proxy = skipped("proxy", "not checked (controller unavailable)")
			dashboard = skipped("dashboard", "not checked (controller unavailable)")
			return assemble(process, controller, provider, proxy, dashboard)
		}
		controller = CheckResult{Name: "controller", Status: StatusPass, Detail: "ready"}

		dashboardCtx, cancelDashboard := context.WithCancel(ctx)
		dashboardCh := make(chan CheckResult, 1)
		go func() {
			dashboardCh <- checkDashboard(dashboardCtx, deadline, client, target.Dashboard)
		}()

		if strings.TrimSpace(target.Provider) == "" {
			provider = CheckResult{Name: "provider", Status: StatusInfo, Detail: "not configured"}
			proxy = checkProxy(ctx, deadline, target)
		} else if err := waitProvider(ctx, deadline, client, target.Provider, target.ProcessCheck); err != nil {
			if errors.Is(err, errProcessFailed) || processFailed(process) {
				process = runProcessCheck(ctx, target.ProcessCheck)
				provider = skipped("provider", "not checked (process unavailable)")
				proxy = skipped("proxy", "not checked (process unavailable)")
				dashboard = skipped("dashboard", "not checked (process unavailable)")
				cancelDashboard()
				return assemble(process, controller, provider, proxy, dashboard)
			}
			provider = CheckResult{Name: "provider", Status: StatusFail, Detail: sanitizeProviderError(err)}
			proxy = skipped("proxy", "not checked (provider unavailable)")
		} else {
			provider = CheckResult{Name: "provider", Status: StatusPass, Detail: "provider loaded"}
			proxy = checkProxy(ctx, deadline, target)
		}
		dashboard = <-dashboardCh
		cancelDashboard()
	}

	if process.Status == StatusPass && target.ProcessCheck != nil {
		if err := target.ProcessCheck(ctx); err != nil {
			process = CheckResult{Name: "process", Status: StatusFail, Detail: err.Error()}
		}
	}
	return assemble(process, controller, provider, proxy, dashboard)
}

func assemble(checks ...CheckResult) Result {
	ordered := []CheckResult{checks[0], checks[1], checks[2], checks[3], checks[4]}
	return Result{Checks: ordered}
}

func skipped(name, detail string) CheckResult {
	return CheckResult{Name: name, Status: StatusInfo, Detail: detail}
}

func runProcessCheck(ctx context.Context, check func(context.Context) error) CheckResult {
	if check == nil {
		return CheckResult{Name: "process", Status: StatusInfo, Detail: "not configured"}
	}
	if err := check(ctx); err != nil {
		return CheckResult{Name: "process", Status: StatusFail, Detail: err.Error()}
	}
	return CheckResult{Name: "process", Status: StatusPass, Detail: "owned process alive"}
}

func processFailed(check CheckResult) bool {
	return check.Status == StatusFail
}

func waitController(ctx context.Context, deadline time.Time, controller *mihomo.Controller, processCheck func(context.Context) error) error {
	var lastErr error
	for {
		if processCheck != nil {
			if err := processCheck(ctx); err != nil {
				return errProcessFailed
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastErr != nil {
				return lastErr
			}
			return errors.New("controller readiness deadline exceeded")
		}
		attemptTimeout := remaining
		if attemptTimeout > time.Second {
			attemptTimeout = time.Second
		}
		attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		err := controller.Ready(attemptCtx)
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
		if !sleepBounded(ctx, deadline, 100*time.Millisecond) {
			if lastErr != nil {
				return lastErr
			}
			return errors.New("controller readiness deadline exceeded")
		}
	}
}

var errProcessFailed = errors.New("owned process unavailable")

func waitProvider(ctx context.Context, deadline time.Time, controller *mihomo.Controller, provider string, processCheck func(context.Context) error) error {
	var lastErr error
	for {
		if processCheck != nil {
			if err := processCheck(ctx); err != nil {
				return errProcessFailed
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastErr != nil {
				return lastErr
			}
			return errors.New("provider readiness deadline exceeded")
		}
		attemptTimeout := remaining
		if attemptTimeout > 2*time.Second {
			attemptTimeout = 2 * time.Second
		}
		attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		found, count, err := controller.ProviderLoaded(attemptCtx, provider)
		cancel()
		switch {
		case err != nil:
			lastErr = err
		case !found:
			lastErr = errors.New("provider not loaded")
		case count == 0:
			lastErr = errors.New("provider loaded with no proxies")
		default:
			return nil
		}
		if !sleepBounded(ctx, deadline, 100*time.Millisecond) {
			return lastErr
		}
	}
}

func checkDashboard(ctx context.Context, deadline time.Time, controller *mihomo.Controller, configured bool) CheckResult {
	if !configured {
		return CheckResult{Name: "dashboard", Status: StatusInfo, Detail: "not configured"}
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return CheckResult{Name: "dashboard", Status: StatusWarning, Detail: "unavailable (deadline exceeded)"}
	}
	timeout := remaining
	if timeout > 2*time.Second {
		timeout = 2 * time.Second
	}
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	available, err := controller.DashboardAvailable(attemptCtx)
	if err != nil || !available {
		return CheckResult{Name: "dashboard", Status: StatusWarning, Detail: "unavailable"}
	}
	return CheckResult{Name: "dashboard", Status: StatusPass, Detail: "available"}
}

func checkProxy(ctx context.Context, deadline time.Time, target Target) CheckResult {
	if target.ProxyURL == nil {
		return CheckResult{Name: "proxy", Status: StatusInfo, Detail: "no local proxy endpoint configured"}
	}
	if len(target.Probes) == 0 {
		return CheckResult{Name: "proxy", Status: StatusInfo, Detail: "no probes configured"}
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyURL(target.ProxyURL),
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   2 * time.Second,
		ResponseHeaderTimeout: 0,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	var lastDetails []string
	for {
		if target.ProcessCheck != nil {
			if err := target.ProcessCheck(ctx); err != nil {
				return skipped("proxy", "not checked (process unavailable)")
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		ok, details := probeRound(ctx, client, target.Probes, target.ProbeTimeout, deadline)
		if ok {
			return CheckResult{Name: "proxy", Status: StatusPass, Detail: "forwarding verified"}
		}
		lastDetails = details
		if !sleepBounded(ctx, deadline, 100*time.Millisecond) {
			break
		}
	}
	detail := "all probes failed"
	if len(lastDetails) > 0 {
		detail += ": " + strings.Join(lastDetails, "; ")
	}
	return CheckResult{Name: "proxy", Status: StatusFail, Detail: detail}
}

func probeRound(ctx context.Context, client *http.Client, probes []string, probeTimeout time.Duration, deadline time.Time) (bool, []string) {
	roundCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type outcome struct {
		index int
		err   error
	}
	results := make(chan outcome, len(probes))
	for i, probe := range probes {
		go func(index int, rawURL string) {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				results <- outcome{index: index, err: errors.New("deadline exceeded")}
				return
			}
			timeout := probeTimeout
			if timeout <= 0 || timeout > remaining {
				timeout = remaining
			}
			results <- outcome{index: index, err: probeOnce(roundCtx, client, rawURL, timeout)}
		}(i, probe)
	}

	var details []string
	for range probes {
		result := <-results
		if result.err == nil {
			cancel()
			return true, nil
		}
		details = append(details, fmt.Sprintf("probe %d: %v", result.index+1, result.err))
	}
	return false, details
}

func probeOnce(ctx context.Context, client *http.Client, rawURL string, timeout time.Duration) error {
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return errors.New("invalid probe URL")
	}
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return errors.New("timeout")
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return errors.New("timeout")
		}
		return errors.New("connection failed")
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode >= 200 && response.StatusCode < 400 {
		return nil
	}
	return fmt.Errorf("HTTP %d", response.StatusCode)
}

func sleepBounded(ctx context.Context, deadline time.Time, duration time.Duration) bool {
	if remaining := time.Until(deadline); duration > remaining {
		duration = remaining
	}
	if duration <= 0 {
		return false
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return time.Now().Before(deadline)
	}
}

func sanitizeControllerError(err error) string {
	if err == nil {
		return "unavailable"
	}
	if errors.Is(err, errProcessFailed) {
		return "process unavailable"
	}
	var statusErr *mihomo.HTTPStatusError
	if errors.As(err, &statusErr) {
		return fmt.Sprintf("HTTP %d from %s", statusErr.StatusCode, statusErr.Path)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "unavailable"
}

func sanitizeProviderError(err error) string {
	if err == nil {
		return "provider not loaded"
	}
	if errors.Is(err, errProcessFailed) {
		return "process unavailable"
	}
	if err.Error() == "provider not loaded" || err.Error() == "provider loaded with no proxies" || err.Error() == "provider readiness deadline exceeded" {
		return err.Error()
	}
	var statusErr *mihomo.HTTPStatusError
	if errors.As(err, &statusErr) {
		return fmt.Sprintf("HTTP %d from %s", statusErr.StatusCode, statusErr.Path)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "provider not ready"
}
