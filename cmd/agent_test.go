package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupAgentTest(t *testing.T, handler http.Handler) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	writeAccountTestCredentials(t, accountTestCreds("testaccount"))

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	agentServerURLOverride = srv.URL
	t.Cleanup(func() { agentServerURLOverride = "" })
}

func TestAgentGet(t *testing.T) {
	dep := map[string]any{
		"id":           "dep-abc-123",
		"name":         "my-agent",
		"display_name": "my-agent",
		"build_id":     "abc12345",
		"namespace":    "astro-testaccount",
		"status":       "active",
		"created_at":   "2026-01-01T10:00:00Z",
	}
	listPayload := map[string]any{"deployments": []any{dep}, "count": 1}
	detailPayload := map[string]any{
		"deployment": map[string]any{
			"id": "dep-abc-123",
			"workloads": []any{
				map[string]any{
					"name":      "my-agent-agent",
					"component": "agent",
					"containers": []any{
						map[string]any{"name": "app"},
						map[string]any{"name": "messaging"},
					},
				},
			},
		},
	}

	cases := []struct {
		name       string
		listBody   any
		jsonOutput bool
		wantErr    bool
		wantOut    string
	}{
		{name: "shows agent name", listBody: listPayload, wantOut: "my-agent"},
		{name: "shows status", listBody: listPayload, wantOut: "active"},
		{name: "shows build id", listBody: listPayload, wantOut: "abc12345"},
		{name: "shows deployment id", listBody: listPayload, wantOut: "dep-abc-123"},
		{name: "shows namespace", listBody: listPayload, wantOut: "astro-testaccount"},
		{name: "shows component name", listBody: listPayload, wantOut: "agent"},
		{name: "json output", listBody: listPayload, jsonOutput: true, wantOut: `"namespace"`},
		{name: "works when paused", listBody: map[string]any{
			"deployments": []any{map[string]any{"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent", "build_id": "abc12345", "namespace": "astro-testaccount", "status": "stopped", "created_at": "2026-01-01T10:00:00Z"}},
			"count":       1,
		}, wantOut: "stopped"},
		{name: "not found", listBody: map[string]any{"deployments": []any{}, "count": 0}, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/deployments/dep-abc-123") {
					jsonHandler(http.StatusOK, detailPayload)(w, r)
				} else {
					jsonHandler(http.StatusOK, tc.listBody)(w, r)
				}
			})
			setupAgentTest(t, handler)
			if tc.jsonOutput {
				require.NoError(t, agentGetCmd.Flags().Set("json", "true"))
				t.Cleanup(func() { agentGetCmd.Flags().Set("json", "false") }) //nolint:errcheck
			}
			buf := &bytes.Buffer{}
			agentGetCmd.SetOut(buf)
			agentGetCmd.SetContext(context.Background())
			setAgentTargetName(t, agentGetCmd, "my-agent")

			err := runAgentGet(agentGetCmd, nil)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Contains(t, buf.String(), tc.wantOut)
			}
		})
	}
}

func TestAgentList(t *testing.T) {
	payload := map[string]any{
		"deployments": []any{
			map[string]any{
				"id":         "dep-1",
				"name":       "my-agent",
				"build_id":   "abc12345",
				"status":     "active",
				"created_at": "2026-01-01T10:00:00Z",
			},
			map[string]any{
				"id":         "dep-2",
				"name":       "other-agent",
				"build_id":   "def67890",
				"status":     "stopped",
				"created_at": "2026-02-01T08:00:00Z",
			},
		},
		"count": 2,
	}

	cases := []struct {
		name       string
		statusCode int
		body       any
		jsonOutput bool
		wantErr    bool
		wantOut    string
	}{
		{
			name:       "shows agent name",
			statusCode: http.StatusOK,
			body:       payload,
			wantOut:    "my-agent",
		},
		{
			name:       "shows build id",
			statusCode: http.StatusOK,
			body:       payload,
			wantOut:    "abc12345",
		},
		{
			name:       "shows status",
			statusCode: http.StatusOK,
			body:       payload,
			wantOut:    "active",
		},
		{
			name:       "shows deployed date",
			statusCode: http.StatusOK,
			body:       payload,
			wantOut:    "2026-01-01",
		},
		{
			name:       "empty account",
			statusCode: http.StatusOK,
			body:       map[string]any{"deployments": []any{}, "count": 0},
			wantOut:    "No deployments",
		},
		{
			name:       "json output",
			statusCode: http.StatusOK,
			body:       payload,
			jsonOutput: true,
			wantOut:    `"count"`,
		},
		{
			name:       "server error",
			statusCode: http.StatusInternalServerError,
			body:       map[string]any{"error": "internal error"},
			wantErr:    true,
		},
		{
			name:       "matches on display_name",
			statusCode: http.StatusOK,
			body: map[string]any{
				"deployments": []any{
					map[string]any{
						"id":           "dep-3",
						"name":         "weather-poet",
						"display_name": "my-weather-agent",
						"build_id":     "ghi11111",
						"status":       "active",
						"created_at":   "2026-03-01T12:00:00Z",
					},
				},
				"count": 1,
			},
			wantOut: "my-weather-agent",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupAgentTest(t, jsonHandler(tc.statusCode, tc.body))
			if tc.jsonOutput {
				require.NoError(t, agentListCmd.Flags().Set("json", "true"))
				t.Cleanup(func() { agentListCmd.Flags().Set("json", "false") }) //nolint:errcheck
			}
			buf := &bytes.Buffer{}
			agentListCmd.SetOut(buf)
			agentListCmd.SetContext(context.Background())

			err := runAgentList(agentListCmd, nil)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Contains(t, buf.String(), tc.wantOut)
			}
		})
	}
}

