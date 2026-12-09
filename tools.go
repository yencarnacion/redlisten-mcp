package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const defaultSubreddit = "LocalLLaMA"

var validSubreddit = regexp.MustCompile(`^[A-Za-z0-9_]{1,21}$`)

func subreddit(name, fallback string) (string, error) {
	name = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(name), "/"), "r/")
	if name == "" {
		name = fallback
	}
	if !validSubreddit.MatchString(name) {
		return "", errors.New("expected a subreddit name such as LocalLLaMA")
	}
	return strings.ToLower(name), nil
}

type Page struct {
	Limit *int   `json:"limit,omitempty" jsonschema:"Items per page (1–100; Redlisten applies your plan limit)."`
	After string `json:"after,omitempty" jsonschema:"The data.after value from a preceding listing."`
}

func (p Page) query() (url.Values, error) {
	q := url.Values{}
	if p.Limit != nil {
		if *p.Limit < 1 || *p.Limit > 100 {
			return nil, errors.New("limit must be 1–100")
		}
		q.Set("limit", strconv.Itoa(*p.Limit))
	}
	if p.After != "" {
		q.Set("after", p.After)
	}
	return q, nil
}

type listingArgs struct {
	Page
	Subreddit string `json:"subreddit,omitempty" jsonschema:"Subreddit name, optionally prefixed with r/."`
}

type searchArgs struct {
	listingArgs
	Q    string `json:"q" jsonschema:"Search words, quoted phrases, or AND/OR/NOT expression."`
	Type string `json:"type,omitempty" jsonschema:"Optional result type: link (post) or comment."`
	T    string `json:"t,omitempty" jsonschema:"Optional time window: hour, day, week or month."`
}

type trendsArgs struct {
	Q        string `json:"q" jsonschema:"Word, quoted phrase or search expression to count."`
	Interval string `json:"interval,omitempty" jsonschema:"Bucket size: hour (default) or day."`
	Days     *int   `json:"days,omitempty" jsonschema:"Positive number of days, default 7. Your plan limits the lookback."`
}

type endpoint struct {
	path  string
	query url.Values
}

func listing(kind, fallback string) func(listingArgs) (endpoint, error) {
	return func(args listingArgs) (endpoint, error) {
		sub, err := subreddit(args.Subreddit, fallback)
		if err != nil {
			return endpoint{}, err
		}
		q, err := args.Page.query()
		return endpoint{"/r/" + sub + "/" + kind, q}, err
	}
}

func search(args searchArgs) (endpoint, error) {
	q, err := args.Page.query()
	if err != nil {
		return endpoint{}, err
	}
	if strings.TrimSpace(args.Q) == "" {
		return endpoint{}, errors.New("q is required")
	}
	q.Set("q", args.Q)
	switch args.Type {
	case "":
	case "link", "comment":
		q.Set("type", args.Type)
	default:
		return endpoint{}, errors.New("type must be link or comment")
	}
	switch args.T {
	case "":
	case "hour", "day", "week", "month":
		q.Set("t", args.T)
	default:
		return endpoint{}, errors.New("t must be hour, day, week or month")
	}
	path := "/search"
	if args.Subreddit != "" {
		sub, err := subreddit(args.Subreddit, "")
		if err != nil {
			return endpoint{}, err
		}
		path = "/r/" + sub + path
	}
	return endpoint{path, q}, nil
}

func trends(args trendsArgs) (endpoint, error) {
	if strings.TrimSpace(args.Q) == "" {
		return endpoint{}, errors.New("q is required")
	}
	q := url.Values{"q": {args.Q}}
	if args.Interval != "" {
		if args.Interval != "hour" && args.Interval != "day" {
			return endpoint{}, errors.New("interval must be hour or day")
		}
		q.Set("interval", args.Interval)
	}
	if args.Days != nil {
		if *args.Days < 1 {
			return endpoint{}, errors.New("days must be positive")
		}
		q.Set("days", strconv.Itoa(*args.Days))
	}
	return endpoint{"/v1/trends", q}, nil
}

func addTool[T any](srv *mcp.Server, api *apiClient, name, description string, build func(T) (endpoint, error)) {
	tool := &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
	mcp.AddTool(srv, tool, func(ctx context.Context, _ *mcp.CallToolRequest, args T) (*mcp.CallToolResult, any, error) {
		ep, err := build(args)
		if err != nil {
			return nil, nil, err
		}
		body, err := api.get(ctx, ep.path, ep.query, "application/json")
		if err != nil {
			return nil, nil, err
		}
		if !json.Valid(body) {
			return nil, nil, fmt.Errorf("Redlisten returned invalid JSON for %s", ep.path)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	})
}

func mcpHandler(api *apiClient) http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: "redlisten-mcp", Version: "1.0.0"}, nil)
	addTool(srv, api, "latest_posts", "Newest posts across Reddit or in one subreddit. Page with data.after.", listing("new", "all"))
	addTool(srv, api, "latest_comments", "Newest comments across Reddit or in one subreddit. Page with data.after.", listing("comments", "all"))
	addTool(srv, api, "subreddit_feed", "Newest posts in one subreddit. Defaults to r/LocalLLaMA. Page with data.after.", listing("new", defaultSubreddit))
	addTool(srv, api, "search", "Search posts and comments across Reddit or within one subreddit, newest first.", search)
	addTool(srv, api, "trends", "Count matching posts and comments over time. Redlisten Pro or higher.", trends)
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}
