package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// opsRequest is one request an agent command sent, other than the deployment
// list its target flags resolve through.
type opsRequest struct {
	Method string
	Path   string
	Query  string
	Body   map[string]any
}

type opsReply struct {
	status int
	body   any
}

// setupAgentOpsServer serves the account's one deployment, my-agent
// (dep-abc-123), and answers every other request from replies, keyed by
// "METHOD path". It returns the requests the command sent, in order.
func setupAgentOpsServer(t *testing.T, replies map[string]opsReply) *[]opsRequest {
	t.Helper()
	list := map[string]any{
		"deployments": []any{map[string]any{
			"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent",
			"build_id": "abc12345", "status": "active", "created_at": "2026-01-01T10:00:00Z",
		}},
		"count": 1,
	}
	var got []opsRequest
	setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/deployments" {
			jsonHandler(http.StatusOK, list)(w, r)
			return
		}
		req := opsRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery}
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			require.NoError(t, json.Unmarshal(raw, &req.Body))
		}
		got = append(got, req)
		reply, ok := replies[r.Method+" "+r.URL.Path]
		if !ok {
			reply = opsReply{status: http.StatusNotImplemented, body: map[string]any{"error": "unexpected request"}}
		}
		if reply.status == http.StatusNoContent {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		jsonHandler(reply.status, reply.body)(w, r)
	}))
	return &got
}

// runAgentOp runs cmd's RunE against my-agent and returns its plain output.
func runAgentOp(t *testing.T, cmd *cobra.Command, flags map[string]string, args ...string) (string, error) {
	t.Helper()
	for name, value := range flags {
		f := cmd.Flags().Lookup(name)
		require.NotNil(t, f, name)
		require.NoError(t, cmd.Flags().Set(name, value))
		t.Cleanup(func() {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		})
	}
	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	cmd.SetContext(context.Background())
	err := cmd.RunE(cmd, args)
	return stripANSI(buf.String()), err
}

// validateAgentOp runs the checks cobra makes before cmd's RunE, its flag
// groups among them, with flags set. runAgentOp skips these checks.
func validateAgentOp(t *testing.T, cmd *cobra.Command, flags map[string]string) error {
	t.Helper()
	for name, value := range flags {
		f := cmd.Flags().Lookup(name)
		require.NotNil(t, f, name)
		require.NoError(t, cmd.Flags().Set(name, value))
		t.Cleanup(func() {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		})
	}
	return cmd.ValidateFlagGroups()
}
