package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setEvalConfigureFlag(t *testing.T, name, value string) {
	t.Helper()
	require.NoError(t, evalConfigureCmd.Flags().Set(name, value))
	t.Cleanup(func() {
		f := evalConfigureCmd.Flags().Lookup(name)
		_ = f.Value.Set(f.DefValue)
		f.Changed = false
	})
}

func TestEvalConfigure(t *testing.T) {
	dep := map[string]any{
		"id": "dep-abc-123", "name": "coach", "display_name": "coach-dev",
		"build_id": "abc12345", "namespace": "astro-testaccount", "status": "active", "created_at": "2026-05-28T10:00:00Z",
	}
	listPayload := map[string]any{"deployments": []any{dep}, "count": 1}
	off := datasetAutoAddSettings{MinConfidence: 0.9}
	on := datasetAutoAddSettings{Enabled: true, MinConfidence: 0.8, UpdateOnReevaluation: true}
	const settingsPath = "/api/v1/agents/testaccount/coach/evaluations/dataset-auto-add"
	const getRequest = "GET " + settingsPath + "?deployment_id=dep-abc-123"

	cases := []struct {
		name         string
		flags        map[string]string
		current      datasetAutoAddSettings
		getStatus    int
		writeStatus  int
		writeBody    any
		wantRequests []string
		wantPutBody  map[string]any
		wantErr      string
		wantOut      []string
	}{
		{name: "no flags prints the settings when auto-add is on", current: on,
			wantRequests: []string{getRequest},
			wantOut:      []string{"Auto-add to dataset\n    Status:                   on\n", "    Minimum confidence:       80%\n", "    Update on re-evaluation:  on"}},
		{name: "no flags prints a three-decimal minimum without rounding it",
			current:      datasetAutoAddSettings{Enabled: true, MinConfidence: 0.995},
			wantRequests: []string{getRequest},
			wantOut:      []string{"    Minimum confidence:       99.5%\n"}},
		{name: "no flags prints only the switch when auto-add is off", current: off,
			wantRequests: []string{getRequest},
			wantOut:      []string{"Auto-add to dataset\n    Status:                   off\n"}},
		{name: "turning auto-add on starts from the defaults", current: off,
			flags:        map[string]string{"auto-add": "on"},
			writeBody:    datasetAutoAddSettings{Enabled: true, MinConfidence: 0.9},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "min_confidence": 0.9, "update_on_reevaluation": false},
			wantOut:      []string{"Auto-add to dataset\n    Status:                   on\n", "    Minimum confidence:       90%\n"}},
		{name: "turning auto-add on applies the settings passed with it", current: off,
			flags:        map[string]string{"auto-add": "on", "auto-add-min-confidence": "0.75", "auto-add-update-on-reevaluation": "true"},
			writeBody:    datasetAutoAddSettings{Enabled: true, MinConfidence: 0.75, UpdateOnReevaluation: true},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "min_confidence": 0.75, "update_on_reevaluation": true}},
		{name: "changing the minimum keeps the saved update setting", current: on,
			flags:        map[string]string{"auto-add-min-confidence": "0.95"},
			writeBody:    datasetAutoAddSettings{Enabled: true, MinConfidence: 0.95, UpdateOnReevaluation: true},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "min_confidence": 0.95, "update_on_reevaluation": true}},
		{name: "update flag set to false turns updates off and keeps the minimum", current: on,
			flags:        map[string]string{"auto-add-update-on-reevaluation": "false"},
			writeBody:    datasetAutoAddSettings{Enabled: true, MinConfidence: 0.8},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "min_confidence": 0.8, "update_on_reevaluation": false}},
		{name: "turning auto-add off when it is already off sends no delete", current: off,
			flags:        map[string]string{"auto-add": "off"},
			wantRequests: []string{getRequest},
			wantOut:      []string{"Auto-add to dataset\n    Status:                   off\n"}},
		{name: "turning auto-add off deletes the setting", current: on,
			flags:        map[string]string{"auto-add": "off"},
			writeBody:    off,
			wantRequests: []string{getRequest, "DELETE " + settingsPath + "?deployment_id=dep-abc-123"},
			wantOut:      []string{"Auto-add to dataset\n    Status:                   off\n"}},
		{name: "json output prints the saved settings", current: on,
			flags:        map[string]string{"json": "true"},
			wantRequests: []string{getRequest},
			wantOut:      []string{`"min_confidence": 0.8`}},
		{name: "a setting flag while auto-add is off is rejected before writing", current: off,
			flags:        map[string]string{"auto-add-min-confidence": "0.8"},
			wantRequests: []string{getRequest},
			wantErr:      errEvalConfigureAutoAddIsOff("coach-dev").Error()},
		{name: "evaluation not configured on the server", getStatus: http.StatusServiceUnavailable,
			wantRequests: []string{getRequest},
			wantErr:      errEvaluationNotConfigured().Error()},
		{name: "deployment not found", getStatus: http.StatusNotFound,
			wantRequests: []string{getRequest},
			wantErr:      errAgentDeploymentNotFound("coach-dev").Error()},
		{name: "a server validation error is reported", current: on,
			flags:        map[string]string{"auto-add-min-confidence": "0.5"},
			writeStatus:  http.StatusBadRequest,
			writeBody:    map[string]any{"error": "min_confidence must be a number from 0 to 1"},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantErr:      errEvalConfigureInvalid("min_confidence must be a number from 0 to 1").Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			var putBody map[string]any
			setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/auto-run") {
					jsonHandler(http.StatusOK, evalAutoRunSettings{})(w, r)
					return
				}
				if !strings.HasSuffix(r.URL.Path, "/dataset-auto-add") {
					jsonHandler(http.StatusOK, listPayload)(w, r)
					return
				}
				request := r.Method + " " + r.URL.Path
				if r.URL.RawQuery != "" {
					request += "?" + r.URL.RawQuery
				}
				requests = append(requests, request)
				switch r.Method {
				case http.MethodGet:
					if tc.getStatus != 0 {
						jsonHandler(tc.getStatus, map[string]any{"error": http.StatusText(tc.getStatus)})(w, r)
						return
					}
					jsonHandler(http.StatusOK, tc.current)(w, r)
				default:
					if r.Method == http.MethodPut {
						_ = json.NewDecoder(r.Body).Decode(&putBody)
					}
					status := tc.writeStatus
					if status == 0 {
						status = http.StatusOK
					}
					jsonHandler(status, tc.writeBody)(w, r)
				}
			}))
			evalServerURLOverride = agentServerURLOverride
			t.Cleanup(func() { evalServerURLOverride = "" })

			setAgentTargetName(t, evalConfigureCmd, "coach")
			for name, value := range tc.flags {
				setEvalConfigureFlag(t, name, value)
			}
			buf := &bytes.Buffer{}
			evalConfigureCmd.SetOut(buf)
			evalConfigureCmd.SetContext(context.Background())

			err := runEvalConfigure(evalConfigureCmd, nil)

			assert.Equal(t, tc.wantRequests, requests, "settings requests in order")
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.wantPutBody != nil {
				assert.Equal(t, tc.wantPutBody, putBody)
			}
			for _, line := range tc.wantOut {
				assert.Contains(t, buf.String(), line)
			}
		})
	}
}

