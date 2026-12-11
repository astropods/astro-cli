package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/registry"
	dockerclient "github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/envvar"
	gitmetadata "github.com/astropods/astro-cli/internal/git"
)

const testEnvToken = "env-agent-token"

var testAgentJWT = "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"agent_reg_01","sub_profile":"ai_agent"}`)) + ".sig"

var (
	agentMe = map[string]any{
		"user":     map[string]any{"id": "user_01"},
		"agent":    map[string]any{"id": "agent_reg_01", "scopes": []string{"deployment:read"}},
		"accounts": []map[string]string{{"id": "acct-simon", "name": "simon", "type": "personal"}},
	}
	appMe = map[string]any{
		"user":     map[string]any{"id": "user_01"},
		"app":      map[string]any{"id": "app_01", "client_id": "client_01", "scopes": []string{}},
		"accounts": []map[string]string{{"id": "acct-acme", "name": "acme", "type": "organization"}},
	}
	personMe = map[string]any{
		"user":     map[string]any{"id": "user_01"},
		"accounts": []map[string]string{{"id": "acct_personal", "name": "alice", "type": "personal"}, {"id": "acct_acme", "name": "acme-corp", "type": "organization"}},
	}
)

// envTokenServer answers GET /api/v1/me with me (or meStatus when it isn't
// 200) and hands every other request to next. It fails the test on any
// request that carries a token other than the env token.
type envTokenServer struct {
	*httptest.Server
	meCalls atomic.Int32
}

func newEnvTokenServer(t *testing.T, meStatus int, me any, next http.HandlerFunc) *envTokenServer {
	t.Helper()
	s := &envTokenServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer "+auth.GetEnvAccessToken(), r.Header.Get("Authorization"), "%s %s", r.Method, r.URL.Path)
		if r.URL.Path == "/api/v1/me" {
			s.meCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(meStatus)
			_ = json.NewEncoder(w).Encode(me)
			return
		}
		if next == nil {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func useEnvToken(t *testing.T, srv *envTokenServer) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envvar.Account, "")
	auth.SetEnvAccessTokenOverride(testEnvToken)
	accountServerURLOverride = srv.URL
	agentServerURLOverride = srv.URL
	environmentsServerURLOverride = srv.URL
	pushServerURLOverride = srv.URL
	resetEnvTokenMode()
	failOnWorkOS(t)
	t.Cleanup(func() {
		auth.SetEnvAccessTokenOverride("")
		accountServerURLOverride = ""
		agentServerURLOverride = ""
		environmentsServerURLOverride = ""
		pushServerURLOverride = ""
		resetEnvTokenMode()
	})
}

func resetEnvTokenMode() {
	envTokenMu.Lock()
	defer envTokenMu.Unlock()
	envTokenResolved, envTokenAccount, envTokenErr = false, "", nil
}

