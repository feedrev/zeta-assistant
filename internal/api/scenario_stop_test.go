package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const stoppedRuntime = `{"activeScenario":null,"installedMappings":[],"cleanupRequired":false}`

func TestStopScenarioRequest(t *testing.T) {
	for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "POST" || r.URL.Path != strings.TrimSuffix(prefix, "/")+"/scenarios/stop" || r.URL.RawQuery != "" {
				t.Errorf("hidden/wrong operation: %s %s", r.Method, r.URL)
			}
			if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
				t.Errorf("marker: %v", h)
			}
			if h := r.Header.Values("Accept"); len(h) != 1 || h[0] != "application/json" {
				t.Errorf("Accept: %v", h)
			}
			if len(r.Header.Values("Content-Type")) != 0 {
				t.Errorf("unexpected Content-Type: %v", r.Header)
			}
			for name := range r.Header {
				if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
					t.Errorf("browser header: %s", name)
				}
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				t.Errorf("stop body changed: %q len=%d transfer=%v err=%v", body, r.ContentLength, r.TransferEncoding, err)
			}
			fmt.Fprint(w, stoppedRuntime)
		}))
		client := NewClient()
		for range 2 {
			before := calls.Load()
			response, err := client.StopScenario(context.Background(), endpoint.URL+prefix)
			if err != nil || response.Status != 200 || string(response.Data) != stoppedRuntime || !response.MutationAttempted || calls.Load() != before+1 {
				t.Fatalf("stop changed/retried: %+v %v calls=%d", response, err, calls.Load())
			}
		}
		client.Close()
		endpoint.Close()
	}
}

func TestStopScenarioResponses(t *testing.T) {
	for _, tt := range []struct {
		status     int
		body, code string
		keep       bool
	}{
		{200, stoppedRuntime, "", true},
		{200, `{"future":9007199254740993,"nested":{"n":1e1000}}`, "", true},
		{400, `{"error":{"code":"INVALID_REQUEST","message":"bad"}}`, "", true},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", true},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"failed"}}`, "", true},
		{500, `{"error":{"code":"CLEANUP_FAILED","message":"Runtime cleanup failed; retry stop. native reset failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true},"precise":9007199254740993}`, "", true},
		{201, stoppedRuntime, "UNEXPECTED_HTTP_STATUS", true},
		{204, "", "UNEXPECTED_HTTP_STATUS", false},
		{404, `{"error":{"code":"NOT_FOUND","message":"not documented"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{409, `{"error":{"code":"MAPPING_ID_CONFLICT","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{413, `{"error":{"code":"FILE_TOO_LARGE","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{422, `{"error":{"code":"INVALID_MAPPING","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{200, "{", "INVALID_HTTP_RESPONSE", false},
		{200, "[]", "INVALID_HTTP_RESPONSE", false},
		{200, "null", "INVALID_HTTP_RESPONSE", false},
		{200, "{\"x\":\"\xff\"}", "INVALID_HTTP_RESPONSE", false},
		{500, `{"error":{"code":"INTERNAL_ERROR"}}`, "INVALID_HTTP_RESPONSE", true},
	} {
		t.Run(fmt.Sprint(tt.status, tt.code, tt.body), func(t *testing.T) {
			var calls atomic.Int64
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" || r.URL.Path != "/scenarios/stop" {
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
			response, err := client.StopScenario(context.Background(), endpoint.URL)
			if response.Status != tt.status || !response.MutationAttempted || calls.Load() != 1 || tt.code == "" && err != nil || tt.code != "" && (err == nil || err.Code != tt.code) {
				t.Fatalf("stop response: %+v %v", response, err)
			}
			if tt.keep && string(response.Data) != tt.body || !tt.keep && response.Data != nil {
				t.Fatalf("raw data changed: %s", response.Data)
			}
		})
	}
}

func TestStop404IsOperationSpecific(t *testing.T) {
	body := `{"error":{"code":"NOT_FOUND","message":"missing"}}`
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(404); fmt.Fprint(w, body) }))
	defer endpoint.Close()
	client := NewClient()
	defer client.Close()
	response, err := client.StopScenario(context.Background(), endpoint.URL)
	if err == nil || err.Code != "UNEXPECTED_HTTP_STATUS" || !response.MutationAttempted || response.Status != 404 || string(response.Data) != body {
		t.Fatalf("stop accepted undocumented 404: %+v %v", response, err)
	}
	for name, op := range map[string]func() (Response, *AdapterError){
		"list": func() (Response, *AdapterError) { return client.ListScenarios(context.Background(), endpoint.URL) },
		"activate": func() (Response, *AdapterError) {
			return client.ActivateScenario(context.Background(), endpoint.URL, "demo")
		},
		"create": func() (Response, *AdapterError) {
			return client.CreateObject(context.Background(), endpoint.URL, "responses", "file", "file")
		},
	} {
		response, err := op()
		if err != nil || response.Status != 404 || string(response.Data) != body {
			t.Fatalf("%s 404 behavior changed: %+v %v", name, response, err)
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("hidden requests: %d", calls.Load())
	}
}

func TestStopScenarioLocalRefusals(t *testing.T) {
	client := NewClient()
	defer client.Close()
	response, err := client.StopScenario(context.Background(), "http://bad%ZZ")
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
		response, err := client.StopScenario(ctx, endpoint.URL)
		cancel()
		if err == nil || err.Code != code || response.MutationAttempted || response.Status != 0 || calls.Load() != 0 {
			t.Fatalf("pre-dispatch cancellation: %+v, %v, calls=%d", response, err, calls.Load())
		}
	}
}

func TestStopScenarioTransportUncertainty(t *testing.T) {
	for _, mode := range []string{"timeout before headers", "body timeout", "context deadline", "cancellation", "disconnect", "truncated body", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64
			accepted := make(chan struct{}, 1)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" {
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
					fmt.Fprint(w, `{"activeScenario":`)
				default:
					if mode == "body timeout" || mode == "context deadline" || mode == "cancellation" {
						w.WriteHeader(200)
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
			response, err := client.StopScenario(ctx, endpoint.URL)
			if err == nil || err.Code != code || !response.MutationAttempted || calls.Load() != 1 {
				t.Fatalf("ambiguous write lost/retried: %+v, %v, calls=%d", response, err, calls.Load())
			}
			if (mode == "body timeout" || mode == "context deadline" || mode == "truncated body") && response.Status != 200 {
				t.Fatalf("known response status lost: %+v", response)
			}
			if mode != "cancellation" {
				select {
				case <-accepted:
				default:
					t.Fatal("POST was not received")
				}
			}
		})
	}
}

func TestStopScenarioBodyLimit(t *testing.T) {
	for _, streamed := range []bool{false, true} {
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if !streamed {
				w.Header().Set("Content-Length", fmt.Sprint(MaxBodyBytes+1))
				fmt.Fprint(w, "x")
			} else {
				w.(http.Flusher).Flush()
				fmt.Fprint(w, strings.Repeat("x", MaxBodyBytes+1))
			}
		}))
		client := NewClient()
		response, err := client.StopScenario(context.Background(), endpoint.URL)
		if err == nil || err.Code != "RESPONSE_TOO_LARGE" || !response.MutationAttempted || response.Status != 200 || response.Data != nil || calls.Load() != 1 {
			t.Fatalf("oversized write response: %+v, %v, calls=%d", response, err, calls.Load())
		}
		client.Close()
		endpoint.Close()
	}
}
