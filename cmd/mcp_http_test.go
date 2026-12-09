package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/astropods/astro-cli/internal/envvar"
)

type mcpTokenRunner struct {
	mu    sync.Mutex
	token string
}

func (r *mcpTokenRunner) run(ctx context.Context, _ []string, _ string, _ time.Duration, _ func(string)) mcpRunResult {
	r.mu.Lock()
	r.token = mcpCallerToken(ctx)
	r.mu.Unlock()
	return mcpRunResult{stdout: []byte(`{"ok":true}`)}
}

type mcpBearerTransport struct{ token string }

func (b mcpBearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestMCPHTTPRunsEachCallAsItsBearerToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runner := &mcpTokenRunner{}
	srv := httptest.NewServer(newMCPHTTPHandler(newMCPServerWithInstructions([]mcpTool{mcpTestWidgetTool(t)}, runner, msgMCPHostedInstructions())))
	defer srv.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   srv.URL,
		HTTPClient: &http.Client{Transport: mcpBearerTransport{token: "tok-alice"}},
	}, nil)
	require.NoError(t, err)
	defer session.Close() //nolint:errcheck

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "widget_get", Arguments: map[string]any{"name": "w1"}})
	require.NoError(t, err)
	assert.False(t, res.IsError, mcpText(t, res))
	runner.mu.Lock()
	defer runner.mu.Unlock()
	assert.Equal(t, "tok-alice", runner.token)
}

func TestMCPHTTPRefusesARequestWithNoBearerToken(t *testing.T) {
	h := newMCPHTTPHandler(newMCPServerWithInstructions(nil, &mcpTokenRunner{}, ""))
	for _, header := range []string{"", "Basic abc", "Bearer"} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`))
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusUnauthorized, rec.Code, header)
	}
}

func TestBuildMCPToolsHosted(t *testing.T) {
	tools, err := buildMCPTools(rootCmd, false, true)
	require.NoError(t, err)
	served := map[string]bool{}
	for _, tool := range tools {
		served[strings.Join(tool.path, " ")] = true
		props := tool.tool.InputSchema.(*jsonschema.Schema).Properties
		assert.NotContains(t, props, mcpDirProperty, tool.tool.Name)
	}
	for key, policy := range mcpPolicies {
		if policy.local {
			assert.False(t, served[key], "%s reads the local machine and must not be hosted", key)
		}
	}
	assert.True(t, served["agent list"])
	assert.True(t, served["agent delete"])
}

func TestMCPHostedEnv(t *testing.T) {
	base := []string{
		"PATH=/usr/bin", "HOME=/root", "XDG_CONFIG_HOME=/root/.config",
		envvar.AccessToken + "=host-token", envvar.RefreshToken + "=r",
		envvar.ClientID + "=c", envvar.ClientSecret + "=s", envvar.Account + "=acme",
	}
	env := mcpHostedEnv(base, "caller-token", "/tmp/empty")
	assert.ElementsMatch(t, []string{
		"PATH=/usr/bin", "HOME=/tmp/empty",
		envvar.AccessToken + "=caller-token",
		envvar.Via + "=mcp", envvar.NoTelemetry + "=1", "NO_COLOR=1",
	}, env)
}

func TestMCPHostedRunnerRefusesWithoutCallerToken(t *testing.T) {
	r := &mcpExecRunner{executable: "/bin/true", hosted: true, hostedDir: t.TempDir()}
	res := r.run(context.Background(), []string{"agent", "list"}, "", time.Second, nil)
	assert.Equal(t, errMCPNoCallerToken(), res.exitErr)
}

func TestEnvTokenAccountToken(t *testing.T) {
	accounts := []map[string]string{{"name": "acme"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/me", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"accounts": accounts})
	}))
	defer srv.Close()
	accountServerURLOverride = srv.URL
	t.Cleanup(func() { accountServerURLOverride = "" })

	tests := []struct {
		name     string
		accounts []map[string]string
		override string
		want     string
		wantErr  error
	}{
		{name: "the token's only account", accounts: []map[string]string{{"name": "acme"}}, want: "acme"},
		{name: "override picks one of several", accounts: []map[string]string{{"name": "acme"}, {"name": "beta"}}, override: "BETA", want: "beta"},
		{name: "several and no override", accounts: []map[string]string{{"name": "acme"}, {"name": "beta"}}, wantErr: errEnvTokenAccountAmbiguous(2)},
		{name: "override the token cannot reach", accounts: []map[string]string{{"name": "acme"}}, override: "other", wantErr: errEnvTokenAccountNotFound("other")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accounts = tt.accounts
			envTokenAccount = ""
			t.Cleanup(func() { envTokenAccount = "" })
			t.Setenv(envvar.Account, tt.override)
			got, err := envTokenAccountToken("tok")
			if tt.wantErr != nil {
				assert.Equal(t, tt.wantErr, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, AccountToken{Account: tt.want, Token: "tok"}, got)
		})
	}
}

func TestEnvTokenAccountList(t *testing.T) {
	var accounts []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/me", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"accounts": accounts})
	}))
	defer srv.Close()
	accountServerURLOverride = srv.URL
	t.Cleanup(func() { accountServerURLOverride = "" })

	tests := []struct {
		name        string
		accounts    []map[string]string
		wantNames   []string
		wantCurrent string
	}{
		{name: "the only account is current", accounts: []map[string]string{{"name": "acme"}}, wantNames: []string{"acme"}, wantCurrent: "acme"},
		{name: "several and none current", accounts: []map[string]string{{"name": "acme"}, {"name": "beta"}}, wantNames: []string{"acme", "beta"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accounts = tt.accounts
			envTokenAccount = ""
			t.Cleanup(func() { envTokenAccount = "" })
			t.Setenv(envvar.Account, "")
			got, current, err := envTokenAccountList("tok")
			require.NoError(t, err)
			names := make([]string, 0, len(got))
			for _, a := range got {
				names = append(names, a.Name)
			}
			assert.Equal(t, tt.wantNames, names)
			assert.Equal(t, tt.wantCurrent, current)
		})
	}
}
