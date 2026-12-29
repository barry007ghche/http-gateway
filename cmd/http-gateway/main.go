package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/config"
	"github.com/gouqi/gouqi-server/internal/discovery"
	"github.com/gouqi/gouqi-server/internal/gateway"
	etcd "go.etcd.io/etcd/client/v3"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func env(k, v string) string {
	if s := os.Getenv(k); s != "" {
		return s
	}
	return v
}
func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("gateway stopped", "error", err)
		os.Exit(1)
	}
}
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c, e := etcd.New(etcd.Config{Endpoints: strings.Split(env("ETCD_ENDPOINTS", "127.0.0.1:2379"), ","), DialTimeout: 2 * time.Second})
	if e != nil {
		return e
	}
	defer c.Close()
	d := new(discovery.Directory)
	go d.Run(ctx, c)
	g := &gateway.Gateway{Clients: gateway.NewClients(d)}
	if err := g.Policy.Watch(ctx, os.Getenv("POLICY_FILE")); err != nil {
		return err
	}
	var opts []config.Option
	if os.Getenv("LOCAL_HTTP") != "1" {
		cert, e := tls.LoadX509KeyPair(os.Getenv("TLS_CERT"), os.Getenv("TLS_KEY"))
		if e != nil {
			return e
		}
		opts = append(opts, server.WithTLS(&tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}))
	}
	h, e := g.Server(env("LISTEN", "127.0.0.1:8080"), opts...)
	if e != nil {
		return e
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := d.Pick("account"); err != nil || g.Draining.Load() {
			w.WriteHeader(503)
		}
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "gateway_requests_total %d\ngateway_failures_total %d\n", g.Requests.Load(), g.Failures.Load())
	})
	admin := &http.Server{Addr: env("ADMIN", "127.0.0.1:9090"), Handler: mux, ReadHeaderTimeout: 3 * time.Second}
	defer admin.Close()
	exits := make(chan error, 2)
	go func() { exits <- admin.ListenAndServe() }()
	go func() { exits <- h.Run() }()
	slog.Info("gateway starting", "spec", gateway.SpecSHA)
	select {
	case err := <-exits:
		return err
	case <-ctx.Done():
	}
	g.Draining.Store(true)
	slog.Info("draining")
	drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return h.Shutdown(drain)
}