func TestEvalConfigureAutoRun(t *testing.T) {
	dep := map[string]any{
		"id": "dep-abc-123", "name": "coach", "display_name": "coach-dev",
		"build_id": "abc12345", "namespace": "astro-testaccount", "status": "active", "created_at": "2026-05-28T10:00:00Z",
	}
	listPayload := map[string]any{"deployments": []any{dep}, "count": 1}
	off := evalAutoRunSettings{RunsToday: 3}
	on := evalAutoRunSettings{Enabled: true, SampleRate: 0.1, MaxRunsPerDay: 150, RunsToday: 37}
	const settingsPath = "/api/v1/agents/testaccount/coach/evaluations/auto-run"
	const getRequest = "GET " + settingsPath + "?deployment_id=dep-abc-123"

	cases := []struct {
		name         string
		flags        map[string]string
		current      evalAutoRunSettings
		getStatus    int
		writeStatus  int
		writeBody    any
		wantRequests []string
		wantPutBody  map[string]any
		wantErr      string
		wantOut      []string
	}{
		{name: "no flags prints the auto-run settings and today's runs", current: on,
			wantRequests: []string{getRequest},
			wantOut:      []string{"Auto-run AI judge\n    Status:                   on\n", "    Sample rate:              10%\n", "    Daily cap:                150 runs", "    Runs today:               37\n"}},
		{name: "no flags prints only the switch when auto-run is off", current: off,
			wantRequests: []string{getRequest},
			wantOut:      []string{"Auto-run AI judge\n    Status:                   off\n"}},
		{name: "turning auto-run on sends the rate and the default cap", current: off,
			flags:        map[string]string{"auto-run": "on", "auto-run-sample-rate": "0.25"},
			writeBody:    evalAutoRunSettings{Enabled: true, SampleRate: 0.25, MaxRunsPerDay: evalAutoRunDefaultDailyCap},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "sample_rate": 0.25, "max_runs_per_day": float64(evalAutoRunDefaultDailyCap)},
			wantOut:      []string{"Auto-run AI judge\n    Status:                   on\n", "    Sample rate:              25%\n", "    Runs today:               3\n"}},
		{name: "turning auto-run on applies the cap passed with it", current: off,
			flags:        map[string]string{"auto-run": "on", "auto-run-sample-rate": "1", "auto-run-daily-cap": "50"},
			writeBody:    evalAutoRunSettings{Enabled: true, SampleRate: 1, MaxRunsPerDay: 50},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "sample_rate": float64(1), "max_runs_per_day": float64(50)}},
		{name: "turning auto-run on without a rate is rejected before writing", current: off,
			flags:        map[string]string{"auto-run": "on"},
			wantRequests: []string{getRequest},
			wantErr:      errEvalConfigureAutoRunNeedsSampleRate("coach-dev").Error()},
		{name: "changing the cap keeps the saved rate", current: on,
			flags:        map[string]string{"auto-run-daily-cap": "500"},
			writeBody:    evalAutoRunSettings{Enabled: true, SampleRate: 0.1, MaxRunsPerDay: 500},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "sample_rate": 0.1, "max_runs_per_day": float64(500)},
			wantOut:      []string{"    Daily cap:                500 runs", "    Runs today:               37\n"}},
		{name: "a cap of one prints the singular", current: on,
			flags:        map[string]string{"auto-run-daily-cap": "1"},
			writeBody:    evalAutoRunSettings{Enabled: true, SampleRate: 0.1, MaxRunsPerDay: 1},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "sample_rate": 0.1, "max_runs_per_day": float64(1)},
			wantOut:      []string{"    Daily cap:                1 run\n"}},
		{name: "changing the rate keeps the saved cap", current: on,
			flags:        map[string]string{"auto-run-sample-rate": "0.5"},
			writeBody:    evalAutoRunSettings{Enabled: true, SampleRate: 0.5, MaxRunsPerDay: 150},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantPutBody:  map[string]any{"deployment_id": "dep-abc-123", "sample_rate": 0.5, "max_runs_per_day": float64(150)}},
		{name: "turning auto-run off when it is already off sends no delete", current: off,
			flags:        map[string]string{"auto-run": "off"},
			wantRequests: []string{getRequest},
			wantOut:      []string{"Auto-run AI judge\n    Status:                   off\n"}},
		{name: "turning auto-run off deletes the setting", current: on,
			flags:        map[string]string{"auto-run": "off"},
			writeBody:    evalAutoRunSettings{},
			wantRequests: []string{getRequest, "DELETE " + settingsPath + "?deployment_id=dep-abc-123"},
			wantOut:      []string{"Auto-run AI judge\n    Status:                   off\n"}},
		{name: "json output after turning auto-run off drops the old rate and cap", current: on,
			flags:        map[string]string{"auto-run": "off", "json": "true"},
			writeBody:    map[string]any{"enabled": false},
			wantRequests: []string{getRequest, "DELETE " + settingsPath + "?deployment_id=dep-abc-123"},
			wantOut:      []string{`"auto_run": {` + "\n" + `    "enabled": false,` + "\n" + `    "runs_today": 37` + "\n" + `  }`}},
		{name: "a setting flag while auto-run is off is rejected before writing", current: off,
			flags:        map[string]string{"auto-run-daily-cap": "80"},
			wantRequests: []string{getRequest},
			wantErr:      errEvalConfigureAutoRunIsOff("coach-dev").Error()},
		{name: "json output nests auto-run beside the auto-add fields", current: on,
			flags:        map[string]string{"json": "true"},
			wantRequests: []string{getRequest},
			wantOut:      []string{`"min_confidence": 0.9`, `"auto_run": {`, `"sample_rate": 0.1`, `"runs_today": 37`}},
		{name: "deployment not found", getStatus: http.StatusNotFound,
			wantRequests: []string{getRequest},
			wantErr:      errAgentDeploymentNotFound("coach-dev").Error()},
		{name: "a server validation error is reported", current: on,
			flags:        map[string]string{"auto-run-daily-cap": "5"},
			writeStatus:  http.StatusBadRequest,
			writeBody:    map[string]any{"error": "max_runs_per_day must be from 1 to 2147483647"},
			wantRequests: []string{getRequest, "PUT " + settingsPath},
			wantErr:      errEvalConfigureInvalid("max_runs_per_day must be from 1 to 2147483647").Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			var putBody map[string]any
			setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/dataset-auto-add") {
					jsonHandler(http.StatusOK, datasetAutoAddSettings{MinConfidence: 0.9})(w, r)
					return
				}
				if !strings.HasSuffix(r.URL.Path, "/auto-run") {
					jsonHandler(http.StatusOK, listPayload)(w, r)
					return
				}
				request := r.Method + " " + r.URL.Path
				if r.URL.RawQuery != "" {
					request += "?" + r.URL.RawQuery
				}
				requests = append(requests, request)
				switch r.Method {
				case http.MethodGet:
					if tc.getStatus != 0 {
						jsonHandler(tc.getStatus, map[string]any{"error": http.StatusText(tc.getStatus)})(w, r)
						return
					}
					jsonHandler(http.StatusOK, tc.current)(w, r)
				default:
					if r.Method == http.MethodPut {
						_ = json.NewDecoder(r.Body).Decode(&putBody)
					}
					status := tc.writeStatus
					if status == 0 {
						status = http.StatusOK
					}
					jsonHandler(status, tc.writeBody)(w, r)
				}
			}))
			evalServerURLOverride = agentServerURLOverride
			t.Cleanup(func() { evalServerURLOverride = "" })

			setAgentTargetName(t, evalConfigureCmd, "coach")
			for name, value := range tc.flags {
				setEvalConfigureFlag(t, name, value)
			}
			buf := &bytes.Buffer{}
			evalConfigureCmd.SetOut(buf)
			evalConfigureCmd.SetContext(context.Background())

			err := runEvalConfigure(evalConfigureCmd, nil)

			assert.Equal(t, tc.wantRequests, requests, "auto-run requests in order")
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.wantPutBody != nil {
				assert.Equal(t, tc.wantPutBody, putBody)
			}
			for _, line := range tc.wantOut {
				assert.Contains(t, buf.String(), line)
			}
		})
	}
}

