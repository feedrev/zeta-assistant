package api

import (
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

const (
	scenarioTree = `{"entries":[{"name":"группа #?&+%2F","type":"directory","children":[{"name":"демо","type":"directory","children":[{"name":"mappings","type":"directory","children":[{"name":"имя с пробелом.json","type":"file","futureNumber":1e1000}],"isScenario":false}],"isScenario":true},{"name":"пустой","type":"directory","children":[],"isScenario":false}],"isScenario":false},{"name":"CON:reply\\name.","type":"file"},{"name":"","type":"file"}],"future":{"integer":9007199254740993,"null":null}}`
	responseTree = `{"entries":[{"name":"ответы #?&+%2F","type":"directory","children":[{"name":"вложенный","type":"directory","children":[{"name":"тело с пробелом.txt","type":"file"}],"isScenario":false}],"isScenario":false},{"name":"reply.txt","type":"file"}]}`
)

func callTreeHTTP(client *Client, area string, ctx context.Context, baseURL string) (Response, *AdapterError) {
	switch area {
	case "scenarios":
		return client.ScenarioFilesTree(ctx, baseURL)
	case "responses":
		return client.ResponseFilesTree(ctx, baseURL)
	default:
		panic("unknown test operation: " + area)
	}
}

func TestFilesTreeEndpointsAndPreservation(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/", "/прокси каталог/__zeta/api"} {
			t.Run(area+prefix, func(t *testing.T) {
				body := scenarioTree
				if area == "responses" {
					body = responseTree
				}
				var calls atomic.Int64
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					path := strings.TrimSuffix(prefix, "/") + "/files/" + area
					expected := (&url.URL{Path: path}).EscapedPath()
					if r.Method != "GET" || r.URL.Path != path || r.RequestURI != expected || r.URL.RawQuery != "" || r.ContentLength > 0 {
						t.Errorf("unexpected request: %s %s length=%d; want %s", r.Method, r.RequestURI, r.ContentLength, expected)
					}
					if r.Header.Get("Accept") != "application/json" {
						t.Error("missing JSON Accept header")
					}
					for name := range r.Header {
						if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") || strings.EqualFold(name, "X-Zeta-Request") {
							t.Errorf("unexpected header %s", name)
						}
					}
					fmt.Fprint(w, " \n"+body+"\n ")
				}))
				defer endpoint.Close()
				client := NewClient()
				defer client.Close()
				response, err := callTreeHTTP(client, area, context.Background(), endpoint.URL+prefix)
				if err != nil || response.Status != 200 || string(response.Data) != body || calls.Load() != 1 {
					t.Fatalf("response changed: %+v, %v; calls=%d", response, err, calls.Load())
				}
			})
		}
	}
}

func TestFilesTreeEmptyAndAPIErrors(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		for _, status := range []int{200, 400, 403, 404, 500} {
			t.Run(fmt.Sprint(area, status), func(t *testing.T) {
				body := `{"entries":[]}`
				if status != 200 {
					body = `{"error":{"code":"ACCESS_DENIED","message":"имя #?&+%2F"},"state":{"activeScenario":null},"saved":false,"number":9007199254740993}`
				}
				endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
					fmt.Fprint(w, body)
				}))
				defer endpoint.Close()
				client := NewClient()
				defer client.Close()
				response, err := callTreeHTTP(client, area, context.Background(), endpoint.URL+"/__admin/zeta/api")
				if err != nil || response.Status != status || string(response.Data) != body {
					t.Fatalf("response = %+v, %v", response, err)
				}
			})
		}
	}
}

