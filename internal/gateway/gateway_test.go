package gateway

import (
	"context"
	"encoding/json"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/cloudwego/kitex/client/callopt"
	pb "github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1"
	"github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1/account"
	"github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1/room"
	"strings"
	"testing"
	"time"
)

// A new optional field (field 100, wire type 2) must not change the public payload.
func TestRoomForwardCompatibility(t *testing.T) {
	original := &pb.RoomResult{RoomId: 42, RoomVersion: 7}
	wire, err := original.Marshal(nil)
	if err != nil {
		t.Fatal(err)
	}
	wire = append(wire, 0xa2, 0x06, 0x03, 'n', 'e', 'w')
	var decoded pb.RoomResult
	if err = decoded.Unmarshal(wire); err != nil || decoded.RoomId != 42 || decoded.RoomVersion != 7 {
		t.Fatalf("optional field changed decode: %v", err)
	}
}

func TestClosedRoutes(t *testing.T) {
	g := &Gateway{Clients: Clients{Directory: directory{}}}
	h, err := g.Server(":0")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if r.mode != "SESSION" {
			continue
		}
		w := ut.PerformRequest(h.Engine, r.method, strings.ReplaceAll(r.path, ":roomId", "42"), nil)
		var doc struct {
			Code      string
			RequestId string
		}
		if w.Code != 401 || json.Unmarshal(w.Body.Bytes(), &doc) != nil || doc.Code != "AUTH_REQUIRED" || doc.RequestId == "" {
			t.Errorf("unguarded route %s: %d", r.id, w.Code)
		}
	}
}

type directory struct{}

func (directory) Pick(string) (string, error) { return "127.0.0.1:9001", nil }

type authStub struct {
	account.Client
	calls int
}

func (a *authStub) ValidateSession(_ context.Context, t *pb.Token, _ ...callopt.Option) (*pb.Session, error) {
	a.calls++
	if t.Token != "good" {
		return &pb.Session{Error: "SESSION_REPLACED"}, nil
	}
	return &pb.Session{Uid: 42, SessionEpoch: 9, ExpiresAt: time.Now().Unix() + 60}, nil
}

type roomStub struct {
	room.Client
	calls int
	last  *pb.RoomRequest
}

func (r *roomStub) JoinRoom(_ context.Context, in *pb.RoomRequest, _ ...callopt.Option) (*pb.RoomResult, error) {
	r.calls++
	r.last = in
	return &pb.RoomResult{RoomId: in.RoomId, Ticket: "hidden"}, nil
}
func TestJoinIdentity(t *testing.T) {
	a, b := new(authStub), new(roomStub)
	g := &Gateway{Clients: Clients{Directory: directory{}, Account: a, Room: b}}
	h, e := g.Server(":0")
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		auth, body string
		status     int
	}{
		{"", "{}", 401}, {"Bearer old", "{}", 401}, {"Bearer good", `{"uid":"12"}`, 400}, {"Bearer good", "{}", 200},
	} {
		w := ut.PerformRequest(h.Engine, "POST", "/v1/rooms/15/join", &ut.Body{Body: strings.NewReader(tc.body), Len: len(tc.body)},
			ut.Header{Key: "Authorization", Value: tc.auth}, ut.Header{Key: "Content-Type", Value: "application/json"}, ut.Header{Key: "X-UID", Value: "999"}, ut.Header{Key: "Idempotency-Key", Value: "abc"})
		if w.Code != tc.status || strings.Contains(w.Body.String(), "hidden") {
			t.Errorf("want %d, got %d %s", tc.status, w.Code, w.Body)
		}
	}
	if a.calls != 3 || b.calls != 1 || b.last.Meta.Uid != 42 || b.last.Meta.SessionEpoch != 9 || b.last.RoomId != 15 {
		t.Fatalf("auth=%d room=%d req=%+v", a.calls, b.calls, b.last)
	}
}
func TestStrictBody(t *testing.T) {
	for _, s := range []string{`{"x":"a","x":"b"}`, `{"x":"a","\u0078":"b"}`, `{"x":null}`, `{"X":"a"}`, `{"uid":"1"}`, `{}{}`, `[]`, `{"x":1}`} {
		if _, f := decode([]byte(s), "x"); f == nil {
			t.Error(s)
		}
	}
}
func TestRoutingClosed(t *testing.T) {
	for _, m := range []string{"", "PUBLIC", "REFRESH"} {
		rs := append([]route(nil), routes...)
		rs[len(rs)-1].mode = m
		if validate(rs) == nil {
			t.Error("accepted changed policy", m)
		}
	}
	if validate(routes[1:]) == nil {
		t.Error("missing operation")
	}
}
func TestPolicyAtomic(t *testing.T) {
	var p Policy
	if err := p.Load([]byte(`{"version":2,"rules":{"login":{"rps":5,"timeoutMs":900}}}`)); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`{"version":1,"rules":{}}`, `{"version":3,"rules":{"login":{"auth":"PUBLIC"}}}`, `{"version":3,"rules":{"oops":{"rps":2,"timeoutMs":300}}}`} {
		if p.Load([]byte(s)) == nil || p.get(route{id: "login"}).RPS != 5 {
			t.Error("policy changed", s)
		}
	}
}
func TestQuotaIsolation(t *testing.T) {
	var l limits
	if !l.allow("one", 1) || l.allow("one", 1) || !l.allow("two", 1) {
		t.Fatal("limit isolation")
	}
}
func TestIDs(t *testing.T) {
	for _, s := range []string{"0", "01", "-2", "18446744073709551616", "1.2"} {
		if number(s) != 0 {
			t.Fatal(s)
		}
	}
	if number("18446744073709551615") != ^uint64(0) {
		t.Fatal("precision lost")
	}
}