func TestEvalConfigureChangesAutoAddAndAutoRunTogether(t *testing.T) {
	dep := map[string]any{
		"id": "dep-abc-123", "name": "coach", "display_name": "coach-dev",
		"build_id": "abc12345", "namespace": "astro-testaccount", "status": "active", "created_at": "2026-05-28T10:00:00Z",
	}
	listPayload := map[string]any{"deployments": []any{dep}, "count": 1}
	const autoAddPath = "/api/v1/agents/testaccount/coach/evaluations/dataset-auto-add"
	const autoRunPath = "/api/v1/agents/testaccount/coach/evaluations/auto-run"
	const query = "?deployment_id=dep-abc-123"
	savedAutoAdd := datasetAutoAddSettings{Enabled: true, MinConfidence: 0.8}

	cases := []struct {
		name          string
		flags         map[string]string
		autoRunStatus int
		autoRunBody   any
		wantRequests  []string
		wantErr       string
		wantOut       []string
	}{
		{name: "both settings are saved and printed",
			flags:         map[string]string{"auto-add": "on", "auto-add-min-confidence": "0.8", "auto-run": "on", "auto-run-sample-rate": "0.1"},
			autoRunStatus: http.StatusOK,
			autoRunBody:   evalAutoRunSettings{Enabled: true, SampleRate: 0.1, MaxRunsPerDay: evalAutoRunDefaultDailyCap},
			wantRequests:  []string{"GET " + autoAddPath + query, "GET " + autoRunPath + query, "PUT " + autoAddPath, "PUT " + autoRunPath},
			wantOut:       []string{"Auto-add to dataset\n    Status:                   on\n", "Auto-run AI judge\n    Status:                   on\n"}},
		{name: "an auto-run server error says auto-add was already saved",
			flags:         map[string]string{"auto-add": "on", "auto-run": "on", "auto-run-sample-rate": "0.1"},
			autoRunStatus: http.StatusBadRequest,
			autoRunBody:   map[string]any{"error": "sample_rate must be greater than 0 and at most 1"},
			wantRequests:  []string{"GET " + autoAddPath + query, "GET " + autoRunPath + query, "PUT " + autoAddPath, "PUT " + autoRunPath},
			wantErr: errEvalConfigureAutoRunNotSaved("coach-dev",
				errEvalConfigureInvalid("sample_rate must be greater than 0 and at most 1")).Error()},
		{name: "a rejected auto-run flag stops the command before auto-add is written",
			flags:        map[string]string{"auto-add": "on", "auto-run": "on"},
			wantRequests: []string{"GET " + autoAddPath + query, "GET " + autoRunPath + query},
			wantErr:      errEvalConfigureAutoRunNeedsSampleRate("coach-dev").Error()},
		{name: "a rejected auto-add flag stops the command before auto-run is written",
			flags:        map[string]string{"auto-add-min-confidence": "0.8", "auto-run": "on", "auto-run-sample-rate": "0.1"},
			wantRequests: []string{"GET " + autoAddPath + query, "GET " + autoRunPath + query},
			wantErr:      errEvalConfigureAutoAddIsOff("coach-dev").Error()},
		{name: "an auto-run error is reported as is when auto-add had nothing to write",
			flags:         map[string]string{"auto-add": "off", "auto-run": "on", "auto-run-sample-rate": "0.1"},
			autoRunStatus: http.StatusBadRequest,
			autoRunBody:   map[string]any{"error": "sample_rate must be greater than 0 and at most 1"},
			wantRequests:  []string{"GET " + autoAddPath + query, "GET " + autoRunPath + query, "PUT " + autoRunPath},
			wantErr:       errEvalConfigureInvalid("sample_rate must be greater than 0 and at most 1").Error()},
		{name: "an auto-run error without an auto-add change is reported as is",
			flags:         map[string]string{"auto-run": "on", "auto-run-sample-rate": "0.1"},
			autoRunStatus: http.StatusBadRequest,
			autoRunBody:   map[string]any{"error": "sample_rate must be greater than 0 and at most 1"},
			wantRequests:  []string{"GET " + autoAddPath + query, "GET " + autoRunPath + query, "PUT " + autoRunPath},
			wantErr:       errEvalConfigureInvalid("sample_rate must be greater than 0 and at most 1").Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				isAutoAdd := strings.HasSuffix(r.URL.Path, "/dataset-auto-add")
				isAutoRun := strings.HasSuffix(r.URL.Path, "/auto-run")
				if !isAutoAdd && !isAutoRun {
					jsonHandler(http.StatusOK, listPayload)(w, r)
					return
				}
				request := r.Method + " " + r.URL.Path
				if r.URL.RawQuery != "" {
					request += "?" + r.URL.RawQuery
				}
				requests = append(requests, request)
				switch {
				case isAutoAdd && r.Method == http.MethodGet:
					jsonHandler(http.StatusOK, datasetAutoAddSettings{MinConfidence: 0.9})(w, r)
				case isAutoAdd:
					jsonHandler(http.StatusOK, savedAutoAdd)(w, r)
				case r.Method == http.MethodGet:
					jsonHandler(http.StatusOK, evalAutoRunSettings{})(w, r)
				default:
					jsonHandler(tc.autoRunStatus, tc.autoRunBody)(w, r)
				}
			}))
			evalServerURLOverride = agentServerURLOverride
			t.Cleanup(func() { evalServerURLOverride = "" })

			setAgentTargetName(t, evalConfigureCmd, "coach")
			for name, value := range tc.flags {
				setEvalConfigureFlag(t, name, value)
			}
			buf := &bytes.Buffer{}
			evalConfigureCmd.SetOut(buf)
			evalConfigureCmd.SetContext(context.Background())

			err := runEvalConfigure(evalConfigureCmd, nil)

			assert.Equal(t, tc.wantRequests, requests, "settings requests in order")
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			for _, line := range tc.wantOut {
				assert.Contains(t, buf.String(), line)
			}
		})
	}
}

