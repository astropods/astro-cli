package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testGatewayPolicy() gatewayPolicy {
	return gatewayPolicy{
		Enabled:          true,
		CredentialMode:   gatewayModeFederated,
		CollectPrompts:   true,
		CollectToolCalls: false,
		ExcludedEmails:   []string{"bob@example.com"},
		RetainRawBodies:  true,
		ExcludedFields:   json.RawMessage(`["messages"]`),
		Tools:            []string{"claude-code"},
		AvailableTools: []gatewayTool{
			{ID: "claude-code", Name: "Claude Code", Billing: []string{gatewayModePassthrough, gatewayModeFederated}},
			{ID: "claude-desktop", Name: "Claude Desktop", Billing: []string{gatewayModeFederated}},
		},
	}
}

func newGatewayAdminHarness(t *testing.T) *gatewayHarness {
	t.Helper()
	h := newGatewayHarness(t)
	h.server.policy = testGatewayPolicy()
	return h
}

func runGatewayAdminCmd(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	buf := &bytes.Buffer{}
	cmd.SetOut(buf)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(context.Background())
	return buf.String(), err
}

func TestGatewayAdminCommands_AreRegisteredUnderGateway(t *testing.T) {
	for _, path := range [][]string{
		{"policy"}, {"policy", "set"},
		{"tools"}, {"tools", "enable"}, {"tools", "disable"},
		{"exclusions"}, {"exclusions", "add"}, {"exclusions", "remove"},
		{"profile", "download"},
	} {
		found, _, err := gatewayCmd.Find(path)
		require.NoError(t, err, "ast gateway %v must exist", path)
		assert.Equal(t, path[len(path)-1], found.Name(), "ast gateway %v resolves to its own command", path)
		assert.NotNil(t, found.Flags().Lookup("account"), "ast gateway %v takes --account", path)
	}
}

func TestGatewayPolicy_ShowsThePolicyWithToolNamesFromTheCatalog(t *testing.T) {
	newGatewayAdminHarness(t)

	out, err := runGatewayAdminCmd(t, newGatewayPolicyCmd())
	require.NoError(t, err)

	row := func(label, value string) string { return fmt.Sprintf("%-19s%s\n", "  "+label, value) }
	assert.Equal(t, msgGatewayPolicyHeading("alice")+"\n"+
		row("Gateway", msgGatewayOnOff(true))+
		row("Billing", "astropods")+
		row("Prompts", msgGatewayCollected(true))+
		row("Tool inputs", msgGatewayCollected(false))+
		row("Excluded users", "1")+
		row("Tools", "Claude Code"), out)
}

func TestGatewayPolicySet_SendsOnlyTheFlagsPassed(t *testing.T) {
	preserved := map[string]any{
		"enabled":           true,
		"credential_mode":   gatewayModeFederated,
		"retain_raw_bodies": true,
		"excluded_fields":   []any{"messages"},
	}
	with := func(extra map[string]any) map[string]any {
		body := map[string]any{}
		for k, v := range preserved {
			body[k] = v
		}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	cases := []struct {
		name string
		args []string
		want map[string]any
	}{
		{name: "turn prompt collection off", args: []string{"--collect-prompts=false"}, want: with(map[string]any{"collect_prompts": false})},
		{name: "turn tool input collection on", args: []string{"--collect-tool-inputs"}, want: with(map[string]any{"collect_tool_calls": true})},
		{name: "turn the gateway off", args: []string{"--enabled=false"}, want: with(map[string]any{"enabled": false})},
		{name: "billing is case-insensitive", args: []string{"--billing", "Astropods"}, want: with(nil)},
		{
			name: "several flags",
			args: []string{"--enabled", "--collect-prompts", "--collect-tool-inputs=false"},
			want: with(map[string]any{"collect_prompts": true, "collect_tool_calls": false}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)

			out, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), tc.args...)
			require.NoError(t, err)

			require.Len(t, h.server.puts, 1)
			assert.Equal(t, tc.want, h.server.puts[0], "the PUT keeps enabled and credential_mode and sends only the optional fields passed")
			assert.Contains(t, out, msgGatewayPolicySaved("alice")+"\n\n"+msgGatewayPolicyHeading("alice")+"\n")
		})
	}
}

