package discovery

import (
	"testing"
	"time"
)

func TestSnapshot(t *testing.T) {
	var d Directory
	entries := map[string]string{Prefix + "room/1": "host:9", Prefix + "account/2": "bad"}
	d.publish(entries)
	if addr, e := d.Pick("room"); e != nil || addr != "host:9" {
		t.Fatal(addr, e)
	}
	if _, e := d.Pick("account"); e == nil {
		t.Error("invalid accepted")
	}
	d.confirmed = time.Now().Add(-2 * maxAge)
	if _, e := d.Pick("room"); e == nil {
		t.Error("stale")
	}
	d.publish(nil)
	if _, e := d.Pick("room"); e == nil {
		t.Error("retained old route")
	}
}
