package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"go.yaml.in/yaml/v3"
)

type config struct {
	Host        string        `yaml:"host"`
	Port        int           `yaml:"port"`
	RSSCacheTTL time.Duration `yaml:"rss_cache_ttl"`
	RSSLimit    int           `yaml:"rss_limit"`
}

func loadConfig() (config, error) {
	c := config{Host: "0.0.0.0", Port: 8089, RSSCacheTTL: time.Hour, RSSLimit: 50}
	f, err := os.Open("config.yaml")
	if err != nil {
		return c, err
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("config.yaml: %w", err)
	}
	if c.Port < 1 || c.Port > 65535 || c.RSSLimit < 1 || c.RSSLimit > 100 || c.RSSCacheTTL <= 0 {
		return c, errors.New("config.yaml requires port 1–65535, rss_limit 1–100, and a positive rss_cache_ttl")
	}
	return c, nil
}

func apiKey() (string, error) {
	key := os.Getenv("REDLISTEN_API_KEY")
	if key == "" {
		values, err := godotenv.Read(".env")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("cannot read .env; check its permissions and KEY=value syntax")
		}
		key = values["REDLISTEN_API_KEY"]
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", errors.New("set REDLISTEN_API_KEY in .env (see .env.example)")
	}
	return key, nil
}

func run() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	key, err := apiKey()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api := newAPI("https://api.redlisten.com", key)
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           newHandler(ctx, api, cfg),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second,
		WriteTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	log.Printf("Listening on %s  |  MCP /mcp  |  Atom /r/LocalLLaMA/new.rss  |  Ctrl-C to stop", ln.Addr())
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stop()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
