package cmd

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gitmetadata "github.com/astropods/astro-cli/internal/git"
)

// cloudflareBlockPage is the page Cloudflare's firewall sent for a real
// `ast push` register call, with the client's IP address replaced.
//
//go:embed testdata/cloudflare_block.html
var cloudflareBlockPage string

const cloudflareBlockRayID = "a6a6879f1e5141ef"

func TestNewAPIErrorRecognizesCloudflarePages(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		body         string
		wantRayID    string
		wantFirewall bool
		wantErr      string
	}{
		{
			name:         "firewall block",
			status:       http.StatusForbidden,
			body:         cloudflareBlockPage,
			wantRayID:    cloudflareBlockRayID,
			wantFirewall: true,
			wantErr:      msgCloudflareRefusal(http.StatusForbidden, cloudflareBlockRayID),
		},
		{
			name:      "Cloudflare error page with another status is not a firewall block",
			status:    http.StatusBadGateway,
			body:      cloudflareBlockPage,
			wantRayID: cloudflareBlockRayID,
			wantErr:   msgCloudflareRefusal(http.StatusBadGateway, cloudflareBlockRayID),
		},
		{
			name:    "the server's own 403 is not a firewall block",
			status:  http.StatusForbidden,
			body:    `{"error":"authorization denied","code":"AUTHORIZATION_DENIED","details":"Your access does not grant blueprint:edit."}`,
			wantErr: "Your access does not grant blueprint:edit.",
		},
		{
			name:    "HTML without a Ray ID is shown as text",
			status:  http.StatusForbidden,
			body:    "<html><body>Forbidden</body></html>",
			wantErr: "server returned status 403: <html><body>Forbidden</body></html>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newAPIError(tt.status, []byte(tt.body))

			assert.Equal(t, tt.wantRayID, e.RayID)
			assert.Equal(t, tt.wantFirewall, e.isFirewallBlock())
			assert.Equal(t, tt.wantErr, e.Error())
			assert.NotContains(t, e.Error(), "<!DOCTYPE", "a Cloudflare page must never reach the user")
		})
	}
}

func TestExplainErrorDoesNotCallAFirewallBlockAPermissionRefusal(t *testing.T) {
	err := errBlueprintPushPermissionCheck("acme", "daily-driver", newAPIError(http.StatusForbidden, []byte(cloudflareBlockPage)))

	explained := explainError(err)

	assert.Equal(t, msgFirewallBlockedHeadline(), explained.headline)
	assert.Equal(t, msgFixFirewallBlock(cloudflareBlockRayID), explained.fix)
	assert.NotEqual(t, msgRequestFailedHeadline(http.StatusForbidden), explained.headline)
}

func TestRegisterAgentWithServer_FirewallBlockIsOneActionableLine(t *testing.T) {
	refusingServer(t, http.StatusForbidden, cloudflareBlockPage)
	var progress bytes.Buffer
	t.Cleanup(redirectProgress(&progress))

	err := registerAgentWithServer(context.Background(), pushBaseURL(), "daily-driver", "build-id",
		"registry.example.com/acme", "spec: blueprint/v1", "", nil, "private", false, true, "acme",
		gitmetadata.Metadata{CommitMessage: "deploy: cron */10 runs `python -m app.jobs <name>`"})

	require.EqualError(t, err, errRegistrationBlockedByFirewall(cloudflareBlockRayID).Error())
	assert.NotContains(t, err.Error(), "<html", "the page must not reach the user")
	assert.NotContains(t, progress.String(), "<!DOCTYPE", "the page must only print with --verbose")
}

// firewallServer stands in for Cloudflare in front of the server: it blocks
// any register call whose body carries blocked, dry run or not, and records
// what reached it.
type firewallServer struct {
	dryRunBodies []map[string]any
	registered   bool
}

func newFirewallServer(t *testing.T, blocked string) *firewallServer {
	t.Helper()
	fs := &firewallServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/register") {
			w.WriteHeader(http.StatusCreated) // create-blueprint-shell
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if message, _ := body["commit_message"].(string); blocked != "" && strings.Contains(message, blocked) {
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(cloudflareBlockPage))
			return
		}
		if r.URL.Query().Get("dryrun") == "true" {
			if body != nil {
				fs.dryRunBodies = append(fs.dryRunBodies, body)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fs.registered = true
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"message":"ok"}`))
	}))
	t.Cleanup(srv.Close)
	pushServerURLOverride = srv.URL
	t.Cleanup(func() { pushServerURLOverride = "" })
	return fs
}

func TestRunBlueprintPushChecksTheRegistrationBodyBeforeTheBuild(t *testing.T) {
	tests := []struct {
		name         string
		message      string
		wantErr      string
		wantRegister bool
	}{
		{
			name:         "a message the firewall lets through registers",
			message:      "Astropods packaging",
			wantRegister: true,
		},
		{
			name:    "a message the firewall blocks stops at the dry run",
			message: "cron */10 runs `python -m app.jobs <name>`",
			wantErr: errRegistrationBlockedByFirewall(cloudflareBlockRayID).Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := newFirewallServer(t, "*/10")
			setupPushHomeAndSpec(t, "", "my-agent")
			resetPushFlags(t)
			require.NoError(t, blueprintPushCmd.Flags().Set("no-build", "true"))
			require.NoError(t, blueprintPushCmd.Flags().Set("message", tt.message))
			t.Cleanup(func() { _ = blueprintPushCmd.Flags().Set("message", "") })
			blueprintPushCmd.SetOut(&bytes.Buffer{})
			t.Cleanup(func() { blueprintPushCmd.SetOut(nil) })
			blueprintPushCmd.SetContext(context.Background())

			err := runBlueprintPush(blueprintPushCmd, nil)

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
				require.Len(t, fs.dryRunBodies, 1, "the dry run must carry the body the register call sends")
				body := fs.dryRunBodies[0]
				assert.Equal(t, tt.message, body["commit_message"])
				assert.Contains(t, body["spec_content"], "my-agent")
				assert.Equal(t, "private", body["visibility"])
			}
			assert.Equal(t, tt.wantRegister, fs.registered)
		})
	}
}