func TestEvalConfigureRejectsInvalidFlagsBeforeCallingTheServer(t *testing.T) {
	cases := []struct {
		name    string
		flags   map[string]string
		wantErr string
	}{
		{name: "auto-add value other than on or off",
			flags: map[string]string{"auto-add": "yes"}, wantErr: errEvalConfigureAutoAddValue("yes").Error()},
		{name: "minimum above 1",
			flags: map[string]string{"auto-add-min-confidence": "1.5"}, wantErr: errEvalConfigureMinConfidence("1.5").Error()},
		{name: "minimum below 0",
			flags: map[string]string{"auto-add-min-confidence": "-0.1"}, wantErr: errEvalConfigureMinConfidence("-0.1").Error()},
		{name: "minimum that is not a number",
			flags: map[string]string{"auto-add-min-confidence": "high"}, wantErr: errEvalConfigureMinConfidence("high").Error()},
		{name: "minimum that is NaN",
			flags: map[string]string{"auto-add-min-confidence": "NaN"}, wantErr: errEvalConfigureMinConfidence("NaN").Error()},
		{name: "off with a minimum",
			flags: map[string]string{"auto-add": "off", "auto-add-min-confidence": "0.8"}, wantErr: errEvalConfigureOffWithSettings().Error()},
		{name: "off with the update flag",
			flags: map[string]string{"auto-add": "off", "auto-add-update-on-reevaluation": "true"}, wantErr: errEvalConfigureOffWithSettings().Error()},
		{name: "auto-run value other than on or off",
			flags: map[string]string{"auto-run": "yes"}, wantErr: errEvalConfigureAutoRunValue("yes").Error()},
		{name: "sample rate of 0",
			flags: map[string]string{"auto-run-sample-rate": "0"}, wantErr: errEvalConfigureSampleRate("0").Error()},
		{name: "sample rate above 1",
			flags: map[string]string{"auto-run-sample-rate": "1.5"}, wantErr: errEvalConfigureSampleRate("1.5").Error()},
		{name: "sample rate that is NaN",
			flags: map[string]string{"auto-run-sample-rate": "NaN"}, wantErr: errEvalConfigureSampleRate("NaN").Error()},
		{name: "daily cap of 0",
			flags: map[string]string{"auto-run-daily-cap": "0"}, wantErr: errEvalConfigureDailyCap("0").Error()},
		{name: "daily cap that is not a whole number",
			flags: map[string]string{"auto-run-daily-cap": "2.5"}, wantErr: errEvalConfigureDailyCap("2.5").Error()},
		{name: "daily cap above the server's limit",
			flags: map[string]string{"auto-run-daily-cap": "2147483648"}, wantErr: errEvalConfigureDailyCap("2147483648").Error()},
		{name: "auto-run off with a sample rate",
			flags: map[string]string{"auto-run": "off", "auto-run-sample-rate": "0.1"}, wantErr: errEvalConfigureAutoRunOffWithSettings().Error()},
		{name: "auto-run off with a daily cap",
			flags: map[string]string{"auto-run": "off", "auto-run-daily-cap": "10"}, wantErr: errEvalConfigureAutoRunOffWithSettings().Error()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				jsonHandler(http.StatusOK, nil)(w, r)
			}))
			evalServerURLOverride = agentServerURLOverride
			t.Cleanup(func() { evalServerURLOverride = "" })

			setAgentTargetName(t, evalConfigureCmd, "coach")
			for name, value := range tc.flags {
				setEvalConfigureFlag(t, name, value)
			}
			evalConfigureCmd.SetContext(context.Background())

			require.EqualError(t, runEvalConfigure(evalConfigureCmd, nil), tc.wantErr)
			assert.False(t, called, "an invalid flag is rejected before any request")
		})
	}
}