func TestAgentPauseResume(t *testing.T) {
	cases := []struct {
		name         string
		action       string // "pause" or "resume"
		useID        bool   // pass --id flag, skip lookup
		emptyList    bool   // simulate agent not found in list
		actionStatus int
		actionBody   any
		wantErr      bool
		wantOut      string
	}{
		{name: "pause success", action: "pause", actionStatus: http.StatusOK, wantOut: "paused"},
		{name: "pause with --id skips lookup", action: "pause", useID: true, actionStatus: http.StatusOK, wantOut: "paused"},
		{name: "pause agent not found", action: "pause", emptyList: true, actionStatus: http.StatusOK, wantErr: true},
		{name: "pause not found", action: "pause", actionStatus: http.StatusNotFound, actionBody: map[string]any{"error": "not found"}, wantErr: true},
		{name: "resume success", action: "resume", actionStatus: http.StatusOK, wantOut: "resumed"},
		{name: "resume with --id skips lookup", action: "resume", useID: true, actionStatus: http.StatusOK, wantOut: "resumed"},
		{name: "resume not found", action: "resume", actionStatus: http.StatusNotFound, actionBody: map[string]any{"error": "not found"}, wantErr: true},
	}

	listPayload := map[string]any{
		"deployments": []any{
			map[string]any{"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent", "build_id": "abc12345", "status": "stopped", "created_at": "2026-01-01T10:00:00Z"},
		},
		"count": 1,
	}
	emptyPayload := map[string]any{"deployments": []any{}, "count": 0}
	detailPayload := map[string]any{
		"deployment": map[string]any{
			"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent",
			"build_id": "abc12345", "status": "stopped", "created_at": "2026-01-01T10:00:00Z",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookupCalled := false
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					if strings.Contains(r.URL.Path, "/deployments/dep-abc-123") {
						jsonHandler(http.StatusOK, detailPayload)(w, r)
						return
					}
					lookupCalled = true
					if tc.emptyList {
						jsonHandler(http.StatusOK, emptyPayload)(w, r)
					} else {
						jsonHandler(http.StatusOK, listPayload)(w, r)
					}
				} else {
					jsonHandler(tc.actionStatus, tc.actionBody)(w, r)
				}
			})
			setupAgentTest(t, handler)

			var (
				buf bytes.Buffer
				err error
			)
			switch tc.action {
			case "pause":
				if tc.useID {
					setAgentTargetID(t, agentPauseCmd, "dep-abc-123")
				} else {
					setAgentTargetName(t, agentPauseCmd, "my-agent")
				}
				agentPauseCmd.SetOut(&buf)
				agentPauseCmd.SetContext(context.Background())
				err = runAgentPause(agentPauseCmd, nil)
			case "resume":
				if tc.useID {
					setAgentTargetID(t, agentResumeCmd, "dep-abc-123")
				} else {
					setAgentTargetName(t, agentResumeCmd, "my-agent")
				}
				agentResumeCmd.SetOut(&buf)
				agentResumeCmd.SetContext(context.Background())
				err = runAgentResume(agentResumeCmd, nil)
			}

			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Contains(t, buf.String(), tc.wantOut)
			}
			if tc.useID {
				assert.False(t, lookupCalled, "lookup should be skipped when --id is provided")
			}
		})
	}
}

func TestAgentDelete(t *testing.T) {
	listPayload := map[string]any{
		"deployments": []any{
			map[string]any{"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent", "build_id": "abc12345", "status": "active", "created_at": "2026-01-01T10:00:00Z"},
		},
		"count": 1,
	}

	cases := []struct {
		name         string
		confirm      string
		listStatus   int
		listBody     any
		deleteStatus int
		deleteBody   any
		wantErr      bool
		wantOut      string
	}{
		{name: "success", confirm: "my-agent", listStatus: http.StatusOK, listBody: listPayload, deleteStatus: http.StatusOK, wantOut: "deleted"},
		{name: "agent not found", confirm: "my-agent", listStatus: http.StatusOK, listBody: map[string]any{"deployments": []any{}, "count": 0}, deleteStatus: http.StatusOK, wantErr: true},
		{name: "delete returns not found", confirm: "my-agent", listStatus: http.StatusOK, listBody: listPayload, deleteStatus: http.StatusNotFound, wantErr: true},
		{name: "wrong confirm value errors immediately", confirm: "wrong-name", listStatus: http.StatusOK, listBody: listPayload, deleteStatus: http.StatusOK, wantOut: "Confirmation does not match"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					jsonHandler(tc.listStatus, tc.listBody)(w, r)
				} else {
					jsonHandler(tc.deleteStatus, tc.deleteBody)(w, r)
				}
			})
			setupAgentTest(t, handler)
			require.NoError(t, agentDeleteCmd.Flags().Set("confirm", tc.confirm))
			t.Cleanup(func() { agentDeleteCmd.Flags().Set("confirm", "") }) //nolint:errcheck

			buf := &bytes.Buffer{}
			agentDeleteCmd.SetOut(buf)
			agentDeleteCmd.SetContext(context.Background())
			setAgentTargetName(t, agentDeleteCmd, "my-agent")

			err := runAgentDelete(agentDeleteCmd, nil)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Contains(t, buf.String(), tc.wantOut)
			}
		})
	}
}

