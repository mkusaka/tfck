package provider

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	v5 "github.com/hashicorp/terraform-plugin-go/tfprotov5"
	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/magodo/terraform-client-go/tfclient/tfprotov5/tf5client"
	"github.com/magodo/terraform-client-go/tfclient/tfprotov6/tf6client"
	"github.com/magodo/terraform-client-go/tfclient/typ"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/msgpack"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// TestPipe exercises raw RPC through separate processes without a plugin socket.
func TestPipe(t *testing.T) {
	for _, ver := range []int{5, 6} {
		t.Run(fmt.Sprint(ver), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			must := func(err error) {
				if err != nil {
					t.Fatal(err)
				}
			}
			binary := os.Getenv("TFCK_PIPE_SERVER")
			if binary == "" {
				t.Skip("run wire.sh for wire validation")
			}
			cmd := exec.CommandContext(ctx, binary, fmt.Sprint(ver))
			in, err := cmd.StdinPipe()
			must(err)
			out, err := cmd.StdoutPipe()
			must(err)
			must(cmd.Start())
			defer func() { in.Close(); cancel(); cmd.Wait() }()
			client, transport := net.Pipe()
			defer transport.Close()
			go io.Copy(in, transport)
			go io.Copy(transport, out)
			cc, err := grpc.NewClient("passthrough:///local", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return client, nil }))
			must(err)
			defer cc.Close()
			var schema *typ.GetProviderSchemaResponse
			var check func([]byte, cty.Value) []Diagnostic
			if ver == 5 {
				raw, err := (&tf5client.GRPCClientPlugin{}).GRPCClient(ctx, nil, cc)
				must(err)
				rpc := raw.(tf5client.TFProtoV5Client)
				c, err := tf5client.New(nil, rpc, nil)
				must(err)
				schema, _ = c.GetProviderSchema()
				check = func(p []byte, v cty.Value) []Diagnostic {
					return validate5(ctx, rpc, "local_file", false, &v5.DynamicValue{MsgPack: p}, v)
				}
			} else {
				raw, err := (&tf6client.GRPCClientPlugin{}).GRPCClient(ctx, nil, cc)
				must(err)
				rpc := raw.(tf6client.TFProtoV6Client)
				c, err := tf6client.New(nil, rpc, nil)
				must(err)
				schema, _ = c.GetProviderSchema()
				check = func(p []byte, v cty.Value) []Diagnostic {
					return validate6(ctx, rpc, "local_file", false, &v6.DynamicValue{MsgPack: p}, v)
				}
			}
			block, err := compile(schema.ResourceTypes["local_file"].Block)
			must(err)
			for _, tc := range []struct {
				mode cty.Value
				want int
			}{
				{cty.StringVal("0600"), 0}, {cty.StringVal("9999"), 1}, {cty.UnknownVal(cty.String), 0}, {cty.NullVal(cty.String), 0},
			} {
				var ds diagnostics
				v := block.normalize("", map[string]cty.Value{"filename": cty.StringVal("demo"), "content": cty.StringVal("demo"), "file_permission": tc.mode}, &ds, true)
				if len(ds) > 0 {
					t.Fatal(ds)
				}
				p, err := msgpack.Marshal(v, block.ty)
				must(err)
				got := check(p, v)
				t.Logf("version=%d len=%d diagnostics=%v", ver, len(got), got)
				if len(got) != tc.want || (tc.want == 1 && (got[0].Attribute != "file_permission" || got[0].Severity != "error")) {
					t.Fatal("mismatched diagnostic")
				}
			}
		})
	}
}