// failOnWorkOS fails the test if anything tries to refresh or exchange a token.
func failOnWorkOS(t *testing.T) {
	t.Helper()
	workos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Fail(t, "no token refresh or exchange is allowed", "%s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(workos.Close)
	auth.SetWorkOSBaseURLOverride(workos.URL)
	t.Cleanup(func() { auth.SetWorkOSBaseURLOverride("") })
}

func expiredBody() []byte { return []byte(`{"error":"token expired"}`) }

func unauthorized(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write(expiredBody())
}

func TestGetCurrentAccountTokenInEnvTokenMode(t *testing.T) {
	noAccounts := map[string]any{"agent": map[string]any{"id": "agent_reg_01"}, "accounts": []any{}}
	cases := []struct {
		name        string
		token       string
		meStatus    int
		me          any
		profile     string
		accountEnv  string
		wantAccount string
		wantErr     error
	}{
		{name: "an agent uses its account from /me, with no profile on disk", me: agentMe, wantAccount: "simon"},
		{name: "an app token uses its account from /me", me: appMe, wantAccount: "acme"},
		{name: "a saved profile on a team account is ignored", me: agentMe, profile: "acme-corp", wantAccount: "simon"},
		{name: "ASTRO_ACCOUNT naming the token's account is accepted", me: agentMe, accountEnv: "SIMON", wantAccount: "simon"},
		{name: "ASTRO_ACCOUNT naming another account is refused", me: agentMe, accountEnv: "acme-corp", wantErr: errEnvTokenAccountMismatch("acme-corp", "simon")},
		{name: "an agent with no account is refused", me: noAccounts, profile: "alice", wantErr: errEnvTokenAccountLookup(errors.New("expected one account, got 0"))},
		{name: "an agent's expired token says to renew it", token: testAgentJWT, meStatus: http.StatusUnauthorized, me: map[string]string{"error": "token expired"}, wantErr: errEnvTokenExpired(newAPIError(http.StatusUnauthorized, []byte(`{"error":"token expired"}`)))},
		{name: "a person's expired token keeps the profile's account", meStatus: http.StatusUnauthorized, me: map[string]string{"error": "token expired"}, profile: "alice", wantAccount: "alice"},
		{name: "a person's own token keeps the profile's account", me: personMe, profile: "alice", wantAccount: "alice"},
		{name: "a person's own token with no profile is not signed in", me: personMe, wantErr: errAccountNotLoggedIn()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status := tc.meStatus
			if status == 0 {
				status = http.StatusOK
			}
			srv := newEnvTokenServer(t, status, tc.me, nil)
			useEnvToken(t, srv)
			if tc.token != "" {
				auth.SetEnvAccessTokenOverride(tc.token)
			}
			if tc.profile != "" {
				writeAccountTestCredentials(t, accountTestCreds(tc.profile))
			}
			t.Setenv(envvar.Account, tc.accountEnv)

			at, err := getCurrentAccountToken(t.Context())

			if tc.wantErr != nil {
				require.EqualError(t, err, tc.wantErr.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantAccount, at.Account)
			assert.Equal(t, auth.GetEnvAccessToken(), at.Token)
		})
	}
}

func TestEnvTokenModeCallsMeOnce(t *testing.T) {
	srv := newEnvTokenServer(t, http.StatusOK, agentMe, nil)
	useEnvToken(t, srv)

	for range 3 {
		_, err := getCurrentAccountToken(t.Context())
		require.NoError(t, err)
		_, err = forceAccountToken(t.Context(), "simon")
		require.NoError(t, err)
	}
	assert.Equal(t, int32(1), srv.meCalls.Load())
}

func TestEnvTokenModeRegistryPasswordIsTheEnvToken(t *testing.T) {
	srv := newEnvTokenServer(t, http.StatusOK, agentMe, nil)
	useEnvToken(t, srv)
	writeAccountTestCredentials(t, accountTestCreds("acme-corp"))

	encoded, err := getDockerRegistryAuth(t.Context(), "simon")
	require.NoError(t, err)

	raw, err := base64.URLEncoding.DecodeString(encoded)
	require.NoError(t, err)
	var cfg registry.AuthConfig
	require.NoError(t, json.Unmarshal(raw, &cfg))
	assert.Equal(t, testEnvToken, cfg.Password)
}

func TestApiCallOn401(t *testing.T) {
	cases := []struct {
		name    string
		me      any
		profile string
		wantErr error
	}{
		{name: "env-token mode says the token expired", me: agentMe, wantErr: errEnvTokenExpired(newAPIError(http.StatusUnauthorized, expiredBody()))},
		{name: "a person's own token keeps the server's error", me: personMe, profile: "alice", wantErr: newAPIError(http.StatusUnauthorized, expiredBody())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newEnvTokenServer(t, http.StatusOK, tc.me, unauthorized)
			useEnvToken(t, srv)
			if tc.profile != "" {
				writeAccountTestCredentials(t, accountTestCreds(tc.profile))
			}
			at, err := getCurrentAccountToken(t.Context())
			require.NoError(t, err)

			status, err := apiCall(t.Context(), http.MethodGet, srv.URL+"/api/v1/deployments/dep-1", nil, at.Token, false, nil)

			assert.Equal(t, http.StatusUnauthorized, status)
			require.EqualError(t, err, tc.wantErr.Error())
		})
	}
}

