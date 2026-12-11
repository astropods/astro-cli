package cmd

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var opsConnections = map[string]any{
	"personal_account": "alice",
	"connections": []any{map[string]any{
		"provider": "github", "required": true, "reason": "Opens pull requests for you",
		"scopes": []any{"repo", "read:org"}, "connection": "connected", "consent": "missing",
	}},
}

func TestAgentConnectionsList(t *testing.T) {
	cases := []struct {
		name    string
		json    bool
		wantOut []string
	}{
		{name: "table", wantOut: []string{"PROVIDER", "github", "yes", "connected", "missing", "repo,read:org", "Opens pull requests for you"}},
		{name: "json", json: true, wantOut: []string{`"personal_account": "alice"`, `"provider": "github"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupAgentOpsServer(t, map[string]opsReply{"GET " + opsDeployment + "/connections": {http.StatusOK, opsConnections}})
			flags := map[string]string{"name": "my-agent"}
			if tc.json {
				flags["json"] = "true"
			}
			out, err := runAgentOp(t, agentConnectionsListCmd, flags)
			require.NoError(t, err)
			assert.Equal(t, []opsRequest{{Method: http.MethodGet, Path: opsDeployment + "/connections"}}, *got)
			for _, want := range tc.wantOut {
				assert.Contains(t, out, want)
			}
		})
	}
}

func TestAgentConnectionsAllowed(t *testing.T) {
	got := setupAgentOpsServer(t, map[string]opsReply{"GET /api/v1/me/connections/consents": {http.StatusOK, map[string]any{"consents": []any{map[string]any{
		"deployment_id": "dep-abc-123", "agent_name": "my-agent", "display_name": "Support bot", "account": "acme",
		"provider": "github", "scopes": []any{"repo"}, "created_at": "2026-12-01T00:00:00Z",
	}}}}})

	out, err := runAgentOp(t, agentConnectionsAllowedCmd, nil)
	require.NoError(t, err)

	assert.Equal(t, []opsRequest{{Method: http.MethodGet, Path: "/api/v1/me/connections/consents"}}, *got)
	for _, want := range []string{"Support bot", "acme", "github", "repo", "until revoked", "dep-abc-123"} {
		assert.Contains(t, out, want)
	}
}

func TestAgentConnectionsAllow(t *testing.T) {
	cases := []struct {
		name     string
		forFlag  string
		reply    opsReply
		wantBody map[string]any
		wantErr  error
		wantOut  []string
	}{
		{
			name:     "grants until revoked and prints the scopes and reason",
			reply:    opsReply{status: http.StatusNoContent},
			wantBody: map[string]any{"providers": []any{"github"}},
			wantOut:  []string{msgAgentConnectionAllowed("my-agent", "github", []string{"repo", "read:org"}, "Opens pull requests for you"), msgAgentConnectionAllowedUntilRevoked()},
		},
		{
			name:     "for sends expires_in",
			forFlag:  "7d",
			reply:    opsReply{status: http.StatusNoContent},
			wantBody: map[string]any{"providers": []any{"github"}, "expires_in": "7d"},
			wantOut:  []string{"Access ends in 7 days."},
		},
		{
			name:     "a 409 says the caller has no personal account",
			reply:    opsReply{http.StatusConflict, map[string]any{"error": "no_personal_account"}},
			wantBody: map[string]any{"providers": []any{"github"}},
			wantErr:  errAgentConnectionNoPersonalAccount(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupAgentOpsServer(t, map[string]opsReply{
				"GET " + opsDeployment + "/connections":         {http.StatusOK, opsConnections},
				"PUT " + opsDeployment + "/connections/consent": tc.reply,
			})
			flags := map[string]string{"name": "my-agent"}
			if tc.forFlag != "" {
				flags["for"] = tc.forFlag
			}
			out, err := runAgentOp(t, agentConnectionsAllowCmd, flags, "github")
			assert.Equal(t, []opsRequest{
				{Method: http.MethodGet, Path: opsDeployment + "/connections"},
				{Method: http.MethodPut, Path: opsDeployment + "/connections/consent", Body: tc.wantBody},
			}, *got)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.Equal(t, tc.wantErr.Error(), err.Error())
				return
			}
			require.NoError(t, err)
			for _, want := range tc.wantOut {
				assert.Contains(t, out, want)
			}
		})
	}
}

func TestAgentConnectionsAllowRefusesAnUnknownForBeforeAnyRequest(t *testing.T) {
	got := setupAgentOpsServer(t, map[string]opsReply{})

	_, err := runAgentOp(t, agentConnectionsAllowCmd, map[string]string{"name": "my-agent", "for": "12h"}, "github")

	require.Error(t, err)
	assert.Equal(t, errAgentConnectionForInvalid("12h").Error(), err.Error())
	assert.Empty(t, *got)
}

func TestAgentConnectionsRevoke(t *testing.T) {
	cases := []struct {
		name    string
		reply   opsReply
		wantErr error
	}{
		{name: "revokes", reply: opsReply{status: http.StatusNoContent}},
		{name: "a 404 says there was nothing to revoke", reply: opsReply{http.StatusNotFound, map[string]any{"error": "no access to revoke"}}, wantErr: errAgentConnectionNothingToRevoke("my-agent", "github")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupAgentOpsServer(t, map[string]opsReply{"DELETE " + opsDeployment + "/connections/consent/github": tc.reply})
			out, err := runAgentOp(t, agentConnectionsRevokeCmd, map[string]string{"name": "my-agent"}, "github")
			assert.Equal(t, []opsRequest{{Method: http.MethodDelete, Path: opsDeployment + "/connections/consent/github"}}, *got)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.Equal(t, tc.wantErr.Error(), err.Error())
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out, msgAgentConnectionRevoked("my-agent", "github"))
		})
	}
}
