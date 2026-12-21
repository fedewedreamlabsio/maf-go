package tools

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fedewedreamlabsio/maf-go/internal/trace"
)

func TestHTTPFetch(t *testing.T) {
	t.Run("returns status and body for allowlisted HTTP responses", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/ok":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("hello"))
			case "/teapot":
				w.WriteHeader(http.StatusTeapot)
				_, _ = w.Write([]byte("short and stout"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		registry := NewRegistry()
		if err := registry.Register(NewHTTPFetchTool([]string{server.URL + "/"})); err != nil {
			t.Fatalf("register http.fetch: %v", err)
		}

		executor, err := NewExecutor("run-http", registry, []string{"http.fetch"}, &recordingAppender{})
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		okOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-1",
			Tool: "http.fetch",
			Input: map[string]any{
				"url": server.URL + "/ok",
			},
		})
		if err != nil {
			t.Fatalf("execute http.fetch /ok: %v", err)
		}
		if !okOutcome.Succeeded() {
			t.Fatalf("expected success for /ok, got: %+v", okOutcome.Failure)
		}
		if got := numericAsInt(t, okOutcome.Output["status_code"]); got != http.StatusOK {
			t.Fatalf("unexpected /ok status_code: %d", got)
		}
		if got := okOutcome.Output["body"]; got != "hello" {
			t.Fatalf("unexpected /ok body: %#v", got)
		}

		teapotOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-2",
			Tool: "http.fetch",
			Input: map[string]any{
				"url": server.URL + "/teapot",
			},
		})
		if err != nil {
			t.Fatalf("execute http.fetch /teapot: %v", err)
		}
		if !teapotOutcome.Succeeded() {
			t.Fatalf("expected success for /teapot, got: %+v", teapotOutcome.Failure)
		}
		if got := numericAsInt(t, teapotOutcome.Output["status_code"]); got != http.StatusTeapot {
			t.Fatalf("unexpected /teapot status_code: %d", got)
		}
		if got := teapotOutcome.Output["body"]; got != "short and stout" {
			t.Fatalf("unexpected /teapot body: %#v", got)
		}
	})

	t.Run("rejects disallowed URL before any outbound request", func(t *testing.T) {
		var disallowedHits atomic.Int32
		disallowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			disallowedHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("should not be called"))
		}))
		defer disallowed.Close()

		allowlisted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("allowed"))
		}))
		defer allowlisted.Close()

		registry := NewRegistry()
		if err := registry.Register(NewHTTPFetchTool([]string{allowlisted.URL + "/"})); err != nil {
			t.Fatalf("register http.fetch: %v", err)
		}

		appender := &recordingAppender{}
		executor, err := NewExecutor("run-http", registry, []string{"http.fetch"}, appender)
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		_, err = executor.Execute(context.Background(), Call{
			ID:   "call-disallowed",
			Tool: "http.fetch",
			Input: map[string]any{
				"url": disallowed.URL + "/blocked",
			},
		})
		if err == nil {
			t.Fatal("expected validation error for disallowed URL")
		}

		vErr, ok := err.(*ValidationError)
		if !ok {
			t.Fatalf("expected ValidationError, got %T (%v)", err, err)
		}
		if vErr.Code != ValidationInvalidArgs {
			t.Fatalf("unexpected validation code: %s", vErr.Code)
		}

		if got := disallowedHits.Load(); got != 0 {
			t.Fatalf("expected no outbound request for disallowed URL, saw %d hits", got)
		}
		if got := appender.countByType(trace.EventToolCalled); got != 0 {
			t.Fatalf("expected no tool_called events, got %d", got)
		}
		if got := appender.countByType(trace.EventError); got != 1 {
			t.Fatalf("expected one validation error event, got %d", got)
		}
	})

	t.Run("classifies refused connections and timeouts as transport failures", func(t *testing.T) {
		registry := NewRegistry()

		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("reserve refused port: %v", err)
		}
		refusedPort := listener.Addr().(*net.TCPAddr).Port
		if err := listener.Close(); err != nil {
			t.Fatalf("close reserved listener: %v", err)
		}

		slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(300 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("late"))
		}))
		defer slowServer.Close()

		if err := registry.Register(NewHTTPFetchTool([]string{
			fmt.Sprintf("http://127.0.0.1:%d/", refusedPort),
			slowServer.URL + "/",
		})); err != nil {
			t.Fatalf("register http.fetch: %v", err)
		}

		executor, err := NewExecutor("run-http", registry, []string{"http.fetch"}, &recordingAppender{})
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		refusedOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-refused",
			Tool: "http.fetch",
			Input: map[string]any{
				"url": fmt.Sprintf("http://127.0.0.1:%d/unreachable", refusedPort),
			},
		})
		if err != nil {
			t.Fatalf("execute http.fetch refused: %v", err)
		}
		if refusedOutcome.Succeeded() || refusedOutcome.Failure == nil {
			t.Fatalf("expected refused outcome failure, got %#v", refusedOutcome)
		}
		if refusedOutcome.Failure.Classification != "transport_error" {
			t.Fatalf("unexpected refused classification: %q", refusedOutcome.Failure.Classification)
		}

		timeoutOutcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-timeout",
			Tool: "http.fetch",
			Input: map[string]any{
				"url":        slowServer.URL + "/slow",
				"timeout_ms": 50,
			},
		})
		if err != nil {
			t.Fatalf("execute http.fetch timeout: %v", err)
		}
		if timeoutOutcome.Succeeded() || timeoutOutcome.Failure == nil {
			t.Fatalf("expected timeout outcome failure, got %#v", timeoutOutcome)
		}
		if timeoutOutcome.Failure.Classification != "transport_error" {
			t.Fatalf("unexpected timeout classification: %q", timeoutOutcome.Failure.Classification)
		}
		if !strings.Contains(strings.ToLower(timeoutOutcome.Failure.Message), "timeout") {
			t.Fatalf("expected timeout message, got %q", timeoutOutcome.Failure.Message)
		}
	})

	t.Run("rejects redirects that escape the allowlist before the follow-up request", func(t *testing.T) {
		var allowlistedHits atomic.Int32
		var disallowedHits atomic.Int32

		disallowed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			disallowedHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("disallowed destination"))
		}))
		defer disallowed.Close()

		allowlisted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			allowlistedHits.Add(1)
			if r.URL.Path == "/allowed/start" {
				http.Redirect(w, r, disallowed.URL+"/blocked", http.StatusFound)
				return
			}

			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("allowed"))
		}))
		defer allowlisted.Close()

		registry := NewRegistry()
		if err := registry.Register(NewHTTPFetchTool([]string{allowlisted.URL + "/allowed"})); err != nil {
			t.Fatalf("register http.fetch: %v", err)
		}

		executor, err := NewExecutor("run-http-redirect", registry, []string{"http.fetch"}, &recordingAppender{})
		if err != nil {
			t.Fatalf("new executor: %v", err)
		}

		outcome, err := executor.Execute(context.Background(), Call{
			ID:   "call-redirect-disallowed",
			Tool: "http.fetch",
			Input: map[string]any{
				"url": allowlisted.URL + "/allowed/start",
			},
		})
		if err != nil {
			t.Fatalf("execute http.fetch redirect: %v", err)
		}
		if outcome.Succeeded() || outcome.Failure == nil {
			t.Fatalf("expected redirect rejection failure, got %#v", outcome)
		}
		if outcome.Failure.Classification != "transport_error" {
			t.Fatalf("unexpected failure classification: %q", outcome.Failure.Classification)
		}
		if !strings.Contains(outcome.Failure.Message, "redirect") {
			t.Fatalf("expected redirect rejection message, got %q", outcome.Failure.Message)
		}

		if got := allowlistedHits.Load(); got != 1 {
			t.Fatalf("expected one request to allowlisted URL, got %d", got)
		}
		if got := disallowedHits.Load(); got != 0 {
			t.Fatalf("expected zero requests to disallowed redirect target, got %d", got)
		}
	})
}
