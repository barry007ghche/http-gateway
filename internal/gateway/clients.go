package gateway

import (
	"context"
	"github.com/cloudwego/kitex/client"
	"github.com/cloudwego/kitex/client/callopt"
	"github.com/cloudwego/kitex/transport"
	"github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1/account"
	"github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1/catalog"
	"github.com/gouqi/gouqi-proto-go/kitex_gen/gateway/v1/room"
	"time"
)

type Directory interface{ Pick(string) (string, error) }
type Clients struct {
	Directory Directory
	Account   account.Client
	Room      room.Client
	Catalog   catalog.Client
}

func NewClients(d Directory) Clients {
	opts := []client.Option{client.WithTransportProtocol(transport.GRPC), client.WithConnectTimeout(250 * time.Millisecond)}
	return Clients{d, account.MustNewClient("account", opts...), room.MustNewClient("room", opts...), catalog.MustNewClient("catalog", opts...)}
}

// Select from the local snapshot on each call. No automatic write retries.
func (c Clients) options(ctx context.Context, service string) ([]callopt.Option, error) {
	addr, err := c.Directory.Pick(service)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	left := time.Until(deadline)
	if left <= 0 {
		return nil, context.DeadlineExceeded
	}
	return []callopt.Option{callopt.WithHostPort(addr), callopt.WithRPCTimeout(left)}, nil
}
