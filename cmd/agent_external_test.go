package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/joho/godotenv"
	"github.com/spf13/cobra"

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

// createKeyBody is a server answer to POST …/ingest-keys.
var createKeyBody = map[string]any{
	"id": "k1", "name": "prod", "token": "astotel_secret", "token_prefix": "astotel_se",
	"otel_env": map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "Authorization=Bearer astotel_secret", "OTEL_EXPORTER_OTLP_ENDPOINT": "https://otel.example"},
}

// runKeysCreate runs `agent keys create bot prod` with the flags, and returns
// stdout and stderr.
func runKeysCreate(t *testing.T, flags map[string]string) (string, string, error) {
	t.Helper()
	cmd := agentKeysCreateCmd
	for _, name := range []string{"json", "env-file"} {
		f := cmd.Flags().Lookup(name)
		require.NoError(t, f.Value.Set(f.DefValue))
		f.Changed = false
	}
	for k, v := range flags {
		require.NoError(t, cmd.Flags().Set(k, v))
	}
	t.Cleanup(func() {
		for _, name := range []string{"json", "env-file"} {
			f := cmd.Flags().Lookup(name)
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		}
	})
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	cmd.SetOut(out)
	cmd.SetErr(errOut)
	cmd.SetContext(context.Background())
	err := runAgentKeysCreate(cmd, []string{"bot", "prod"})
	return out.String(), errOut.String(), err
}

const createKeySettings = "  OTEL_EXPORTER_OTLP_ENDPOINT\n  OTEL_EXPORTER_OTLP_HEADERS\n"

func TestAgentKeysCreatePrintsNamesAndPrefixOnly(t *testing.T) {
	gotPath, gotBody := serveExternalAgent(t, http.StatusCreated, createKeyBody)

	out, _, err := runKeysCreate(t, nil)

	require.NoError(t, err)
	assert.Equal(t, "POST /api/v1/agents/testaccount/bot/ingest-keys", *gotPath)
	assert.Equal(t, map[string]any{"name": "prod"}, *gotBody)
	assert.Equal(t, msgAgentKeyCreated("prod", "k1", "astotel_se")+"\n"+createKeySettings+
		msgAgentKeyNotSaved("bot", "k1")+"\n", out)
	assert.NotContains(t, out, "astotel_secret")
}

func TestAgentKeysCreateWritesTheEnvFile(t *testing.T) {
	cases := []struct {
		name     string
		existing string
		mode     os.FileMode
		want     string
		wantWarn string
	}{
		{name: "a new file",
			want: "# Astropods ingest key prod for bot\n" +
				"OTEL_EXPORTER_OTLP_ENDPOINT=\"https://otel.example\"\n" +
				"OTEL_EXPORTER_OTLP_HEADERS=\"Authorization=Bearer astotel_secret\"\n"},
		{name: "adds to a file and narrows its mode", existing: "# mine\nOTHER=1\n", mode: 0o644,
			want: "# mine\nOTHER=1\n\n# Astropods ingest key prod for bot\n" +
				"OTEL_EXPORTER_OTLP_ENDPOINT=\"https://otel.example\"\n" +
				"OTEL_EXPORTER_OTLP_HEADERS=\"Authorization=Bearer astotel_secret\"\n"},
		{name: "replaces an older key in place", existing: "OTEL_EXPORTER_OTLP_HEADERS=old\nOTHER=1\n", mode: 0o600,
			want: "OTEL_EXPORTER_OTLP_HEADERS=\"Authorization=Bearer astotel_secret\"\nOTHER=1\n\n" +
				"# Astropods ingest key prod for bot\nOTEL_EXPORTER_OTLP_ENDPOINT=\"https://otel.example\"\n",
			wantWarn: "OTEL_EXPORTER_OTLP_HEADERS"},
		{name: "keeps export on a replaced line", existing: "export OTEL_EXPORTER_OTLP_HEADERS=old\n", mode: 0o600,
			want: "export OTEL_EXPORTER_OTLP_HEADERS=\"Authorization=Bearer astotel_secret\"\n\n" +
				"# Astropods ingest key prod for bot\nOTEL_EXPORTER_OTLP_ENDPOINT=\"https://otel.example\"\n",
			wantWarn: "OTEL_EXPORTER_OTLP_HEADERS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			serveExternalAgent(t, http.StatusCreated, createKeyBody)
			path := filepath.Join(t.TempDir(), ".env")
			if tc.existing != "" {
				require.NoError(t, os.WriteFile(path, []byte(tc.existing), tc.mode))
			}

			out, errOut, err := runKeysCreate(t, map[string]string{"env-file": path})

			require.NoError(t, err)
			assert.Equal(t, msgAgentKeyCreated("prod", "k1", "astotel_se")+"\n"+createKeySettings+
				msgAgentKeyEnvFileWritten(path)+"\n", out)
			assert.NotContains(t, out, "astotel_secret")
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			if tc.wantWarn != "" {
				assert.Contains(t, errOut, tc.wantWarn)
			}
			parsed, err := godotenv.Read(path)
			require.NoError(t, err)
			assert.Equal(t, "Authorization=Bearer astotel_secret", parsed["OTEL_EXPORTER_OTLP_HEADERS"])
		})
	}
}

func TestAgentKeysCreateEnvFileUnwritable(t *testing.T) {
	serveExternalAgent(t, http.StatusCreated, createKeyBody)
	path := filepath.Join(t.TempDir(), "missing-dir", ".env")

	out, _, err := runKeysCreate(t, map[string]string{"env-file": path})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "agent keys revoke bot k1")
	assert.NotContains(t, err.Error()+out, "astotel_secret")
}

func TestAgentKeysCreateJSONKeepsTheKey(t *testing.T) {
	serveExternalAgent(t, http.StatusCreated, createKeyBody)

	out, _, err := runKeysCreate(t, map[string]string{"json": "true"})

	require.NoError(t, err)
	var got createAgentIngestKeyResponse
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "astotel_secret", got.Token)
	assert.Equal(t, "Authorization=Bearer astotel_secret", got.OtelEnv["OTEL_EXPORTER_OTLP_HEADERS"])
}

func TestAgentKeysCreateFlagsExclusive(t *testing.T) {
	cmd := &cobra.Command{Use: "create", RunE: func(*cobra.Command, []string) error { return nil }}
	cmd.Flags().AddFlagSet(agentKeysCreateCmd.Flags())
	cmd.SetArgs([]string{"--json", "--env-file", ".env"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "none of the others can be")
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

func TestAgentKeysCreateWithoutOtelEnvPrintsNoKey(t *testing.T) {
	serveExternalAgent(t, http.StatusCreated, map[string]any{"id": "k1", "name": "prod", "token": "astotel_secret"})

	out, _, err := runKeysCreate(t, nil)

	require.EqualError(t, err, errAgentKeyNoSettings("prod", "k1", "bot").Error())
	assert.NotContains(t, out, "astotel_secret")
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
