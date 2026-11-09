package api

import (
	"context"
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

func TestDeleteObjectRequests(t *testing.T) {
	for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
		var area, path string
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "DELETE" || r.URL.Path != strings.TrimSuffix(prefix, "/")+"/files/"+area {
				t.Errorf("unexpected operation: %s %s", r.Method, r.URL)
			}
			query, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(query) != 1 || len(query["path"]) != 1 || query["path"][0] != path {
				t.Errorf("query changed: %q: %v", r.URL.RawQuery, err)
			}
			if strings.Contains(path, "%2F") && !strings.Contains(r.URL.RawQuery, "%252F") {
				t.Errorf("literal percent decoded: %s", r.URL.RawQuery)
			}
			if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
				t.Errorf("marker: %v", h)
			}
			if r.Header.Get("Accept") != "application/json" || r.Header.Get("Content-Type") != "" {
				t.Errorf("headers: %v", r.Header)
			}
			for name := range r.Header {
				if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
					t.Errorf("browser header: %s", name)
				}
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) != 0 || r.ContentLength != 0 {
				t.Errorf("DELETE body: %q: %v", body, err)
			}
			w.WriteHeader(204)
		}))
		client := NewClient()
		for _, a := range []string{"scenarios", "responses"} {
			area = a
			for _, value := range []string{"группа/файл %2F + & #.json", "parent/ name ", "...", "mappings", "a/%252F", "group"} {
				path = value
				before := calls.Load()
				response, err := client.DeleteObject(context.Background(), endpoint.URL+prefix, area, path)
				if err != nil || response.Status != 204 || !response.MutationAttempted || response.Data != nil || calls.Load() != before+1 {
					t.Fatalf("delete changed/retried: %+v, %v", response, err)
				}
			}
		}
		before := calls.Load()
		response, err := client.DeleteObject(context.Background(), endpoint.URL+prefix, "../scenarios", "file")
		if err == nil || err.Code != "INVALID_ARGUMENT" || response.MutationAttempted || calls.Load() != before {
			t.Fatalf("arbitrary endpoint dispatched: %+v, %v", response, err)
		}
		client.Close()
		endpoint.Close()
	}
}

func TestDeleteObjectResponses(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, tt := range []struct {
			status     int
			body, code string
			keep       bool
		}{
			{204, "", "", false},
			{400, `{"error":{"code":"INVALID_PATH","message":"bad"}}`, "", true},
			{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", true},
			{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, "", true},
			{500, `{"deleted":true,"deletionStarted":true,"path":"группа/файл","error":{"code":"MAPPING_DELETE_APPLY_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true},"precise":9007199254740993,"future":1e1000}`, "", true},
			{200, `{"path":"file"}`, "UNEXPECTED_HTTP_STATUS", true},
			{201, `{"path":"file"}`, "UNEXPECTED_HTTP_STATUS", true},
			{202, "", "UNEXPECTED_HTTP_STATUS", false},
			{307, `{"error":{"code":"REDIRECT","message":"bad"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{409, `{"error":{"code":"ALREADY_EXISTS","message":"bad"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{413, `{"error":{"code":"FILE_TOO_LARGE","message":"bad"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"bad"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{422, `{"error":{"code":"INVALID_MAPPING","message":"bad"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{500, "{", "INVALID_HTTP_RESPONSE", false},
			{500, "[]", "INVALID_HTTP_RESPONSE", false},
			{500, "null", "INVALID_HTTP_RESPONSE", false},
			{500, "{\"x\":\"\xff\"}", "INVALID_HTTP_RESPONSE", false},
			{500, `{"error":{"code":"IO_ERROR"}}`, "INVALID_HTTP_RESPONSE", true},
		} {
			t.Run(fmt.Sprint(area, tt.status, tt.code, tt.body), func(t *testing.T) {
				var calls atomic.Int64
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.Method != "DELETE" {
						t.Errorf("hidden operation: %s", r.Method)
					}
					w.WriteHeader(tt.status)
					if tt.status != 204 {
						fmt.Fprint(w, " \n"+tt.body+"\n ")
					}
				}))
				defer endpoint.Close()
				client := NewClient()
				defer client.Close()
				response, err := client.DeleteObject(context.Background(), endpoint.URL, area, "file")
				if response.Status != tt.status || !response.MutationAttempted || calls.Load() != 1 || tt.code == "" && err != nil || tt.code != "" && (err == nil || err.Code != tt.code) {
					t.Fatalf("delete response: %+v, %v", response, err)
				}
				if tt.keep && string(response.Data) != tt.body || !tt.keep && response.Data != nil {
					t.Fatalf("original data changed: %s", response.Data)
				}
			})
		}
	}
}

func TestDeleteObjectLocalRefusals(t *testing.T) {
	client := NewClient()
	defer client.Close()
	response, err := client.DeleteObject(context.Background(), "http://bad%ZZ", "scenarios", "file")
	if err == nil || err.Code != "HTTP_TRANSPORT_ERROR" || response.MutationAttempted {
		t.Fatalf("preparation treated as dispatch: %+v, %v", response, err)
	}
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	response, err = client.DeleteObject(ctx, endpoint.URL, "responses", "file")
	if err == nil || err.Code != "HTTP_CANCELED" || response.MutationAttempted || calls.Load() != 0 {
		t.Fatalf("canceled DELETE dispatched: %+v, %v", response, err)
	}
}

func TestDeleteObjectTransportUncertainty(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, mode := range []string{"timeout", "body timeout", "deadline", "cancellation", "disconnect", "truncated", "redirect"} {
			t.Run(area+"/"+mode, func(t *testing.T) {
				var calls atomic.Int64
				accepted := make(chan struct{}, 1)
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.Method != "DELETE" {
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
						w.WriteHeader(200)
						fmt.Fprint(w, `{"path":`)
					case "redirect":
						http.Redirect(w, r, "/must-not-follow", 307)
					default:
						if mode == "body timeout" || mode == "deadline" {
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
				response, err := client.DeleteObject(ctx, endpoint.URL, area, "file")
				if err == nil || err.Code != code || !response.MutationAttempted || calls.Load() != 1 {
					t.Fatalf("accepted DELETE lost/retried: %+v, %v, calls=%d", response, err, calls.Load())
				}
				if (mode == "body timeout" || mode == "deadline" || mode == "truncated") && response.Status != 200 {
					t.Fatalf("known 200 lost: %+v", response)
				}
			})
		}
	}
}

func TestDeleteObjectBodyLimit(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(MaxBodyBytes+1))
			w.WriteHeader(500)
			fmt.Fprint(w, "x")
		}))
		client := NewClient()
		response, err := client.DeleteObject(context.Background(), endpoint.URL, area, "file")
		if err == nil || err.Code != "RESPONSE_TOO_LARGE" || !response.MutationAttempted || response.Status != 500 || response.Data != nil {
			t.Fatalf("oversized delete response: %+v, %v", response, err)
		}
		client.Close()
		endpoint.Close()
	}
}