func TestGatewayPolicySet_RejectsBadInputBeforeCallingTheServer(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr error
	}{
		{name: "no flags", args: nil, wantErr: errGatewayPolicyNoChange()},
		{name: "unknown billing", args: []string{"--billing", "federated"}, wantErr: errGatewayUnknownBilling("federated", []string{"astropods", "subscription"})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)

			_, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), tc.args...)
			require.Error(t, err)
			assert.Equal(t, tc.wantErr.Error(), err.Error())
			assert.Empty(t, h.server.puts, "a rejected command never saves the policy")
		})
	}
}

func TestGatewayPolicySet_ConfirmsBeforeLeavingAstropodsBilling(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		interactive bool
		answer      bool
		wantErr     error
		wantSaved   bool
		wantAsked   bool
	}{
		{name: "script without --yes", wantErr: errGatewayBillingSwitchNeedsYes("alice")},
		{name: "script with --yes", args: []string{"--yes"}, wantSaved: true},
		{name: "person declines", interactive: true, answer: false, wantAsked: true},
		{name: "person accepts", interactive: true, answer: true, wantSaved: true, wantAsked: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)
			h.confirmAnswer = tc.answer
			interactiveTerminal = func() bool { return tc.interactive }

			out, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), append([]string{"--billing", "subscription"}, tc.args...)...)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.Equal(t, tc.wantErr.Error(), err.Error())
			} else {
				require.NoError(t, err)
			}

			title, _ := msgGatewayConfirmBillingSwitch("alice")
			if tc.wantAsked {
				assert.Equal(t, []string{title}, h.confirmed)
			} else {
				assert.Empty(t, h.confirmed, "--yes and scripts never prompt")
			}
			if !tc.wantSaved {
				assert.Empty(t, h.server.puts, "billing stays astropods until the switch is confirmed")
				return
			}
			require.Len(t, h.server.puts, 1)
			assert.Equal(t, gatewayModePassthrough, h.server.puts[0]["credential_mode"], "subscription maps to passthrough")
			assert.Contains(t, out, fmt.Sprintf("%-19s%s\n", "  Billing", "subscription"))
		})
	}
}

func TestGatewayPolicySet_DoesNotAskWhenBillingIsAlreadySubscription(t *testing.T) {
	h := newGatewayAdminHarness(t)
	h.server.policy.CredentialMode = gatewayModePassthrough

	_, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), "--billing", "subscription")
	require.NoError(t, err)
	assert.Empty(t, h.confirmed)
	require.Len(t, h.server.puts, 1)
}

func TestGatewayPolicySet_SurfacesTheServersRejection(t *testing.T) {
	h := newGatewayAdminHarness(t)
	h.server.putRefusal = `{"error":"excluded_fields: unknown field"}`

	_, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), "--collect-prompts")
	require.Error(t, err)
	assert.Equal(t, errGatewayRequestRejected("save the AI Gateway policy", "excluded_fields: unknown field").Error(), err.Error())
}

func TestGatewayTools_ListsTheCatalogWithBillingAndProfileNotes(t *testing.T) {
	h := newGatewayAdminHarness(t)
	h.server.policy.CredentialMode = gatewayModePassthrough
	h.server.policy.Tools = []string{"claude-code", "claude-desktop"}

	out, err := runGatewayAdminCmd(t, newGatewayToolsCmd())
	require.NoError(t, err)

	assert.Equal(t,
		"ID              NAME            ENABLED  BILLING\n"+
			"claude-code     Claude Code     yes      subscription, astropods\n"+
			"claude-desktop  Claude Desktop  yes      astropods\n"+
			msgGatewayToolNotInProfile("Claude Desktop", "subscription")+"\n", out)
}

