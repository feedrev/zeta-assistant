package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCreateObjectRequests(t *testing.T) {
	for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
		var area, objectType string
		path := "группа/имя %2F + & #.json"
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "POST" || r.URL.Path != strings.TrimSuffix(prefix, "/")+"/files/"+area || r.URL.RawQuery != "" {
				t.Errorf("unexpected operation: %s %s", r.Method, r.URL)
			}
			if values := r.Header.Values("X-Zeta-Request"); len(values) != 1 || values[0] != "1" {
				t.Errorf("marker: %v", values)
			}
			if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("JSON headers: %v", r.Header)
			}
			for name := range r.Header {
				if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
					t.Errorf("browser header: %s", name)
				}
			}
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["path"] != path || body["type"] != objectType {
				t.Errorf("body changed: %+v, %v", body, err)
			}
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(body)
		}))
		client := NewClient()
		for _, tt := range []struct{ area, kind string }{
			{"scenarios", "file"}, {"scenarios", "directory"}, {"scenarios", "scenario"}, {"responses", "file"}, {"responses", "directory"},
		} {
			area, objectType = tt.area, tt.kind
			before := calls.Load()
			response, err := client.CreateObject(context.Background(), endpoint.URL+prefix, area, path, objectType)
			var got map[string]string
			if err != nil || response.Status != 201 || !response.MutationAttempted || json.Unmarshal(response.Data, &got) != nil || got["path"] != path || got["type"] != objectType || calls.Load() != before+1 {
				t.Fatalf("create result: %+v, %v, calls=%d", response, err, calls.Load())
			}
		}
		before := calls.Load()
		response, err := client.CreateObject(context.Background(), endpoint.URL+prefix, "../scenarios", path, "file")
		if err == nil || err.Code != "INVALID_ARGUMENT" || response.MutationAttempted || calls.Load() != before {
			t.Fatalf("arbitrary endpoint dispatched: %+v, %v", response, err)
		}
		client.Close()
		endpoint.Close()
	}
}

