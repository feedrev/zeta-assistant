package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const goodState = `{"scenarios":["demo"],"activeScenario":null,"installedMappings":[{"id":"11111111-1111-4111-8111-111111111111","sourcePath":"demo/mappings/a.json"}],"cleanupRequired":true,"future":{"integer":9007199254740993,"null":null}}`

func TestListScenariosPrefixesAndJSON(t *testing.T) {
	for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
		t.Run(prefix, func(t *testing.T) {
			var calls atomic.Int64
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" || r.URL.Path != strings.TrimSuffix(prefix, "/")+"/scenarios" || r.URL.RawQuery != "" || r.ContentLength > 0 {
					t.Errorf("unexpected request: %s %s length=%d", r.Method, r.URL, r.ContentLength)
				}
				for name := range r.Header {
					if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") || strings.EqualFold(name, "X-Zeta-Request") {
						t.Errorf("unexpected header %s", name)
					}
				}
				fmt.Fprint(w, " \n"+goodState+"\n ")
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			if client.httpClient.Timeout != 30*time.Second {
				t.Fatalf("HTTP timeout = %s", client.httpClient.Timeout)
			}
			response, err := client.ListScenarios(context.Background(), endpoint.URL+prefix)
			if err != nil || response.Status != 200 || string(response.Data) != goodState {
				t.Fatalf("response = %+v, %v", response, err)
			}
			if calls.Load() != 1 {
				t.Fatalf("HTTP calls = %d", calls.Load())
			}
		})
	}
}

func TestListScenariosAPIErrors(t *testing.T) {
	for _, status := range []int{400, 403, 404, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			body := `{"error":{"code":"IO_ERROR","message":"native error"},"state":{"activeScenario":null},"saved":false,"number":9007199254740993}`
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				fmt.Fprint(w, body)
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := client.ListScenarios(context.Background(), endpoint.URL+"/__zeta/api")
			if err != nil || response.Status != status || string(response.Data) != body {
				t.Fatalf("API response lost fields: %+v, %v", response, err)
			}
		})
	}
}

func TestListScenariosInvalidResponses(t *testing.T) {
	for _, tt := range []struct {
		name       string
		status     int
		body       string
		code       string
		keepObject bool
	}{
		{"JSON syntax", 200, "{", "INVALID_HTTP_RESPONSE", false},
		{"array", 200, "[]", "INVALID_HTTP_RESPONSE", false},
		{"null", 200, "null", "INVALID_HTTP_RESPONSE", false},
		{"missing API error", 403, `{"message":"denied"}`, "INVALID_HTTP_RESPONSE", true},
		{"unexpected status", 202, goodState, "UNEXPECTED_HTTP_STATUS", true},
		{"unexpected empty", 204, "", "UNEXPECTED_HTTP_STATUS", false},
		{"invalid UTF8", 200, "{\"x\":\"\xff\"}", "INVALID_HTTP_RESPONSE", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := client.ListScenarios(context.Background(), endpoint.URL+"/__zeta/api")
			if err == nil || err.Code != tt.code || response.Status != tt.status {
				t.Fatalf("response = %+v, %v; want %s", response, err, tt.code)
			}
			if tt.keepObject && string(response.Data) != tt.body {
				t.Fatalf("parseable API object was lost: %s", response.Data)
			}
			if !tt.keepObject && response.Data != nil {
				t.Fatalf("invalid/non-object body was exposed as API data: %s", response.Data)
			}
		})
	}
}

func TestListScenariosPassesJSONObjectThrough(t *testing.T) {
	for name, body := range map[string]string{
		"empty object":        `{}`,
		"missing state":       `{"scenarios":[]}`,
		"null list":           `{"scenarios":null,"activeScenario":null,"installedMappings":[],"cleanupRequired":false}`,
		"null scenario":       `{"scenarios":[null],"activeScenario":null,"installedMappings":[],"cleanupRequired":false}`,
		"unvalidated mapping": `{"scenarios":[],"activeScenario":null,"installedMappings":[{"id":"x","sourcePath":"a"}],"cleanupRequired":false}`,
		"missing active":      `{"scenarios":[],"installedMappings":[],"cleanupRequired":false}`,
		"arbitrary JSON":      `{"future":{"items":[null,false,{},[]],"integer":9007199254740993,"number":1e1000},"text":"имя #?&+%2F","cleanupRequired":"not a boolean"}`,
	} {
		t.Run(name, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, " \n"+body+"\n ")
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := client.ListScenarios(context.Background(), endpoint.URL+"/__zeta/api")
			if err != nil || response.Status != 200 || string(response.Data) != body {
				t.Fatalf("valid JSON object was rejected or transformed: %+v, %v", response, err)
			}
		})
	}
}