func TestGatewayToolsEnableDisable(t *testing.T) {
	cases := []struct {
		name      string
		start     []string
		mode      string
		cmd       []string
		wantTools []any
		wantOut   string
	}{
		{
			name: "enable a tool", start: []string{"claude-code"}, mode: gatewayModeFederated,
			cmd: []string{"enable", "claude-desktop"}, wantTools: []any{"claude-code", "claude-desktop"},
			wantOut: msgGatewayToolChanged("Claude Desktop", true) + "\n",
		},
		{
			name: "enable a tool the billing leaves out of the profile", start: []string{"claude-code"}, mode: gatewayModePassthrough,
			cmd: []string{"enable", "claude-desktop"}, wantTools: []any{"claude-code", "claude-desktop"},
			wantOut: msgGatewayToolChanged("Claude Desktop", true) + "\n" + msgGatewayToolNotInProfile("Claude Desktop", "subscription") + "\n",
		},
		{
			name: "enable only what is not enabled", start: []string{"claude-code"}, mode: gatewayModeFederated,
			cmd: []string{"enable", "claude-code", "CLAUDE-DESKTOP", "claude-desktop"}, wantTools: []any{"claude-code", "claude-desktop"},
			wantOut: msgGatewayToolAlready("Claude Code", true) + "\n" + msgGatewayToolChanged("Claude Desktop", true) + "\n",
		},
		{
			name: "disable the last tool", start: []string{"claude-code"}, mode: gatewayModeFederated,
			cmd: []string{"disable", "claude-code"}, wantTools: []any{},
			wantOut: msgGatewayToolChanged("Claude Code", false) + "\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)
			h.server.policy.Tools = tc.start
			h.server.policy.CredentialMode = tc.mode

			out, err := runGatewayAdminCmd(t, newGatewayToolsCmd(), tc.cmd...)
			require.NoError(t, err)

			require.Len(t, h.server.puts, 1)
			assert.Equal(t, tc.wantTools, h.server.puts[0]["tools"])
			assert.Equal(t, tc.mode, h.server.puts[0]["credential_mode"], "changing tools keeps the billing")
			assert.NotContains(t, h.server.puts[0], "excluded_emails", "changing tools leaves the exclusions alone")
			assert.Equal(t, tc.wantOut, out)
		})
	}
}

func TestGatewayToolsEnableDisable_IsIdempotent(t *testing.T) {
	cases := []struct {
		name    string
		cmd     []string
		wantOut string
	}{
		{name: "enable an enabled tool", cmd: []string{"enable", "claude-code"}, wantOut: msgGatewayToolAlready("Claude Code", true) + "\n"},
		{name: "disable a disabled tool", cmd: []string{"disable", "claude-desktop"}, wantOut: msgGatewayToolAlready("Claude Desktop", false) + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)

			out, err := runGatewayAdminCmd(t, newGatewayToolsCmd(), tc.cmd...)
			require.NoError(t, err)
			assert.Empty(t, h.server.puts, "nothing changes, so nothing is saved")
			assert.Equal(t, tc.wantOut, out)
		})
	}
}

func TestGatewayToolsEnable_RejectsAnIDOutsideTheCatalog(t *testing.T) {
	h := newGatewayAdminHarness(t)

	_, err := runGatewayAdminCmd(t, newGatewayToolsCmd(), "enable", "claude-desktop", "cursor")
	require.Error(t, err)
	assert.Equal(t, errGatewayUnknownTool("cursor", []string{"claude-code", "claude-desktop"}).Error(), err.Error())
	assert.Empty(t, h.server.puts, "one unknown id stops the whole change")
}

func TestGatewayExclusions(t *testing.T) {
	t.Run("lists the excluded emails", func(t *testing.T) {
		newGatewayAdminHarness(t)
		out, err := runGatewayAdminCmd(t, newGatewayExclusionsCmd())
		require.NoError(t, err)
		assert.Equal(t, "bob@example.com\n", out)
	})

	t.Run("says so when no one is excluded", func(t *testing.T) {
		h := newGatewayAdminHarness(t)
		h.server.policy.ExcludedEmails = nil
		out, err := runGatewayAdminCmd(t, newGatewayExclusionsCmd())
		require.NoError(t, err)
		assert.Equal(t, msgGatewayNoExclusions("alice")+"\n", out)
	})
}

func TestGatewayExclusionsAddRemove(t *testing.T) {
	cases := []struct {
		name       string
		cmd        []string
		wantEmails []any
		wantOut    string
	}{
		{
			name: "add dedupes against the list and the arguments", cmd: []string{"add", "BOB@example.com", " carol@example.com", "Carol@example.com"},
			wantEmails: []any{"bob@example.com", "carol@example.com"},
			wantOut:    msgGatewayExclusionAlready("BOB@example.com", true) + "\n" + msgGatewayExclusionChanged("carol@example.com", true) + "\n",
		},
		{
			name: "remove matches regardless of case", cmd: []string{"remove", "Bob@Example.com"},
			wantEmails: []any{},
			wantOut:    msgGatewayExclusionChanged("Bob@Example.com", false) + "\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)

			out, err := runGatewayAdminCmd(t, newGatewayExclusionsCmd(), tc.cmd...)
			require.NoError(t, err)

			require.Len(t, h.server.puts, 1)
			assert.Equal(t, tc.wantEmails, h.server.puts[0]["excluded_emails"])
			assert.NotContains(t, h.server.puts[0], "tools", "changing exclusions leaves the tools alone")
			assert.Equal(t, true, h.server.puts[0]["enabled"], "changing exclusions keeps the gateway on")
			assert.Equal(t, tc.wantOut, out)
		})
	}
}

