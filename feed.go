package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/beevik/etree"
	"golang.org/x/sync/singleflight"
)

const atomNS = "http://www.w3.org/2005/Atom"

type feedEntry struct {
	doc     *etree.Document
	expires time.Time
}

type feeds struct {
	api      *apiClient
	lifetime context.Context
	cfg      config
	mu       sync.Mutex
	cache    map[string]feedEntry
	refresh  singleflight.Group
}

func newHandler(ctx context.Context, api *apiClient, cfg config) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.NewCrossOriginProtection().Handler(mcpHandler(api)))
	f := &feeds{api: api, lifetime: ctx, cfg: cfg, cache: make(map[string]feedEntry)}
	for _, route := range []string{"/r/{sub}/new.rss", "/r/{sub}/.rss", "/r/{sub}/new/.rss", "/r/{sub}"} {
		mux.HandleFunc("GET "+route, f.handler("new"))
	}
	mux.HandleFunc("GET /r/{sub}/comments.rss", f.handler("comments"))
	return mux
}

func (f *feeds) handler(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("sub")
		if r.Pattern == "GET /r/{sub}" {
			var ok bool
			name, ok = strings.CutSuffix(name, ".rss")
			if !ok {
				http.NotFound(w, r)
				return
			}
		}
		sub, err := subreddit(name, "")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			http.Error(w, "invalid feed query", http.StatusBadRequest)
			return
		}
		for k, v := range q {
			if (k != "limit" && k != "after") || len(v) != 1 {
				http.Error(w, "supported feed parameters: limit, after", http.StatusBadRequest)
				return
			}
		}
		limit := f.cfg.RSSLimit
		if q.Has("limit") {
			limit, err = strconv.Atoi(q.Get("limit"))
			if err != nil || limit < 1 || limit > 100 {
				http.Error(w, "limit must be 1–100", http.StatusBadRequest)
				return
			}
		}
		q.Set("limit", strconv.Itoa(limit))
		path := "/r/" + sub + "/" + kind + ".rss"
		doc, err := f.load(r.Context(), path, q)
		if err != nil {
			status := http.StatusBadGateway
			var upstream *apiError
			if errors.As(err, &upstream) && upstream.status >= 400 && upstream.status < 500 {
				status = upstream.status
				if upstream.retryAfter != "" {
					w.Header().Set("Retry-After", upstream.retryAfter)
				}
			}
			http.Error(w, err.Error(), status)
			return
		}
		// Each reader should follow its own subscription URL on subsequent polls.
		// Keep the cached upstream document immutable, including all entry IDs.
		self := url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawQuery: r.URL.RawQuery}
		if r.TLS != nil {
			self.Scheme = "https"
		}
		body, err := renderFeed(doc, self.String())
		if err != nil {
			http.Error(w, "unable to encode feed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(body)))
		http.ServeContent(w, r, "feed.atom", time.Time{}, bytes.NewReader(body))
	}
}

func renderFeed(source *etree.Document, self string) ([]byte, error) {
	doc := source.Copy()
	root := doc.Root()
	found := false
	for _, link := range root.ChildElements() {
		if link.Tag == "link" && link.NamespaceURI() == atomNS && link.SelectAttrValue("rel", "") == "self" {
			link.CreateAttr("href", self)
			found = true
		}
	}
	if !found {
		link := root.CreateElement("link")
		link.Space = root.Space
		link.CreateAttr("rel", "self")
		link.CreateAttr("href", self)
	}
	return doc.WriteToBytes()
}

func (f *feeds) load(ctx context.Context, path string, q url.Values) (*etree.Document, error) {
	key := path + "?" + q.Encode()
	// Coalesce overlapping polls, including requests through aliases. A reader
	// disconnecting cannot cancel another reader's refresh.
	result := f.refresh.DoChan(key, func() (any, error) {
		f.mu.Lock()
		entry := f.cache[key]
		f.mu.Unlock()
		if time.Now().Before(entry.expires) {
			return entry.doc, nil
		}
		body, err := f.api.get(f.lifetime, path, q, "application/atom+xml")
		if err != nil {
			return nil, err
		}
		doc := etree.NewDocument()
		doc.ReadSettings.ValidateInput = true
		if err := doc.ReadFromBytes(body); err != nil || doc.Root() == nil || doc.Root().Tag != "feed" || doc.Root().NamespaceURI() != atomNS {
			return nil, errors.New("Redlisten returned an invalid Atom feed")
		}
		f.store(key, doc)
		return doc, nil
	})
	select {
	case res := <-result:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*etree.Document), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *feeds) store(key string, doc *etree.Document) {
	f.mu.Lock()
	defer f.mu.Unlock()
	const capacity = 16
	now := time.Now()
	var oldest string
	for k, entry := range f.cache {
		if !now.Before(entry.expires) {
			delete(f.cache, k)
			continue
		}
		if oldest == "" || entry.expires.Before(f.cache[oldest].expires) {
			oldest = k
		}
	}
	if len(f.cache) >= capacity {
		delete(f.cache, oldest)
	}
	f.cache[key] = feedEntry{doc: doc, expires: now.Add(f.cfg.RSSCacheTTL)}
}
