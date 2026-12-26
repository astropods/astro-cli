package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/envvar"
	gitmetadata "github.com/astropods/astro-cli/internal/git"
	spec "github.com/astropods/astro-spec"
)

func TestPushRegistryURL(t *testing.T) {
	origDefaultRegistryURL := buildinfo.DefaultRegistryURL
	origDefaultServerURL := buildinfo.DefaultServerURL
	t.Cleanup(func() {
		pushServerURLOverride = ""
		buildinfo.DefaultRegistryURL = origDefaultRegistryURL
		buildinfo.DefaultServerURL = origDefaultServerURL
	})

	tests := []struct {
		name               string
		serverOverride     string
		defaultRegistryURL string
		defaultServerURL   string
		want               string
	}{
		{
			name:               "production build uses DefaultRegistryURL ldflag",
			serverOverride:     "",
			defaultRegistryURL: "https://registry.astropods.ai",
			defaultServerURL:   "https://astropods.com",
			want:               "https://registry.astropods.ai",
		},
		{
			name:               "test mode derives registry from server override, ignores DefaultRegistryURL",
			serverOverride:     "http://localhost:9999",
			defaultRegistryURL: "https://registry.astropods.ai",
			defaultServerURL:   "https://astropods.com",
			want:               "http://registry.localhost",
		},
		{
			name:               "local dev derives registry from DefaultServerURL when no ldflag set",
			serverOverride:     "",
			defaultRegistryURL: "",
			defaultServerURL:   "http://localhost:8080",
			want:               "http://registry.localhost",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pushServerURLOverride = tt.serverOverride
			buildinfo.DefaultRegistryURL = tt.defaultRegistryURL
			buildinfo.DefaultServerURL = tt.defaultServerURL

			got := pushRegistryURL()
			require.Equal(t, tt.want, got)
		})
	}
}

func TestCheckBlueprintPushPermission(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
		wantErr    string
	}{
		{
			name:       "allowed",
			statusCode: http.StatusNoContent,
		},
		{
			name:       "server-owned denial",
			statusCode: http.StatusForbidden,
			body:       `{"error":"authorization denied","code":"AUTHORIZATION_DENIED","action":"blueprint:create","details":"Your access does not grant blueprint:create."}`,
			wantErr:    "Your access does not grant blueprint:create.",
		},
		{
			name:       "legacy concealed response is not interpreted as policy",
			statusCode: http.StatusNotFound,
			body:       `{"error":"resource not found"}`,
			wantErr: errBlueprintPushPermissionCheck(
				"acme",
				"daily-driver",
				newAPIError(http.StatusNotFound, []byte(`{"error":"resource not found"}`)),
			).Error(),
		},
		{
			name:       "authorization unavailable",
			statusCode: http.StatusServiceUnavailable,
			body:       `{"error":"authorization temporarily unavailable"}`,
			wantErr: errBlueprintPushPermissionCheck(
				"acme",
				"daily-driver",
				newAPIError(http.StatusServiceUnavailable, []byte(`{"error":"authorization temporarily unavailable"}`)),
			).Error(),
		},
		{
			name:       "non-verdict success",
			statusCode: http.StatusCreated,
			body:       `{"message":"registered"}`,
			wantErr:    errBlueprintPushPermissionVerdict("acme", "daily-driver", http.StatusCreated).Error(),
		},
		{
			name:       "CLI below the server minimum",
			statusCode: http.StatusUpgradeRequired,
			body:       `{"error":"CLI version 0.31.2 is below the minimum required version 0.32.0. Please upgrade"}`,
			wantErr:    "CLI version 0.31.2 is below the minimum required version 0.32.0. Please upgrade\nRun '" + buildinfo.BinaryName + " upgrade' to update",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var method, path, query, authorization, cliVersion string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method = r.Method
				path = r.URL.Path
				query = r.URL.RawQuery
				authorization = r.Header.Get("Authorization")
				cliVersion = r.Header.Get("X-Cli-Version")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(srv.Close)

			err := checkBlueprintPushPermission(
				context.Background(),
				srv.URL,
				AccountToken{Account: "acme", Token: "token"},
				"daily-driver",
				false,
			)

			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tt.wantErr)
			}
			assert.Equal(t, http.MethodPost, method)
			assert.Equal(t, "/api/v1/agents/acme/daily-driver/register", path)
			assert.Equal(t, "dryrun=true", query)
			assert.Equal(t, "Bearer token", authorization)
			assert.Equal(t, buildinfo.Version, cliVersion, "the dry run must carry the version so the server's minimum gate can refuse it before the build")
		})
	}
}

func TestBlueprintExists(t *testing.T) {
	tests := []struct {
		name         string
		statusCode   int
		body         string
		wantExists   bool
		wantArchived bool
		wantErr      bool
	}{
		{name: "200 means it exists", statusCode: http.StatusOK, body: `{}`, wantExists: true},
		{
			name: "200 with archived_at means it's archived", statusCode: http.StatusOK,
			body: `{"archived_at":"2026-01-01T00:00:00Z"}`, wantExists: true, wantArchived: true,
		},
		{name: "404 means it does not exist", statusCode: http.StatusNotFound, wantExists: false},
		{name: "403 is inconclusive", statusCode: http.StatusForbidden, wantErr: true},
		{name: "500 is inconclusive", statusCode: http.StatusInternalServerError, wantErr: true},
		{
			name:       "200 with a body that doesn't decode is an error, not a silent exists",
			statusCode: http.StatusOK, body: `not json`, wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				w.WriteHeader(tt.statusCode)
				if tt.body != "" {
					_, _ = w.Write([]byte(tt.body))
				}
			}))
			t.Cleanup(srv.Close)

			exists, archived, err := blueprintExists(context.Background(), srv.URL, AccountToken{Account: "acme", Token: "token"}, "my-agent", false)

			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantExists, exists)
			assert.Equal(t, tt.wantArchived, archived)
			assert.Equal(t, http.MethodGet, gotMethod)
			assert.Equal(t, "/api/v1/agents/acme/my-agent", gotPath)
		})
	}
}

