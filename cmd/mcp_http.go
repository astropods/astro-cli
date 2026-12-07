package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/envvar"
)

// runMCPHTTP serves the tools over stateless streamable HTTP for a hosted
// server, such as astro-server's /mcp. The host authenticates the caller and
// forwards its bearer token; each tool call runs as that token and nothing else.
func runMCPHTTP(cmd *cobra.Command, addr string, readOnly bool) error {
	exe, err := mcpExecutable()
	if err != nil {
		return err
	}
	tools, err := buildMCPTools(rootCmd, readOnly, true)
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "ast-mcp-hosted-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home) //nolint:errcheck

	server := newMCPServerWithInstructions(tools, &mcpExecRunner{executable: exe, hosted: true, hostedDir: home}, msgMCPHostedInstructions())
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	httpServer := &http.Server{Handler: newMCPHTTPHandler(server), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-cmd.Context().Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(ctx)
	}()
	fmt.Fprintln(cmd.ErrOrStderr(), msgMCPServingHTTP(len(tools), listener.Addr().String())) //nolint:errcheck
	if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func newMCPHTTPHandler(server *mcp.Server) http.Handler {
	return mcpRequireBearer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
}

// mcpRequireBearer refuses a request with no bearer token, so no tool call can
// run without one.
func mcpRequireBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := mcpBearerFromHeader(r.Header); !ok {
			http.Error(w, "no bearer token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func mcpBearerToken(req *mcp.CallToolRequest) (string, bool) {
	if req == nil || req.Extra == nil {
		return "", false
	}
	return mcpBearerFromHeader(req.Extra.Header)
}

func mcpBearerFromHeader(h http.Header) (string, bool) {
	fields := strings.Fields(h.Get("Authorization"))
	if len(fields) != 2 || !strings.EqualFold(fields[0], "bearer") {
		return "", false
	}
	return fields[1], true
}

type mcpCallerTokenKey struct{}

func withMCPCallerToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, mcpCallerTokenKey{}, token)
}

func mcpCallerToken(ctx context.Context) string {
	token, _ := ctx.Value(mcpCallerTokenKey{}).(string)
	return token
}

// mcpHostedEnv is a hosted child's environment: the host's, without any
// credential or account, with HOME at an empty directory so no stored login is
// found, and with the caller's token as the only credential.
func mcpHostedEnv(base []string, token, home string) []string {
	drop := map[string]bool{
		envvar.AccessToken: true, envvar.RefreshToken: true,
		envvar.ClientID: true, envvar.ClientSecret: true,
		envvar.Account: true, "HOME": true, "XDG_CONFIG_HOME": true,
	}
	env := make([]string, 0, len(base)+6)
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if !drop[name] {
			env = append(env, kv)
		}
	}
	return append(env,
		"HOME="+home,
		envvar.AccessToken+"="+token,
		envvar.Via+"=mcp",
		envvar.NoTelemetry+"=1",
		"NO_COLOR=1",
	)
}