func TestGatewayExclusionsRemove_SkipsTheSaveWhenNothingChanges(t *testing.T) {
	h := newGatewayAdminHarness(t)

	out, err := runGatewayAdminCmd(t, newGatewayExclusionsCmd(), "remove", "dana@example.com")
	require.NoError(t, err)
	assert.Empty(t, h.server.puts)
	assert.Equal(t, msgGatewayExclusionAlready("dana@example.com", false)+"\n", out)
}

func TestGatewayProfileDownload(t *testing.T) {
	t.Run("writes the server's file name in the current directory", func(t *testing.T) {
		h := newGatewayAdminHarness(t)
		out, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download")
		require.NoError(t, err)

		data, err := os.ReadFile("Astropods-AI-Gateway.mobileconfig")
		require.NoError(t, err)
		assert.Equal(t, "profile:mobileconfig", string(data))
		assert.Equal(t, []string{"format=mobileconfig"}, h.server.profileQueries, "mobileconfig is the default format")
		assert.Equal(t, msgGatewayProfileSaved("Astropods-AI-Gateway.mobileconfig")+"\n", out)
	})

	t.Run("honors -o and --format", func(t *testing.T) {
		newGatewayAdminHarness(t)
		path := filepath.Join(t.TempDir(), "setup.ps1")
		out, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "--format", "ps1", "-o", path)
		require.NoError(t, err)

		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "profile:ps1", string(data))
		assert.Equal(t, msgGatewayProfileSaved(path)+"\n", out)
	})

	t.Run("an -o directory gets the server's file name", func(t *testing.T) {
		newGatewayAdminHarness(t)
		dir := t.TempDir()
		_, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "--format", "reg", "-o", dir)
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(dir, "Astropods-AI-Gateway.reg"))
		assert.NoError(t, err)
	})

	t.Run("-o - writes to stdout", func(t *testing.T) {
		newGatewayAdminHarness(t)
		out, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "-o", "-")
		require.NoError(t, err)
		assert.Equal(t, "profile:mobileconfig", out, "stdout carries only the profile, so it can be piped")
	})

	t.Run("refuses to overwrite without --force", func(t *testing.T) {
		newGatewayAdminHarness(t)
		require.NoError(t, os.WriteFile("Astropods-AI-Gateway.mobileconfig", []byte("mine"), 0o600))

		_, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download")
		require.Error(t, err)
		assert.Equal(t, errGatewayProfileExists("Astropods-AI-Gateway.mobileconfig").Error(), err.Error())
		data, _ := os.ReadFile("Astropods-AI-Gateway.mobileconfig")
		assert.Equal(t, "mine", string(data), "a refused download leaves the existing file as it was")

		_, err = runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "--force")
		require.NoError(t, err)
		data, _ = os.ReadFile("Astropods-AI-Gateway.mobileconfig")
		assert.Equal(t, "profile:mobileconfig", string(data), "--force replaces the file")
	})

	t.Run("rejects an unknown format before calling the server", func(t *testing.T) {
		h := newGatewayAdminHarness(t)
		_, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "--format", "pkg")
		require.Error(t, err)
		assert.Equal(t, errGatewayUnknownProfileFormat("pkg", gatewayProfileFormats).Error(), err.Error())
		assert.Empty(t, h.server.profileQueries)
	})

	t.Run("surfaces the server's rejection and writes nothing", func(t *testing.T) {
		h := newGatewayAdminHarness(t)
		h.server.profileRefusal = `{"error":"no enabled tool works with subscription billing"}`
		_, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download")
		require.Error(t, err)
		assert.Equal(t, errGatewayRequestRejected("download the device profile", "no enabled tool works with subscription billing").Error(), err.Error())
		_, statErr := os.Stat("Astropods-AI-Gateway.mobileconfig")
		assert.True(t, os.IsNotExist(statErr), "a rejected download creates no file")
	})
}

func TestGatewayProfileFileName(t *testing.T) {
	cases := []struct {
		disposition, want string
	}{
		{`attachment; filename="Astropods-AI-Gateway.reg"`, "Astropods-AI-Gateway.reg"},
		{`attachment; filename="../../etc/profile.reg"`, "profile.reg"},
		{`attachment; filename=".."`, "Astropods-AI-Gateway.ps1"},
		{"", "Astropods-AI-Gateway.ps1"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, gatewayProfileFileName(tc.disposition, "ps1"), "Content-Disposition %q", tc.disposition)
	}
}
