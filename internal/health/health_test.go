package health

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func controllerServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func proxyServer(t *testing.T, status int, delayHost string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delayHost != "" && r.Host == delayHost {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestHealthHealthyWithDashboardWarning(t *testing.T) {
	controller := controllerServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
		case "/providers/proxies":
			_, _ = w.Write([]byte(`{"providers":{"work":{"proxies":[{"name":"node1"},{"name":"node2"}]}}}`))
		case "/ui/":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	proxy := proxyServer(t, http.StatusNoContent, "")
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	result := Check(ctx, Target{
		ControllerURL:    controller.URL,
		ControllerSecret: "secret",
		Provider:         "work",
		ProxyURL:         proxyURL,
		Probes:           []string{"http://probe.invalid/generate_204"},
		ProbeTimeout:     time.Second,
		Deadline:         time.Now().Add(3 * time.Second),
		Dashboard:        true,
		ProcessCheck:     func(context.Context) error { return nil },
	})
	if !result.Healthy() {
		t.Fatalf("Healthy() = false; checks=%#v", result.Checks)
	}
	statuses := map[string]string{}
	for _, check := range result.Checks {
		statuses[check.Name] = check.Status
	}
	for name, want := range map[string]string{
		"process":    StatusPass,
		"controller": StatusPass,
		"provider":   StatusPass,
		"proxy":      StatusPass,
		"dashboard":  StatusWarning,
	} {
		if statuses[name] != want {
			t.Errorf("check %s = %q, want %q; checks=%#v", name, statuses[name], want, result.Checks)
		}
	}
	if len(result.Warnings()) != 1 || !strings.Contains(result.Warnings()[0], "dashboard") {
		t.Errorf("Warnings() = %#v", result.Warnings())
	}
	if strings.Contains(result.Checks[0].Detail, "secret") {
		t.Error("detail leaked controller secret")
	}
}

func TestHealthWaitsForProviderReadiness(t *testing.T) {
	var calls atomic.Int32
	controller := controllerServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
		case "/providers/proxies":
			if calls.Add(1) < 3 {
				_, _ = w.Write([]byte(`{"providers":{"work":{"proxies":[]}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"providers":{"work":{"proxies":[{"name":"node"}]}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	proxy := proxyServer(t, http.StatusNoContent, "")
	proxyURL, _ := url.Parse(proxy.URL)
	result := Check(context.Background(), Target{
		ControllerURL: controller.URL,
		Provider:      "work",
		ProxyURL:      proxyURL,
		Probes:        []string{"http://probe.invalid/generate_204"},
		ProbeTimeout:  time.Second,
		Deadline:      time.Now().Add(3 * time.Second),
		ProcessCheck:  func(context.Context) error { return nil },
	})
	if !result.Healthy() {
		t.Fatalf("Healthy() = false; checks=%#v", result.Checks)
	}
	if calls.Load() < 3 {
		t.Errorf("provider calls = %d, want >= 3", calls.Load())
	}
}

func TestHealthProviderFailureBounded(t *testing.T) {
	controller := controllerServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
		case "/providers/proxies":
			_, _ = w.Write([]byte(`{"providers":{"work":{"proxies":[]}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	start := time.Now()
	result := Check(context.Background(), Target{
		ControllerURL: controller.URL,
		Provider:      "work",
		Deadline:      time.Now().Add(150 * time.Millisecond),
		ProcessCheck:  func(context.Context) error { return nil },
	})
	if result.Healthy() {
		t.Fatalf("Healthy() = true; checks=%#v", result.Checks)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Check took %v, want bounded", elapsed)
	}
	failed := result.FailedChecks()
	if len(failed) != 1 || failed[0].Name != "provider" {
		t.Errorf("FailedChecks() = %#v, want provider", failed)
	}
}

func TestHealthProxyFailureBoundedAndSafe(t *testing.T) {
	controller := controllerServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
		case "/providers/proxies":
			_, _ = w.Write([]byte(`{"providers":{"work":{"proxies":[{"name":"node"}]}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	proxy := proxyServer(t, http.StatusBadGateway, "")
	proxyURL, _ := url.Parse(proxy.URL)
	start := time.Now()
	result := Check(context.Background(), Target{
		ControllerURL: controller.URL,
		Provider:      "work",
		ProxyURL:      proxyURL,
		Probes:        []string{"http://probe.invalid/token-secret"},
		ProbeTimeout:  time.Second,
		Deadline:      time.Now().Add(150 * time.Millisecond),
		ProcessCheck:  func(context.Context) error { return nil },
	})
	if result.Healthy() {
		t.Fatalf("Healthy() = true; checks=%#v", result.Checks)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Check took %v, want bounded", elapsed)
	}
	failed := result.FailedChecks()
	if len(failed) != 1 || failed[0].Name != "proxy" {
		t.Errorf("FailedChecks() = %#v, want proxy", failed)
	}
	for _, check := range result.Checks {
		if strings.Contains(check.Detail, "token-secret") || strings.Contains(check.Detail, "probe.invalid") {
			t.Errorf("detail leaked probe URL: %#v", check)
		}
	}
}

func TestHealthProcessExitDetectedEarly(t *testing.T) {
	controller := controllerServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	start := time.Now()
	result := Check(context.Background(), Target{
		ControllerURL: controller.URL,
		Provider:      "work",
		Deadline:      time.Now().Add(5 * time.Second),
		ProcessCheck:  func(context.Context) error { return errors.New("owned process exited: pid 42") },
	})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Check took %v, want early process failure", elapsed)
	}
	if result.Healthy() {
		t.Fatalf("Healthy() = true; checks=%#v", result.Checks)
	}
	if result.Checks[0].Name != "process" || result.Checks[0].Status != StatusFail {
		t.Errorf("process check = %#v", result.Checks[0])
	}
	if result.Checks[1].Status != StatusInfo || result.Checks[2].Status != StatusInfo {
		t.Errorf("remaining checks = %#v", result.Checks[1:])
	}
}

func TestHealthControllerAuthFailure(t *testing.T) {
	controller := controllerServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	result := Check(context.Background(), Target{
		ControllerURL:    controller.URL,
		ControllerSecret: "wrong",
		Provider:         "work",
		Deadline:         time.Now().Add(150 * time.Millisecond),
		ProcessCheck:     func(context.Context) error { return nil },
	})
	if result.Healthy() {
		t.Fatalf("Healthy() = true; checks=%#v", result.Checks)
	}
	if result.Checks[1].Name != "controller" || result.Checks[1].Status != StatusFail {
		t.Errorf("controller check = %#v", result.Checks[1])
	}
	if strings.Contains(result.Checks[1].Detail, "wrong") {
		t.Errorf("detail leaked secret: %#v", result.Checks[1])
	}
}

func TestHealthCancelsRedundantProbesAfterSuccess(t *testing.T) {
	controller := controllerServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			w.WriteHeader(http.StatusOK)
		case "/providers/proxies":
			_, _ = w.Write([]byte(`{"providers":{"work":{"proxies":[{"name":"node"}]}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	proxy := proxyServer(t, http.StatusNoContent, "slow.invalid")
	proxyURL, _ := url.Parse(proxy.URL)
	start := time.Now()
	result := Check(context.Background(), Target{
		ControllerURL: controller.URL,
		Provider:      "work",
		ProxyURL:      proxyURL,
		Probes:        []string{"http://slow.invalid/slow", "http://fast.invalid/fast"},
		ProbeTimeout:  time.Second,
		Deadline:      time.Now().Add(3 * time.Second),
		ProcessCheck:  func(context.Context) error { return nil },
	})
	if !result.Healthy() {
		t.Fatalf("Healthy() = false; checks=%#v", result.Checks)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Check took %v, want fast probe success without waiting for slow probe", elapsed)
	}
}

func TestHealthProxyCheckRunsWithoutController(t *testing.T) {
	proxy := proxyServer(t, http.StatusNoContent, "")
	proxyURL, _ := url.Parse(proxy.URL)
	result := Check(context.Background(), Target{
		ProxyURL:     proxyURL,
		Probes:       []string{"http://probe.invalid/generate_204"},
		ProbeTimeout: time.Second,
		Deadline:     time.Now().Add(time.Second),
		ProcessCheck: func(context.Context) error { return nil },
	})
	if !result.Healthy() {
		t.Fatalf("Healthy() = false; checks=%#v", result.Checks)
	}
	if result.Checks[1].Status != StatusInfo || result.Checks[2].Status != StatusInfo {
		t.Errorf("controller/provider checks = %#v", result.Checks[1:3])
	}
	if result.Checks[3].Name != "proxy" || result.Checks[3].Status != StatusPass {
		t.Errorf("proxy check = %#v", result.Checks[3])
	}
}

func TestHealthCheckJSONShape(t *testing.T) {
	check := CheckResult{Name: "proxy", Status: StatusPass, Detail: "forwarding verified"}
	data, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"name":"proxy","status":"pass","detail":"forwarding verified"}` {
		t.Errorf("json = %s", data)
	}
}