func TestCreateObjectResponses(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, tt := range []struct {
			status     int
			body, code string
			keep       bool
		}{
			{201, `{"path":"file","type":"file"}`, "", true},
			{201, `{"future":9007199254740993,"nested":{"n":1e1000}}`, "", true},
			{400, `{"error":{"code":"INVALID_PATH","message":"bad"}}`, "", true},
			{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", true},
			{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, "", true},
			{409, `{"error":{"code":"ALREADY_EXISTS","message":"exists"}}`, "", true},
			{500, `{"created":false,"creationStarted":true,"path":"file","error":{"code":"SCENARIO_CREATE_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true},"precise":9007199254740993}`, "", true},
			{200, `{"path":"file","type":"file"}`, "UNEXPECTED_HTTP_STATUS", true},
			{202, `{"path":"file","type":"file"}`, "UNEXPECTED_HTTP_STATUS", true},
			{204, "", "UNEXPECTED_HTTP_STATUS", false},
			{413, `{"error":{"code":"FILE_TOO_LARGE","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{422, `{"error":{"code":"INVALID_MAPPING","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{201, "{", "INVALID_HTTP_RESPONSE", false},
			{201, "[]", "INVALID_HTTP_RESPONSE", false},
			{201, "null", "INVALID_HTTP_RESPONSE", false},
			{201, "{\"x\":\"\xff\"}", "INVALID_HTTP_RESPONSE", false},
			{500, `{"error":{"code":"IO_ERROR"}}`, "INVALID_HTTP_RESPONSE", true},
		} {
			t.Run(fmt.Sprint(area, tt.status, tt.code, tt.body), func(t *testing.T) {
				var calls atomic.Int64
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.Method != "POST" {
						t.Errorf("hidden operation: %s", r.Method)
					}
					w.WriteHeader(tt.status)
					fmt.Fprint(w, " \n"+tt.body+"\n ")
				}))
				defer endpoint.Close()
				client := NewClient()
				defer client.Close()
				response, err := client.CreateObject(context.Background(), endpoint.URL, area, "file", "file")
				if response.Status != tt.status || !response.MutationAttempted || calls.Load() != 1 || tt.code == "" && err != nil || tt.code != "" && (err == nil || err.Code != tt.code) {
					t.Fatalf("create response: %+v, %v", response, err)
				}
				if tt.keep && string(response.Data) != tt.body || !tt.keep && response.Data != nil {
					t.Fatalf("original data changed: %s", response.Data)
				}
			})
		}
	}
}

func TestCreateObjectLocalRefusals(t *testing.T) {
	client := NewClient()
	defer client.Close()
	response, err := client.CreateObject(context.Background(), "http://bad%ZZ", "scenarios", "file", "file")
	if err == nil || err.Code != "HTTP_TRANSPORT_ERROR" || response.MutationAttempted {
		t.Fatalf("preparation treated as dispatch: %+v, %v", response, err)
	}
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	response, err = client.CreateObject(ctx, endpoint.URL, "responses", "file", "file")
	if err == nil || err.Code != "HTTP_CANCELED" || response.MutationAttempted || calls.Load() != 0 {
		t.Fatalf("canceled POST dispatched: %+v, %v", response, err)
	}
}

func TestCreateObjectTransportUncertainty(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, mode := range []string{"timeout", "body timeout", "deadline", "cancellation", "disconnect", "truncated", "redirect"} {
			t.Run(area+"/"+mode, func(t *testing.T) {
				var calls atomic.Int64
				accepted := make(chan struct{}, 1)
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.Method != "POST" {
						t.Errorf("hidden operation: %s", r.Method)
					}
					io.Copy(io.Discard, r.Body)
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
					case "truncated":
						w.Header().Set("Content-Length", "200")
						w.WriteHeader(201)
						fmt.Fprint(w, `{"path":`)
					case "redirect":
						http.Redirect(w, r, "/must-not-follow", 307)
					default:
						if mode == "body timeout" || mode == "deadline" {
							w.WriteHeader(201)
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
				case "timeout", "body timeout":
					client.httpClient.Timeout = 50 * time.Millisecond
					code = "HTTP_TIMEOUT"
				case "deadline":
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
				response, err := client.CreateObject(ctx, endpoint.URL, area, "file", "file")
				if err == nil || err.Code != code || !response.MutationAttempted || calls.Load() != 1 {
					t.Fatalf("accepted POST lost/retried: %+v, %v, calls=%d", response, err, calls.Load())
				}
				if (mode == "body timeout" || mode == "deadline" || mode == "truncated") && response.Status != 201 {
					t.Fatalf("known 201 lost: %+v", response)
				}
			})
		}
	}
}

func TestCreateStatusDoesNotChangeGETOrPUT(t *testing.T) {
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		fmt.Fprint(w, `{"path":"file","type":"file"}`)
	}))
	defer endpoint.Close()
	client := NewClient()
	defer client.Close()
	for _, read := range []func(context.Context, string) (Response, *AdapterError){
		client.ListScenarios, client.ScenarioFilesTree, client.ResponseFilesTree,
		func(ctx context.Context, u string) (Response, *AdapterError) {
			return client.ReadFile(ctx, u, "scenarios", "file")
		},
		func(ctx context.Context, u string) (Response, *AdapterError) {
			return client.ReadFile(ctx, u, "responses", "file")
		},
		func(ctx context.Context, u string) (Response, *AdapterError) {
			return client.WriteScenarioFile(ctx, u, "file", "text")
		},
		func(ctx context.Context, u string) (Response, *AdapterError) {
			return client.WriteResponseFile(ctx, u, "file", "text")
		},
	} {
		response, err := read(context.Background(), endpoint.URL)
		if response.Status != 201 || err == nil || err.Code != "UNEXPECTED_HTTP_STATUS" {
			t.Fatalf("GET/PUT now accepts 201: %+v, %v", response, err)
		}
	}
}

func TestCreateObjectBodyLimit(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(MaxBodyBytes+1))
			w.WriteHeader(201)
			fmt.Fprint(w, "x")
		}))
		client := NewClient()
		response, err := client.CreateObject(context.Background(), endpoint.URL, area, "file", "file")
		if err == nil || err.Code != "RESPONSE_TOO_LARGE" || !response.MutationAttempted || response.Status != 201 || response.Data != nil {
			t.Fatalf("oversized create response: %+v, %v", response, err)
		}
		client.Close()
		endpoint.Close()
	}
}