func TestAgentHistory(t *testing.T) {
	listPayload := map[string]any{
		"deployments": []any{
			map[string]any{"id": "dep-1", "name": "my-agent", "display_name": "my-agent", "build_id": "abc12345", "status": "active", "created_at": "2026-01-01T10:00:00Z"},
		},
		"count": 1,
	}
	payload := map[string]any{
		"deployments": []any{
			map[string]any{
				"id":          "dep-3",
				"agent_name":  "my-agent",
				"revision":    3,
				"build_id":    "abc12345",
				"status":      "active",
				"deployed_at": "2026-03-01T12:00:00Z",
			},
			map[string]any{
				"id":          "dep-2",
				"agent_name":  "my-agent",
				"revision":    2,
				"build_id":    "def67890",
				"status":      "stopped",
				"deployed_at": "2026-02-01T08:00:00Z",
			},
		},
		"count": 2,
	}

	cases := []struct {
		name       string
		statusCode int
		body       any
		jsonOutput bool
		wantErr    bool
		wantOut    string
	}{
		{name: "shows build id", statusCode: http.StatusOK, body: payload, wantOut: "abc12345"},
		{name: "shows revision", statusCode: http.StatusOK, body: payload, wantOut: "3"},
		{name: "shows status", statusCode: http.StatusOK, body: payload, wantOut: "active"},
		{name: "shows deployed date", statusCode: http.StatusOK, body: payload, wantOut: "2026-03-01"},
		{name: "empty history", statusCode: http.StatusOK, body: map[string]any{"deployments": []any{}, "count": 0}, wantOut: "No deployment history"},
		{name: "json output", statusCode: http.StatusOK, body: payload, jsonOutput: true, wantOut: `"revision"`},
		{name: "server error", statusCode: http.StatusInternalServerError, body: map[string]any{"error": "internal error"}, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/api/v1/deployments") && r.URL.Query().Get("account") != "" {
					jsonHandler(http.StatusOK, listPayload)(w, r)
					return
				}
				jsonHandler(tc.statusCode, tc.body)(w, r)
			})
			setupAgentTest(t, handler)
			if tc.jsonOutput {
				require.NoError(t, agentHistoryCmd.Flags().Set("json", "true"))
				t.Cleanup(func() { agentHistoryCmd.Flags().Set("json", "false") }) //nolint:errcheck
			}
			buf := &bytes.Buffer{}
			agentHistoryCmd.SetOut(buf)
			agentHistoryCmd.SetContext(context.Background())
			setAgentTargetName(t, agentHistoryCmd, "my-agent")

			err := runAgentHistory(agentHistoryCmd, nil)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Contains(t, buf.String(), tc.wantOut)
			}
		})
	}
}

func TestAgentRestart(t *testing.T) {
	listPayload := map[string]any{
		"deployments": []any{
			map[string]any{"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent", "build_id": "abc12345", "status": "active", "created_at": "2026-01-01T10:00:00Z"},
		},
		"count": 1,
	}
	detailPayload := map[string]any{
		"deployment": map[string]any{
			"id": "dep-abc-123",
			"workloads": []any{
				map[string]any{
					"name":      "my-agent-agent",
					"component": "agent",
					"containers": []any{
						map[string]any{"name": "app"},
						map[string]any{"name": "messaging"},
					},
				},
			},
		},
	}

	// The deployment record is database-only and carries no pod names. They
	// come from the runtime endpoint, keyed by workload name.
	runtimeWithPod := map[string]any{
		"runtime": map[string]any{
			"workloads": []any{
				map[string]any{"name": "my-agent-agent", "pod_name": "my-agent-agent-abc-xyz"},
			},
		},
	}
	runtimeWithoutPod := map[string]any{
		"runtime": map[string]any{
			"workloads": []any{
				map[string]any{"name": "my-agent-agent"},
			},
		},
	}

	cases := []struct {
		name         string
		component    string
		useID        bool
		runtime      map[string]any
		runtimeErr   bool
		noAgent      bool
		actionStatus int
		wantErr      error
		wantOut      string
	}{
		{name: "restart agent component", component: "agent", runtime: runtimeWithPod, actionStatus: http.StatusOK, wantOut: "restarted"},
		{name: "restart with --id skips lookup", component: "agent", useID: true, runtime: runtimeWithPod, actionStatus: http.StatusOK, wantOut: "restarted"},
		{name: "unknown component returns error", component: "collector", runtime: runtimeWithPod, actionStatus: http.StatusOK, wantErr: errAgentUnknownRestartComponent("collector")},
		{name: "not found", component: "agent", runtime: runtimeWithPod, actionStatus: http.StatusNotFound, wantErr: errAgentDeploymentNotFound("my-agent")},
		{name: "no agent workload returns error", component: "agent", runtime: runtimeWithPod, noAgent: true, actionStatus: http.StatusOK, wantErr: errAgentNoComponent("agent", "my-agent")},
		{name: "workload without a pod returns error", component: "agent", runtime: runtimeWithoutPod, actionStatus: http.StatusOK, wantErr: errAgentNoRunningPod("agent", "my-agent")},
		{name: "failed runtime request returns error", component: "agent", runtimeErr: true, actionStatus: http.StatusOK, wantErr: fmt.Errorf(`fetching deployment runtime: server returned status 500: {"error":"runtime unavailable"}`)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookupCalled := false
			restartedPath := ""
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					if strings.HasSuffix(r.URL.Path, "/deployments/dep-abc-123/runtime") {
						if tc.runtimeErr {
							jsonHandler(http.StatusInternalServerError, map[string]any{"error": "runtime unavailable"})(w, r)
						} else {
							jsonHandler(http.StatusOK, tc.runtime)(w, r)
						}
					} else if strings.Contains(r.URL.Path, "/deployments/dep-abc-123") {
						if tc.noAgent {
							jsonHandler(http.StatusOK, map[string]any{"deployment": map[string]any{"id": "dep-abc-123"}})(w, r)
						} else {
							jsonHandler(http.StatusOK, detailPayload)(w, r)
						}
					} else {
						lookupCalled = true
						jsonHandler(http.StatusOK, listPayload)(w, r)
					}
				} else {
					restartedPath = r.URL.Path
					jsonHandler(tc.actionStatus, nil)(w, r)
				}
			})
			setupAgentTest(t, handler)

			require.NoError(t, agentRestartCmd.Flags().Set("component", tc.component))
			t.Cleanup(func() { agentRestartCmd.Flags().Set("component", "") }) //nolint:errcheck
			if tc.useID {
				setAgentTargetID(t, agentRestartCmd, "dep-abc-123")
			} else {
				setAgentTargetName(t, agentRestartCmd, "my-agent")
			}

			buf := &bytes.Buffer{}
			agentRestartCmd.SetOut(buf)
			agentRestartCmd.SetContext(context.Background())

			err := runAgentRestart(agentRestartCmd, nil)
			if tc.wantErr != nil {
				require.EqualError(t, err, tc.wantErr.Error())
			} else {
				require.NoError(t, err)
				assert.Contains(t, buf.String(), tc.wantOut)
				assert.Equal(t, "/api/v1/deployments/dep-abc-123/pods/my-agent-agent-abc-xyz/restart", restartedPath)
			}
			if tc.wantErr != nil && tc.actionStatus != http.StatusNotFound {
				assert.Empty(t, restartedPath, "no restart should be sent when resolution fails")
			}
			if tc.useID {
				assert.False(t, lookupCalled, "lookup should be skipped when --id is provided")
			}
		})
	}
}

