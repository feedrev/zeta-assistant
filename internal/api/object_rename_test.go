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

func TestRenameObjectRequests(t *testing.T) {
	for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
		var area, newName string
		path := "группа/старое %2F + & #.json"
		returned := `{"path":"server\\returned\\new name.json"}`
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "PATCH" || r.URL.Path != strings.TrimSuffix(prefix, "/")+"/files/"+area || r.URL.RawQuery != "" {
				t.Errorf("unexpected operation: %s %s", r.Method, r.URL)
			}
			if h := r.Header.Values("X-Zeta-Request"); len(h) != 1 || h[0] != "1" {
				t.Errorf("marker: %v", h)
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
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["path"] != path || body["newName"] != newName {
				t.Errorf("body changed: %+v, %v", body, err)
			}
			fmt.Fprint(w, returned)
		}))
		client := NewClient()
		for _, a := range []string{"scenarios", "responses"} {
			area = a
			for _, name := range []string{"новое %2F + & #.json", " name with spaces ", "..."} {
				newName = name
				before := calls.Load()
				response, err := client.RenameObject(context.Background(), endpoint.URL+prefix, area, path, newName)
				if err != nil || response.Status != 200 || !response.MutationAttempted || string(response.Data) != returned || calls.Load() != before+1 {
					t.Fatalf("rename changed/retried: %+v, %v", response, err)
				}
			}
		}
		before := calls.Load()
		response, err := client.RenameObject(context.Background(), endpoint.URL+prefix, "../scenarios", path, "new")
		if err == nil || err.Code != "INVALID_ARGUMENT" || response.MutationAttempted || calls.Load() != before {
			t.Fatalf("arbitrary endpoint dispatched: %+v, %v", response, err)
		}
		client.Close()
		endpoint.Close()
	}
}

func TestRenameObjectResponses(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, tt := range []struct {
			status     int
			body, code string
			keep       bool
		}{
			{200, `{"path":"server-result"}`, "", true},
			{200, `{"future":9007199254740993,"nested":{"n":1e1000}}`, "", true},
			{400, `{"error":{"code":"INVALID_PATH","message":"bad"}}`, "", true},
			{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", true},
			{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, "", true},
			{409, `{"error":{"code":"ALREADY_EXISTS","message":"exists"}}`, "", true},
			{500, `{"renamed":true,"path":"new-file","error":{"code":"MAPPING_RENAME_APPLY_FAILED","message":"failed"},"state":{"activeScenario":null,"installedMappings":[],"cleanupRequired":true},"precise":9007199254740993}`, "", true},
			{201, `{"path":"file"}`, "UNEXPECTED_HTTP_STATUS", true},
			{202, `{"path":"file","newName":"file"}`, "UNEXPECTED_HTTP_STATUS", true},
			{204, "", "UNEXPECTED_HTTP_STATUS", false},
			{413, `{"error":{"code":"FILE_TOO_LARGE","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{422, `{"error":{"code":"INVALID_MAPPING","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
			{200, "{", "INVALID_HTTP_RESPONSE", false},
			{200, "[]", "INVALID_HTTP_RESPONSE", false},
			{200, "null", "INVALID_HTTP_RESPONSE", false},
			{200, "{\"x\":\"\xff\"}", "INVALID_HTTP_RESPONSE", false},
			{500, `{"error":{"code":"IO_ERROR"}}`, "INVALID_HTTP_RESPONSE", true},
		} {
			if area == "scenarios" && (tt.status == 413 || tt.status == 415 || tt.status == 422) {
				tt.code = ""
			}
			t.Run(fmt.Sprint(area, tt.status, tt.code, tt.body), func(t *testing.T) {
				var calls atomic.Int64
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.Method != "PATCH" {
						t.Errorf("hidden operation: %s", r.Method)
					}
					w.WriteHeader(tt.status)
					fmt.Fprint(w, " \n"+tt.body+"\n ")
				}))
				defer endpoint.Close()
				client := NewClient()
				defer client.Close()
				response, err := client.RenameObject(context.Background(), endpoint.URL, area, "file", "file")
				if response.Status != tt.status || !response.MutationAttempted || calls.Load() != 1 || tt.code == "" && err != nil || tt.code != "" && (err == nil || err.Code != tt.code) {
					t.Fatalf("rename response: %+v, %v", response, err)
				}
				if tt.keep && string(response.Data) != tt.body || !tt.keep && response.Data != nil {
					t.Fatalf("original data changed: %s", response.Data)
				}
			})
		}
	}
}

func TestRenameObjectLocalRefusals(t *testing.T) {
	client := NewClient()
	defer client.Close()
	response, err := client.RenameObject(context.Background(), "http://bad%ZZ", "scenarios", "file", "file")
	if err == nil || err.Code != "HTTP_TRANSPORT_ERROR" || response.MutationAttempted {
		t.Fatalf("preparation treated as dispatch: %+v, %v", response, err)
	}
	var calls atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer endpoint.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	response, err = client.RenameObject(ctx, endpoint.URL, "responses", "file", "file")
	if err == nil || err.Code != "HTTP_CANCELED" || response.MutationAttempted || calls.Load() != 0 {
		t.Fatalf("canceled PATCH dispatched: %+v, %v", response, err)
	}
}

func TestRenameObjectTransportUncertainty(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, mode := range []string{"timeout", "body timeout", "deadline", "cancellation", "disconnect", "truncated", "redirect"} {
			t.Run(area+"/"+mode, func(t *testing.T) {
				var calls atomic.Int64
				accepted := make(chan struct{}, 1)
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if r.Method != "PATCH" {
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
				response, err := client.RenameObject(ctx, endpoint.URL, area, "file", "file")
				if err == nil || err.Code != code || !response.MutationAttempted || calls.Load() != 1 {
					t.Fatalf("accepted PATCH lost/retried: %+v, %v, calls=%d", response, err, calls.Load())
				}
				if (mode == "body timeout" || mode == "deadline" || mode == "truncated") && response.Status != 200 {
					t.Fatalf("known 201 lost: %+v", response)
				}
			})
		}
	}
}

func TestRenameStatusesAreOperationSpecific(t *testing.T) {
	client := NewClient()
	defer client.Close()
	for _, status := range []int{413, 415, 422} {
		body := `{"error":{"code":"INVALID_MAPPING","message":"test"}}`
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}))
		response, err := client.RenameObject(context.Background(), endpoint.URL, "scenarios", "file", "new")
		if err != nil || response.Status != status || !response.MutationAttempted || string(response.Data) != body {
			t.Fatalf("scenario status %d not accepted: %+v, %v", status, response, err)
		}
		response, err = client.RenameObject(context.Background(), endpoint.URL, "responses", "file", "new")
		if err == nil || err.Code != "UNEXPECTED_HTTP_STATUS" || response.Status != status || !response.MutationAttempted {
			t.Fatalf("response PATCH accepted %d: %+v, %v", status, response, err)
		}
		endpoint.Close()
	}
}

func TestRenameObjectBodyLimit(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(MaxBodyBytes+1))
			w.WriteHeader(200)
			fmt.Fprint(w, "x")
		}))
		client := NewClient()
		response, err := client.RenameObject(context.Background(), endpoint.URL, area, "file", "file")
		if err == nil || err.Code != "RESPONSE_TOO_LARGE" || !response.MutationAttempted || response.Status != 200 || response.Data != nil {
			t.Fatalf("oversized rename response: %+v, %v", response, err)
		}
		client.Close()
		endpoint.Close()
	}
}