// TestResolvePushName covers every branch of resolvePushName: a free name
// gets reserved outright, an existing one goes through untouched for the
// caller's own personal account or with --yes, and any other existing name
// is a plain error naming the conflict.
func TestResolvePushName(t *testing.T) {
	tests := []struct {
		name string
		// getStatus is the existence-check GET's response. getBody is its
		// body on a 200. createStatus is the create-shell POST's response,
		// consulted only when getStatus is 404 (blueprintExists reported
		// the name free).
		getStatus                int
		getBody                  string
		createStatus             int
		personalAccount          string
		yes                      bool
		wantWarning              bool
		wantArchiveWarning       bool
		wantErr                  string
		wantExistenceCheckFailed bool
	}{
		{name: "fresh name (404) is reserved by the create call and needs nothing further", getStatus: http.StatusNotFound, createStatus: http.StatusCreated},
		{
			name:      "fresh name (404) that a concurrent push just won (create 409) still proceeds silently in the personal namespace",
			getStatus: http.StatusNotFound, createStatus: http.StatusConflict, personalAccount: "acme",
		},
		{
			name:      "fresh name (404) that a concurrent push just won (create 409) still proceeds silently with --yes",
			getStatus: http.StatusNotFound, createStatus: http.StatusConflict, yes: true,
		},
		{
			name:      "fresh name (404) whose reservation attempt fails outright aborts the push",
			getStatus: http.StatusNotFound, createStatus: http.StatusInternalServerError, wantErr: `failed to reserve "my-agent" in "acme"`,
		},
		{name: "existing name (200) in personal namespace proceeds silently", getStatus: http.StatusOK, getBody: `{}`, personalAccount: "acme"},
		{name: "existing name (200) at an org target with --yes proceeds silently", getStatus: http.StatusOK, getBody: `{}`, yes: true},
		{
			name: "archived existing name (200) in personal namespace warns, then proceeds", getStatus: http.StatusOK,
			getBody: `{"archived_at":"2026-01-01T00:00:00Z"}`, personalAccount: "acme", wantArchiveWarning: true,
		},
		{name: "inconclusive response (403) is treated as existing", getStatus: http.StatusForbidden, personalAccount: "acme", wantWarning: true},
		{name: "inconclusive response (500) is treated as existing", getStatus: http.StatusInternalServerError, yes: true, wantWarning: true},
		{
			name:      "existing name (200) at an org target with no --yes and no link is a plain conflict, not a prompt",
			getStatus: http.StatusOK, getBody: `{}`, personalAccount: "alice",
			wantErr: errBlueprintNameConflict("my-agent", "acme", false).Error(),
		},
		{
			name:      "archived existing name (200) at an org target with no --yes and no link is a conflict naming the archive, not a restore warning",
			getStatus: http.StatusOK, getBody: `{"archived_at":"2026-01-01T00:00:00Z"}`, personalAccount: "alice",
			wantErr: errBlueprintNameConflict("my-agent", "acme", true).Error(),
		},
		{
			name:                     "a failed check with nothing else authorizing the push stops instead of falling through to the conflict error",
			getStatus:                http.StatusInternalServerError,
			wantExistenceCheckFailed: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())

			var gotMethod, gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					gotMethod, gotPath = r.Method, r.URL.Path
					w.WriteHeader(tt.getStatus)
					if tt.getBody != "" {
						_, _ = w.Write([]byte(tt.getBody))
					}
					return
				}
				w.WriteHeader(tt.createStatus)
			}))
			t.Cleanup(srv.Close)

			var warnBuf bytes.Buffer
			got, err := resolvePushName(
				context.Background(), &warnBuf, srv.URL, AccountToken{Account: "acme", Token: "token"},
				"my-agent", tt.personalAccount, testSpecPath, tt.yes, false,
			)

			if tt.wantExistenceCheckFailed {
				_, _, existsErr := blueprintExists(context.Background(), srv.URL, AccountToken{Account: "acme", Token: "token"}, "my-agent", false)
				require.Error(t, existsErr)
				require.Error(t, err)
				assert.EqualError(t, err, errBlueprintExistenceCheckFailed("my-agent", "acme", existsErr).Error())
				assert.Empty(t, warnBuf.String(), "a failed check that stops the push has nothing to warn about")
				return
			}
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Empty(t, warnBuf.String(), "a conflict that stops the push has nothing to warn about")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "my-agent", got)
			assert.Equal(t, http.MethodGet, gotMethod)
			assert.Equal(t, "/api/v1/agents/acme/my-agent", gotPath)
			switch {
			case tt.wantWarning:
				_, _, existsErr := blueprintExists(context.Background(), srv.URL, AccountToken{Account: "acme", Token: "token"}, "my-agent", false)
				require.Error(t, existsErr)
				assert.Contains(t, warnBuf.String(), msgBlueprintExistenceCheckInconclusive("my-agent", "acme", existsErr))
			case tt.wantArchiveWarning:
				assert.Contains(t, warnBuf.String(), msgBlueprintWillUnarchive("my-agent", "acme"))
			default:
				assert.Empty(t, warnBuf.String())
			}
		})
	}
}

// TestResolvePushNamePushLink covers the push-link short circuit: a repeat
// push for the same account and name a prior resolution already settled
// goes through without needing yes or a personal account, while a link for
// any other account or name is still a plain conflict — proving the match
// requires both fields, not just a link's presence. The existence check
// itself still runs every time (asserted via getCalls), so a blueprint
// deleted and recreated server-side since the link was written is still
// re-validated rather than blindly trusted. resolvePushName never writes
// the link itself (that's runPush's job, after permission is actually
// granted — see TestRunPushDoesNotPersistTheLinkWhenPermissionCheckFails),
// so this only covers the read side.
func TestResolvePushNamePushLink(t *testing.T) {
	tests := []struct {
		name         string
		existingLink *pushLink
		yes          bool
		wantConflict bool
	}{
		{name: "no link needs yes to avoid a conflict error", yes: true},
		{
			name:         "a link for a different name is still a conflict without yes",
			existingLink: &pushLink{Account: "acme", Name: "other-agent"},
			wantConflict: true,
		},
		{
			name:         "a link for a different account is still a conflict without yes",
			existingLink: &pushLink{Account: "other-org", Name: "my-agent"},
			wantConflict: true,
		},
		{
			name:         "a matching link resolves on its own, without yes",
			existingLink: &pushLink{Account: "acme", Name: "my-agent"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			if tt.existingLink != nil {
				writePushLink(testSpecPath, tt.existingLink.Account, tt.existingLink.Name)
			}

			getCalls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					getCalls++
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{}`))
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srv.Close)

			var warnBuf bytes.Buffer
			got, err := resolvePushName(
				context.Background(), &warnBuf, srv.URL, AccountToken{Account: "acme", Token: "token"},
				"my-agent", "", testSpecPath, tt.yes, false,
			)

			assert.Equal(t, 1, getCalls, "the existence check always runs, link or not")
			if tt.wantConflict {
				assert.EqualError(t, err, errBlueprintNameConflict("my-agent", "acme", false).Error(),
					"only a link for this exact account and name skips the conflict check")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "my-agent", got)
		})
	}
}

// TestResolvePushNamePushLinkSelfHealsAfterServerSideDeletion covers the
// case the all-or-nothing short circuit would have missed: the linked name
// no longer exists (deleted server-side since the link was written), so
// resolution must still fall into the create path and reserve it, rather
// than trusting the stale link and skipping that.
func TestResolvePushNamePushLinkSelfHealsAfterServerSideDeletion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writePushLink(testSpecPath, "acme", "my-agent")

	var gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotMethod = r.Method
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	var warnBuf bytes.Buffer
	got, err := resolvePushName(
		context.Background(), &warnBuf, srv.URL, AccountToken{Account: "acme", Token: "token"},
		"my-agent", "", testSpecPath, false, false,
	)

	require.NoError(t, err)
	assert.Equal(t, "my-agent", got)
	assert.Equal(t, http.MethodPost, gotMethod, "a linked but now-missing name must still be reserved via createBlueprintShell")
}

// TestRunPushDoesNotPersistTheLinkWhenPermissionCheckFails covers the
// regression a premature write would cause: a rejected permission check
// must leave no link behind, or a retry would see a match and skip straight
// past the name-conflict check for the same rejected target, every time,
// until the user deletes the state file by hand. Combined with
// TestResolvePushNamePushLink's "no link" case (proving a missing link
// falls through to the normal check), this closes the loop: after a
// denial, the next attempt behaves exactly as if no push had happened here
// before.
func TestRunPushDoesNotPersistTheLinkWhenPermissionCheckFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	specPath := filepath.Join(t.TempDir(), "astropods.yml")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"authorization denied","code":"AUTHORIZATION_DENIED","action":"blueprint:create","details":"Your access does not grant blueprint:create."}`))
	}))
	t.Cleanup(srv.Close)
	pushServerURLOverride = srv.URL
	t.Cleanup(func() { pushServerURLOverride = "" })

	err := runPush(
		context.Background(), io.Discard, io.Discard,
		AccountToken{Account: "acme", Token: "token"},
		PushPipelineConfig{SpecPath: specPath, AgentName: "daily-driver"},
	)

	require.Error(t, err)
	assert.Nil(t, readPushLink(specPath), "a rejected permission check must not leave a link behind")
}

// TestRunPushPersistsTheLinkOncePermissionIsGranted covers the positive
// side of the same ordering: once checkBlueprintPushPermission actually
// allows the push, the link is written — proven by making the permission
// check pass and then letting the pipeline fail at ParseSpec (SpecPath
// deliberately names a file that doesn't exist), so the write is observed
// without needing to mock a real build.
func TestRunPushPersistsTheLinkOncePermissionIsGranted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	specPath := filepath.Join(t.TempDir(), "astropods.yml")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	pushServerURLOverride = srv.URL
	t.Cleanup(func() { pushServerURLOverride = "" })

	err := runPush(
		context.Background(), io.Discard, io.Discard,
		AccountToken{Account: "acme", Token: "token"},
		PushPipelineConfig{SpecPath: specPath, AgentName: "daily-driver"},
	)
	require.Error(t, err, "ParseSpec is expected to fail on the missing file, after the link write")

	link := readPushLink(specPath)
	require.NotNil(t, link)
	assert.Equal(t, pushLink{Account: "acme", Name: "daily-driver"}, *link)
}