func TestAgentLogsWorkload(t *testing.T) {
	// Verifies that the workload in the logs URL is derived from the deployment
	// detail workload name, not the user's input (which may be a display name).
	listPayload := map[string]any{
		"deployments": []any{
			map[string]any{
				"id": "dep-abc-123", "name": "weather-poet", "display_name": "ABC !#@#",
				"build_id": "abc12345", "status": "active", "created_at": "2026-01-01T10:00:00Z",
			},
		},
		"count": 1,
	}
	detailPayload := map[string]any{
		"deployment": map[string]any{
			"id": "dep-abc-123",
			"workloads": []any{
				map[string]any{"name": "weather-poet-agent", "component": "agent"},
			},
		},
	}
	logsPayload := `[{"timestamp":"2026-01-01T10:00:00Z","level":"","message":"started"}]`

	var capturedWorkload string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/logs") {
			capturedWorkload = r.URL.Query().Get("workload")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, logsPayload)
		} else if strings.Contains(r.URL.Path, "/deployments/") {
			jsonHandler(http.StatusOK, detailPayload)(w, r)
		} else {
			jsonHandler(http.StatusOK, listPayload)(w, r)
		}
	})
	setupAgentTest(t, handler)

	buf := &bytes.Buffer{}
	agentLogsCmd.SetOut(buf)
	agentLogsCmd.SetContext(context.Background())
	setAgentTargetName(t, agentLogsCmd, "ABC !#@#")

	require.NoError(t, runAgentLogs(agentLogsCmd, nil))
	assert.Equal(t, "weather-poet-agent", capturedWorkload)
}

func TestAgentLogsSinceShowsAShortDefault(t *testing.T) {
	flag := agentLogsCmd.Flags().Lookup("since")
	require.NotNil(t, flag)
	assert.Equal(t, "15m", flag.DefValue, "help and the MCP schema show the default as messages write it")

	echoed := logTimeFlag{name: "since"}
	require.NoError(t, echoed.Set(flag.DefValue), "an MCP client that echoes the default back must parse")
	assert.Equal(t, daysDuration(agentLogsDefaultWindow), echoed.ago)
}

