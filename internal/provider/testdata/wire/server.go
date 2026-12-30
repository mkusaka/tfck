package main

import (
	"io"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5/tf5server"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6/tf6server"
	"github.com/terraform-providers/terraform-provider-local/internal/provider"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"
)

func main() {
	const name = "registry.terraform.io/hashicorp/local"
	s := grpc.NewServer()
	var err error
	if os.Args[1] == "5" {
		err = (&tf5server.GRPCProviderPlugin{Name: name, GRPCProvider: providerserver.NewProtocol5(provider.New())}).GRPCServer(nil, s)
	} else {
		err = (&tf6server.GRPCProviderPlugin{Name: name, GRPCProvider: providerserver.NewProtocol6(provider.New())}).GRPCServer(nil, s)
	}
	if err != nil {
		panic(err)
	}
	l := bufconn.Listen(1 << 20)
	go s.Serve(l)
	c, err := l.Dial()
	if err != nil {
		panic(err)
	}
	go io.Copy(os.Stdout, c)
	io.Copy(c, os.Stdin)
}
