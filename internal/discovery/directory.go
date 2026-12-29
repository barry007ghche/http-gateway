// Package discovery holds the last confirmed etcd snapshot off the request path.
package discovery

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	etcd "go.etcd.io/etcd/client/v3"
)

const Prefix = "/gouqi/local/instances/"
const maxAge = 15 * time.Second

var Unavailable = errors.New("no healthy instance")

type Directory struct {
	mu        sync.RWMutex
	endpoints map[string][]string
	confirmed time.Time
	sequence  sync.Map // per-service counters; Account traffic must not skew Room picks
}

func (d *Directory) Pick(service string) (string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	a := d.endpoints[service]
	if len(a) == 0 || time.Since(d.confirmed) > maxAge {
		return "", Unavailable
	}
	counter, ok := d.sequence.Load(service)
	if !ok {
		counter, _ = d.sequence.LoadOrStore(service, new(atomic.Uint64))
	}
	return a[(counter.(*atomic.Uint64).Add(1)-1)%uint64(len(a))], nil
}

// Local registry keys end in service/instance, values are dialable host:port.
func (d *Directory) publish(entries map[string]string) {
	next := map[string][]string{}
	for k, addr := range entries {
		parts := strings.Split(strings.TrimPrefix(k, Prefix), "/")
		host, port, err := net.SplitHostPort(addr)
		if err != nil || host == "" || port == "" || len(parts) != 2 {
			continue
		}
		next[parts[0]] = append(next[parts[0]], addr)
	}
	for _, values := range next {
		slices.Sort(values)
	}
	d.mu.Lock()
	d.endpoints = next
	d.confirmed = time.Now()
	d.mu.Unlock()
}

// A periodic linearizable snapshot bounds staleness even on a silent Watch.
// Each watch lifetime is bounded by the snapshot context.
func (d *Directory) Run(ctx context.Context, c *etcd.Client) {
	for ctx.Err() == nil {
		if err := d.syncOnce(ctx, c); err != nil && ctx.Err() == nil {
			slog.Warn("directory unavailable", "retry", "1s")
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}
func (d *Directory) syncOnce(parent context.Context, c *etcd.Client) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	r, err := c.Get(ctx, Prefix, etcd.WithPrefix())
	if err != nil {
		return err
	}
	entries := map[string]string{}
	for _, kv := range r.Kvs {
		entries[string(kv.Key)] = string(kv.Value)
	}
	d.publish(entries)
	for batch := range c.Watch(ctx, Prefix, etcd.WithPrefix(), etcd.WithRev(r.Header.Revision+1)) {
		if batch.Err() != nil {
			return batch.Err()
		}
		for _, e := range batch.Events {
			if e.Type == etcd.EventTypeDelete {
				delete(entries, string(e.Kv.Key))
			} else {
				entries[string(e.Kv.Key)] = string(e.Kv.Value)
			}
		}
		d.publish(entries)
	}
	return nil
}