func TestAgentLogs(t *testing.T) {
	listPayload := map[string]any{
		"deployments": []any{
			map[string]any{"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent", "build_id": "abc12345", "status": "active", "created_at": "2026-01-01T10:00:00Z"},
		},
		"count": 1,
	}
	detailPayload := map[string]any{
		"deployment": map[string]any{
			"id": "dep-abc-123",
			"workloads": []any{
				map[string]any{
					"name": "my-agent-agent", "component": "agent",
					"containers": []any{
						map[string]any{"name": "app"},
						map[string]any{"name": "messaging"},
					},
				},
				map[string]any{"name": "my-agent-knowledge-chat-sandbox", "component": "knowledge"},
				map[string]any{"name": "my-agent-knowledge-vectors", "component": "knowledge"},
			},
		},
	}
	logsPayload := `[{"timestamp":"2026-01-01T10:00:00Z","level":"","message":"agent started"}]`
	ssePayload := "data: {\"timestamp\":\"2026-01-01T10:00:00Z\",\"level\":\"\",\"message\":\"agent started\"}\n\n"
	// fullPage fills the first request, which asks for the limit plus the overlap.
	fullPage := make([]string, agentLogsDefaultLines+agentLogsBatchLines/10)
	for i := range fullPage {
		fullPage[i] = `{"timestamp":"2026-01-01T10:00:00Z","level":"","message":"agent started"}`
	}
	fullPagePayload := "[" + strings.Join(fullPage, ",") + "]"
	untilTime := time.Now().UTC().Add(-time.Hour).Truncate(time.Second).Add(500 * time.Millisecond)
	untilStamp := untilTime.Format(time.RFC3339Nano)
	sinceTime := untilTime.Add(-2 * time.Hour)
	sinceStamp := sinceTime.Format(time.RFC3339Nano)
	afterUntilTime := untilTime.Add(time.Minute)
	futureTime := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	nowLine := fmt.Sprintf(`{"timestamp":%q,"level":"","message":"agent started"}`, time.Now().UTC().Format(time.RFC3339Nano))
	fallbackPage := make([]string, agentLogsDefaultLines)
	for i := range fallbackPage {
		fallbackPage[i] = nowLine
	}
	fallbackPagePayload := "[" + strings.Join(fallbackPage, ",") + "]"

	cases := []struct {
		name       string
		workload   string
		tail       bool
		useID      bool
		since      string
		until      string
		limit      string
		wantWindow time.Duration
		wantSince  time.Time
		// wantCappedLastWindow expects the cap note for a window relative to now, whose start the test reads from the request.
		wantCappedLastWindow time.Duration
		wantUntil            time.Time
		wantUntilAgo         time.Duration
		wantTailLines        string
		listStatus           int
		logsStatus           int
		logsBody             string
		wantErr              bool
		wantErrText          string
		wantNoRequests       bool
		wantOut              string
		wantExactOut         string
		wantErrOut           string
		wantNoOut            bool
		wantWorkload         string
		wantContainer        string
	}{
		{name: "default agent workload, no container", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantOut: "agent started", wantWorkload: "my-agent-agent", wantContainer: ""},
		{name: "logs print one line per entry with no header", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantExactOut: "2026-01-01T10:00:00Z INFO agent started\n", wantWorkload: "my-agent-agent"},
		{name: "agent/messaging selects container", workload: "agent/messaging", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantOut: "agent started", wantWorkload: "my-agent-agent", wantContainer: "messaging"},
		{name: "agent/app selects container", workload: "agent/app", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantOut: "agent started", wantWorkload: "my-agent-agent", wantContainer: "app"},
		{name: "unknown container rejected locally", workload: "agent/collector", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true},
		{name: "with --id skips lookup", useID: true, listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantOut: "agent started", wantWorkload: "my-agent-agent"},
		{name: "--tail streams SSE", tail: true, listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: ssePayload, wantOut: "agent started", wantWorkload: "my-agent-agent"},
		{name: "empty logs name the default window", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: `[]`, wantWindow: agentLogsDefaultWindow, wantNoOut: true, wantErrOut: msgNoLogsFound(logWindow{Last: agentLogsDefaultWindow}) + "\n", wantWorkload: "my-agent-agent"},
		{name: "--since widens the window and the empty message names it", since: "2h", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: `[]`, wantWindow: 2 * time.Hour, wantNoOut: true, wantErrOut: msgNoLogsFound(logWindow{Last: 2 * time.Hour}) + "\n", wantWorkload: "my-agent-agent"},
		{name: "--since accepts days", since: "2d", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: `[]`, wantWindow: 48 * time.Hour, wantNoOut: true, wantErrOut: msgNoLogsFound(logWindow{Last: 48 * time.Hour}) + "\n", wantWorkload: "my-agent-agent"},
		{name: "a full page of logs notes the cap on stderr", since: "7d", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: fullPagePayload, wantWindow: 7 * 24 * time.Hour, wantOut: "agent started", wantCappedLastWindow: 7 * 24 * time.Hour, wantWorkload: "my-agent-agent"},
		{name: "--since rejects zero", since: "0s", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsSinceNotPositive(0).Error()},
		{name: "--since rejects a negative duration", since: "-5m", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsSinceNotPositive(-5 * time.Minute).Error()},
		{name: "--since rejects a sub-second window", since: "500ms", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsSinceTooShort(500 * time.Millisecond).Error()},
		{name: "--since cannot be combined with --tail", tail: true, since: "1h", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: ssePayload, wantErr: true, wantNoRequests: true, wantErrText: "--since cannot be used with --tail, which streams from now"},
		{name: "a server range refusal reaches the user as its sentence", since: "2h", listStatus: http.StatusOK, logsStatus: http.StatusBadRequest, logsBody: `{"error":"the range from since to until (now by default) is longer than 30 days","code":"LOGS_RANGE_TOO_LONG"}`, wantErr: true, wantErrText: "the range from since to until (now by default) is longer than 30 days"},
		{name: "--until takes a printed timestamp and sends it beside since", since: "2h", until: untilStamp, listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantWindow: 2 * time.Hour, wantUntil: untilTime, wantOut: "agent started", wantWorkload: "my-agent-agent"},
		{name: "--until takes a duration ago, as --since does", since: "2h", until: "1h", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantWindow: 2 * time.Hour, wantUntilAgo: time.Hour, wantOut: "agent started", wantWorkload: "my-agent-agent"},
		{name: "--since takes a timestamp and sends it as written, in UTC", since: sinceStamp, until: untilStamp, listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantSince: sinceTime, wantUntil: untilTime, wantOut: "agent started", wantWorkload: "my-agent-agent"},
		{name: "--until alone counts the default window back from it", until: "1h", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantWindow: time.Hour + agentLogsDefaultWindow, wantUntilAgo: time.Hour, wantOut: "agent started", wantWorkload: "my-agent-agent"},
		{name: "a full page with fixed ends names them in the cap note", since: sinceStamp, until: untilStamp, listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: fullPagePayload, wantSince: sinceTime, wantUntil: untilTime, wantOut: "agent started", wantErrOut: msgLogsCapped(agentLogsDefaultLines, logWindow{Start: sinceTime, End: untilTime}, false) + "\n", wantWorkload: "my-agent-agent"},
		{name: "--limit asks the server for that many lines and the overlap", limit: "1200", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantTailLines: "1700", wantOut: "agent started", wantWorkload: "my-agent-agent"},
		{name: "--limit with --tail names the conflict before the range", tail: true, limit: "0", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: ssePayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsLimitWithTail().Error()},
		{name: "--limit cannot be combined with --tail", tail: true, limit: "100", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: ssePayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsLimitWithTail().Error()},
		{name: "--limit rejects zero", limit: "0", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsLimitOutOfRange(0, agentLogsMaxLines).Error()},
		{name: "--limit rejects more than the most it holds", limit: "50001", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsLimitOutOfRange(50001, agentLogsMaxLines).Error()},
		{name: "--until with no logs names the window's ends", since: sinceStamp, until: untilStamp, listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: `[]`, wantSince: sinceTime, wantUntil: untilTime, wantNoOut: true, wantErrOut: msgNoLogsFound(logWindow{Start: sinceTime, End: untilTime}) + "\n", wantWorkload: "my-agent-agent"},
		{name: "a line past --until says the cluster ignored it, with no hint", since: "2h", until: untilStamp, listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: fallbackPagePayload, wantWindow: 2 * time.Hour, wantUntil: untilTime, wantOut: "agent started", wantErrOut: msgLogsUntilIgnored() + "\n", wantWorkload: "my-agent-agent"},
		{name: "--until rejects a negative duration", until: "-1h", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsUntilNegative(-time.Hour).Error()},
		{name: "--until cannot be combined with --tail", tail: true, until: "1h", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: ssePayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsUntilWithTail().Error()},
		{name: "--until not after --since names both", since: afterUntilTime.Format(time.RFC3339Nano), until: untilStamp, listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsUntilNotAfterSince(afterUntilTime, untilTime).Error()},
		{name: "--since rejects a timestamp in the future", since: futureTime.Format(time.RFC3339), listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true, wantNoRequests: true, wantErrText: errLogsSinceInFuture(futureTime).Error()},
		{name: "deployment not found", listStatus: http.StatusOK, logsStatus: http.StatusNotFound, logsBody: `{}`, wantErr: true},
		{name: "--workload by knowledge entry name", workload: "chat-sandbox", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantOut: "agent started", wantWorkload: "my-agent-knowledge-chat-sandbox"},
		{name: "--workload by full workload name", workload: "my-agent-knowledge-vectors", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantOut: "agent started", wantWorkload: "my-agent-knowledge-vectors"},
		{name: "--workload with container suffix on knowledge entry", workload: "vectors/app", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantOut: "agent started", wantWorkload: "my-agent-knowledge-vectors", wantContainer: "app"},
		{name: "--workload ambiguous component errors", workload: "knowledge", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true},
		{name: "--workload no match errors", workload: "ghost", listStatus: http.StatusOK, logsStatus: http.StatusOK, logsBody: logsPayload, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookupCalled := false
			var capturedWorkload, capturedContainer, capturedSince, capturedUntil, capturedTailLines string
			requests := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if strings.Contains(r.URL.Path, "/logs/stream") {
					capturedWorkload = r.URL.Query().Get("workload")
					capturedContainer = r.URL.Query().Get("container")
					if tc.tail {
						assert.NotEmpty(t, r.URL.Query().Get("since"), "tail stream must pass since to skip backfill")
					}
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(tc.logsStatus)
					fmt.Fprint(w, tc.logsBody)
				} else if strings.Contains(r.URL.Path, "/logs") {
					capturedWorkload = r.URL.Query().Get("workload")
					capturedContainer = r.URL.Query().Get("container")
					capturedSince = r.URL.Query().Get("since")
					capturedUntil = r.URL.Query().Get("until")
					capturedTailLines = r.URL.Query().Get("tailLines")
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.logsStatus)
					fmt.Fprint(w, tc.logsBody)
				} else if strings.Contains(r.URL.Path, "/deployments/") {
					jsonHandler(http.StatusOK, detailPayload)(w, r)
				} else {
					lookupCalled = true
					jsonHandler(tc.listStatus, listPayload)(w, r)
				}
			})
			setupAgentTest(t, handler)

			if tc.workload != "" {
				require.NoError(t, agentLogsCmd.Flags().Set("workload", tc.workload))
				t.Cleanup(func() { agentLogsCmd.Flags().Set("workload", "") }) //nolint:errcheck
			}
			if tc.useID {
				setAgentTargetID(t, agentLogsCmd, "dep-abc-123")
			} else {
				setAgentTargetName(t, agentLogsCmd, "my-agent")
			}
			if tc.since != "" {
				require.NoError(t, agentLogsCmd.Flags().Set("since", tc.since))
				t.Cleanup(func() {
					agentLogsCmd.Flags().Set("since", agentLogsDefaultWindow.String()) //nolint:errcheck
					agentLogsCmd.Flags().Lookup("since").Changed = false
				})
			}
			if tc.until != "" {
				require.NoError(t, agentLogsCmd.Flags().Set("until", tc.until))
				t.Cleanup(func() {
					agentLogsCmd.Flags().Set("until", "") //nolint:errcheck
					agentLogsCmd.Flags().Lookup("until").Changed = false
				})
			}
			if tc.limit != "" {
				require.NoError(t, agentLogsCmd.Flags().Set("limit", tc.limit))
				t.Cleanup(func() {
					agentLogsCmd.Flags().Set("limit", strconv.Itoa(agentLogsDefaultLines)) //nolint:errcheck
					agentLogsCmd.Flags().Lookup("limit").Changed = false
				})
			}
			if tc.tail {
				require.NoError(t, agentLogsCmd.Flags().Set("tail", "true"))
				t.Cleanup(func() { agentLogsCmd.Flags().Set("tail", "false") }) //nolint:errcheck
			}

			buf := &bytes.Buffer{}
			agentLogsCmd.SetOut(buf)
			errBuf := &bytes.Buffer{}
			agentLogsCmd.SetErr(errBuf)
			t.Cleanup(func() { agentLogsCmd.SetErr(nil) })

			ctx := context.Background()
			if tc.tail {
				// cancel the context after a brief delay so the reconnect loop exits
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
				defer cancel()
			}
			agentLogsCmd.SetContext(ctx)

			err := runAgentLogs(agentLogsCmd, nil)
			if tc.wantErr {
				require.Error(t, err)
				if tc.wantErrText != "" {
					assert.EqualError(t, err, tc.wantErrText)
				}
				if tc.wantNoRequests {
					assert.Zero(t, requests, "a bad flag value should fail before any API call")
				}
			} else {
				require.NoError(t, err)
				if tc.wantNoOut {
					assert.Empty(t, buf.String(), "hints go to stderr so piped stdout holds only log lines")
				} else if tc.wantExactOut != "" {
					assert.Equal(t, tc.wantExactOut, buf.String())
				} else {
					assert.Contains(t, buf.String(), tc.wantOut)
				}
				wantErrOut := tc.wantErrOut
				if tc.wantCappedLastWindow != 0 {
					start, err := time.Parse(time.RFC3339, capturedSince)
					require.NoError(t, err)
					wantErrOut = msgLogsCapped(agentLogsDefaultLines, logWindow{Start: start, Last: tc.wantCappedLastWindow}, false) + "\n"
				}
				assert.Equal(t, wantErrOut, errBuf.String(), "stderr holds only the empty-result hint or the cap note")
				if !tc.wantSince.IsZero() {
					assert.Equal(t, tc.wantSince.Format(time.RFC3339Nano), capturedSince, "server should receive since as RFC3339Nano in UTC")
				}
				if tc.wantWindow != 0 {
					since, err := time.Parse(time.RFC3339, capturedSince)
					require.NoError(t, err, "server should receive an RFC3339 since")
					assert.WithinDuration(t, time.Now().UTC().Add(-tc.wantWindow), since, 5*time.Second)
				}
				switch {
				case !tc.wantUntil.IsZero():
					assert.Equal(t, tc.wantUntil.Format(time.RFC3339Nano), capturedUntil, "server should receive until as RFC3339Nano in UTC")
				case tc.wantUntilAgo != 0:
					until, err := time.Parse(time.RFC3339Nano, capturedUntil)
					require.NoError(t, err, "server should receive an RFC3339Nano until")
					assert.WithinDuration(t, time.Now().UTC().Add(-tc.wantUntilAgo), until, 5*time.Second)
				default:
					assert.Empty(t, capturedUntil, "with no --until the window ends now")
				}
				if capturedUntil != "" {
					since, err := time.Parse(time.RFC3339, capturedSince)
					require.NoError(t, err)
					until, err := time.Parse(time.RFC3339Nano, capturedUntil)
					require.NoError(t, err)
					assert.True(t, since.Before(until), "since %s should be before until %s", since, until)
				}
				if tc.wantTailLines != "" {
					assert.Equal(t, tc.wantTailLines, capturedTailLines)
				}
				if tc.wantWorkload != "" {
					assert.Equal(t, tc.wantWorkload, capturedWorkload, "server should receive resolved workload name")
				}
				assert.Equal(t, tc.wantContainer, capturedContainer, "server should receive resolved container")
			}
			if tc.useID {
				assert.False(t, lookupCalled, "lookup should be skipped when --id is provided")
			}
		})
	}
}

