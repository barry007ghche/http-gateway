// Package gateway binds reviewed operations to HTTP and Kitex. It owns no sessions.
package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/config"
	pb "github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Independent review boundary: changing OpenAPI alone cannot expose a route.
var modes = map[string]string{
	"requestCode": "PUBLIC", "register": "PUBLIC", "login": "PUBLIC",
	"refreshSession": "REFRESH",
	"logout":         "SESSION", "getMe": "SESSION", "searchSongs": "SESSION",
	"getRoom": "SESSION", "joinRoom": "SESSION", "enqueueSong": "SESSION",
	"issueMediaTicket": "SESSION",
}

type Gateway struct {
	Clients
	Policy             Policy
	limits             limits
	authSlots          chan struct{}
	Requests, Failures atomic.Uint64
	Draining           atomic.Bool
}

func validate(rs []route) error {
	seen := map[string]bool{}
	for _, r := range rs {
		key := r.method + " " + r.path
		if seen[key] || seen[r.id] || r.mode == "" || modes[r.id] != r.mode {
			return fmt.Errorf("invalid binding %s", r.id)
		}
		seen[key] = true
		seen[r.id] = true
	}
	if len(rs) != len(modes) {
		return errors.New("incomplete route set")
	}
	return nil
}

func (g *Gateway) Server(addr string, extra ...config.Option) (*server.Hertz, error) {
	if err := validate(routes); err != nil {
		return nil, err
	}
	g.authSlots = make(chan struct{}, 256)
	opts := []config.Option{
		server.WithHostPorts(addr),
		server.WithRedirectTrailingSlash(false), server.WithRedirectFixedPath(false),
		server.WithHandleMethodNotAllowed(true), server.WithDisablePreParseMultipartForm(true),
		server.WithMaxHeaderBytes(16384), server.WithMaxRequestBodySize(65536),
		server.WithReadTimeout(5 * time.Second), server.WithWriteTimeout(12 * time.Second),
		server.WithIdleTimeout(60 * time.Second), server.WithExitWaitTime(10 * time.Second),
	}
	h := server.New(append(opts, extra...)...)
	for _, r := range routes {
		h.Handle(r.method, r.path, g.handle(r))
	}
	h.NoRoute(g.reject(404, "ROUTE_NOT_FOUND"))
	h.NoMethod(g.reject(405, "METHOD_NOT_ALLOWED"))
	return h, nil
}

type result map[string]any
type failure struct {
	status int
	code   string
}

func fail(status int, code string) *failure { return &failure{status, code} }

var invalid = fail(400, "INVALID_ARGUMENT")
var unavailable = fail(503, "SERVICE_UNAVAILABLE")
var limited = fail(429, "RATE_LIMITED")

func requestID() string { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func reply(c *app.RequestContext, id string, data result, f *failure) {
	c.Header("X-Request-Id", id)
	c.Header("Cache-Control", "no-store")
	if f == nil {
		c.JSON(200, result{"requestId": id, "data": data})
		return
	}
	if f.status == 401 {
		c.Header("WWW-Authenticate", "Bearer")
	}
	if f.status == 429 {
		c.Header("Retry-After", "1")
	}
	// A timeout can occur after a credential has been consumed. Never signal
	// blind retries for login, refresh, registration or SMS delivery.
	replayable := string(c.Method()) == "GET" || c.GetBool("keyedWrite")
	retry := replayable && (f.status == 429 || f.status == 503 || f.status == 504)
	c.JSON(f.status, result{"requestId": id, "code": f.code, "message": http.StatusText(f.status), "retryable": retry})
}
func (g *Gateway) reject(status int, code string) app.HandlerFunc {
	return func(_ context.Context, c *app.RequestContext) { reply(c, requestID(), nil, fail(status, code)) }
}
func (g *Gateway) handle(r route) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		id := requestID()
		c.Set("keyedWrite", r.keyed)
		start := time.Now()
		defer func() {
			if recover() != nil {
				reply(c, id, nil, fail(500, "INTERNAL_ERROR"))
				slog.Error("handler panic", "requestId", id)
			}
			status := c.Response.StatusCode()
			g.Requests.Add(1)
			if status >= 400 {
				g.Failures.Add(1)
			}
			// Never log headers, raw paths, request bodies or backend payloads.
			slog.Info("http", "requestId", id, "op", r.id, "mode", r.mode, "status", status, "elapsed_us", time.Since(start).Microseconds())
		}()
		data, f := g.serve(ctx, c, r, id)
		reply(c, id, data, f)
	}
}

func (g *Gateway) serve(parent context.Context, c *app.RequestContext, r route, id string) (result, *failure) {
	cfg := g.Policy.get(r)
	if cfg.Disabled || g.Draining.Load() {
		return nil, unavailable
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.TimeoutMS-100)*time.Millisecond)
	defer cancel()
	raw, _, _ := strings.Cut(string(c.Request.Header.RequestURI()), "?")
	if raw != string(c.Path()) || strings.ContainsAny(raw, "%\\") || strings.Contains(raw, "//") || strings.Contains(raw, "..") {
		return nil, invalid
	}
	hdr := &c.Request.Header
	for _, name := range []string{"Authorization", "Idempotency-Key", "Content-Type", "Content-Length"} {
		if len(hdr.GetAll(name)) > 1 {
			return nil, invalid
		}
	}
	if len(hdr.Peek("X-HTTP-Method-Override")) > 0 {
		return nil, invalid
	}
	host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	if !g.limits.allow(r.id+":ip:"+host, cfg.RPS) {
		return nil, limited
	}
	meta := &pb.Meta{RequestId: id}
	if r.mode == "SESSION" {
		uid, epoch, f := g.authenticate(ctx, string(hdr.Peek("Authorization")), id)
		if f != nil {
			return nil, f
		}
		meta.Uid = uid
		meta.SessionEpoch = epoch
		if !g.limits.allow(fmt.Sprintf("%s:user:%d", r.id, uid), cfg.RPS) {
			return nil, limited
		}
	}
	if r.keyed {
		meta.Key = string(hdr.Peek("Idempotency-Key"))
		if !keyPattern.MatchString(meta.Key) {
			return nil, invalid
		}
	}
	args, f := bind(c, r)
	if f != nil {
		return nil, f
	}
	return g.dispatch(ctx, r.id, meta, args)
}

// Check every protected request with Account so a new login invalidates the previous session.
func (g *Gateway) authenticate(parent context.Context, header, id string) (uint64, uint64, *failure) {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > 4096 || strings.ContainsAny(token, " ,\t") {
		return 0, 0, fail(401, "AUTH_REQUIRED")
	}
	select {
	case g.authSlots <- struct{}{}:
		defer func() { <-g.authSlots }()
	default:
		return 0, 0, unavailable
	}
	ctx, cancel := context.WithTimeout(parent, 300*time.Millisecond)
	defer cancel()
	options, err := g.options(ctx, "account")
	if err != nil {
		return 0, 0, rpcError(ctx, err)
	}
	s, err := g.Account.ValidateSession(ctx, &pb.Token{Token: token, RequestId: id}, options...)
	if err != nil {
		return 0, 0, rpcError(ctx, err)
	}
	if f := business(s.Error); f != nil {
		return 0, 0, f
	}
	if s.Uid == 0 || s.SessionEpoch == 0 || s.ExpiresAt <= time.Now().Unix() {
		return 0, 0, fail(401, "TOKEN_INVALID")
	}
	return s.Uid, s.SessionEpoch, nil
}
