package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testKey = "example-test-token"

func testServer(t *testing.T, upstream http.HandlerFunc) string {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey || r.URL.Query().Has("key") {
			t.Error("expected server-side bearer authentication only")
		}
		upstream(w, r)
	}))
	t.Cleanup(api.Close)
	local := httptest.NewServer(newHandler(t.Context(), newAPI(api.URL, testKey), config{RSSLimit: 50, RSSCacheTTL: time.Hour}))
	t.Cleanup(local.Close)
	return local.URL
}

func TestMCPClient(t *testing.T) {
	var calls atomic.Int32
	base := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("q") == "unavailable" {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"message":"Pro plan required"}}`)
			return
		}
		json.NewEncoder(w).Encode(r.URL.RequestURI())
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: base + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"latest_comments", "latest_posts", "search", "subreddit_feed", "trends"}) {
		t.Fatal(names)
	}
	for _, tc := range []struct {
		name     string
		args     map[string]any
		endpoint string
	}{
		{"latest_posts", nil, "/r/all/new"},
		{"latest_comments", map[string]any{"limit": 5, "after": "t1_abc"}, "/r/all/comments?after=t1_abc&limit=5"},
		{"subreddit_feed", nil, "/r/localllama/new"},
		{"subreddit_feed", map[string]any{"subreddit": "r/golang"}, "/r/golang/new"},
		{"search", map[string]any{"q": "Qwen AND llama.cpp", "subreddit": "LocalLLaMA", "type": "comment", "t": "week", "limit": 5}, "/r/localllama/search?limit=5&q=Qwen+AND+llama.cpp&t=week&type=comment"},
		{"search", map[string]any{"q": "c++"}, "/search?q=c%2B%2B"},
		{"trends", map[string]any{"q": "llama.cpp", "interval": "day", "days": 2}, "/v1/trends?days=2&interval=day&q=llama.cpp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			content := res.Content[0].(*mcp.TextContent).Text
			var path string
			if res.IsError || json.Unmarshal([]byte(content), &path) != nil || path != tc.endpoint {
				t.Fatalf("got %s; want %s", content, tc.endpoint)
			}
		})
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "trends", Arguments: map[string]any{"q": "unavailable"}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "403") {
		t.Fatalf("plan error: %+v, %v", res, err)
	}
	before := calls.Load()
	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "latest_posts", Arguments: map[string]any{"limit": 101}})
	if err != nil || !res.IsError || calls.Load() != before {
		t.Fatalf("invalid limit reached upstream or was accepted: %v, %v", res, err)
	}
}

const sampleAtom = `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom"><id>/r/LocalLLaMA/new</id><title>LocalLLaMA</title>
<link rel="self" href="https://api.redlisten.com/r/LocalLLaMA/new.rss"/><updated>2026-12-01T10:00:00Z</updated>
<entry><title>A &amp; B</title><id>t3_abc</id><link href="https://www.reddit.com/r/LocalLLaMA/comments/abc"/>
<updated>2026-12-01T10:00:00Z</updated><content type="html">&lt;p&gt;Hello &amp;amp; goodbye&lt;/p&gt;</content></entry></feed>`

func TestReaderSubscription(t *testing.T) {
	var calls atomic.Int32
	base := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/r/localllama/new.rss?limit=50" {
			t.Errorf("unexpected upstream URL %v", r.URL)
		}
		calls.Add(1)
		fmt.Fprint(w, sampleAtom)
	})
	suffixes := []string{"/r/LocalLLaMA/new.rss", "/r/localllama/.rss", "/r/LocalLLaMA.rss", "/r/localllama/new/.rss?limit=50"}
	for _, suffix := range suffixes {
		t.Run(suffix, func(t *testing.T) {
			resp, err := http.Get(base + suffix)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/atom+xml") {
				t.Fatalf("unexpected response %s", resp.Status)
			}
			var feed struct {
				XMLName xml.Name `xml:"http://www.w3.org/2005/Atom feed"`
				Self    struct {
					Href string `xml:"href,attr"`
				} `xml:"link"`
				Entries []struct {
					ID    string `xml:"id"`
					Title string `xml:"title"`
					URL   struct {
						Href string `xml:"href,attr"`
					} `xml:"link"`
					HTML string `xml:"content"`
				} `xml:"entry"`
			}
			if err := xml.NewDecoder(resp.Body).Decode(&feed); err != nil {
				t.Fatal(err)
			}
			if feed.Self.Href != base+suffix || len(feed.Entries) != 1 {
				t.Fatalf("%+v", feed)
			}
			item := feed.Entries[0]
			if item.ID != "t3_abc" || item.Title != "A & B" || item.URL.Href != "https://www.reddit.com/r/LocalLLaMA/comments/abc" || item.HTML != "<p>Hello &amp; goodbye</p>" {
				t.Fatalf("%+v", item)
			}
			req, err := http.NewRequest(http.MethodGet, base+suffix, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("If-None-Match", resp.Header.Get("ETag"))
			again, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			again.Body.Close()
			if again.StatusCode != 304 {
				t.Fatal(again.Status)
			}
		})
	}
	if calls.Load() != 1 {
		t.Fatalf("four subscriptions caused %d upstream calls", calls.Load())
	}
}

func TestFeedErrors(t *testing.T) {
	var calls atomic.Int32
	base := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/r/localllama/comments.rss" {
			t.Error(r.URL.Path)
		}
		if r.URL.Query().Has("after") {
			fmt.Fprint(w, "<html/>")
			return
		}
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
		fmt.Fprint(w, `{"error":{"message":"Quota exceeded"}}`)
	})
	for _, tc := range []struct {
		path  string
		code  int
		retry string
	}{
		{"/r/LocalLLaMA/comments.rss", 429, "30"},
		{"/r/LocalLLaMA/comments.rss?after=t1_abc", 502, ""},
		{"/r/LocalLLaMA/new.rss?limit=0", 400, ""},
		{"/r/LocalLLaMA/new.rss?key=do-not-forward", 400, ""},
	} {
		resp, err := http.Get(base + tc.path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tc.code || resp.Header.Get("Retry-After") != tc.retry || strings.Contains(string(body), testKey) {
			t.Fatalf("%s: %d %s", tc.path, resp.StatusCode, body)
		}
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}

func TestFeedRefresh(t *testing.T) {
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := fmt.Sprintf("t3_%d", calls.Add(1))
		fmt.Fprint(w, strings.ReplaceAll(sampleAtom, "t3_abc", id))
	}))
	defer api.Close()
	f := &feeds{
		api: newAPI(api.URL, testKey), lifetime: t.Context(), cfg: config{RSSCacheTTL: time.Hour},
		cache: make(map[string]feedEntry),
	}
	const path = "/r/localllama/new.rss"
	const count = 8
	poll := func(want string) {
		t.Helper()
		errs := make(chan error, count)
		for range count {
			go func() {
				doc, err := f.load(t.Context(), path, nil)
				if err == nil {
					got := doc.Root().FindElement("entry/id").Text()
					if got != want {
						err = fmt.Errorf("got entry %q, want %q", got, want)
					}
				}
				errs <- err
			}()
		}
		for range count {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
	}
	poll("t3_1")
	// Move the real cached entry just past its TTL without sleeping.
	for key, entry := range f.cache {
		entry.expires = time.Now().Add(-time.Second)
		f.cache[key] = entry
	}
	poll("t3_2")
	if calls.Load() != 2 {
		t.Fatalf("two refreshes generated %d upstream calls", calls.Load())
	}
}