func TestListScenariosNoRedirectOrRetry(t *testing.T) {
	var targetCalls atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		fmt.Fprint(w, goodState)
	}))
	defer target.Close()
	var calls atomic.Int64
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	client := NewClient()
	defer client.Close()
	response, err := client.ListScenarios(context.Background(), redirect.URL+"/__zeta/api")
	if err == nil || err.Code != "UNEXPECTED_HTTP_STATUS" || response.Status != 307 || calls.Load() != 1 || targetCalls.Load() != 0 {
		t.Fatalf("redirect was followed: %+v, %v, counts=%d/%d", response, err, calls.Load(), targetCalls.Load())
	}

	calls.Store(0)
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		connection.Close()
	}))
	defer broken.Close()
	_, err = client.ListScenarios(context.Background(), broken.URL+"/__zeta/api")
	if err == nil || err.Code != "HTTP_TRANSPORT_ERROR" || calls.Load() != 1 {
		t.Fatalf("failed GET retried: %v, calls=%d", err, calls.Load())
	}
}

func TestListScenariosTimeoutAndCancellation(t *testing.T) {
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer endpoint.Close()
	for _, tt := range []struct {
		name           string
		clientTimeout  time.Duration
		contextTimeout time.Duration
	}{
		{"HTTP body timeout", 40 * time.Millisecond, time.Second},
		{"earlier context", time.Second, 40 * time.Millisecond},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := NewClient()
			defer client.Close()
			client.httpClient.Timeout = tt.clientTimeout
			ctx, cancel := context.WithTimeout(context.Background(), tt.contextTimeout)
			defer cancel()
			response, err := client.ListScenarios(ctx, endpoint.URL+"/__zeta/api")
			if err == nil || err.Code != "HTTP_TIMEOUT" || response.Status != 200 || response.Data != nil {
				t.Fatalf("body timeout = %+v, %v", response, err)
			}
		})
	}
	client := NewClient()
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	response, err := client.ListScenarios(ctx, endpoint.URL+"/__zeta/api")
	if err == nil || err.Code != "HTTP_CANCELED" || response.Status != 0 {
		t.Fatalf("canceled request = %+v, %v", response, err)
	}
}

func TestListScenariosBodySize(t *testing.T) {
	prefix := `{"activeScenario":null,"scenarios":["`
	suffix := `"],"installedMappings":[],"cleanupRequired":true}`
	exact := prefix + strings.Repeat("x", MaxBodyBytes-len(prefix)-len(suffix)) + suffix
	for _, tt := range []struct {
		name     string
		body     string
		chunked  bool
		gzip     bool
		tooLarge bool
	}{
		{"exact limit", exact, false, false, false},
		{"declared overflow", exact + " ", false, false, true},
		{"streamed overflow", exact + " ", true, false, true},
		{"gzip overflow", exact + " ", true, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.gzip {
					w.Header().Set("Content-Encoding", "gzip")
				} else if !tt.chunked {
					w.Header().Set("Content-Length", fmt.Sprint(len(tt.body)))
				}
				if tt.chunked {
					w.(http.Flusher).Flush()
				}
				if tt.gzip {
					writer := gzip.NewWriter(w)
					_, _ = writer.Write([]byte(tt.body))
					_ = writer.Close()
				} else {
					_, _ = fmt.Fprint(w, tt.body)
				}
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := client.ListScenarios(context.Background(), endpoint.URL+"/__zeta/api")
			if response.Status != 200 {
				t.Fatalf("lost HTTP status: %d", response.Status)
			}
			if tt.tooLarge {
				if err == nil || err.Code != "RESPONSE_TOO_LARGE" || response.Data != nil {
					t.Fatalf("overflow = status %d, %v, data bytes %d", response.Status, err, len(response.Data))
				}
			} else if err != nil || !bytes.Equal(response.Data, []byte(exact)) {
				t.Fatalf("exact limit was rejected or changed: %v", err)
			}
		})
	}
}
