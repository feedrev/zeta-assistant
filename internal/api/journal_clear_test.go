package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClearJournalRequests(t *testing.T) {
	for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
		var expected url.Values
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "DELETE" || r.URL.Path != strings.TrimSuffix(prefix, "/")+"/requests" {
				t.Errorf("hidden/wrong operation: %s %s", r.Method, r.URL)
			}
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(q) != 1 || q.Encode() != expected.Encode() {
				t.Errorf("query changed: %q %v expected=%v", r.URL.RawQuery, err, expected)
			}
			if expected.Get("scenario") != "" && strings.Contains(expected.Get("scenario"), "%2F") && !strings.Contains(r.URL.RawQuery, "%252F") {
				t.Errorf("literal percent decoded: %s", r.URL.RawQuery)
			}
			if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
				t.Errorf("marker: %v", h)
			}
			if h := r.Header.Values("Accept"); len(h) != 1 || h[0] != "application/json" {
				t.Errorf("Accept: %v", h)
			}
			if len(r.Header.Values("Content-Type")) != 0 {
				t.Errorf("Content-Type: %v", r.Header)
			}
			for name := range r.Header {
				if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
					t.Errorf("browser header: %s", name)
				}
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				t.Errorf("unexpected body: %q %v", body, err)
			}
			w.WriteHeader(204)
		}))
		client := NewClient()
		for _, scenario := range []string{"удалённая группа/старый %2F + & #", " parent/name ", "a/%252F", "C:history", "a\n/old"} {
			expected = url.Values{"scenario": {scenario}}
			before := calls.Load()
			response, err := client.ClearJournal(context.Background(), endpoint.URL+prefix, &scenario, false)
			if err != nil || response.Status != 204 || response.Data != nil || !response.MutationAttempted || calls.Load() != before+1 {
				t.Fatalf("clear changed/retried: %+v %v", response, err)
			}
		}
		expected = url.Values{"noScenario": {"true"}}
		response, err := client.ClearJournal(context.Background(), endpoint.URL+prefix, nil, true)
		if err != nil || response.Status != 204 || response.Data != nil || !response.MutationAttempted || calls.Load() != 6 {
			t.Fatalf("noScenario changed/retried: %+v %v", response, err)
		}
		client.Close()
		endpoint.Close()
	}
}