func TestCreateBlueprintShell(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		wantErr    string
	}{
		{name: "201 reserves the name", statusCode: http.StatusCreated},
		{name: "409 reports it already exists", statusCode: http.StatusConflict, wantErr: errBlueprintAlreadyExists.Error()},
		{name: "unexpected status aborts with a clear error", statusCode: http.StatusInternalServerError, wantErr: `failed to reserve "my-agent" in "acme"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotMethod, gotPath string
			var gotBody map[string]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.WriteHeader(tt.statusCode)
			}))
			t.Cleanup(srv.Close)

			err := createBlueprintShell(context.Background(), srv.URL, AccountToken{Account: "acme", Token: "token"}, "my-agent", false)

			assert.Equal(t, http.MethodPost, gotMethod)
			assert.Equal(t, "/api/v1/agents/acme", gotPath)
			assert.Equal(t, map[string]string{"name": "my-agent"}, gotBody)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestRunPush_PermissionDenialStopsBeforeThePipeline(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"authorization denied","code":"AUTHORIZATION_DENIED","action":"blueprint:create","details":"Your access does not grant blueprint:create."}`))
	}))
	t.Cleanup(srv.Close)
	pushServerURLOverride = srv.URL
	t.Cleanup(func() { pushServerURLOverride = "" })

	var out bytes.Buffer
	err := runPush(
		context.Background(),
		&out,
		io.Discard,
		AccountToken{Account: "acme", Token: "token"},
		PushPipelineConfig{
			SpecPath:  filepath.Join(t.TempDir(), "missing.yml"),
			AgentName: "daily-driver",
		},
	)

	require.EqualError(t, err, "Your access does not grant blueprint:create.")
	assert.Equal(t, 1, requests)
	assert.NotContains(t, out.String(), "Pushing")
}