func TestEnvTokenModeRetriesOn401WithTheEnvToken(t *testing.T) {
	var requests atomic.Int32
	srv := newEnvTokenServer(t, http.StatusOK, agentMe, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		unauthorized(w, r)
	})
	useEnvToken(t, srv)
	writeAccountTestCredentials(t, accountTestCreds("alice"))
	at, err := getCurrentAccountToken(t.Context())
	require.NoError(t, err)
	wantErr := errEnvTokenExpired(newAPIError(http.StatusUnauthorized, expiredBody()))

	t.Run("environment deletion", func(t *testing.T) {
		requests.Store(0)
		_, err := apiCallForAccount(t.Context(), http.MethodDelete, environmentPath(at, "env-1"), nil, at.Account, false, nil)
		require.EqualError(t, err, wantErr.Error())
		assert.Equal(t, int32(2), requests.Load())
	})
	t.Run("register", func(t *testing.T) {
		requests.Store(0)
		err := postAgentRegistration(t.Context(), srv.URL, "my-agent", "b1", "registry.example.com/simon", "spec", "", nil, "", false, false, at.Account, gitmetadata.Metadata{})
		require.EqualError(t, err, wantErr.Error())
		assert.Equal(t, int32(2), requests.Load())
	})
}

func TestPollDeploymentPublicURLStopsOnAnExpiredEnvToken(t *testing.T) {
	var polls atomic.Int32
	srv := newEnvTokenServer(t, http.StatusOK, agentMe, func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		unauthorized(w, r)
	})
	useEnvToken(t, srv)
	at, err := getCurrentAccountToken(t.Context())
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	var buf bytes.Buffer
	err = pollDeploymentPublicURL(ctx, "dep-1", at, false, &buf)

	require.EqualError(t, err, errEnvTokenExpired(newAPIError(http.StatusUnauthorized, expiredBody())).Error())
	assert.Equal(t, int32(1), polls.Load(), "the loop stops at the first 401 instead of polling to its timeout")
}

func TestFindDeploymentByTargetInEnvTokenModePagesAccountDeployments(t *testing.T) {
	firstPage := make([]agentDeployment, accountDeploymentsPageSize)
	for i := range firstPage {
		firstPage[i] = agentDeployment{ID: fmt.Sprintf("dep-%d", i), Name: fmt.Sprintf("other-%d", i)}
	}
	pages := map[string]accountDeploymentsPage{
		"0":   {Deployments: firstPage, HasMore: true},
		"100": {Deployments: []agentDeployment{{ID: "dep-target", Name: "weather", DisplayName: "Weather"}}},
	}
	cases := []struct {
		name    string
		target  string
		wantID  string
		wantErr error
	}{
		{name: "a deployment past the first page is found", target: "Weather", wantID: "dep-target"},
		{name: "a blueprint name past the first page is found", target: "weather", wantID: "dep-target"},
		{name: "a missing name is reported after the last page", target: "missing", wantErr: errAgentDeploymentNotFound("missing")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var offsets []string
			srv := newEnvTokenServer(t, http.StatusOK, agentMe, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, "/api/v1/accounts/simon/deployments", r.URL.Path) {
					http.NotFound(w, r)
					return
				}
				assert.Equal(t, "100", r.URL.Query().Get("limit"))
				offset := r.URL.Query().Get("offset")
				mu.Lock()
				offsets = append(offsets, offset)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(pages[offset])
			})
			useEnvToken(t, srv)
			at, err := getCurrentAccountToken(t.Context())
			require.NoError(t, err)
			agentLogsCmd.SetContext(t.Context())

			dep, err := findDeploymentByTarget(agentLogsCmd, tc.target, at, false)

			assert.Equal(t, []string{"0", "100"}, offsets)
			if tc.wantErr != nil {
				require.EqualError(t, err, tc.wantErr.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantID, dep.ID)
		})
	}
}

