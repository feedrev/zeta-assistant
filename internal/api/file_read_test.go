package api

import (
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadFileEncodesOneUnchangedPath(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
			paths := []string{"demo/mappings/a.json", "имя с пробелами/ответ.txt", "a%2Fb/%/+&?#.txt", "a//./b/", ".", "...", " ", "a/..x"}
			var calls atomic.Int64
			var wantPath string
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				wantEndpoint := strings.TrimSuffix(prefix, "/") + "/files/" + area + "/content"
				if r.Method != "GET" || r.URL.Path != wantEndpoint || r.ContentLength > 0 {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				values, err := url.ParseQuery(r.URL.RawQuery)
				if err != nil || len(values) != 1 || len(values["path"]) != 1 || values.Get("path") != wantPath {
					t.Errorf("path was changed or duplicated: %q / %v / %v", wantPath, values, err)
				}
				if strings.Contains(wantPath, "%2F") && !strings.Contains(r.URL.RawQuery, "%252F") {
					t.Errorf("literal %%2F was decoded: %s", r.URL.RawQuery)
				}
				for name := range r.Header {
					if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") || strings.EqualFold(name, "X-Zeta-Request") {
						t.Errorf("unexpected header: %s", name)
					}
				}
				fmt.Fprint(w, `{"content":""}`)
			}))
			client := NewClient()
			for _, path := range paths {
				wantPath = path
				before := calls.Load()
				response, err := client.ReadFile(context.Background(), endpoint.URL+prefix, area, path)
				if err != nil || response.Status != 200 || string(response.Data) != `{"content":""}` || calls.Load() != before+1 {
					t.Fatalf("read %q: %+v, %v, calls=%d", path, response, err, calls.Load())
				}
			}
			for _, area := range []string{"", "SCENARIOS", "../scenarios", "responses/content?x=y"} {
				before := calls.Load()
				response, err := client.ReadFile(context.Background(), endpoint.URL+prefix, area, "file")
				if err == nil || err.Code != "INVALID_ARGUMENT" || response.Status != 0 || calls.Load() != before {
					t.Fatalf("invalid area dispatched: %+v, %v", response, err)
				}
			}
			client.Close()
			endpoint.Close()
		}
	}
}

func TestReadFileResponses(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, tt := range []struct {
			status     int
			body, code string
			keep       bool
		}{
			{200, `{"content":""}`, "", true},
			{200, `{"content":"\ufeffline\r\nnext\n\t{\"mapping\":true}","future":{"n":9007199254740993,"big":1e1000}}`, "", true},
			{200, `{"content":null}`, "", true},
			{200, `{"future":false}`, "", true},
			{400, `{"error":{"code":"INVALID_PATH","message":"bad"}}`, "", true},
			{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", true},
			{404, `{"error":{"code":"NOT_FOUND","message":"missing"}}`, "", true},
			{413, `{"error":{"code":"FILE_TOO_LARGE","message":"large"},"future":9007199254740993}`, "", true},
			{415, `{"error":{"code":"UNSUPPORTED_TEXT","message":"binary"}}`, "", true},
			{500, `{"error":{"code":"IO_ERROR","message":"failed"},"state":{"activeScenario":null},"saved":false}`, "", true},
			{413, `{"error":{"code":"FILE_TOO_LARGE"}}`, "INVALID_HTTP_RESPONSE", true},
			{415, "{", "INVALID_HTTP_RESPONSE", false},
			{200, "{", "INVALID_HTTP_RESPONSE", false},
			{200, "[]", "INVALID_HTTP_RESPONSE", false},
			{200, "null", "INVALID_HTTP_RESPONSE", false},
			{200, "{\"content\":\"\xff\"}", "INVALID_HTTP_RESPONSE", false},
			{202, `{"content":"pending"}`, "UNEXPECTED_HTTP_STATUS", true},
			{204, "", "UNEXPECTED_HTTP_STATUS", false},
		} {
			t.Run(fmt.Sprint(area, tt.status, tt.code, tt.body), func(t *testing.T) {
				var calls atomic.Int64
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.WriteHeader(tt.status)
					fmt.Fprint(w, " \n"+tt.body+"\n ")
				}))
				defer endpoint.Close()
				client := NewClient()
				defer client.Close()
				response, err := client.ReadFile(context.Background(), endpoint.URL+"/__zeta/api", area, "a")
				if (tt.code == "" && err != nil) || (tt.code != "" && (err == nil || err.Code != tt.code)) || response.Status != tt.status || calls.Load() != 1 {
					t.Fatalf("response: %+v, %v, calls=%d", response, err, calls.Load())
				}
				if tt.keep && string(response.Data) != tt.body || !tt.keep && response.Data != nil {
					t.Fatalf("JSON body changed: %s", response.Data)
				}
			})
		}
	}
}

