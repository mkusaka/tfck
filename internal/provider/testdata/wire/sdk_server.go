package main

import (
	"io"
	"net"
	"os"

	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
	tf5server "github.com/hashicorp/terraform-plugin-go/tfprotov5/server"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/terraform-providers/terraform-provider-local/internal/provider"
	"google.golang.org/grpc"
)

// The release vendors gRPC without test/bufconn. Hand the server exactly
// one duplex pipe, then leave Accept blocked until the process shuts down.
type listener struct {
	next chan net.Conn
	addr net.Addr
}

func (l listener) Accept() (net.Conn, error) {
	c, ok := <-l.next
	if !ok {
		return nil, io.EOF
	}
	return c, nil
}
func (l listener) Addr() net.Addr { return l.addr }
func (l listener) Close() error   { close(l.next); return nil }

func main() {
	grpcServer := grpc.NewServer()
	sdk := schema.NewGRPCProviderServer(provider.New())
	plugin := tf5server.GRPCProviderPlugin{GRPCProvider: func() tfprotov5.ProviderServer { return sdk }}
	if plugin.GRPCServer(nil, grpcServer) != nil {
		os.Exit(1)
	}
	server, client := net.Pipe()
	l := listener{make(chan net.Conn, 1), server.LocalAddr()}
	l.next <- server
	go grpcServer.Serve(l)
	go io.Copy(os.Stdout, client)
	io.Copy(client, os.Stdin)
}
