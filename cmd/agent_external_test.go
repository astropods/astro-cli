package cmd

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentCreate(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    any
		wantOut string
		wantErr string
	}{
		{name: "prints the uid", status: http.StatusCreated,
			body:    map[string]any{"account": "testaccount", "name": "bot", "uid": "uid-1"},
			wantOut: msgAgentCreated("bot", "uid-1")},
		{name: "a taken name", status: http.StatusConflict, body: map[string]any{"error": "exists"},
			wantErr: errAgentExists("bot", "testaccount").Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotBody := serveExternalAgent(t, tc.status, tc.body)
			buf := &bytes.Buffer{}
			agentCreateCmd.SetOut(buf)
			agentCreateCmd.SetContext(context.Background())

			err := runAgentCreate(agentCreateCmd, []string{"bot"})

			assert.Equal(t, "POST /api/v1/agents/testaccount", *gotPath)
			assert.Equal(t, map[string]any{"name": "bot"}, *gotBody)
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, buf.String(), tc.wantOut)
		})
	}
}

func TestAgentKeysCreatePrintsTheSettingsOnce(t *testing.T) {
	gotPath, gotBody := serveExternalAgent(t, http.StatusCreated, map[string]any{
		"id": "k1", "name": "prod", "token": "astotel_secret",
		"otel_env": map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "Authorization=astotel_secret", "OTEL_EXPORTER_OTLP_ENDPOINT": "https://otel.example"},
	})
	buf := &bytes.Buffer{}
	agentKeysCreateCmd.SetOut(buf)
	agentKeysCreateCmd.SetContext(context.Background())

	require.NoError(t, runAgentKeysCreate(agentKeysCreateCmd, []string{"bot", "prod"}))

	assert.Equal(t, "POST /api/v1/agents/testaccount/bot/ingest-keys", *gotPath)
	assert.Equal(t, map[string]any{"name": "prod"}, *gotBody)
	assert.Equal(t, msgAgentKeyCreated("prod", "k1")+"\n"+
		"OTEL_EXPORTER_OTLP_ENDPOINT=https://otel.example\n"+
		"OTEL_EXPORTER_OTLP_HEADERS=Authorization=astotel_secret\n", buf.String())
}

func TestAgentKeysList(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    any
		wantOut string
		wantErr string
	}{
		{name: "lists the keys", status: http.StatusOK,
			body:    map[string]any{"keys": []any{map[string]any{"id": "k1", "name": "prod", "token_prefix": "astotel_ab", "created_at": "2026-12-08T00:00:00Z"}}},
			wantOut: "ID  NAME  PREFIX      LAST USED\nk1  prod  astotel_ab  never\n"},
		{name: "no keys", status: http.StatusOK, body: map[string]any{"keys": []any{}}, wantOut: msgAgentNoKeys("bot")},
		{name: "unknown agent", status: http.StatusNotFound, body: map[string]any{"error": "not found"},
			wantErr: errExternalAgentNotFound("bot", "testaccount").Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, _ := serveExternalAgent(t, tc.status, tc.body)
			buf := &bytes.Buffer{}
			agentKeysListCmd.SetOut(buf)
			agentKeysListCmd.SetContext(context.Background())

			err := runAgentKeysList(agentKeysListCmd, []string{"bot"})

			assert.Equal(t, "GET /api/v1/agents/testaccount/bot/ingest-keys", *gotPath)
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, buf.String(), tc.wantOut)
		})
	}
}

func TestAgentKeysRevoke(t *testing.T) {
	gotPath, _ := serveExternalAgent(t, http.StatusNoContent, nil)
	buf := &bytes.Buffer{}
	agentKeysRevokeCmd.SetOut(buf)
	agentKeysRevokeCmd.SetContext(context.Background())

	require.NoError(t, runAgentKeysRevoke(agentKeysRevokeCmd, []string{"bot", "k1"}))

	assert.Equal(t, "DELETE /api/v1/agents/testaccount/bot/ingest-keys/k1", *gotPath)
	assert.Equal(t, msgAgentKeyRevoked("k1")+"\n", buf.String())

	serveExternalAgent(t, http.StatusNotFound, map[string]any{"error": "not found"})
	require.EqualError(t, runAgentKeysRevoke(agentKeysRevokeCmd, []string{"bot", "k1"}), errAgentKeyNotFound("k1", "bot").Error())
}

func TestAgentKeysCreateWithoutOtelEnvPrintsTheKey(t *testing.T) {
	serveExternalAgent(t, http.StatusCreated, map[string]any{"id": "k1", "name": "prod", "token": "astotel_secret"})
	buf := &bytes.Buffer{}
	agentKeysCreateCmd.SetOut(buf)
	agentKeysCreateCmd.SetContext(context.Background())

	require.NoError(t, runAgentKeysCreate(agentKeysCreateCmd, []string{"bot", "prod"}))

	assert.Equal(t, msgAgentKeyCreated("prod", "k1")+"\nKey: astotel_secret\n", buf.String())
}

func TestAgentNameArgsRejectNamesThatChangeTheRoute(t *testing.T) {
	for _, name := range []string{"a/b", "a?x", "A B", "../x", ""} {
		assert.Error(t, agentNameArgs(1)(agentCreateCmd, []string{name}), "name %q", name)
	}
	assert.NoError(t, agentNameArgs(1)(agentCreateCmd, []string{"my-agent"}))
	assert.Error(t, agentNameArgs(2)(agentKeysCreateCmd, []string{"my-agent"}), "wrong count")
}

func TestAgentKeysRevokeEscapesTheKeyID(t *testing.T) {
	path, _ := serveExternalAgent(t, http.StatusNoContent, nil)
	agentKeysRevokeCmd.SetOut(&bytes.Buffer{})
	agentKeysRevokeCmd.SetContext(context.Background())
	require.NoError(t, runAgentKeysRevoke(agentKeysRevokeCmd, []string{"bot", "k/../x?y"}))
	assert.Equal(t, "DELETE /api/v1/agents/testaccount/bot/ingest-keys/k/../x?y", *path)
}

func TestAgentKeysCreateUnknownAgent(t *testing.T) {
	serveExternalAgent(t, http.StatusNotFound, map[string]any{"error": "not found"})
	agentKeysCreateCmd.SetOut(&bytes.Buffer{})
	agentKeysCreateCmd.SetContext(context.Background())
	require.EqualError(t, runAgentKeysCreate(agentKeysCreateCmd, []string{"bot", "prod"}), errExternalAgentNotFound("bot", "testaccount").Error())
}