func TestFileOnlyErrorStatusesDoNotChangeExistingReads(t *testing.T) {
	client := NewClient()
	defer client.Close()
	for _, status := range []int{413, 415} {
		body := `{"error":{"code":"FILE_TOO_LARGE","message":"error"}}`
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}))
		for _, read := range []func(context.Context, string) (Response, *AdapterError){
			client.ListScenarios, client.ScenarioFilesTree, client.ResponseFilesTree,
		} {
			response, err := read(context.Background(), endpoint.URL)
			if err == nil || err.Code != "UNEXPECTED_HTTP_STATUS" || response.Status != status || string(response.Data) != body {
				t.Fatalf("existing operation changed: %+v, %v", response, err)
			}
		}
		endpoint.Close()
	}
}

func TestReadFileTransportRules(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		t.Run(area, func(t *testing.T) {
			var calls atomic.Int64
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/followed")
				w.WriteHeader(307)
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := client.ReadFile(context.Background(), endpoint.URL, area, "file")
			if err == nil || err.Code != "UNEXPECTED_HTTP_STATUS" || response.Status != 307 || calls.Load() != 1 {
				t.Fatalf("redirect followed: %+v, %v, calls=%d", response, err, calls.Load())
			}
			broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
			}))
			defer broken.Close()
			before := calls.Load()
			_, err = client.ReadFile(context.Background(), broken.URL, area, "file")
			if err == nil || err.Code != "HTTP_TRANSPORT_ERROR" || calls.Load() != before+1 {
				t.Fatalf("failed read retried: %v, calls=%d", err, calls.Load())
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			before = calls.Load()
			_, err = client.ReadFile(ctx, endpoint.URL, area, "file")
			if err == nil || err.Code != "HTTP_CANCELED" || calls.Load() != before {
				t.Fatalf("canceled read dispatched: %v", err)
			}
			stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(200)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer stalled.Close()
			for _, useContext := range []bool{false, true} {
				timeout := time.Second
				client.httpClient.Timeout = 40 * time.Millisecond
				if useContext {
					timeout = 40 * time.Millisecond
					client.httpClient.Timeout = time.Second
				}
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				response, err = client.ReadFile(ctx, stalled.URL, area, "file")
				cancel()
				if err == nil || err.Code != "HTTP_TIMEOUT" || response.Status != 200 || response.Data != nil {
					t.Fatalf("body timeout lost: %+v, %v", response, err)
				}
			}
		})
	}
}

func TestReadFileBodySize(t *testing.T) {
	prefix, suffix := `{"content":"`, `"}`
	exact := prefix + strings.Repeat("x", MaxBodyBytes-len(prefix)-len(suffix)) + suffix
	for _, tt := range []struct {
		name                          string
		overflow, chunked, compressed bool
	}{
		{"exact", false, false, false},
		{"declared overflow", true, false, false},
		{"streamed overflow", true, true, false},
		{"gzip overflow", true, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := exact
			if tt.overflow {
				body += " "
			}
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.compressed {
					w.Header().Set("Content-Encoding", "gzip")
				} else if !tt.chunked {
					w.Header().Set("Content-Length", fmt.Sprint(len(body)))
				}
				if tt.chunked {
					w.(http.Flusher).Flush()
				}
				if tt.compressed {
					writer := gzip.NewWriter(w)
					_, _ = writer.Write([]byte(body))
					_ = writer.Close()
				} else {
					fmt.Fprint(w, body)
				}
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := client.ReadFile(context.Background(), endpoint.URL, "responses", "file")
			if response.Status != 200 {
				t.Fatalf("lost status: %d", response.Status)
			}
			if tt.overflow {
				if err == nil || err.Code != "RESPONSE_TOO_LARGE" || response.Data != nil {
					t.Fatalf("overflow: %+v, %v", response, err)
				}
			} else if err != nil || string(response.Data) != exact {
				t.Fatalf("exact limit changed: %v", err)
			}
		})
	}
}