func TestRegisterAgent_PermissionRaceIsActionable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"authorization denied","code":"AUTHORIZATION_DENIED","action":"blueprint:edit","details":"Your access does not grant blueprint:edit."}`))
	}))
	t.Cleanup(srv.Close)

	err := registerAgentWithServer(
		context.Background(),
		srv.URL,
		"daily-driver",
		"build-id",
		"registry.example.com/acme",
		"spec: blueprint/v1",
		"",
		nil,
		nil,
		"private",
		false,
		true,
		"acme",
		gitmetadata.Metadata{},
	)

	require.EqualError(t, err, "Your access does not grant blueprint:edit.")
}

func TestRegisterAgentWithServerSendsGitMetadataWhenAvailable(t *testing.T) {
	var received map[string]any
	var decodeErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeErr = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	err := registerAgentWithServer(
		context.Background(), srv.URL, "daily-driver", "build-id", "registry.example.com/acme",
		"spec: blueprint/v1", "", nil, nil, "private", false, true, "acme",
		gitmetadata.Metadata{
			CommitSHA:        "0123456789abcdef0123456789abcdef01234567",
			CommitMessage:    "feat: preserve git context\n\nCommit body",
			WorkingTreeDirty: true,
		},
	)

	require.NoError(t, err)
	require.NoError(t, decodeErr)
	assert.Equal(t, "0123456789abcdef0123456789abcdef01234567", received["commit_sha"])
	assert.Equal(t, "feat: preserve git context\n\nCommit body", received["commit_message"])
	assert.Equal(t, true, received["working_tree_dirty"])
}

func TestRegisterAgentWithServerUpgradeRequired(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "server sentence then the upgrade command",
			body:    `{"error":"CLI version 0.31.2 is below the minimum required version 0.32.0. Please upgrade"}`,
			wantErr: "registration failed: CLI version 0.31.2 is below the minimum required version 0.32.0. Please upgrade\nRun '" + buildinfo.BinaryName + " upgrade' to update",
		},
		{
			name:    "no server sentence names the running version",
			body:    `not json`,
			wantErr: "registration failed: CLI version " + buildinfo.Version + " is too old. Run '" + buildinfo.BinaryName + " upgrade' to update",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUpgradeRequired)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(srv.Close)

			err := registerAgentWithServer(
				context.Background(), srv.URL, "daily-driver", "build-id", "registry.example.com/acme",
				"spec: blueprint/v1", "", nil, nil, "private", false, true, "acme", gitmetadata.Metadata{},
			)

			require.EqualError(t, err, tt.wantErr)
		})
	}
}

func TestRegisterAgentWithServerOmitsUnavailableGitMetadata(t *testing.T) {
	var received map[string]any
	var decodeErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeErr = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	err := registerAgentWithServer(
		context.Background(), srv.URL, "daily-driver", "build-id", "registry.example.com/acme",
		"spec: blueprint/v1", "", nil, nil, "private", false, true, "acme",
		gitmetadata.Metadata{},
	)

	require.NoError(t, err)
	require.NoError(t, decodeErr)
	assert.NotContains(t, received, "commit_sha")
	assert.NotContains(t, received, "commit_message")
	assert.NotContains(t, received, "working_tree_dirty")
}

func TestRegisterAgentWithServerOmitsUnknownGitStatusButKeepsCommit(t *testing.T) {
	var received map[string]any
	var decodeErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeErr = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	err := registerAgentWithServer(
		context.Background(), srv.URL, "daily-driver", "build-id", "registry.example.com/acme",
		"spec: blueprint/v1", "", nil, nil, "private", false, true, "acme",
		gitmetadata.Metadata{
			CommitSHA:     "0123456789abcdef0123456789abcdef01234567",
			CommitMessage: "feat: incomplete provenance",
		},
	)

	require.NoError(t, err)
	require.NoError(t, decodeErr)
	assert.Equal(t, "0123456789abcdef0123456789abcdef01234567", received["commit_sha"])
	assert.Equal(t, "feat: incomplete provenance", received["commit_message"])
	assert.NotContains(t, received, "working_tree_dirty")
}

func TestRegisterAgentWithServerSendsVerifiedCleanGitStatus(t *testing.T) {
	var received map[string]any
	var decodeErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeErr = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	err := registerAgentWithServer(
		context.Background(), srv.URL, "daily-driver", "build-id", "registry.example.com/acme",
		"spec: blueprint/v1", "", nil, nil, "private", false, true, "acme",
		gitmetadata.Metadata{
			CommitSHA:              "0123456789abcdef0123456789abcdef01234567",
			CommitMessage:          "feat: clean build",
			WorkingTreeStatusKnown: true,
		},
	)

	require.NoError(t, err)
	require.NoError(t, decodeErr)
	assert.Equal(t, false, received["working_tree_dirty"])
}

const (
	quotaDetails = "Blueprints limit reached (5 of 5 used): Your account has reached its Blueprint limit. To continue, request a quota increase from Settings > Usage."
	planDetails  = "Custom domains are not included in your current plan. To access this feature, contact your account admin about upgrading your plan."
)

var registrationRefusals = []struct {
	name     string
	status   int
	body     string
	wantErr  string
	wantExit int
}{
	{
		name:     "quota limit shows the server sentence alone",
		status:   http.StatusPaymentRequired,
		body:     `{"code":"ENTITLEMENT_LIMIT_REACHED","details":"` + quotaDetails + `","error":"Limit reached","feature":"blueprints","limit":5,"usage":5}`,
		wantErr:  quotaDetails,
		wantExit: 1,
	},
	{
		name:     "feature outside the plan shows the server sentence alone",
		status:   http.StatusPaymentRequired,
		body:     `{"code":"FEATURE_NOT_IN_PLAN","details":"` + planDetails + `","error":"Feature not available","feature":"custom_domains","limit":0,"usage":0}`,
		wantErr:  planDetails,
		wantExit: 1,
	},
	{
		name:     "billing suspension keeps its block and exit code",
		status:   http.StatusPaymentRequired,
		body:     `{"code":"BILLING_SUSPENDED","error":"account suspended","action":"add_card","details":"This account has no payment method."}`,
		wantErr:  newAPIError(http.StatusPaymentRequired, []byte(`{"code":"BILLING_SUSPENDED","error":"account suspended","action":"add_card","details":"This account has no payment method."}`)).billingMessage(),
		wantExit: exitCodeBillingSuspended,
	},
	{
		name:     "uncoded body with only an error names the status once",
		status:   http.StatusPaymentRequired,
		body:     `{"error":"Limit reached"}`,
		wantErr:  errRegistrationFailed(errServerStatus(http.StatusPaymentRequired, "Limit reached")).Error(),
		wantExit: 1,
	},
	{
		name:     "uncoded body with details prefers the details",
		status:   http.StatusBadRequest,
		body:     `{"error":"invalid spec","details":"agent.image is required"}`,
		wantErr:  errRegistrationFailed(errServerStatus(http.StatusBadRequest, "agent.image is required")).Error(),
		wantExit: 1,
	},
	{
		name:     "non-JSON body is shown as text",
		status:   http.StatusBadGateway,
		body:     "upstream unavailable",
		wantErr:  errRegistrationFailed(errServerStatus(http.StatusBadGateway, "upstream unavailable")).Error(),
		wantExit: 1,
	},
	{
		name:     "JSON body without a sentence is not dumped",
		status:   http.StatusInternalServerError,
		body:     `{"trace_id":"abc"}`,
		wantErr:  errRegistrationFailed(errServerStatus(http.StatusInternalServerError, "")).Error(),
		wantExit: 1,
	},
}

func refusingServer(t *testing.T, status int, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	pushServerURLOverride = srv.URL
	t.Cleanup(func() { pushServerURLOverride = "" })
}

func assertSingleRegistrationMessage(t *testing.T, err error, wantErr string, wantExit int) {
	t.Helper()
	require.EqualError(t, err, wantErr)
	msg := err.Error()
	assert.LessOrEqual(t, strings.Count(msg, "registration failed"), 1, "the registration context must appear at most once: %q", msg)
	assert.LessOrEqual(t, strings.Count(strings.ToLower(msg), "limit reached"), 1, "the refusal must not repeat: %q", msg)
	assert.NotContains(t, msg, "map[", "a Go map must never reach the user")
	assert.NotContains(t, msg, "{", "raw JSON must never reach the user")
	assert.Equal(t, wantExit, exitCodeFor(err))
}

func TestRegisterAgentWithServer_RefusalIsReportedOnce(t *testing.T) {
	for _, tt := range registrationRefusals {
		t.Run(tt.name, func(t *testing.T) {
			refusingServer(t, tt.status, tt.body)

			err := registerAgentWithServer(context.Background(), pushBaseURL(), "daily-driver", "build-id",
				"registry.example.com/acme", "spec: blueprint/v1", "", nil, nil, "private", false, true, "acme", gitmetadata.Metadata{})

			assertSingleRegistrationMessage(t, err, tt.wantErr, tt.wantExit)
		})
	}
}

func TestPushPipelineRegister_RefusalIsReportedOnce(t *testing.T) {
	for _, tt := range registrationRefusals {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			writeAccountTestCredentials(t, accountTestCreds("alice"))
			refusingServer(t, tt.status, tt.body)
			var progress bytes.Buffer
			t.Cleanup(redirectProgress(&progress))

			p := NewPushPipeline(context.Background(), PushPipelineConfig{
				Account:      "alice",
				AgentName:    "daily-driver",
				RegistryHost: "registry.example.com",
			})
			err := p.Register().Err()

			assertSingleRegistrationMessage(t, err, tt.wantErr, tt.wantExit)
			assert.Equal(t, 1, strings.Count(progress.String(), "Registering agent with server..."), "the step must print once")
			assert.NotContains(t, progress.String(), "Response body", "the raw body must only print with --verbose")
		})
	}
}

func TestRegisterAgentWithServer_UnauthorizedSuggestsLogin(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "uncoded body",
			body:    `{"error":"invalid token"}`,
			wantErr: errRegistrationUnauthorized("invalid token").Error(),
		},
		{
			name:    "coded body",
			body:    `{"error":"unauthorized","code":"TOKEN_EXPIRED","details":"The token has expired."}`,
			wantErr: errRegistrationUnauthorized("The token has expired.").Error(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refusingServer(t, http.StatusUnauthorized, tt.body)

			err := registerAgentWithServer(context.Background(), pushBaseURL(), "daily-driver", "build-id",
				"registry.example.com/acme", "spec: blueprint/v1", "", nil, nil, "private", false, true, "acme", gitmetadata.Metadata{})

			require.EqualError(t, err, tt.wantErr)
			assert.NotContains(t, err.Error(), "{", "raw JSON must never reach the user")
		})
	}
}

func TestGenerateBuildID(t *testing.T) {
	id := generateBuildID()

	// Should be 8-char hex string
	if len(id) != 8 {
		t.Errorf("generateBuildID() length = %d, want 8", len(id))
	}

	hexRE := regexp.MustCompile(`^[a-f0-9]{8}$`)
	if !hexRE.MatchString(id) {
		t.Errorf("generateBuildID() = %q, want 8-char hex string", id)
	}

	// Two calls should produce different IDs (probabilistic but effectively guaranteed)
	id2 := generateBuildID()
	if id == id2 {
		t.Errorf("generateBuildID() produced same ID twice: %q", id)
	}
}

func TestPush_ExpiredCredentialsFailBeforeBuild(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	_ = os.Unsetenv(envvar.AccessToken)

	credsPath := filepath.Join(tmpDir, buildinfo.AppDirName, "credentials.json")
	if err := os.MkdirAll(filepath.Dir(credsPath), 0700); err != nil {
		t.Fatal(err)
	}
	creds := auth.Credentials{
		CurrentProfile: "default",
		Profiles: map[string]*auth.Profile{
			"default": {
				AccessToken:  "expired_token",
				RefreshToken: "",
				ExpiresAt:    time.Now().Add(-1 * time.Hour),
				User: &auth.StoredUser{
					ID:          "user-1",
					Email:       "test@example.com",
					AccountName: "testaccount",
					AccountID:   "acct-1",
				},
				Accounts: []auth.StoredAccount{
					{ID: "acct-1", Name: "testaccount", Type: "personal"},
				},
			},
		},
	}
	data, _ := json.Marshal(creds)
	if err := os.WriteFile(credsPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("spec: blueprint/v1\nname: test-agent\nmeta: {}\nagent:\n  image: test:latest\n"), 0600); err != nil {
		t.Fatal(err)
	}

	origDir, _ := os.Getwd()
	_ = os.Chdir(tmpDir)
	defer os.Chdir(origDir) //nolint:errcheck

	rootCmd.SetArgs([]string{"push", "test-agent"})
	err := rootCmd.Execute()

	if err == nil {
		t.Fatal("expected push to fail with expired credentials, got nil")
	}
	if !strings.Contains(err.Error(), msgFixSignIn()) {
		t.Errorf("expected a sign-in error, got: %s", err.Error())
	}
}

func TestRegisterAgent_PrintsServerHints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		resp := map[string]any{
			"message":  "Agent registered successfully",
			"account":  "testaccount",
			"name":     "test-agent",
			"build_id": "abc123",
			"hints":    []string{"No AGENT.md provided — add one next to your astropods.yml to make your agent more discoverable"},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("name: test-agent\nversion: 1.0.0\n"), 0600); err != nil {
		t.Fatal(err)
	}

	oldStderr := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w

	err := registerAgent(srv.URL, "test-agent", "abc123", "registry.example.com", specPath, "", "", "", false, true, "")

	w.Close()
	os.Stderr = oldStderr

	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	var buf [4096]byte
	n, _ := r.Read(buf[:])
	output := string(buf[:n])

	if !strings.Contains(output, "AGENT.md") {
		t.Errorf("expected hint about AGENT.md in stderr output, got: %q", output)
	}
}

func TestRegisterAgent_NoHintsWhenReadmePresent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		resp := map[string]any{
			"message":  "Agent registered successfully",
			"account":  "testaccount",
			"name":     "test-agent",
			"build_id": "abc123",
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("name: test-agent\nversion: 1.0.0\n"), 0600); err != nil {
		t.Fatal(err)
	}

	oldStderr := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w

	err := registerAgent(srv.URL, "test-agent", "abc123", "registry.example.com", specPath, "", "", "", false, true, "")

	w.Close()
	os.Stderr = oldStderr

	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}

	var buf [4096]byte
	n, _ := r.Read(buf[:])
	output := string(buf[:n])

	if strings.Contains(output, "AGENT.md") {
		t.Errorf("expected no hint about AGENT.md when readme is present, got: %q", output)
	}
}

func TestStripSecretDefaults(t *testing.T) {
	specObj := map[string]interface{}{
		"name": "test-agent",
		// Top-level inputs (map)
		"inputs": map[string]interface{}{
			"api_key": map[string]interface{}{
				"name": "API_KEY", "secret": true, "default": "sk-secret",
			},
			"log_level": map[string]interface{}{
				"name": "LOG_LEVEL", "default": "debug",
			},
		},
		// Agent inputs (list)
		"agent": map[string]interface{}{
			"image": "test:latest",
			"inputs": []interface{}{
				map[string]interface{}{"name": "AGENT_SECRET", "secret": true, "default": "agent-val"},
				map[string]interface{}{"name": "AGENT_PLAIN", "default": "plain-val"},
			},
		},
		// Model inputs (list)
		"models": map[string]interface{}{
			"llm": map[string]interface{}{
				"inputs": []interface{}{
					map[string]interface{}{"name": "MODEL_KEY", "secret": true, "default": "model-secret"},
				},
			},
		},
		// Provider variables (list)
		"providers": map[string]interface{}{
			"anthropic": map[string]interface{}{
				"scope": []interface{}{"models"},
				"variables": []interface{}{
					map[string]interface{}{"name": "ANTHROPIC_API_KEY", "secret": true, "default": "sk-ant-test"},
					map[string]interface{}{"name": "ANTHROPIC_ORG", "default": "org-123"},
				},
			},
		},
	}

	spec.StripSecretDefaults(specObj)

	// Secret input default should be stripped
	apiKey := specObj["inputs"].(map[string]interface{})["api_key"].(map[string]interface{})
	if _, ok := apiKey["default"]; ok {
		t.Error("secret input API_KEY should have default stripped")
	}

	// Non-secret input default should be preserved
	logLevel := specObj["inputs"].(map[string]interface{})["log_level"].(map[string]interface{})
	if logLevel["default"] != "debug" {
		t.Error("non-secret LOG_LEVEL default should be preserved")
	}

	// Agent secret input stripped
	agentInputs := specObj["agent"].(map[string]interface{})["inputs"].([]interface{})
	if _, ok := agentInputs[0].(map[string]interface{})["default"]; ok {
		t.Error("agent secret input should have default stripped")
	}
	// Agent non-secret preserved
	if agentInputs[1].(map[string]interface{})["default"] != "plain-val" {
		t.Error("agent non-secret input default should be preserved")
	}

	// Model secret input stripped
	modelInputs := specObj["models"].(map[string]interface{})["llm"].(map[string]interface{})["inputs"].([]interface{})
	if _, ok := modelInputs[0].(map[string]interface{})["default"]; ok {
		t.Error("model secret input should have default stripped")
	}

	// Provider secret variable stripped
	provVars := specObj["providers"].(map[string]interface{})["anthropic"].(map[string]interface{})["variables"].([]interface{})
	if _, ok := provVars[0].(map[string]interface{})["default"]; ok {
		t.Error("provider secret variable should have default stripped")
	}
	// Provider non-secret variable preserved
	if provVars[1].(map[string]interface{})["default"] != "org-123" {
		t.Error("provider non-secret variable default should be preserved")
	}
}

// TestPush_InvalidSpecFailsBeforeAuth asserts that a spec which fails validation
// causes push to exit with a validation error, not an authentication error,
// even when credentials are missing. This locks in the ordering guarantee that
// validation runs before auth/build/push.
func TestPush_InvalidSpecFailsBeforeAuth(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	_ = os.Unsetenv(envvar.AccessToken)

	// No credentials file — if validation weren't first, push would fail with "not authenticated".
	// Spec is missing required top-level `agent`, so validation must fail first.
	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("spec: blueprint/v1\nname: test-agent\n"), 0600); err != nil {
		t.Fatal(err)
	}

	origDir, _ := os.Getwd()
	_ = os.Chdir(tmpDir)
	defer os.Chdir(origDir) //nolint:errcheck

	var err error
	_ = captureStdout(t, func() {
		rootCmd.SetArgs([]string{"push", "test-agent"})
		err = rootCmd.Execute()
	})

	if err == nil {
		t.Fatal("expected push to fail, got nil")
	}
	if !strings.Contains(err.Error(), "validation failed") {
		t.Errorf("expected validation failure, got: %s", err.Error())
	}
	if strings.Contains(err.Error(), "not authenticated") || strings.Contains(err.Error(), "authentication failed") {
		t.Errorf("validation should have failed before auth check, got auth error: %s", err.Error())
	}
}

func TestPush_StaleRefreshTokenFailBeforeBuild(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	_ = os.Unsetenv(envvar.AccessToken)

	credsPath := filepath.Join(tmpDir, buildinfo.AppDirName, "credentials.json")
	if err := os.MkdirAll(filepath.Dir(credsPath), 0700); err != nil {
		t.Fatal(err)
	}
	creds := auth.Credentials{
		CurrentProfile: "default",
		Profiles: map[string]*auth.Profile{
			"default": {
				AccessToken:  "expired_token",
				RefreshToken: "stale_refresh_token",
				ExpiresAt:    time.Now().Add(-1 * time.Hour),
				User: &auth.StoredUser{
					ID:          "user-1",
					Email:       "test@example.com",
					AccountName: "testaccount",
					AccountID:   "acct-1",
				},
				Accounts: []auth.StoredAccount{
					{ID: "acct-1", Name: "testaccount", Type: "personal"},
				},
			},
		},
	}
	data, _ := json.Marshal(creds)
	if err := os.WriteFile(credsPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("spec: blueprint/v1\nname: test-agent\nmeta: {}\nagent:\n  image: test:latest\n"), 0600); err != nil {
		t.Fatal(err)
	}

	origDir, _ := os.Getwd()
	_ = os.Chdir(tmpDir)
	defer os.Chdir(origDir) //nolint:errcheck

	rootCmd.SetArgs([]string{"push", "test-agent"})
	err := rootCmd.Execute()

	if err == nil {
		t.Fatal("expected push to fail with stale refresh token, got nil")
	}
	if !strings.Contains(err.Error(), msgFixSignIn()) {
		t.Errorf("expected a sign-in error, got: %s", err.Error())
	}
}

func TestSplitAgentName(t *testing.T) {
	tests := []struct {
		name            string
		input           string
		expectedAccount string
		expectedName    string
	}{
		{
			name:            "bare name",
			input:           "my-agent",
			expectedAccount: "",
			expectedName:    "my-agent",
		},
		{
			name:            "org-scoped name",
			input:           "@my-org/my-agent",
			expectedAccount: "my-org",
			expectedName:    "my-agent",
		},
		{
			name:            "org with complex agent name",
			input:           "@acme-corp/data-pipeline-v2",
			expectedAccount: "acme-corp",
			expectedName:    "data-pipeline-v2",
		},
		{
			name:            "@ without slash treated as bare name",
			input:           "@justname",
			expectedAccount: "",
			expectedName:    "@justname",
		},
		{
			name:            "@ with trailing slash treated as bare name",
			input:           "@org/",
			expectedAccount: "",
			expectedName:    "@org/",
		},
		{
			name:            "@ with leading slash treated as bare name",
			input:           "@/name",
			expectedAccount: "",
			expectedName:    "@/name",
		},
		{
			name:            "no @ with slash is bare name",
			input:           "org/name",
			expectedAccount: "",
			expectedName:    "org/name",
		},
		{
			name:            "empty string",
			input:           "",
			expectedAccount: "",
			expectedName:    "",
		},
		{
			name:            "just @",
			input:           "@",
			expectedAccount: "",
			expectedName:    "@",
		},
		{
			name:            "multiple slashes picks first",
			input:           "@org/name/extra",
			expectedAccount: "org",
			expectedName:    "name/extra",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account, name := spec.SplitAgentName(tt.input)
			if account != tt.expectedAccount {
				t.Errorf("SplitAgentName(%q) account = %q, want %q", tt.input, account, tt.expectedAccount)
			}
			if name != tt.expectedName {
				t.Errorf("SplitAgentName(%q) name = %q, want %q", tt.input, name, tt.expectedName)
			}
		})
	}
}

func TestRegisterAgent_UsesFreshAccountToken(t *testing.T) {
	var receivedAuthHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuthHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		resp := map[string]any{
			"message":  "Agent registered successfully",
			"account":  "my-org",
			"name":     "test-agent",
			"build_id": "abc123",
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	_ = os.Unsetenv(envvar.AccessToken)

	writeAccountTestCredentials(t, &auth.Credentials{
		CurrentProfile: "default",
		Profiles: map[string]*auth.Profile{
			"default": {
				AccessToken:    authTestJWT(time.Now().Add(-10 * time.Minute)),
				RefreshToken:   "valid_refresh_token",
				ExpiresAt:      time.Now().Add(1 * time.Hour),
				CurrentAccount: "my-org",
				User: &auth.StoredUser{
					ID:          "user-1",
					Email:       "test@example.com",
					AccountName: "my-org",
					AccountID:   "acct-org",
				},
				Accounts: []auth.StoredAccount{
					{ID: "acct-org", Name: "my-org", Type: "organization", OrganizationID: "org_workos_123"},
				},
			},
		},
	})

	workos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(auth.TokenResponse{
			AccessToken:  "org-scoped-jwt-token",
			RefreshToken: "new_refresh_token",
			ExpiresIn:    3600,
			TokenType:    "Bearer",
		})
	}))
	defer workos.Close()
	auth.SetWorkOSBaseURLOverride(workos.URL)
	t.Cleanup(func() { auth.SetWorkOSBaseURLOverride("") })

	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("name: test-agent\nversion: 1.0.0\n"), 0600); err != nil {
		t.Fatal(err)
	}

	err := registerAgent(srv.URL, "test-agent", "abc123", "registry.example.com/my-org", specPath, "", "", "", false, false, "my-org")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expectedAuth := "Bearer org-scoped-jwt-token"
	if receivedAuthHeader != expectedAuth {
		t.Errorf("expected Authorization header %q, got %q", expectedAuth, receivedAuthHeader)
	}
}

func TestRegisterAgent_UsesAccountFromRegistryPath(t *testing.T) {
	var receivedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"message": "ok"})
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("name: test-agent\nversion: 1.0.0\n"), 0600); err != nil {
		t.Fatal(err)
	}

	err := registerAgent(srv.URL, "my-agent", "abc123", "registry.example.com/my-org", specPath, "", "", "", false, true, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expectedPath := "/api/v1/agents/my-org/my-agent/register"
	if receivedPath != expectedPath {
		t.Errorf("expected URL path %q, got %q", expectedPath, receivedPath)
	}
}

func TestRegisterAgent_SendsPrivateVisibility(t *testing.T) {
	var receivedBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&receivedBody) //nolint:errcheck
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"message": "ok"}) //nolint:errcheck
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("spec: blueprint/v1\nname: test-agent\nagent:\n  image: test:latest\n"), 0600); err != nil {
		t.Fatal(err)
	}

	err := registerAgent(srv.URL, "test-agent", "abc123", "registry.example.com/testuser", specPath, "abc123", "", "private", false, true, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if receivedBody["visibility"] != "private" {
		t.Errorf("expected visibility 'private', got %q", receivedBody["visibility"])
	}
}

func TestRegisterAgent_SendsPublicVisibility(t *testing.T) {
	var receivedBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&receivedBody) //nolint:errcheck
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"message": "ok"}) //nolint:errcheck
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("spec: blueprint/v1\nname: test-agent\nagent:\n  image: test:latest\n"), 0600); err != nil {
		t.Fatal(err)
	}

	err := registerAgent(srv.URL, "test-agent", "abc123", "registry.example.com/testuser", specPath, "abc123", "", "public", false, true, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if receivedBody["visibility"] != "public" {
		t.Errorf("expected visibility 'public', got %q", receivedBody["visibility"])
	}
}

func TestGetAgentFromServer_ReturnsVisibility(t *testing.T) {
	tests := []struct {
		name               string
		responseBody       map[string]any
		statusCode         int
		expectedExists     bool
		expectedVisibility string
	}{
		{
			name:               "public agent",
			statusCode:         http.StatusOK,
			responseBody:       map[string]any{"visibility": "public"},
			expectedExists:     true,
			expectedVisibility: "public",
		},
		{
			name:               "private agent",
			statusCode:         http.StatusOK,
			responseBody:       map[string]any{"visibility": "private"},
			expectedExists:     true,
			expectedVisibility: "private",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.statusCode)
				if tt.responseBody != nil {
					json.NewEncoder(w).Encode(tt.responseBody) //nolint:errcheck
				}
			}))
			defer srv.Close()

			info := getAgentFromServer(context.Background(), srv.URL, "testaccount", "test-agent", true)

			if info.Exists != tt.expectedExists {
				t.Errorf("Exists = %v, want %v", info.Exists, tt.expectedExists)
			}
			if info.Visibility != tt.expectedVisibility {
				t.Errorf("Visibility = %q, want %q", info.Visibility, tt.expectedVisibility)
			}
		})
	}
}

func TestVisibilityNeedsConfirm(t *testing.T) {
	tests := []struct {
		name          string
		pushPublic    bool
		pushPrivate   bool
		serverExists  bool
		serverVis     string
		expectConfirm bool
		expectVis     string // resolved visibility after preservation logic
	}{
		{
			name:          "no flags, new agent — private, no confirm",
			serverExists:  false,
			expectVis:     "private",
			expectConfirm: false,
		},
		{
			name:          "no flags, already private — private, no confirm",
			serverExists:  true,
			serverVis:     "private",
			expectVis:     "private",
			expectConfirm: false,
		},
		{
			name:          "no flags, already public — preserved public, no confirm",
			serverExists:  true,
			serverVis:     "public",
			expectVis:     "public",
			expectConfirm: false,
		},
		{
			name:          "--public, new agent — public, confirm",
			pushPublic:    true,
			serverExists:  false,
			expectVis:     "public",
			expectConfirm: true,
		},
		{
			name:          "--public, already public — public, no confirm",
			pushPublic:    true,
			serverExists:  true,
			serverVis:     "public",
			expectVis:     "public",
			expectConfirm: false,
		},
		{
			name:          "--public, was private — public, confirm",
			pushPublic:    true,
			serverExists:  true,
			serverVis:     "private",
			expectVis:     "public",
			expectConfirm: true,
		},
		{
			name:          "--private, was public — private, confirm",
			pushPrivate:   true,
			serverExists:  true,
			serverVis:     "public",
			expectVis:     "private",
			expectConfirm: true,
		},
		{
			name:          "--private, new agent — private, no confirm",
			pushPrivate:   true,
			serverExists:  false,
			expectVis:     "private",
			expectConfirm: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := agentServerInfo{Exists: tt.serverExists, Visibility: tt.serverVis}

			// Reproduce the production visibility resolution logic
			visibility := "private"
			if tt.pushPublic {
				visibility = "public"
			}
			if server.Exists && server.Visibility == "public" && !tt.pushPrivate {
				visibility = "public"
			}

			needsConfirm := (visibility == "public" && (!server.Exists || server.Visibility != "public")) ||
				(tt.pushPrivate && server.Exists && server.Visibility == "public")

			if visibility != tt.expectVis {
				t.Errorf("visibility = %q, want %q", visibility, tt.expectVis)
			}
			if needsConfirm != tt.expectConfirm {
				t.Errorf("needsConfirm = %v, want %v", needsConfirm, tt.expectConfirm)
			}
		})
	}
}

func TestVisibilityChangePromptPrivateWarnsAboutExistingDeployments(t *testing.T) {
	title, description := visibilityChangePrompt("public", "private")

	assert.Equal(t, "Make blueprint private?", title)
	assert.Equal(t, msgMakeBlueprintPrivateDescription("public"), description)
}

func TestTransformSpecForRegistry_UsesAgentName(t *testing.T) {
	tests := []struct {
		name         string
		specName     string
		agentName    string // the resolved name passed by the cobra handler
		expectedName string
	}{
		{
			name:         "org-scoped spec name: agentName is the stripped form",
			specName:     "@example/foobar",
			agentName:    "foobar",
			expectedName: "foobar",
		},
		{
			name:         "org-scoped spec name: agentName overrides stripped spec name",
			specName:     "@example/foobar",
			agentName:    "barbat",
			expectedName: "barbat",
		},
		{
			name:         "bare spec name: agentName matches spec",
			specName:     "my-agent",
			agentName:    "my-agent",
			expectedName: "my-agent",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			specObj := map[string]interface{}{
				"name": tt.specName,
				"agent": map[string]interface{}{
					"image": "existing:latest",
				},
			}

			result := spec.TransformSpecForRegistry(specObj, tt.agentName, func(imageName string) string {
				return fmt.Sprintf("registry.example.com/ns/%s:tag1", imageName)
			})

			gotName, ok := result["name"].(string)
			if !ok {
				t.Fatal("expected name to be a string")
			}
			if gotName != tt.expectedName {
				t.Errorf("TransformSpecForRegistry() name = %q, want %q", gotName, tt.expectedName)
			}
		})
	}
}

func TestPush_OrgScopedSpecName(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	_ = os.Unsetenv(envvar.AccessToken)

	credsPath := filepath.Join(tmpDir, buildinfo.AppDirName, "credentials.json")
	if err := os.MkdirAll(filepath.Dir(credsPath), 0700); err != nil {
		t.Fatal(err)
	}
	creds := auth.Credentials{
		CurrentProfile: "default",
		Profiles: map[string]*auth.Profile{
			"default": {
				AccessToken:  "valid_token",
				RefreshToken: "refresh_token",
				ExpiresAt:    time.Now().Add(1 * time.Hour),
				User: &auth.StoredUser{
					ID:          "user-1",
					Email:       "test@example.com",
					AccountName: "personal",
					AccountID:   "acct-1",
				},
				Accounts: []auth.StoredAccount{
					{ID: "acct-1", Name: "personal", Type: "personal"},
					{ID: "acct-2", Name: "my-org", Type: "organization", OrganizationID: "org_workos_123"},
				},
			},
		},
	}
	data, _ := json.Marshal(creds)
	if err := os.WriteFile(credsPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	// Spec with @org/name format — the push should resolve to org namespace
	specPath := filepath.Join(tmpDir, "astropods.yml")
	if err := os.WriteFile(specPath, []byte("spec: blueprint/v1\nname: \"@my-org/test-agent\"\nmeta: {}\nagent:\n  image: test:latest\n"), 0600); err != nil {
		t.Fatal(err)
	}

	origDir, _ := os.Getwd()
	_ = os.Chdir(tmpDir)
	defer os.Chdir(origDir) //nolint:errcheck

	// The spec has @my-org/test-agent but the logged-in account is personal; expect mismatch error
	rootCmd.SetArgs([]string{"push", "test-agent"})
	err := rootCmd.Execute()

	if err == nil {
		t.Fatal("expected push to fail with account mismatch, got nil")
	}
	if !strings.Contains(err.Error(), "does not match current account") {
		t.Errorf("expected account mismatch error, got: %s", err.Error())
	}
}

func TestPush_AllowAccountOverride(t *testing.T) {
	registerCalled := false
	var registration map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/register") {
			if r.URL.Query().Get("dryrun") == "true" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			registerCalled = true
			require.NoError(t, json.NewDecoder(r.Body).Decode(&registration))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"message": "ok"}) //nolint:errcheck
			return
		}
		// GET agent status — return 404 (new agent)
		if r.Method == http.MethodPost && !strings.HasSuffix(r.URL.Path, "/register") {
			// create-blueprint-shell: the name doesn't exist yet in any of these tests.
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	pushServerURLOverride = srv.URL
	t.Cleanup(func() { pushServerURLOverride = "" })

	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	_ = os.Unsetenv(envvar.AccessToken)

	// Standard creds: current account is "alice" (personal).
	writeAccountTestCredentials(t, accountTestCreds(""))

	// Spec references a different account (@acme-corp/test-agent).
	specPath := filepath.Join(tmpDir, "astropods.yml")
	specContent := "spec: blueprint/v1\nname: \"@acme-corp/test-agent\"\nmeta: {}\nagent:\n  image: test:latest\n"
	require.NoError(t, os.WriteFile(specPath, []byte(specContent), 0600))

	origDir, _ := os.Getwd()
	_ = os.Chdir(tmpDir)
	defer os.Chdir(origDir) //nolint:errcheck

	var err error
	out := captureStdout(t, func() {
		rootCmd.SetArgs([]string{"push", "test-agent", "--allow-account-override", "--no-build"})
		err = rootCmd.Execute()
	})

	require.NoError(t, err)
	assert.True(t, registerCalled, "expected /register endpoint to be called")
	assert.NotContains(t, registration, "commit_sha")
	assert.NotContains(t, registration, "commit_message")
	assert.NotContains(t, registration, "working_tree_dirty")
	assert.Contains(t, out, "overridden to current account", "expected account override warning in output")
}

// setupPushHomeAndSpec creates a temp HOME, writes credentials for currentAccount,
// writes an astropods.yml spec with the given agent name, and chdirs into the temp dir.
func setupPushHomeAndSpec(t *testing.T, currentAccount, specAgentName string) {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	_ = os.Unsetenv(envvar.AccessToken)

	writeAccountTestCredentials(t, accountTestCreds(currentAccount))

	specPath := filepath.Join(tmpDir, "astropods.yml")
	specContent := fmt.Sprintf("spec: blueprint/v1\nname: %q\nmeta: {}\nagent:\n  image: test:latest\n", specAgentName)
	require.NoError(t, os.WriteFile(specPath, []byte(specContent), 0600))

	origDir, _ := os.Getwd()
	t.Cleanup(func() { os.Chdir(origDir) }) //nolint:errcheck
	require.NoError(t, os.Chdir(tmpDir))
}

// resetPushFlags resets all push-command flags to their defaults and clears Changed.
func resetPushFlags(t *testing.T) {
	t.Helper()
	for _, name := range []string{"visibility", "no-build", "allow-dirty", "yes", "allow-account-override", "file", "json"} {
		if f := blueprintPushCmd.Flags().Lookup(name); f != nil {
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		}
	}
}

func TestReusableBuildFlagsAreNotRegistered(t *testing.T) {
	assert.Nil(t, blueprintPushCmd.Flags().Lookup("build-id"))
	assert.Nil(t, blueprintBuildCmd.Flags().Lookup("json"))
	command, _, err := rootCmd.Find([]string{"build"})
	require.NoError(t, err)
	assert.Nil(t, command.Flags().Lookup("json"))
}

func TestRunBlueprintPush_AccountMismatchErrorIsActionableNotMisleading(t *testing.T) {
	setupPushHomeAndSpec(t, "alice", "@acme-corp/my-agent")
	resetPushFlags(t)

	blueprintPushCmd.SetContext(context.Background())
	err := runBlueprintPush(blueprintPushCmd, []string{"my-agent"})

	require.EqualError(t, err, errAccountMismatch("acme-corp", "alice").Error())
}

func TestRunBlueprintPush(t *testing.T) {
	tests := []struct {
		name           string
		specName       string   // spec agent name (bare or @org/name)
		args           []string // positional args (name override)
		allowOverride  bool
		yes            bool
		visibility     Visibility
		wantErr        error
		wantOutput     []string // must appear in cmd output
		wantNoOutput   []string // must not appear in cmd output
		wantRegistered string   // name delivered to /register; empty if error expected
	}{
		// Bare spec name, no arg — name comes from spec.
		{
			name:           "bare spec no arg",
			specName:       "my-agent",
			wantRegistered: "my-agent",
		},
		// Org-scoped spec, account matches org prefix, no arg — bare name used, no warning.
		{
			name:           "org-scoped spec matching account no arg",
			specName:       "@alice/my-agent",
			wantNoOutput:   []string{"overridden"},
			wantRegistered: "my-agent",
		},
		// Org-scoped spec, account mismatches, no arg, no override — error returned.
		{
			name:     "org-scoped spec mismatch no arg no override",
			specName: "@acme-corp/my-agent",
			wantErr:  errAccountMismatch("acme-corp", "alice"),
		},
		// Org-scoped spec, account mismatches, no arg, override flag — account warning only, spec bare name registered.
		{
			name:           "org-scoped spec mismatch no arg with override",
			specName:       "@acme-corp/my-agent",
			allowOverride:  true,
			wantOutput:     []string{`spec account "acme-corp" overridden to current account "alice"`},
			wantNoOutput:   []string{`spec name`},
			wantRegistered: "my-agent",
		},
		// Arg matches spec bare name — no override warning emitted.
		{
			name:           "arg matches spec name no warning",
			specName:       "my-agent",
			args:           []string{"my-agent"},
			wantNoOutput:   []string{"overridden"},
			wantRegistered: "my-agent",
		},
		// Arg differs from spec bare name — name override warning, arg name registered.
		{
			name:           "arg overrides spec name",
			specName:       "my-agent",
			args:           []string{"new-name"},
			wantOutput:     []string{`spec name "my-agent" overridden to "new-name"`},
			wantRegistered: "new-name",
		},
		// Arg present, spec has mismatching org, no override — error before name resolution.
		{
			name:     "arg with account mismatch no override",
			specName: "@acme-corp/my-agent",
			args:     []string{"my-agent"},
			wantErr:  errAccountMismatch("acme-corp", "alice"),
		},
		// Arg differs from spec AND account mismatches with override — both warnings, arg name registered.
		{
			name:          "arg overrides name and account with override",
			specName:      "@acme-corp/my-agent",
			args:          []string{"fooo"},
			allowOverride: true,
			wantOutput: []string{
				`spec account "acme-corp" overridden to current account "alice"`,
				`spec name "my-agent" overridden to "fooo"`,
			},
			wantRegistered: "fooo",
		},
		// --yes skips the visibility confirmation prompt for a public push.
		{
			name:           "yes flag skips public visibility confirmation",
			specName:       "my-agent",
			visibility:     VisibilityPublic,
			yes:            true,
			wantRegistered: "my-agent",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var registeredName string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/register") {
					if r.URL.Query().Get("dryrun") == "true" {
						w.WriteHeader(http.StatusNoContent)
						return
					}
					parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/register"), "/")
					registeredName = parts[len(parts)-1]
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusCreated)
					json.NewEncoder(w).Encode(map[string]any{"message": "ok"}) //nolint:errcheck
					return
				}
				if r.Method == http.MethodPost && !strings.HasSuffix(r.URL.Path, "/register") {
					// create-blueprint-shell: the name doesn't exist yet in any of these tests.
					w.WriteHeader(http.StatusCreated)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()
			pushServerURLOverride = srv.URL
			t.Cleanup(func() { pushServerURLOverride = "" })

			setupPushHomeAndSpec(t, "", tt.specName)

			resetPushFlags(t)
			require.NoError(t, blueprintPushCmd.Flags().Set("no-build", "true"))
			if tt.allowOverride {
				require.NoError(t, blueprintPushCmd.Flags().Set("allow-account-override", "true"))
			}
			if tt.yes {
				require.NoError(t, blueprintPushCmd.Flags().Set("yes", "true"))
			}
			if tt.visibility != "" {
				require.NoError(t, blueprintPushCmd.Flags().Set("visibility", string(tt.visibility)))
			}

			buf := &bytes.Buffer{}
			blueprintPushCmd.SetOut(buf)
			t.Cleanup(func() { blueprintPushCmd.SetOut(nil) })
			blueprintPushCmd.SetContext(context.Background())

			err := runBlueprintPush(blueprintPushCmd, tt.args)

			if tt.wantErr != nil {
				require.EqualError(t, err, tt.wantErr.Error())
			} else {
				require.NoError(t, err)
			}

			out := buf.String()
			for _, s := range tt.wantOutput {
				assert.Contains(t, out, s)
			}
			for _, s := range tt.wantNoOutput {
				assert.NotContains(t, out, s)
			}
			if tt.wantRegistered != "" {
				assert.Equal(t, tt.wantRegistered, registeredName)
			}
		})
	}
}

func TestFindAgentReadme(t *testing.T) {
	tests := []struct {
		name     string
		filename string // readme file to create; "" means none
		mkdir    string // directory to create (to verify dirs are skipped)
		want     bool   // whether a match is expected
	}{
		{name: "canonical uppercase", filename: "AGENT.md", want: true},
		{name: "all lowercase", filename: "agent.md", want: true},
		{name: "mixed case", filename: "Agent.md", want: true},
		{name: "uppercase extension", filename: "agent.MD", want: true},
		{name: "missing", want: false},
		{name: "unrelated file", filename: "README.md", want: false},
		{name: "directory matching name is ignored", mkdir: "AGENT.md", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.filename != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, tt.filename), []byte("body"), 0o600))
			}
			if tt.mkdir != "" {
				require.NoError(t, os.Mkdir(filepath.Join(dir, tt.mkdir), 0o755))
			}

			got := findAgentReadme(dir)
			if tt.want {
				require.NotEmpty(t, got)
				assert.Equal(t, tt.filename, filepath.Base(got))
			} else {
				assert.Empty(t, got)
			}
		})
	}
}

func TestWritePushResultCarriesTheBuildID(t *testing.T) {
	// The build ID is the whole point: without it a caller has to scrape the
	// tag out of the ANSI success box to redeploy what it just pushed.
	buf := &bytes.Buffer{}
	require.NoError(t, writePushResult(buf, "testaccount", "weather-agent", "b70f7e77", "private"))

	var got pushResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	assert.Equal(t, pushResult{
		Account:    "testaccount",
		Name:       "weather-agent",
		BuildID:    "b70f7e77",
		Visibility: "private",
	}, got)
}

func TestWritePushResultIsParseableOnItsOwn(t *testing.T) {
	buf := &bytes.Buffer{}
	require.NoError(t, writePushResult(buf, "acct", "agent", "deadbeef", ""))

	// No ANSI, no banner: the stream has to survive a pipe into jq.
	out := buf.String()
	assert.NotContains(t, out, "\033[")
	assert.NotContains(t, out, "Pushed successfully")

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "deadbeef", got["build_id"])
	assert.NotContains(t, got, "visibility", "an unresolved visibility is omitted, not empty-stringed")
}

func TestRedirectProgressRestoresPreviousDestination(t *testing.T) {
	original := progressOut
	buf := &bytes.Buffer{}

	restore := redirectProgress(buf)
	printStep("Building images")
	restore()

	assert.Contains(t, stripANSI(buf.String()), "Building images")
	assert.Equal(t, original, progressOut, "progress destination must be restored")
}

func TestRunBlueprintPushJSONKeepsStdoutToTheResultObject(t *testing.T) {
	// The contract --json sells is `ast push --json | jq -r .build_id`, so every
	// human line has to leave stdout, including the name-override warning that
	// prints before the pipeline starts.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/register") {
			if r.URL.Query().Get("dryrun") == "true" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"message": "ok"}) //nolint:errcheck
			return
		}
		if r.Method == http.MethodPost && !strings.HasSuffix(r.URL.Path, "/register") {
			// create-blueprint-shell: the name doesn't exist yet in any of these tests.
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	pushServerURLOverride = srv.URL
	t.Cleanup(func() { pushServerURLOverride = "" })

	setupPushHomeAndSpec(t, "alice", "spec-name")
	resetPushFlags(t)
	for _, name := range []string{"json", "no-build", "yes"} {
		require.NoError(t, blueprintPushCmd.Flags().Set(name, "true"))
	}

	var stdout, stderr bytes.Buffer
	blueprintPushCmd.SetOut(&stdout)
	blueprintPushCmd.SetErr(&stderr)
	t.Cleanup(func() {
		blueprintPushCmd.SetOut(nil)
		blueprintPushCmd.SetErr(nil)
	})
	blueprintPushCmd.SetContext(context.Background())

	require.NoError(t, runBlueprintPush(blueprintPushCmd, []string{"renamed-agent"}))

	// Unmarshal rejects trailing data, so this passing means stdout carried the
	// result object and nothing else.
	var got pushResult
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, "renamed-agent", got.Name)
	assert.Equal(t, "alice", got.Account)
	assert.NotEmpty(t, got.BuildID)
	assert.NotContains(t, stdout.String(), "\033[", "no ANSI may reach the piped stream")

	human := stripANSI(stderr.String())
	assert.Contains(t, human, `spec name "spec-name" overridden to "renamed-agent"`)
	assert.Contains(t, human, "Pushing")
}

// ingestKeyServer answers the agent read with agentType and the key list with
// keys active keys, and counts the key reads.
func ingestKeyServer(t *testing.T, agentType string, keys int, keyReads *int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/agents/acme/my-agent":
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "my-agent", "agent_type": agentType})
		case "/api/v1/agents/acme/my-agent/ingest-keys":
			*keyReads++
			list := make([]map[string]any, keys)
			for i := range list {
				list[i] = map[string]any{"id": fmt.Sprintf("key-%d", i), "name": "k", "token_prefix": "ak_"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": list})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The first push of an external agent makes it hosted, and the server then
// revokes its ingest keys, so the push warns first.
func TestWarnIngestKeysRevoked(t *testing.T) {
	for _, tc := range []struct {
		name      string
		agentType string
		keys      int
		want      string
		keyReads  int
	}{
		{"external with keys", "external", 2, "This revokes 2 ingest keys,", 1},
		{"external with one key", "external", 1, "This revokes 1 ingest key,", 1},
		{"external with no active key", "external", 0, "", 1},
		{"hosted agent", "hosted", 3, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var keyReads int
			srv := ingestKeyServer(t, tc.agentType, tc.keys, &keyReads)
			var warn bytes.Buffer
			warnIngestKeysRevoked(context.Background(), &warn, srv.URL, AccountToken{Account: "acme", Token: "token"}, "my-agent", false)
			if tc.want == "" && warn.Len() != 0 {
				t.Errorf("warning = %q, want none", warn.String())
			}
			if tc.want != "" && !strings.Contains(warn.String(), tc.want) {
				t.Errorf("warning = %q, want it to contain %q", warn.String(), tc.want)
			}
			if keyReads != tc.keyReads {
				t.Errorf("key reads = %d, want %d: only an external agent's keys are read", keyReads, tc.keyReads)
			}
		})
	}
}

// A failed read never blocks the push and prints no warning.
func TestWarnIngestKeysRevokedIsSilentWhenTheReadFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	var warn bytes.Buffer
	warnIngestKeysRevoked(context.Background(), &warn, srv.URL, AccountToken{Account: "acme", Token: "token"}, "my-agent", false)
	if warn.Len() != 0 {
		t.Errorf("warning = %q, want none", warn.String())
	}
}
