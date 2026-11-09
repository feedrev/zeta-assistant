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

const journalPage = `{"requests":[{"id":"22222222-2222-4222-8222-222222222222","timestamp":"2026-10-25T10:00:00Z","scenario":"deleted","noScenario":false,"matched":false},{"id":"33333333-3333-4333-8333-333333333333","timestamp":"2026-10-25T10:00:01Z","noScenario":true,"method":"GET","url":"/old?token=%5BREDACTED%5D","status":404,"matched":false}],"hasMore":true,"total":3,"limit":50,"offset":0,"scenarios":["deleted","other"]}`

func TestListJournalRequests(t *testing.T) {
	for _, prefix := range []string{"/__admin/zeta/api", "/__zeta/api/"} {
		var expected url.Values
		var calls atomic.Int64
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "GET" || r.URL.Path != strings.TrimSuffix(prefix, "/")+"/requests" {
				t.Errorf("hidden page/detail/mutation: %s %s", r.Method, r.URL)
			}
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || q.Encode() != expected.Encode() {
				t.Errorf("query changed: %s expected=%v err=%v", r.URL.RawQuery, expected, err)
			}
			for key, values := range q {
				if len(values) != 1 {
					t.Errorf("repeated query %s: %v", key, values)
				}
			}
			if expected.Get("scenario") != "" && strings.Contains(expected.Get("scenario"), "%2F") && !strings.Contains(r.URL.RawQuery, "%252F") {
				t.Errorf("literal percent decoded: %s", r.URL.RawQuery)
			}
			if r.Header.Get("Accept") != "application/json" || len(r.Header.Values("X-Zeta-Request")) != 0 || len(r.Header.Values("Content-Type")) != 0 {
				t.Errorf("read headers: %v", r.Header)
			}
			for name := range r.Header {
				if strings.EqualFold(name, "Origin") || strings.HasPrefix(strings.ToLower(name), "sec-fetch-") {
					t.Errorf("browser header: %s", name)
				}
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) != 0 || r.ContentLength != 0 {
				t.Errorf("body: %q %v", body, err)
			}
			fmt.Fprint(w, journalPage)
		}))
		client := NewClient()
		for _, tt := range []struct {
			options JournalListOptions
			query   url.Values
		}{
			{JournalListOptions{}, url.Values{}},
			{JournalListOptions{Scenario: new("историческая группа/старый %2F + & #")}, url.Values{"scenario": {"историческая группа/старый %2F + & #"}}},
			{JournalListOptions{Scenario: new(" old/ name ")}, url.Values{"scenario": {" old/ name "}}},
			{JournalListOptions{NoScenario: true}, url.Values{"noScenario": {"true"}}},
			{JournalListOptions{Unmatched: new(true)}, url.Values{"unmatched": {"true"}}},
			{JournalListOptions{Unmatched: new(false)}, url.Values{"unmatched": {"false"}}},
			{JournalListOptions{Limit: new(1), Offset: new(0)}, url.Values{"limit": {"1"}, "offset": {"0"}}},
			{JournalListOptions{NoScenario: true, Unmatched: new(false), Limit: new(100), Offset: new(1000000)}, url.Values{"noScenario": {"true"}, "unmatched": {"false"}, "limit": {"100"}, "offset": {"1000000"}}},
			{JournalListOptions{Scenario: new("deleted"), Unmatched: new(true), Limit: new(50), Offset: new(2)}, url.Values{"scenario": {"deleted"}, "unmatched": {"true"}, "limit": {"50"}, "offset": {"2"}}},
		} {
			expected = tt.query
			before := calls.Load()
			response, err := client.ListJournal(context.Background(), endpoint.URL+prefix, tt.options)
			if err != nil || response.Status != 200 || string(response.Data) != journalPage || response.MutationAttempted || calls.Load() != before+1 {
				t.Fatalf("page followed/transformed: %+v %v", response, err)
			}
		}
		client.Close()
		endpoint.Close()
	}
}

func TestListJournalResponses(t *testing.T) {
	for _, tt := range []struct {
		status     int
		body, code string
		keep       bool
	}{
		{200, journalPage, "", true},
		{200, `{"requests":[],"hasMore":false,"total":1,"limit":100,"offset":1000000,"scenarios":["historical"]}`, "", true},
		{200, `{"future":9007199254740993,"nested":{"n":1e1000}}`, "", true},
		{400, `{"error":{"code":"INVALID_REQUEST","message":"bad"}}`, "", true},
		{403, `{"error":{"code":"REQUEST_ORIGIN_DENIED","message":"Request origin is not permitted"}}`, "", true},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"Unable to process the workspace request"}}`, "", true},
		{500, `{"error":{"code":"INTERNAL_ERROR","message":"bad"},"future":9007199254740993}`, "", true},
		{201, `{}`, "UNEXPECTED_HTTP_STATUS", true},
		{204, "", "UNEXPECTED_HTTP_STATUS", false},
		{404, `{"error":{"code":"NOT_FOUND","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
		{413, `{"error":{"code":"FILE_TOO_LARGE","message":"unexpected"}}`, "UNEXPECTED_HTTP_STATUS", true},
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
				if r.Method != "GET" || r.URL.Path != "/requests" {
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
			response, err := client.ListJournal(context.Background(), endpoint.URL, JournalListOptions{})
			if response.Status != tt.status || response.MutationAttempted || calls.Load() != 1 || tt.code == "" && err != nil || tt.code != "" && (err == nil || err.Code != tt.code) {
				t.Fatalf("list response: %+v %v", response, err)
			}
			if tt.keep && string(response.Data) != tt.body || !tt.keep && response.Data != nil {
				t.Fatalf("raw data changed: %s", response.Data)
			}
		})
	}
}

func TestListJournalLocalRefusals(t *testing.T) {
	client := NewClient()
	defer client.Close()
	response, err := client.ListJournal(context.Background(), "http://bad%ZZ", JournalListOptions{})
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
		response, err := client.ListJournal(ctx, endpoint.URL, JournalListOptions{})
		cancel()
		if err == nil || err.Code != code || response.MutationAttempted || response.Status != 0 || calls.Load() != 0 {
			t.Fatalf("pre-dispatch cancellation: %+v, %v, calls=%d", response, err, calls.Load())
		}
	}
}

func TestListJournalTransportUncertainty(t *testing.T) {
	for _, mode := range []string{"timeout before headers", "body timeout", "context deadline", "cancellation", "disconnect", "truncated body", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64
			accepted := make(chan struct{}, 1)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" {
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
			response, err := client.ListJournal(ctx, endpoint.URL, JournalListOptions{})
			if err == nil || err.Code != code || response.MutationAttempted || calls.Load() != 1 {
				t.Fatalf("failed journal read lost/retried: %+v, %v, calls=%d", response, err, calls.Load())
			}
			if (mode == "body timeout" || mode == "context deadline" || mode == "truncated body") && response.Status != 500 {
				t.Fatalf("known response status lost: %+v", response)
			}
			if mode != "cancellation" {
				select {
				case <-accepted:
				default:
					t.Fatal("GET was not received")
				}
			}
		})
	}
}

func TestListJournalBodyLimit(t *testing.T) {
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
		response, err := client.ListJournal(context.Background(), endpoint.URL, JournalListOptions{})
		if err == nil || err.Code != "RESPONSE_TOO_LARGE" || response.MutationAttempted || response.Status != 500 || response.Data != nil || calls.Load() != 1 {
			t.Fatalf("oversized journal list response: %+v, %v, calls=%d", response, err, calls.Load())
		}
		client.Close()
		endpoint.Close()
	}
}
