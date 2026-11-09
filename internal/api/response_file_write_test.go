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

func TestWriteResponseFileRequest(t *testing.T) {
	for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
		var calls atomic.Int64
		path := "ответы//./a%2F % + & #.json"
		var content string
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "PUT" || r.URL.Path != strings.TrimSuffix(prefix, "/")+"/files/responses/content" || r.URL.RawQuery != "" {
				t.Errorf("unexpected operation: %s %s", r.Method, r.URL)
			}
			if values := r.Header.Values("X-Zeta-Request"); len(values) != 1 || values[0] != "1" {
				t.Errorf("mutation marker: %v", values)
			}
			if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" {
				t.Errorf("JSON headers: %v", r.Header)
			}
			for name := range r.Header {
				if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
					t.Errorf("browser header: %s", name)
				}
			}
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["path"] != path || body["content"] != content {
				t.Errorf("body changed: %+v, %v", body, err)
			}
			fmt.Fprint(w, `{"saved":true,"mappingUpdated":false}`)
		}))
		client := NewClient()
		for _, text := range []string{"", "\ufeffстрока\r\nnext\n\t% + & #", `{"request":{"url":"/a"},"response":{"body":"ok"}}`} {
			content = text
			before := calls.Load()
			response, err := client.WriteResponseFile(context.Background(), endpoint.URL+prefix, path, content)
			if err != nil || response.Status != 200 || !response.MutationAttempted || string(response.Data) != `{"saved":true,"mappingUpdated":false}` || calls.Load() != before+1 {
				t.Fatalf("PUT response: %+v, %v, calls=%d", response, err, calls.Load())
			}
		}
		client.Close()
		endpoint.Close()
	}
}

func TestWriteResponseFileResponseContracts(t *testing.T) {
	for _, tt := range []struct {
		status     int
		body, code string
		keep       bool
	}{
		{200, `{"saved":true,"mappingUpdated":false}`, "", true},
		{200, `{"saved":true,"mappingUpdated":true,"future":9007199254740993}`, "", true},
		{200, `{}`, "", true},
		{400, `{"error":{"code":"INVALID_PATH","message":"bad"}}`, "", true},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", true},
		{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, "", true},
		{413, `{"error":{"code":"FILE_TOO_LARGE","message":"large"}}`, "", true},
		{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"binary"}}`, "", true},
		{500, `{"error":{"code":"IO_ERROR","message":"failed"},"saved":true,"future":9007199254740993}`, "", true},
		{409, `{"error":{"code":"ALREADY_EXISTS","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{422, `{"error":{"code":"INVALID_MAPPING","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{202, `{"saved":true}`, "UNEXPECTED_HTTP_STATUS", true},
		{204, "", "UNEXPECTED_HTTP_STATUS", false},
		{200, "{", "INVALID_HTTP_RESPONSE", false},
		{200, "[]", "INVALID_HTTP_RESPONSE", false},
		{200, "null", "INVALID_HTTP_RESPONSE", false},
		{200, "{\"saved\":true,\"x\":\"\xff\"}", "INVALID_HTTP_RESPONSE", false},
		{500, `{"error":{"code":"IO_ERROR"}}`, "INVALID_HTTP_RESPONSE", true},
		{400, "{", "INVALID_HTTP_RESPONSE", false},
	} {
		t.Run(fmt.Sprint(tt.status, tt.code, tt.body), func(t *testing.T) {
			var calls atomic.Int64
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "PUT" {
					t.Errorf("hidden operation: %s", r.Method)
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, " \n"+tt.body+"\n ")
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := client.WriteResponseFile(context.Background(), endpoint.URL, "file", "text")
			if response.Status != tt.status || !response.MutationAttempted || calls.Load() != 1 ||
				tt.code == "" && err != nil || tt.code != "" && (err == nil || err.Code != tt.code) {
				t.Fatalf("response: %+v, %v, calls=%d", response, err, calls.Load())
			}
			if tt.keep && string(response.Data) != tt.body || !tt.keep && response.Data != nil {
				t.Fatalf("original body changed: %s", response.Data)
			}
		})
	}
}

func TestWriteResponseFileLocalRefusals(t *testing.T) {
	client := NewClient()
	defer client.Close()
	response, err := client.WriteResponseFile(context.Background(), "http://bad%ZZ", "file", "text")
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
		response, err := client.WriteResponseFile(ctx, endpoint.URL, "file", "text")
		cancel()
		if err == nil || err.Code != code || response.MutationAttempted || response.Status != 0 || calls.Load() != 0 {
			t.Fatalf("pre-dispatch cancellation: %+v, %v, calls=%d", response, err, calls.Load())
		}
	}
}

func TestWriteResponseFileTransportUncertainty(t *testing.T) {
	for _, mode := range []string{"timeout before headers", "body timeout", "context deadline", "cancellation", "disconnect", "truncated body", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64
			accepted := make(chan struct{}, 1)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "PUT" {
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
					fmt.Fprint(w, `{"saved":`)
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
			response, err := client.WriteResponseFile(ctx, endpoint.URL, "file", "written")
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
					t.Fatal("PUT was not received")
				}
			}
		})
	}
}

func TestWriteResponseFileBodyLimit(t *testing.T) {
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
		response, err := client.WriteResponseFile(context.Background(), endpoint.URL, "file", "text")
		if err == nil || err.Code != "RESPONSE_TOO_LARGE" || !response.MutationAttempted || response.Status != 200 || response.Data != nil || calls.Load() != 1 {
			t.Fatalf("oversized write response: %+v, %v, calls=%d", response, err, calls.Load())
		}
		client.Close()
		endpoint.Close()
	}
}
