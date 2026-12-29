// Test-only Kitex peers. Fixed OTP and control endpoint must never enter the gateway image.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/cloudwego/kitex/server"
	pb "github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1"
	"github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1/account"
	"github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1/catalog"
	"github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1/room"
	"github.com/gouqi/gouqi-server/internal/discovery"
	etcd "go.etcd.io/etcd/client/v3"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

type fixture struct {
	sync.Mutex
	epoch                               uint64
	seq                                 int
	access, refresh, challenge, purpose string
	validated, rooms                    int
	lastUID, lastEpoch                  uint64
	slow                                bool
	keys                                map[string]uint64
}

func (f *fixture) RequestCode(_ context.Context, c *pb.Challenge) (*pb.ChallengeResult, error) {
	f.Lock()
	defer f.Unlock()
	f.seq++
	f.challenge = fmt.Sprint("challenge-", f.seq)
	f.purpose = c.Purpose
	return &pb.ChallengeResult{ChallengeId: f.challenge, RetryAfter: 30}, nil
}
func (f *fixture) consume(c *pb.Credentials, purpose string) bool {
	if f.challenge == "" || f.challenge != c.ChallengeId || f.purpose != purpose || c.Code != "123456" {
		return false
	}
	f.challenge = ""
	return true
}
func (f *fixture) Register(_ context.Context, c *pb.Credentials) (*pb.Profile, error) {
	f.Lock()
	defer f.Unlock()
	if !f.consume(c, "register") {
		return &pb.Profile{Error: "INVALID_CREDENTIALS"}, nil
	}
	return &pb.Profile{Uid: 42, Nickname: "test"}, nil
}
func (f *fixture) issue() *pb.Session {
	f.seq++
	f.access = fmt.Sprint("fixture-access-", f.seq)
	f.refresh = fmt.Sprint("fixture-refresh-", f.seq)
	return &pb.Session{Uid: 42, SessionEpoch: f.epoch, AccessToken: f.access, RefreshToken: f.refresh, ExpiresAt: time.Now().Unix() + 300}
}
func (f *fixture) Login(_ context.Context, c *pb.Credentials) (*pb.Session, error) {
	f.Lock()
	defer f.Unlock()
	if !f.consume(c, "login") {
		return &pb.Session{Error: "INVALID_CREDENTIALS"}, nil
	}
	f.epoch++
	return f.issue(), nil
}
func (f *fixture) Refresh(_ context.Context, c *pb.Token) (*pb.Session, error) {
	f.Lock()
	defer f.Unlock()
	if c.Token != f.refresh || f.refresh == "" {
		return &pb.Session{Error: "TOKEN_INVALID"}, nil
	}
	return f.issue(), nil
}
func (f *fixture) ValidateSession(_ context.Context, c *pb.Token) (*pb.Session, error) {
	f.Lock()
	defer f.Unlock()
	f.validated++
	if c.Token == "slow" {
		time.Sleep(600 * time.Millisecond)
	}
	if c.Token == "expired" {
		return &pb.Session{Error: "TOKEN_EXPIRED"}, nil
	}
	if c.Token != f.access || f.access == "" {
		return &pb.Session{Error: "SESSION_REPLACED"}, nil
	}
	return &pb.Session{Uid: 42, SessionEpoch: f.epoch, ExpiresAt: time.Now().Unix() + 300}, nil
}
func (f *fixture) Logout(_ context.Context, m *pb.Meta) (*pb.Profile, error) {
	f.Lock()
	defer f.Unlock()
	if m.SessionEpoch == f.epoch {
		f.access = ""
		f.refresh = ""
	}
	return &pb.Profile{}, nil
}
func (f *fixture) GetMe(_ context.Context, m *pb.Meta) (*pb.Profile, error) {
	return &pb.Profile{Uid: m.Uid, Nickname: "test"}, nil
}
func (f *fixture) Search(_ context.Context, q *pb.Query) (*pb.Results, error) {
	return &pb.Results{Songs: []*pb.Song{{Id: 23, Title: q.Q}}}, nil
}
func (f *fixture) JoinRoom(_ context.Context, r *pb.RoomRequest) (*pb.RoomResult, error) {
	f.Lock()
	defer f.Unlock()
	f.rooms++
	f.lastUID = r.Meta.Uid
	f.lastEpoch = r.Meta.SessionEpoch
	if r.RoomId == 77 {
		return &pb.RoomResult{Error: "ROOM_FORBIDDEN"}, nil
	}
	return &pb.RoomResult{RoomId: r.RoomId, MemberEpoch: 5, RoomVersion: 7, Ticket: "test-ticket", PrivateNote: "must-not-leak"}, nil
}
func (f *fixture) GetSnapshot(ctx context.Context, r *pb.RoomRequest) (*pb.RoomResult, error) {
	return f.JoinRoom(ctx, r)
}
func (f *fixture) IssueMediaTicket(ctx context.Context, r *pb.RoomRequest) (*pb.RoomResult, error) {
	return f.JoinRoom(ctx, r)
}
func (f *fixture) EnqueueSong(ctx context.Context, r *pb.RoomRequest) (*pb.RoomResult, error) {
	f.Lock()
	v, ok := f.keys[r.Meta.Key]
	if !ok {
		f.keys[r.Meta.Key] = r.SongId
	}
	f.Unlock()
	if ok && v != r.SongId {
		return &pb.RoomResult{Error: "IDEMPOTENCY_CONFLICT"}, nil
	}
	if !ok && r.SongId == 99 {
		time.Sleep(3200 * time.Millisecond)
	}
	return f.JoinRoom(ctx, r)
}
func address(port int) server.Option { return server.WithServiceAddr(&net.TCPAddr{Port: port}) }
func main() {
	f := &fixture{keys: map[string]uint64{}}
	peers := []server.Server{account.NewServer(f, address(9001)), room.NewServer(f, address(9002)), catalog.NewServer(f, address(9003)), room.NewServer(f, address(9004))}
	for _, s := range peers {
		go func() { log.Fatal(s.Run()) }()
	}
	c, err := etcd.New(etcd.Config{Endpoints: []string{"etcd:2379"}})
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	lease, err := c.Grant(ctx, 60)
	if err != nil {
		log.Fatal(err)
	}
	keep, err := c.KeepAlive(ctx, lease.ID)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		for range keep {
		}
		log.Fatal("fixture lease lost")
	}()
	put := func(name string, port int) error {
		_, e := c.Put(ctx, discovery.Prefix+name+"/fixture", fmt.Sprintf("fixture:%d", port), etcd.WithLease(lease.ID))
		return e
	}
	for name, port := range map[string]int{"account": 9001, "room": 9002, "catalog": 9003} {
		if e := put(name, port); e != nil {
			log.Fatal(e)
		}
	}
	http.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		f.Lock()
		defer f.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"validations": f.validated, "rooms": f.rooms, "uid": f.lastUID, "epoch": f.lastEpoch, "songs": len(f.keys)})
	})
	http.HandleFunc("POST /remove", func(w http.ResponseWriter, r *http.Request) {
		if _, err := c.Delete(ctx, discovery.Prefix+"room/fixture"); err != nil {
			w.WriteHeader(500)
		}
	})
	http.HandleFunc("POST /restore", func(w http.ResponseWriter, r *http.Request) {
		if put("room", 9004) != nil {
			w.WriteHeader(500)
		}
	})
	log.Fatal(http.ListenAndServe(":9900", nil))
}
