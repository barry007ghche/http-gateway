package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"golang.org/x/time/rate"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

type route struct {
	method, path, id, mode string
	keyed                  bool
	fields                 string
}
type rule struct {
	RPS       int
	TimeoutMS int
	Disabled  bool
}
type snapshot struct {
	Version int
	Rules   map[string]rule
}
type Policy struct{ current atomic.Pointer[snapshot] }

// Only runtime tuning can be loaded; identity and RPC dispatch stay compiled.
func (p *Policy) Load(raw []byte) error {
	var s snapshot
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&s) != nil || d.Decode(new(any)) != io.EOF || s.Version < 1 || s.Rules == nil {
		return errors.New("invalid policy")
	}
	if old := p.current.Load(); old != nil && old.Version >= s.Version {
		return errors.New("stale policy")
	}
	for id, v := range s.Rules {
		if modes[id] == "" || v.RPS < 1 || v.RPS > 10000 || v.TimeoutMS < 150 || v.TimeoutMS > 10000 {
			return errors.New("invalid route limits")
		}
	}
	p.current.Store(&s)
	slog.Info("policy activated", "version", s.Version)
	return nil
}
func (p *Policy) get(r route) rule {
	if s := p.current.Load(); s != nil {
		if v, ok := s.Rules[r.id]; ok {
			return v
		}
	}
	t := 3000
	if r.method == "GET" {
		t = 1500
	}
	return rule{100, t, false}
}
func (p *Policy) Watch(ctx context.Context, path string) error {
	if path == "" {
		return nil
	}
	prev, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err = p.Load(prev); err != nil {
		return err
	}
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				raw, e := os.ReadFile(path)
				if e != nil || bytes.Equal(raw, prev) {
					continue
				}
				prev = raw
				if err := p.Load(raw); err != nil {
					slog.Warn("policy rejected", "reason", err)
				}
			}
		}
	}()
	return nil
}

type bucket struct {
	limiter *rate.Limiter
	last    time.Time
	rps     int
}
type limits struct {
	mu      sync.Mutex
	entries map[string]*bucket
	sweep   time.Time
}

// Bound cardinality even under traffic from many distinct IPs.
func (l *limits) allow(key string, rps int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.entries == nil {
		l.entries = make(map[string]*bucket)
	}
	if now.After(l.sweep) {
		for k, v := range l.entries {
			if now.Sub(v.last) > time.Minute {
				delete(l.entries, k)
			}
		}
		l.sweep = now.Add(time.Minute)
	}
	b := l.entries[key]
	if b == nil || b.rps != rps {
		if len(l.entries) >= 50000 {
			return false
		}
		b = &bucket{limiter: rate.NewLimiter(rate.Limit(rps), rps), rps: rps}
		l.entries[key] = b
	}
	b.last = now
	return b.limiter.Allow()
}
