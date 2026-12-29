package gateway

import (
	"context"
	"errors"
	"github.com/cloudwego/kitex/pkg/kerrors"
	pb "github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1"
	"strconv"
)

func rpcError(ctx context.Context, err error) *failure {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || kerrors.IsTimeoutError(err) {
		return fail(504, "DEADLINE_EXCEEDED")
	}
	return unavailable
}
func business(code string) *failure {
	switch code {
	case "":
		return nil
	case "TOKEN_EXPIRED", "SESSION_REPLACED", "TOKEN_INVALID", "INVALID_CREDENTIALS":
		return fail(401, code)
	case "ROOM_FORBIDDEN", "ACCOUNT_DISABLED":
		return fail(403, code)
	case "ALREADY_IN_OTHER_ROOM", "IDEMPOTENCY_CONFLICT":
		return fail(409, code)
	case "INVALID_ARGUMENT":
		return invalid
	case "RATE_LIMITED":
		return limited
	case "SERVICE_UNAVAILABLE":
		return unavailable
	default:
		return fail(502, "BAD_UPSTREAM_RESPONSE")
	}
}
func decimal(n uint64) string { return strconv.FormatUint(n, 10) }

// Explicit response projections prevent new internal PB fields leaking into JSON.
func (g *Gateway) dispatch(ctx context.Context, op string, m *pb.Meta, a input) (result, *failure) {
	service := "account"
	switch op {
	case "searchSongs":
		service = "catalog"
	case "getRoom", "joinRoom", "enqueueSong", "issueMediaTicket":
		service = "room"
	}
	opts, err := g.options(ctx, service)
	if err != nil {
		return nil, rpcError(ctx, err)
	}
	v := a.values
	creds := &pb.Credentials{RequestId: m.RequestId, ChallengeId: v["challengeId"], Code: v["code"]}
	switch op {
	case "requestCode":
		x, e := g.Account.RequestCode(ctx, &pb.Challenge{RequestId: m.RequestId, Phone: v["phone"], Purpose: v["purpose"]}, opts...)
		if e != nil {
			return nil, rpcError(ctx, e)
		}
		return result{"challengeId": x.ChallengeId, "retryAfter": x.RetryAfter}, business(x.Error)
	case "login", "refreshSession":
		var x *pb.Session
		if op == "login" {
			x, err = g.Account.Login(ctx, creds, opts...)
		} else {
			x, err = g.Account.Refresh(ctx, &pb.Token{RequestId: m.RequestId, Token: v["refreshToken"]}, opts...)
		}
		if err != nil {
			return nil, rpcError(ctx, err)
		}
		return result{"accessToken": x.AccessToken, "refreshToken": x.RefreshToken, "expiresAt": x.ExpiresAt}, business(x.Error)
	case "logout", "register", "getMe":
		var x *pb.Profile
		switch op {
		case "logout":
			x, err = g.Account.Logout(ctx, m, opts...)
		case "register":
			x, err = g.Account.Register(ctx, creds, opts...)
		default:
			x, err = g.Account.GetMe(ctx, m, opts...)
		}
		if err != nil {
			return nil, rpcError(ctx, err)
		}
		if op == "logout" {
			return result{}, business(x.Error)
		}
		return result{"uid": decimal(x.Uid), "nickname": x.Nickname}, business(x.Error)
	case "searchSongs":
		x, e := g.Catalog.Search(ctx, &pb.Query{Meta: m, Q: a.q}, opts...)
		if e != nil {
			return nil, rpcError(ctx, e)
		}
		songs := make([]result, 0, len(x.Songs))
		for _, s := range x.Songs {
			songs = append(songs, result{"id": decimal(s.Id), "title": s.Title})
		}
		return result{"songs": songs}, business(x.Error)
	case "joinRoom", "getRoom", "enqueueSong", "issueMediaTicket":
		req := &pb.RoomRequest{Meta: m, RoomId: a.room, SongId: a.song, Password: v["password"]}
		var x *pb.RoomResult
		switch op {
		case "joinRoom":
			x, err = g.Room.JoinRoom(ctx, req, opts...)
		case "getRoom":
			x, err = g.Room.GetSnapshot(ctx, req, opts...)
		case "enqueueSong":
			x, err = g.Room.EnqueueSong(ctx, req, opts...)
		case "issueMediaTicket":
			x, err = g.Room.IssueMediaTicket(ctx, req, opts...)
		}
		if err != nil {
			return nil, rpcError(ctx, err)
		}
		if op == "issueMediaTicket" {
			return result{"ticket": x.Ticket}, business(x.Error)
		}
		return result{"roomId": decimal(x.RoomId), "memberEpoch": decimal(x.MemberEpoch), "roomVersion": decimal(x.RoomVersion)}, business(x.Error)
	}
	return nil, fail(500, "INTERNAL_ERROR")
}
