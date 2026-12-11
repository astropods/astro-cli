package cmd

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSandboxDelete(t *testing.T) {
	const path = opsDeployment + "/sandboxes/sb-1"
	cases := []struct {
		name     string
		flags    map[string]string
		reply    opsReply
		wantReqs []opsRequest
		wantErr  error
		wantOut  string
	}{
		{
			name:     "deletes with a matching confirmation",
			flags:    map[string]string{"name": "my-agent", "confirm": "sb-1"},
			reply:    opsReply{status: http.StatusNoContent},
			wantReqs: []opsRequest{{Method: http.MethodDelete, Path: path}},
			wantOut:  msgSandboxDeleted("sb-1", "my-agent"),
		},
		{
			name:    "a confirmation that does not match deletes nothing",
			flags:   map[string]string{"name": "my-agent", "confirm": "sb-2"},
			wantOut: "Confirmation does not match",
		},
		{
			name:     "a 404 names the sandbox",
			flags:    map[string]string{"name": "my-agent", "confirm": "sb-1"},
			reply:    opsReply{http.StatusNotFound, map[string]any{"error": "sandbox not found"}},
			wantReqs: []opsRequest{{Method: http.MethodDelete, Path: path}},
			wantErr:  errSandboxDeleteNotFound("sb-1", "my-agent"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupAgentOpsServer(t, map[string]opsReply{"DELETE " + path: tc.reply})
			out, err := runAgentOp(t, sandboxDeleteCmd, tc.flags, "sb-1")
			if tc.wantReqs == nil {
				assert.Empty(t, *got)
			} else {
				assert.Equal(t, tc.wantReqs, *got)
			}
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.Equal(t, tc.wantErr.Error(), err.Error())
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out, tc.wantOut)
		})
	}
}

func TestSandboxDeleteWithoutTargetSendsNoRequest(t *testing.T) {
	requests := 0
	setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusInternalServerError)
	}))

	err := validateAgentOp(t, sandboxDeleteCmd, map[string]string{"confirm": "sb-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at least one of the flags in the group [name id env] is required")

	_, err = runAgentOp(t, sandboxDeleteCmd, map[string]string{"confirm": "sb-1"}, "sb-1")
	require.Error(t, err)
	assert.Zero(t, requests)
}