func TestFilesTreePassThroughAndInvalidResponses(t *testing.T) {
	for _, tt := range []struct {
		name, area, body string
		status           int
		code             string
	}{
		{"bad JSON", "scenarios", "{", 200, "INVALID_HTTP_RESPONSE"},
		{"array", "responses", "[]", 200, "INVALID_HTTP_RESPONSE"},
		{"missing entries", "scenarios", `{}`, 200, ""},
		{"null entries", "responses", `{"entries":null}`, 200, ""},
		{"null node", "scenarios", `{"entries":[null]}`, 200, ""},
		{"missing name", "responses", `{"entries":[{"type":"file"}]}`, 200, ""},
		{"null name", "scenarios", `{"entries":[{"name":null,"type":"file"}]}`, 200, ""},
		{"bad type", "scenarios", `{"entries":[{"name":"a","type":"scenario"}]}`, 200, ""},
		{"file children", "responses", `{"entries":[{"name":"a","type":"file","children":null}]}`, 200, ""},
		{"file scenario flag", "scenarios", `{"entries":[{"name":"a","type":"file","isScenario":false}]}`, 200, ""},
		{"missing children", "scenarios", `{"entries":[{"name":"a","type":"directory","isScenario":false}]}`, 200, ""},
		{"null children", "responses", `{"entries":[{"name":"a","type":"directory","children":null,"isScenario":false}]}`, 200, ""},
		{"missing scenario flag", "scenarios", `{"entries":[{"name":"a","type":"directory","children":[]}]}`, 200, ""},
		{"response scenario", "responses", `{"entries":[{"name":"a","type":"directory","children":[],"isScenario":true}]}`, 200, ""},
		{"nested response scenario", "responses", `{"entries":[{"name":"a","type":"directory","children":[{"name":"b","type":"directory","children":[],"isScenario":true}],"isScenario":false}]}`, 200, ""},
		{"bad error", "responses", `{"error":{"code":"IO_ERROR"}}`, 500, "INVALID_HTTP_RESPONSE"},
		{"unexpected status", "scenarios", `{"entries":[]}`, 202, "UNEXPECTED_HTTP_STATUS"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int64
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := callTreeHTTP(client, tt.area, context.Background(), endpoint.URL+"/__zeta/api")
			if tt.code == "" && err != nil || tt.code != "" && (err == nil || err.Code != tt.code) {
				t.Fatalf("response = %+v, %v; want %s", response, err, tt.code)
			}
			if response.Status != tt.status || calls.Load() != 1 {
				t.Fatalf("status or request count changed: %d / %d", response.Status, calls.Load())
			}
			if strings.HasPrefix(tt.body, "{") && tt.body != "{" && string(response.Data) != tt.body {
				t.Fatalf("parseable API object was changed: %s", response.Data)
			}
		})
	}
}

func TestFilesTreeTransportRules(t *testing.T) {
	for _, area := range []string{"scenarios", "responses"} {
		t.Run(area, func(t *testing.T) {
			var calls atomic.Int64
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/target")
				w.WriteHeader(http.StatusTemporaryRedirect)
			}))
			defer endpoint.Close()
			client := NewClient()
			defer client.Close()
			response, err := callTreeHTTP(client, area, context.Background(), endpoint.URL+"/__zeta/api")
			if err == nil || err.Code != "UNEXPECTED_HTTP_STATUS" || response.Status != 307 || calls.Load() != 1 {
				t.Fatalf("redirect/retry rule changed: %+v, %v, calls=%d", response, err, calls.Load())
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err = callTreeHTTP(client, area, ctx, endpoint.URL+"/__zeta/api")
			if err == nil || err.Code != "HTTP_CANCELED" || calls.Load() != 1 {
				t.Fatalf("cancellation changed: %v; calls=%d", err, calls.Load())
			}

			stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(200)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer stalled.Close()
			client.httpClient.Timeout = 40 * time.Millisecond
			response, err = callTreeHTTP(client, area, context.Background(), stalled.URL+"/__zeta/api")
			if err == nil || err.Code != "HTTP_TIMEOUT" || response.Status != 200 || response.Data != nil {
				t.Fatalf("body timeout changed: %+v, %v", response, err)
			}

			oversized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", fmt.Sprint(MaxBodyBytes+1))
				fmt.Fprint(w, "x")
			}))
			defer oversized.Close()
			response, err = callTreeHTTP(client, area, context.Background(), oversized.URL+"/__zeta/api")
			if err == nil || err.Code != "RESPONSE_TOO_LARGE" || response.Status != 200 || response.Data != nil {
				t.Fatalf("body size limit changed: %+v, %v", response, err)
			}
		})
	}
}