func TestRunBlueprintPushInEnvTokenModeUsesTheMeAccountAsPersonal(t *testing.T) {
	var registered atomic.Int32
	srv := newEnvTokenServer(t, http.StatusOK, agentMe, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/agents/simon/my-agent":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"visibility":"private"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agents/simon/my-agent/register":
			if r.URL.Query().Get("dryrun") == "true" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			registered.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"message":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	})
	useEnvToken(t, srv)
	setupPushHomeAndSpec(t, "acme-corp", "my-agent")
	resetPushFlags(t)
	require.NoError(t, blueprintPushCmd.Flags().Set("no-build", "true"))
	var out bytes.Buffer
	blueprintPushCmd.SetOut(&out)
	blueprintPushCmd.SetErr(&out)
	t.Cleanup(func() {
		blueprintPushCmd.SetOut(nil)
		blueprintPushCmd.SetErr(nil)
	})
	blueprintPushCmd.SetContext(t.Context())

	err := runBlueprintPush(blueprintPushCmd, nil)

	require.NoError(t, err, "an existing blueprint in the agent's own account needs no --yes: %s", out.String())
	assert.Equal(t, int32(1), registered.Load())
}

func TestAnAgentTokenNeverFallsBackToTheSavedProfile(t *testing.T) {
	cases := []struct {
		name     string
		meStatus int
		me       any
		wantErr  error
	}{
		{name: "/me fails", meStatus: http.StatusBadGateway, me: map[string]string{"error": "upstream"}, wantErr: errEnvTokenAccountLookup(newAPIError(http.StatusBadGateway, []byte(`{"error":"upstream"}`)))},
		{name: "/me answers as a person", meStatus: http.StatusOK, me: personMe, wantErr: errEnvTokenAccountLookup(errors.New("the server did not recognize the agent token"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newEnvTokenServer(t, tc.meStatus, tc.me, nil)
			useEnvToken(t, srv)
			auth.SetEnvAccessTokenOverride(testAgentJWT)
			writeAccountTestCredentials(t, accountTestCreds("alice"))

			_, err := getCurrentAccountToken(t.Context())

			require.EqualError(t, err, tc.wantErr.Error())
		})
	}
}

func TestFetchAgentDeploymentSummaryErrors(t *testing.T) {
	cases := []struct {
		name    string
		me      any
		profile string
		status  int
		wantErr error
	}{
		{name: "env-token mode says the token expired on a 401", me: agentMe, status: http.StatusUnauthorized, wantErr: errEnvTokenExpired(newAPIError(http.StatusUnauthorized, expiredBody()))},
		{name: "a person's 401 keeps the server's error", me: personMe, profile: "alice", status: http.StatusUnauthorized, wantErr: newAPIError(http.StatusUnauthorized, expiredBody())},
		{name: "a 404 is not found", me: agentMe, status: http.StatusNotFound, wantErr: errAgentDeploymentNotFoundForID("dep-1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newEnvTokenServer(t, http.StatusOK, tc.me, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v1/deployments/dep-1", r.URL.Path)
				w.WriteHeader(tc.status)
				_, _ = w.Write(expiredBody())
			})
			useEnvToken(t, srv)
			if tc.profile != "" {
				writeAccountTestCredentials(t, accountTestCreds(tc.profile))
			}
			at, err := getCurrentAccountToken(t.Context())
			require.NoError(t, err)

			_, err = fetchAgentDeploymentSummary(t.Context(), "dep-1", at, false)

			require.EqualError(t, err, tc.wantErr.Error())
		})
	}
}

func TestTelemetryUserID(t *testing.T) {
	cases := []struct {
		name    string
		token   string
		me      any
		resolve bool
		want    string
	}{
		{name: "env-token mode is not attributed to the profile", me: appMe, resolve: true, want: ""},
		{name: "an agent token is not attributed to the profile before resolving", token: testAgentJWT, me: agentMe, want: ""},
		{name: "a person's own token uses the profile", me: personMe, resolve: true, want: "u1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newEnvTokenServer(t, http.StatusOK, tc.me, nil)
			useEnvToken(t, srv)
			if tc.token != "" {
				auth.SetEnvAccessTokenOverride(tc.token)
			}
			writeAccountTestCredentials(t, accountTestCreds("alice"))
			if tc.resolve {
				_, err := getCurrentAccountToken(t.Context())
				require.NoError(t, err)
			}

			assert.Equal(t, tc.want, telemetryUserID())
		})
	}
}