func TestClearJournalResponses(t *testing.T) {
	for _, tt := range []struct {
		status     int
		body, code string
		keep       bool
	}{
		{204, "", "", false},
		{400, `{"error":{"code":"INVALID_REQUEST","message":"bad"}}`, "", true},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", true},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"Unable to process the workspace request"}}`, "", true},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"failed"},"future":9007199254740993,"nested":{"n":1e1000}}`, "", true},
		{200, `{"count":0}`, "UNEXPECTED_HTTP_STATUS", true},
		{201, `{}`, "UNEXPECTED_HTTP_STATUS", true},
		{404, `{"error":{"code":"NOT_FOUND","message":"not documented"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{409, `{"error":{"code":"ALREADY_EXISTS","message":"not documented"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{413, `{"error":{"code":"FILE_TOO_LARGE","message":"not documented"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"not documented"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{422, `{"error":{"code":"INVALID_MAPPING","message":"not documented"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{500, "{", "INVALID_HTTP_RESPONSE", false},
		{500, "[]", "INVALID_HTTP_RESPONSE", false},
		{500, "null", "INVALID_HTTP_RESPONSE", false},
		{500, "{\"x\":\"\xff\"}", "INVALID_HTTP_RESPONSE", false},
		{500, `{"error":{"code":"INTERNAL_ERROR"}}`, "INVALID_HTTP_RESPONSE", true},
	} {
		t.Run(fmt.Sprint(tt.status, tt.code, tt.body), func(t *testing.T) {
			var calls atomic.Int64
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "DELETE" || r.URL.Path != "/requests" {
					t.Errorf("hidden operation: %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tt.status)
				if tt.status != 204 {
					fmt.Fprint(w, " \n"+tt.body+"\n ")
				}
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := client.ClearJournal(context.Background(), endpoint.URL, nil, true)
			if response.Status != tt.status || !response.MutationAttempted || calls.Load() != 1 || tt.code == "" && err != nil || tt.code != "" && (err == nil || err.Code != tt.code) {
				t.Fatalf("clear response: %+v %v", response, err)
			}
			if tt.keep && string(response.Data) != tt.body || !tt.keep && response.Data != nil {
				t.Fatalf("raw data changed: %s", response.Data)
			}
		})
	}
}

func TestClearJournalRejectsMissingOrAmbiguousFilter(t *testing.T) {
	client := NewClient()
	defer client.Close()
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	for _, tt := range []struct {
		scenario   *string
		noScenario bool
	}{{nil, false}, {new(""), false}, {new(""), true}, {new("demo"), true}} {
		response, err := client.ClearJournal(context.Background(), endpoint.URL, tt.scenario, tt.noScenario)
		if err == nil || err.Code != "INVALID_ARGUMENT" || response.MutationAttempted || response.Status != 0 || calls.Load() != 0 {
			t.Fatalf("invalid filter dispatched: %+v %v", response, err)
		}
	}
}

func TestClearJournalPreservesLifecycleContracts(t *testing.T) {
	var operations []string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operations = append(operations, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/scenarios/activate":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["path"] != "demo" || r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("activate changed: %v %v", body, err)
			}
			fmt.Fprint(w, `{"activeScenario":"demo","installedMappings":[],"cleanupRequired":false}`)
		case "/requests":
			if r.Method != "DELETE" || r.URL.RawQuery != "noScenario=true" {
				t.Errorf("clear request: %s %s", r.Method, r.URL)
			}
			w.WriteHeader(204)
		case "/scenarios/stop":
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) != 0 || r.Method != "POST" || r.Header.Get("Content-Type") != "" {
				t.Errorf("stop changed: %q %v", body, err)
			}
			fmt.Fprint(w, `{"activeScenario":null,"installedMappings":[],"cleanupRequired":false}`)
		default:
			t.Errorf("hidden operation: %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	}))
	defer endpoint.Close()
	client := NewClient()
	defer client.Close()
	response, err := client.ActivateScenario(context.Background(), endpoint.URL, "demo")
	if err != nil || response.Status != 200 || !response.MutationAttempted {
		t.Fatalf("activate changed: %+v %v", response, err)
	}
	response, err = client.ClearJournal(context.Background(), endpoint.URL, nil, true)
	if err != nil || response.Status != 204 || response.Data != nil || !response.MutationAttempted {
		t.Fatalf("clear changed: %+v %v", response, err)
	}
	response, err = client.StopScenario(context.Background(), endpoint.URL)
	if err != nil || response.Status != 200 || !response.MutationAttempted {
		t.Fatalf("stop changed: %+v %v", response, err)
	}
	if strings.Join(operations, ",") != "POST /scenarios/activate,DELETE /requests,POST /scenarios/stop" {
		t.Fatalf("hidden/repeated operation: %v", operations)
	}
}

func TestClearJournalLocalRefusals(t *testing.T) {
	client := NewClient()
	defer client.Close()
	response, err := client.ClearJournal(context.Background(), "http://bad%ZZ", nil, true)
	if err == nil || err.Code != "HTTP_TRANSPORT_ERROR" || response.MutationAttempted || response.Status != 0 {
		t.Fatalf("request construction was treated as dispatch: %+v, %v", response, err)
	}
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer endpoint.Close()
	for _, deadline := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		code := "HTTP_CANCELED"
		if deadline {
			cancel()
			ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			code = "HTTP_TIMEOUT"
		} else {
			cancel()
		}
		response, err := client.ClearJournal(ctx, endpoint.URL, nil, true)
		cancel()
		if err == nil || err.Code != code || response.MutationAttempted || response.Status != 0 || calls.Load() != 0 {
			t.Fatalf("pre-dispatch cancellation: %+v, %v, calls=%d", response, err, calls.Load())
		}
	}
}

func TestClearJournalTransportUncertainty(t *testing.T) {
	for _, mode := range []string{"timeout before headers", "body timeout", "context deadline", "cancellation", "disconnect", "truncated body", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64
			accepted := make(chan struct{}, 1)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "DELETE" {
					t.Errorf("hidden operation: %s", r.Method)
				}
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
				}
				select {
				case accepted <- struct{}{}:
				default:
				}
				switch mode {
				case "disconnect":
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
				case "redirect":
					http.Redirect(w, r, "/must-not-follow", 307)
				case "truncated body":
					w.Header().Set("Content-Length", "200")
					w.WriteHeader(500)
					fmt.Fprint(w, `{"error":`)
				default:
					if mode == "body timeout" || mode == "context deadline" || mode == "cancellation" {
						w.WriteHeader(500)
						w.(http.Flusher).Flush()
					}
					<-r.Context().Done()
				}
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			code := "HTTP_TRANSPORT_ERROR"
			switch mode {
			case "timeout before headers", "body timeout":
				client.httpClient.Timeout = 50 * time.Millisecond
				code = "HTTP_TIMEOUT"
			case "context deadline":
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
				code = "HTTP_TIMEOUT"
			case "cancellation":
				go func() {
					select {
					case <-accepted:
						cancel()
					case <-ctx.Done():
					}
				}()
				code = "HTTP_CANCELED"
			case "redirect":
				code = "UNEXPECTED_HTTP_STATUS"
			}
			response, err := client.ClearJournal(ctx, endpoint.URL, nil, true)
			if err == nil || err.Code != code || !response.MutationAttempted || calls.Load() != 1 {
				t.Fatalf("ambiguous journal clear lost/retried: %+v, %v, calls=%d", response, err, calls.Load())
			}
			if (mode == "body timeout" || mode == "context deadline" || mode == "truncated body") && response.Status != 500 {
				t.Fatalf("known response status lost: %+v", response)
			}
			if mode != "cancellation" {
				select {
				case <-accepted:
				default:
					t.Fatal("DELETE was not received")
				}
			}
		})
	}
}

func TestClearJournalBodyLimit(t *testing.T) {
	for _, streamed := range []bool{false, true} {
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if !streamed {
				w.Header().Set("Content-Length", fmt.Sprint(MaxBodyBytes+1))
				w.WriteHeader(500)
				fmt.Fprint(w, "x")
			} else {
				w.WriteHeader(500)
				w.(http.Flusher).Flush()
				fmt.Fprint(w, strings.Repeat("x", MaxBodyBytes+1))
			}
		}))
		client := NewClient()
		response, err := client.ClearJournal(context.Background(), endpoint.URL, nil, true)
		if err == nil || err.Code != "RESPONSE_TOO_LARGE" || !response.MutationAttempted || response.Status != 500 || response.Data != nil || calls.Load() != 1 {
			t.Fatalf("oversized journal clear response: %+v, %v, calls=%d", response, err, calls.Load())
		}
		client.Close()
		endpoint.Close()
	}
}