// Добавление поддержки 204 не должно менять успешные статусы прежних операций.
func TestDelete204DoesNotChangeExistingOperations(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(204)
		}))
		client := NewClient()
		for name, operation := range map[string]func() (Response, *AdapterError){
			"GET scenarios": func() (Response, *AdapterError) { return client.ListScenarios(context.Background(), endpoint.URL) },
			"GET tree": func() (Response, *AdapterError) {
				if area == "scenarios" {
					return client.ScenarioFilesTree(context.Background(), endpoint.URL)
				}
				return client.ResponseFilesTree(context.Background(), endpoint.URL)
			},
			"GET content": func() (Response, *AdapterError) {
				return client.ReadFile(context.Background(), endpoint.URL, area, "file")
			},
			"PUT": func() (Response, *AdapterError) {
				if area == "scenarios" {
					return client.WriteScenarioFile(context.Background(), endpoint.URL, "file", "")
				}
				return client.WriteResponseFile(context.Background(), endpoint.URL, "file", "")
			},
			"POST": func() (Response, *AdapterError) {
				return client.CreateObject(context.Background(), endpoint.URL, area, "file", "file")
			},
			"PATCH": func() (Response, *AdapterError) {
				return client.RenameObject(context.Background(), endpoint.URL, area, "file", "new")
			},
		} {
			before := calls.Load()
			response, err := operation()
			if err == nil || err.Code != "UNEXPECTED_HTTP_STATUS" || response.Status != 204 || response.Data != nil || calls.Load() != before+1 {
				t.Fatalf("%s accepted/retried 204: %+v, %v", name, response, err)
			}
			if response.MutationAttempted != !strings.HasPrefix(name, "GET") {
				t.Fatalf("%s dispatch changed", name)
			}
		}
		client.Close()
		endpoint.Close()
	}
}

func TestDeleteNoContentResponseReader(t *testing.T) {
	for _, body := range []string{"", " ", "{}"} {
		response, err := readJSONResponse(&http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader(body))}, "DELETE", "/files/scenarios", 204)
		if response.Status != 204 || response.Data != nil || body == "" && err != nil || body != "" && (err == nil || err.Code != "INVALID_HTTP_RESPONSE") {
			t.Fatalf("204 reader: %+v %v", response, err)
		}
	}
}
