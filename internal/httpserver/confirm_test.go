package httpserver

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/proxmox-mcp/internal/config"
	"github.com/mattoddie/proxmox-mcp/internal/proxmox"
	"github.com/mattoddie/proxmox-mcp/internal/proxmox/proxmoxtest"
	"github.com/mattoddie/proxmox-mcp/internal/tools"
)

// Over stateless HTTP the question and the answer are separate requests: a current client
// is asked, and an older one, which can't be, needs confirm: true.
func TestConfirmOverHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, version, action string
		args                  map[string]any
		asked                 int
		isError, deleted      bool
	}{
		{"current client accepts", "", "accept", map[string]any{"vmid": 101}, 1, false, true},
		{"current client declines", "", "decline", map[string]any{"vmid": 101}, 1, false, false},
		{"older client", "2025-11-25", "accept", map[string]any{"vmid": 101}, 0, true, false},
		{"older client with confirm", "2025-11-25", "accept", map[string]any{"vmid": 101, "confirm": true}, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := proxmoxtest.New(t, "token")
			cfg, err := config.Load(config.MapEnv(map[string]string{
				"PROXMOX_URL": m.URL, "PROXMOX_TOKEN_ID": proxmoxtest.TokenID, "PROXMOX_TOKEN_SECRET": proxmoxtest.TokenSecret,
				"PROXMOX_ALLOW_WRITES": "true", "PROXMOX_ALLOW_DELETES": "true", "MCP_TRANSPORT": "http", "MCP_AUTH_TOKEN": strings.Repeat("t", 32),
			}))
			if err != nil {
				t.Fatal(err)
			}
			client, err := proxmox.New(cfg.Proxmox)
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(Handler(config.HTTP{}, tools.NewServer(client, cfg.Tools, nil)))
			t.Cleanup(srv.Close)

			asked := 0
			c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
				ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					asked++
					return &mcp.ElicitResult{Action: tc.action, Content: map[string]any{"confirm": tc.action == "accept"}}, nil
				}})
			ctx := context.Background()
			session, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", DisableStandaloneSSE: true},
				&mcp.ClientSessionOptions{ProtocolVersion: tc.version})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { session.Close() })
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "proxmox_delete_vm", Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if deleted := len(m.RequestsTo(`^/nodes/pve2/qemu/101$`, "DELETE")) > 0; asked != tc.asked || res.IsError != tc.isError || deleted != tc.deleted {
				t.Fatalf("asked %d, error %v, deleted %v; want %d, %v, %v", asked, res.IsError, deleted, tc.asked, tc.isError, tc.deleted)
			}
		})
	}
}