func TestParseMinConfidenceAcceptsAnyNumberFromZeroToOne(t *testing.T) {
	for value, want := range map[string]float64{"0": 0, "1": 1, "0.9": 0.9, "0.75": 0.75, ".5": 0.5, "0.855": 0.855, "9e-1": 0.9} {
		got, err := parseMinConfidence(value)
		require.NoError(t, err, value)
		assert.InDelta(t, want, got, 1e-9, value)
	}
}

func TestFormatPercentKeepsEveryDecimalPlace(t *testing.T) {
	cases := map[float64]string{0: "0%", 1: "100%", 0.8: "80%", 0.9: "90%", 0.75: "75%", 0.855: "85.5%", 0.995: "99.5%", 0.001: "0.1%", 0.12345: "12.345%"}
	for value, want := range cases {
		assert.Equal(t, want, formatPercent(value), "formatPercent(%v)", value)
	}
}

func TestEvalConfigureRejectsPositionalArgs(t *testing.T) {
	require.EqualError(t, agentTargetArgs(evalConfigureCmd, []string{"coach"}), errAgentUnexpectedArgument("coach").Error())
}

func TestEvalConfigureExternalAgentSendsNoDeployment(t *testing.T) {
	const autoAddPath = "/api/v1/agents/testaccount/bot/evaluations/dataset-auto-add"
	const autoRunPath = "/api/v1/agents/testaccount/bot/evaluations/auto-run"
	var requests []string
	var autoRunBody map[string]any
	setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			request += "?" + r.URL.RawQuery
		}
		requests = append(requests, request)
		switch {
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/auto-run"):
			_ = json.NewDecoder(r.Body).Decode(&autoRunBody)
			jsonHandler(http.StatusOK, evalAutoRunSettings{Enabled: true, SampleRate: 0.5, MaxRunsPerDay: evalAutoRunDefaultDailyCap})(w, r)
		case strings.HasSuffix(r.URL.Path, "/dataset-auto-add"):
			jsonHandler(http.StatusOK, datasetAutoAddSettings{})(w, r)
		default:
			jsonHandler(http.StatusOK, evalAutoRunSettings{})(w, r)
		}
	}))
	evalServerURLOverride = agentServerURLOverride
	t.Cleanup(func() { evalServerURLOverride = "" })
	setCmdFlag(t, evalConfigureCmd, "agent", "bot", "")
	setEvalConfigureFlag(t, "auto-run", "on")
	setEvalConfigureFlag(t, "auto-run-sample-rate", "0.5")
	buf := &bytes.Buffer{}
	evalConfigureCmd.SetOut(buf)
	evalConfigureCmd.SetContext(context.Background())

	require.NoError(t, runEvalConfigure(evalConfigureCmd, nil))

	assert.Equal(t, []string{"GET /api/v1/agents/testaccount/bot", "GET " + autoAddPath, "GET " + autoRunPath, "PUT " + autoRunPath}, requests)
	assert.Equal(t, map[string]any{"deployment_id": "", "sample_rate": 0.5, "max_runs_per_day": float64(evalAutoRunDefaultDailyCap)}, autoRunBody)
	assert.Contains(t, buf.String(), "Evaluation settings for bot")
}
