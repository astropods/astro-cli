package cmd

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gitmetadata "github.com/astropods/astro-cli/internal/git"
)

// firewallBlockPage is the page the firewall (Cloudflare) sent for a real
// `ast push` register call, with the client's IP address replaced.
//
//go:embed testdata/firewall_block.html
var firewallBlockPage string

const firewallBlockID = "a6a6879f1e5141ef"

func TestNewAPIErrorRecognizesFirewallPages(t *testing.T) {
	tests := []struct {
		name           string
		status         int
		body           string
		wantFirewallID string
		wantFirewall   bool
		wantErr        string
	}{
		{
			name:           "firewall block",
			status:         http.StatusForbidden,
			body:           firewallBlockPage,
			wantFirewallID: firewallBlockID,
			wantFirewall:   true,
			wantErr:        msgFirewallRefusal(http.StatusForbidden, firewallBlockID),
		},
		{
			name:           "firewall page with another status is not a block",
			status:         http.StatusBadGateway,
			body:           firewallBlockPage,
			wantFirewallID: firewallBlockID,
			wantErr:        msgFirewallRefusal(http.StatusBadGateway, firewallBlockID),
		},
		{
			name:    "the server's own 403 is not a firewall block",
			status:  http.StatusForbidden,
			body:    `{"error":"authorization denied","code":"AUTHORIZATION_DENIED","details":"Your access does not grant blueprint:edit."}`,
			wantErr: "Your access does not grant blueprint:edit.",
		},
		{
			name:    "a challenge page has no labelled firewall ID, so it is shown as text",
			status:  http.StatusForbidden,
			body:    "<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><script>window._cf_chl_opt={cRay:'a6b130719c1b4263'}</script></body></html>",
			wantErr: "server returned status 403: <!DOCTYPE html><html><head><title>Just a moment...</title></head><body><script>window._cf_chl_opt={cRay:'a6b130719c1b4263'}</script></body></html>",
		},
		{
			name:    "HTML without a firewall ID is shown as text",
			status:  http.StatusForbidden,
			body:    "<html><body>Forbidden</body></html>",
			wantErr: "server returned status 403: <html><body>Forbidden</body></html>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newAPIError(tt.status, []byte(tt.body))

			assert.Equal(t, tt.wantFirewallID, e.FirewallID)
			assert.Equal(t, tt.wantFirewall, e.isFirewallBlock())
			assert.Equal(t, tt.wantErr, e.Error())
			if tt.wantFirewallID != "" {
				assert.NotContains(t, e.Error(), "<!DOCTYPE", "a recognized firewall page must never reach the user")
			}
		})
	}
}

func TestExplainErrorDoesNotCallAFirewallBlockAPermissionRefusal(t *testing.T) {
	err := errBlueprintPushPermissionCheck("acme", "daily-driver", newAPIError(http.StatusForbidden, []byte(firewallBlockPage)))

	explained := explainError(err)

	assert.Equal(t, msgFirewallBlockedHeadline(), explained.headline)
	assert.Equal(t, msgFixFirewallBlock(firewallBlockID), explained.fix)
	assert.NotEqual(t, msgRequestFailedHeadline(http.StatusForbidden), explained.headline)
}

func TestRegisterAgentWithServer_FirewallBlockIsOneActionableLine(t *testing.T) {
	refusingServer(t, http.StatusForbidden, firewallBlockPage)
	var progress bytes.Buffer
	t.Cleanup(redirectProgress(&progress))

	err := registerAgentWithServer(context.Background(), pushBaseURL(), "daily-driver", "build-id",
		"registry.example.com/acme", "spec: blueprint/v1", "", nil, "private", false, true, "acme",
		gitmetadata.Metadata{CommitMessage: "deploy: cron */10 runs `python -m app.jobs <name>`"})

	require.EqualError(t, err, errRegistrationBlockedByFirewall(firewallBlockID).Error())
	assert.NotContains(t, err.Error(), "<html", "the page must not reach the user")
	assert.NotContains(t, progress.String(), "<!DOCTYPE", "the page must only print with --verbose")
}

// firewallServer stands in for the firewall in front of the server: it blocks
// any register call whose body carries blocked, dry run or not, and records
// what reached it.
type firewallServer struct {
	dryRunBodies []map[string]any
	// registerCalls counts register calls that aren't dry runs, blocked or not.
	registerCalls int
	registered    bool
	// dryRunStatus is what an allowed dry run answers; 204 unless set.
	dryRunStatus int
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
		dryRun := r.URL.Query().Get("dryrun") == "true"
		if !dryRun {
			fs.registerCalls++
		}
		if message, _ := body["commit_message"].(string); blocked != "" && strings.Contains(message, blocked) {
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(firewallBlockPage))
			return
		}
		if dryRun {
			if body != nil {
				fs.dryRunBodies = append(fs.dryRunBodies, body)
			}
			status := http.StatusNoContent
			if fs.dryRunStatus != 0 && body != nil {
				status = fs.dryRunStatus
			}
			w.WriteHeader(status)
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
		name              string
		message           string
		wantErr           string
		wantRegister      bool
		wantRegisterCalls int
	}{
		{
			name:              "a message the firewall lets through registers",
			message:           "Astropods packaging",
			wantRegister:      true,
			wantRegisterCalls: 1,
		},
		{
			name:    "a message the firewall blocks stops at the dry run",
			message: "cron */10 runs `python -m app.jobs <name>`",
			wantErr: errRegistrationBlockedByFirewall(firewallBlockID).Error(),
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
			assert.Equal(t, tt.wantRegisterCalls, fs.registerCalls, "a blocked dry run must stop the push before the register call")
		})
	}
}