// TestAgentLogsPaging runs the command against a server that keeps lines and
// answers each request as Loki does, so it covers the requests after the first
// and the notes that only paging prints.
func TestAgentLogsPaging(t *testing.T) {
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	distinct := func(n int) []logEntry {
		entries := make([]logEntry, n)
		for i := range entries {
			entries[i] = logEntry{Timestamp: formatLogTime(base.Add(time.Duration(i) * time.Millisecond)), Message: fmt.Sprintf("line %d", i)}
		}
		return entries
	}
	burstAt := base.Add(time.Hour)
	burst := distinct(10)
	for i := range agentLogsBatchLines + 3 {
		burst = append(burst, logEntry{Timestamp: formatLogTime(burstAt), Message: fmt.Sprintf("burst %d", i)})
	}
	lines6000 := distinct(6000)
	// The first batch's oldest tenth is read again, so the second request ends just past the cut above it.
	cutOfFirstBatch, err := time.Parse(time.RFC3339, lines6000[6000-agentLogsBatchLines+agentLogsBatchLines/10].Timestamp)
	require.NoError(t, err)

	cases := []struct {
		name        string
		stored      []logEntry
		ignoreUntil bool
		// failSecond makes the second logs request fail with a 502.
		failSecond   bool
		limit        int
		wantLines    int
		wantRequests int
		// wantSecondUntil is the until the second request sends, or zero to skip the check.
		wantSecondUntil time.Time
		wantErrOut      func(start time.Time) string
		// wantErr is the error runAgentLogs returns, or empty for none.
		wantErr string
	}{
		{
			name: "paging past one batch keeps since and ends just past the cut", stored: lines6000, limit: 5500,
			wantLines: 5500, wantRequests: 2, wantSecondUntil: cutOfFirstBatch.Add(time.Nanosecond),
			wantErrOut: func(start time.Time) string {
				return msgLogsCapped(5500, logWindow{Start: start, Last: agentLogsDefaultWindow}, false) + "\n"
			},
		},
		{
			name: "a fallback that ignores until on the second batch says older lines can't be read", stored: lines6000, ignoreUntil: true, limit: 6000,
			wantLines: agentLogsBatchLines, wantRequests: 2,
			wantErrOut: func(time.Time) string { return msgLogsCannotPage(agentLogsBatchLines) + "\n" },
		},
		{
			name: "a failed later batch prints the lines read so far and exits with an error", stored: lines6000, failSecond: true, limit: 6000,
			wantLines: agentLogsBatchLines * 9 / 10, wantRequests: 2,
			wantErrOut: func(time.Time) string { return "" },
			wantErr:    errLogsStoppedEarly(agentLogsBatchLines*9/10, errors.New("")).Error(),
		},
		{
			name: "a capped read at the most --limit allows points to --until", stored: distinct(55000), limit: agentLogsMaxLines,
			wantLines: agentLogsMaxLines, wantRequests: 12,
			wantErrOut: func(start time.Time) string {
				return msgLogsCapped(agentLogsMaxLines, logWindow{Start: start, Last: agentLogsDefaultWindow}, true) + "\n"
			},
		},
		{
			name: "a fallback pod with fewer lines than a batch prints no can't-page note", stored: distinct(3000), ignoreUntil: true, limit: 6000,
			wantLines: 3000, wantRequests: 2,
			wantErrOut: func(time.Time) string { return "" },
		},
		{
			name: "an instant with more lines than a batch is skipped with a note", stored: burst, limit: 6000,
			wantLines: agentLogsBatchLines + 10, wantRequests: 3,
			wantErrOut: func(time.Time) string { return msgLogsInstantSkipped(agentLogsBatchLines, burstAt) + "\n" },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			type logsRequest struct{ since, until string }
			var requests []logsRequest
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "/logs"):
					q := r.URL.Query()
					requests = append(requests, logsRequest{since: q.Get("since"), until: q.Get("until")})
					if tc.failSecond && len(requests) == 2 {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					n, err := strconv.Atoi(q.Get("tailLines"))
					if !assert.NoError(t, err, "tailLines is an integer") {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					var before []logEntry
					until, _ := time.Parse(time.RFC3339, q.Get("until"))
					for _, e := range tc.stored {
						ts, _ := time.Parse(time.RFC3339, e.Timestamp)
						if tc.ignoreUntil || until.IsZero() || ts.Before(until) {
							before = append(before, e)
						}
					}
					w.Header().Set("Content-Type", "application/json")
					assert.NoError(t, json.NewEncoder(w).Encode(before[max(0, len(before)-n):]))
				case strings.Contains(r.URL.Path, "/deployments/"):
					jsonHandler(http.StatusOK, map[string]any{"deployment": map[string]any{
						"id":        "dep-abc-123",
						"workloads": []any{map[string]any{"name": "my-agent-agent", "component": "agent"}},
					}})(w, r)
				default:
					jsonHandler(http.StatusOK, map[string]any{"deployments": []any{
						map[string]any{"id": "dep-abc-123", "name": "my-agent", "display_name": "my-agent", "build_id": "abc12345", "status": "active", "created_at": "2026-01-01T10:00:00Z"},
					}, "count": 1})(w, r)
				}
			})
			setupAgentTest(t, handler)
			setAgentTargetName(t, agentLogsCmd, "my-agent")
			require.NoError(t, agentLogsCmd.Flags().Set("limit", strconv.Itoa(tc.limit)))
			t.Cleanup(func() {
				agentLogsCmd.Flags().Set("limit", strconv.Itoa(agentLogsDefaultLines)) //nolint:errcheck
				agentLogsCmd.Flags().Lookup("limit").Changed = false
			})
			out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
			agentLogsCmd.SetOut(out)
			agentLogsCmd.SetErr(errOut)
			t.Cleanup(func() { agentLogsCmd.SetErr(nil) })
			agentLogsCmd.SetContext(context.Background())

			err := runAgentLogs(agentLogsCmd, nil)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.True(t, strings.HasPrefix(err.Error(), tc.wantErr), "got %q, want it to start with %q", err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, requests, tc.wantRequests)
			for _, req := range requests[1:] {
				assert.Equal(t, requests[0].since, req.since, "every batch reads the same window start")
				assert.NotEmpty(t, req.until, "batches after the first end at the previous batch's oldest line")
			}
			if !tc.wantSecondUntil.IsZero() {
				assert.Equal(t, formatLogTime(tc.wantSecondUntil), requests[1].until)
			}
			assert.Equal(t, tc.wantLines, strings.Count(out.String(), "\n"))
			start, err := time.Parse(time.RFC3339, requests[0].since)
			require.NoError(t, err)
			assert.Equal(t, tc.wantErrOut(start), errOut.String())
		})
	}
}