// fakeDockerPush answers an image push with one stream event carrying pushErr.
func fakeDockerPush(t *testing.T, pushErr string) *dockerclient.Client {
	t.Helper()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.True(t, strings.HasSuffix(r.URL.Path, "/push"), r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"error": pushErr})
	}))
	t.Cleanup(daemon.Close)
	cli, err := dockerclient.New(dockerclient.WithHost("tcp://"+daemon.Listener.Addr().String()), dockerclient.WithAPIVersion("1.47"))
	require.NoError(t, err)
	return cli
}

func TestDockerPushWithRetryOnUnauthorized(t *testing.T) {
	const refused = "unauthorized: authentication required"
	const denied = "denied: Access denied"
	cases := []struct {
		name    string
		me      any
		profile string
		pushErr string
		wantErr error
	}{
		{name: "env-token mode says the token expired", me: agentMe, pushErr: refused, wantErr: errEnvTokenExpired(errors.New(refused))},
		{name: "env-token mode keeps a denial", me: agentMe, pushErr: denied, wantErr: errors.New(denied)},
		{name: "a person's own token keeps the daemon's error", me: personMe, profile: "alice", pushErr: refused, wantErr: errors.New(refused)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newEnvTokenServer(t, http.StatusOK, tc.me, nil)
			useEnvToken(t, srv)
			if tc.profile != "" {
				writeAccountTestCredentials(t, accountTestCreds(tc.profile))
			}
			_, err := getCurrentAccountToken(t.Context())
			require.NoError(t, err)

			_, err = dockerPushWithRetry(t.Context(), fakeDockerPush(t, tc.pushErr), "registry.example.com/simon/bot:latest", "", "pushing")

			require.EqualError(t, err, tc.wantErr.Error())
		})
	}
}

func TestScanAccountDeploymentPagesAdvancesByWhatTheServerReturned(t *testing.T) {
	full := make([]agentDeployment, accountDeploymentsPageSize)
	cases := []struct {
		name        string
		page        func(offset int) accountDeploymentsPage
		wantOffsets []int
	}{
		{
			name: "a short page advances by its length",
			page: func(offset int) accountDeploymentsPage {
				return accountDeploymentsPage{Deployments: make([]agentDeployment, 3), HasMore: offset < 6}
			},
			wantOffsets: []int{0, 3, 6},
		},
		{
			name: "an empty page stops even when has_more is set",
			page: func(offset int) accountDeploymentsPage {
				if offset > 0 {
					return accountDeploymentsPage{HasMore: true}
				}
				return accountDeploymentsPage{Deployments: full, HasMore: true}
			},
			wantOffsets: []int{0, 100},
		},
		{
			name: "paging stops at the server's offset cap",
			page: func(int) accountDeploymentsPage {
				return accountDeploymentsPage{Deployments: full, HasMore: true}
			},
			wantOffsets: func() []int {
				var offsets []int
				for o := 0; o <= accountDeploymentsMaxOffset; o += accountDeploymentsPageSize {
					offsets = append(offsets, o)
				}
				return offsets
			}(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var offsets []int
			srv := newEnvTokenServer(t, http.StatusOK, agentMe, func(w http.ResponseWriter, r *http.Request) {
				offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
				require.NoError(t, err)
				mu.Lock()
				offsets = append(offsets, offset)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tc.page(offset))
			})
			useEnvToken(t, srv)
			at, err := getCurrentAccountToken(t.Context())
			require.NoError(t, err)

			dep, err := scanAccountDeploymentPages(t.Context(), at, false, func([]agentDeployment) *agentDeployment { return nil })

			require.NoError(t, err)
			assert.Nil(t, dep)
			assert.Equal(t, tc.wantOffsets, offsets)
		})
	}
}