// newBlockedPipeline is a pipeline whose commit message the firewall blocks,
// set up to build for real: nothing has stubbed out Docker.
func newBlockedPipeline(t *testing.T) *PushPipeline {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	writeAccountTestCredentials(t, accountTestCreds("alice"))
	p := NewPushPipeline(context.Background(), PushPipelineConfig{
		Account:      "alice",
		AgentName:    "daily-driver",
		RegistryHost: "registry.example.com",
		Platform:     "linux/amd64",
	})
	p.specMap = map[string]any{"spec": "blueprint/v1", "name": "daily-driver", "agent": map[string]any{"image": "test:latest"}}
	p.gitMetadata = gitmetadata.Metadata{CommitMessage: "runs `python -m app`"}
	return p
}

func TestCheckRegistrationStopsThePipelineBeforeTheBuild(t *testing.T) {
	fs := newFirewallServer(t, "python -m")
	var progress bytes.Buffer
	t.Cleanup(redirectProgress(&progress))

	err := newBlockedPipeline(t).CheckRegistration().Build().Push().Register().Err()

	require.EqualError(t, err, errRegistrationBlockedByFirewall(firewallBlockID).Error())
	assert.NotContains(t, progress.String(), "Building images", "a blocked dry run must stop the push before the build")
	assert.Zero(t, fs.registerCalls)
}

func TestCheckRegistrationRefusesANonDryRunAnswer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeAccountTestCredentials(t, accountTestCreds("alice"))
	fs := newFirewallServer(t, "")
	fs.dryRunStatus = http.StatusCreated // a server that registered instead of answering the dry run

	p := NewPushPipeline(context.Background(), PushPipelineConfig{Account: "alice", AgentName: "daily-driver", RegistryHost: "registry.example.com"})
	p.specMap = map[string]any{"spec": "blueprint/v1", "name": "daily-driver", "agent": map[string]any{"image": "test:latest"}}

	err := p.CheckRegistration().Err()

	require.EqualError(t, err, errRegistrationCheckVerdict("alice", "daily-driver", http.StatusCreated).Error())
}

func TestRegisterAgentWithServer_FirewallPageWithAnotherStatusKeepsTheID(t *testing.T) {
	refusingServer(t, http.StatusBadGateway, firewallBlockPage)

	err := registerAgentWithServer(context.Background(), pushBaseURL(), "daily-driver", "build-id",
		"registry.example.com/acme", "spec: blueprint/v1", "", nil, "private", false, true, "acme", gitmetadata.Metadata{})

	require.EqualError(t, err, errRegistrationFailed(errors.New(msgFirewallRefusal(http.StatusBadGateway, firewallBlockID))).Error())
	explained := explainError(err)
	assert.Equal(t, msgFixRetryLater(), explained.fix, "a 5xx keeps its retry-later advice")
	assert.NotContains(t, err.Error(), "<html")
}

func TestCheckRegistrationSendsTheSpecWithoutSecretDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeAccountTestCredentials(t, accountTestCreds("alice"))
	fs := newFirewallServer(t, "")

	p := NewPushPipeline(context.Background(), PushPipelineConfig{
		Account:      "alice",
		AgentName:    "daily-driver",
		RegistryHost: "registry.example.com",
	})
	p.specMap = map[string]any{
		"spec":  "blueprint/v1",
		"name":  "daily-driver",
		"agent": map[string]any{"build": map[string]any{"context": "."}},
		"inputs": map[string]any{
			"API_KEY":   map[string]any{"name": "API_KEY", "secret": true, "default": "sk-secret"},
			"LOG_LEVEL": map[string]any{"name": "LOG_LEVEL", "default": "debug"},
		},
	}
	p.readme = "Run `python -m app` to start it."
	p.gitMetadata = gitmetadata.Metadata{CommitMessage: "feat: add jobs"}

	require.NoError(t, p.CheckRegistration().Err())

	require.Len(t, fs.dryRunBodies, 1)
	body := fs.dryRunBodies[0]
	specContent, _ := body["spec_content"].(string)
	assert.NotContains(t, specContent, "sk-secret", "a secret default must never leave the machine")
	assert.Contains(t, specContent, "debug", "a non-secret default is part of the spec")
	assert.Contains(t, specContent, "registry.example.com/alice/", "the spec is the registry form Register sends")
	assert.Equal(t, "Run `python -m app` to start it.", body["readme"])
	assert.Equal(t, "feat: add jobs", body["commit_message"])

	inputs := p.specMap["inputs"].(map[string]any)
	assert.Equal(t, "sk-secret", inputs["API_KEY"].(map[string]any)["default"], "the check works on a copy; the pipeline's spec is unchanged")
	assert.Contains(t, p.specMap["agent"], "build", "the copy, not the pipeline's spec, is put in registry form")
}
