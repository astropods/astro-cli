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

const claudeProviderPath = "/api/v1/accounts/alice/devtool-gateway/providers/claude"

func testGatewayProviders() []gatewayProvider {
	return []gatewayProvider{
		{ID: "claude", Name: "Claude", Tools: []gatewayTool{
			{ID: "claude-code", Name: "Claude Code", Billing: []string{gatewayModePassthrough, gatewayModeFederated}},
			{ID: "claude-desktop", Name: "Claude Desktop", Billing: []string{gatewayModeFederated}},
		}},
		{ID: "openai", Name: "OpenAI", Tools: []gatewayTool{
			{ID: "codex", Name: "Codex", Billing: []string{gatewayModePassthrough}},
		}},
	}
}

func testGatewayPolicies() map[string]*gatewayPolicy {
	providers := testGatewayProviders()
	return map[string]*gatewayPolicy{
		"claude": {
			Provider:         "claude",
			Enabled:          true,
			CredentialMode:   gatewayModeFederated,
			CollectPrompts:   true,
			CollectToolCalls: false,
			ExcludedEmails:   []string{"bob@example.com"},
			RetainRawBodies:  true,
			ExcludedFields:   json.RawMessage(`["messages"]`),
			Tools:            []string{"claude-code"},
			AvailableTools:   providers[0].Tools,
		},
		"openai": {
			Provider:       "openai",
			CredentialMode: gatewayModePassthrough,
			ExcludedFields: json.RawMessage(`[]`),
			AvailableTools: providers[1].Tools,
		},
	}
}

func newGatewayAdminHarness(t *testing.T) *gatewayHarness {
	t.Helper()
	h := newGatewayHarness(t)
	h.server.providers = testGatewayProviders()
	h.server.policies = testGatewayPolicies()
	return h
}

func (h *gatewayHarness) claude() *gatewayPolicy { return h.server.policies["claude"] }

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
		{"providers"},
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

	found, rest, err := gatewayCmd.Find([]string{"policy", "claude"})
	require.NoError(t, err)
	assert.Equal(t, "policy", found.Name(), "a provider id after policy is an argument, not an unknown subcommand")
	assert.Equal(t, []string{"claude"}, rest)
}

func TestGatewayAdminCommands_ReadAndWriteOnlyTheNamedProvider(t *testing.T) {
	providers := "GET /api/v1/accounts/alice/devtool-gateway/providers"
	cases := []struct {
		name string
		cmd  func() *cobra.Command
		args []string
		want []string
	}{
		{name: "policy", cmd: newGatewayPolicyCmd, args: []string{"claude"}, want: []string{providers, "GET " + claudeProviderPath}},
		{name: "policy set", cmd: newGatewayPolicySetCmd, args: []string{"claude", "--collect-prompts=false"}, want: []string{providers, "GET " + claudeProviderPath, "PUT " + claudeProviderPath}},
		{name: "tools", cmd: newGatewayToolsCmd, args: []string{"claude"}, want: []string{providers, "GET " + claudeProviderPath}},
		{name: "tools enable", cmd: newGatewayToolsCmd, args: []string{"enable", "claude", "claude-desktop"}, want: []string{providers, "GET " + claudeProviderPath, "PUT " + claudeProviderPath}},
		{name: "exclusions", cmd: newGatewayExclusionsCmd, args: []string{"claude"}, want: []string{providers, "GET " + claudeProviderPath}},
		{name: "exclusions add", cmd: newGatewayExclusionsCmd, args: []string{"add", "claude", "dana@example.com"}, want: []string{providers, "GET " + claudeProviderPath, "PUT " + claudeProviderPath}},
		{name: "profile download", cmd: newGatewayProfileCmd, args: []string{"download", "claude"}, want: []string{providers, "GET " + claudeProviderPath + "/profile"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)
			before := *h.server.policies["openai"]

			_, err := runGatewayAdminCmd(t, tc.cmd(), tc.args...)
			require.NoError(t, err)
			assert.Equal(t, tc.want, h.server.adminRequests, "the command checks the provider, then calls only its provider-scoped path")
			assert.Equal(t, before, *h.server.policies["openai"], "another provider's policy never changes")
		})
	}
}

func TestGatewayAdminCommands_RejectAnUnknownProviderBeforeAnyProviderCall(t *testing.T) {
	cases := []struct {
		name string
		cmd  func() *cobra.Command
		args []string
	}{
		{name: "policy", cmd: newGatewayPolicyCmd, args: []string{"gemini"}},
		{name: "policy set", cmd: newGatewayPolicySetCmd, args: []string{"gemini", "--enabled"}},
		{name: "tools", cmd: newGatewayToolsCmd, args: []string{"gemini"}},
		{name: "tools enable", cmd: newGatewayToolsCmd, args: []string{"enable", "gemini", "claude-code"}},
		{name: "tools disable", cmd: newGatewayToolsCmd, args: []string{"disable", "gemini", "claude-code"}},
		{name: "exclusions", cmd: newGatewayExclusionsCmd, args: []string{"gemini"}},
		{name: "exclusions add", cmd: newGatewayExclusionsCmd, args: []string{"add", "gemini", "dana@example.com"}},
		{name: "exclusions remove", cmd: newGatewayExclusionsCmd, args: []string{"remove", "gemini", "bob@example.com"}},
		{name: "profile download", cmd: newGatewayProfileCmd, args: []string{"download", "gemini"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)

			_, err := runGatewayAdminCmd(t, tc.cmd(), tc.args...)
			require.Error(t, err)
			assert.Equal(t, errGatewayUnknownProvider("gemini", []string{"claude", "openai"}).Error(), err.Error())
			assert.Equal(t, []string{"GET /api/v1/accounts/alice/devtool-gateway/providers"}, h.server.adminRequests,
				"an unknown provider stops the command after the provider list")
		})
	}
}

func TestGatewayAdminCommands_MapTheServers404ToUnknownProvider(t *testing.T) {
	cases := []struct {
		name string
		cmd  func() *cobra.Command
		args []string
	}{
		{name: "policy", cmd: newGatewayPolicyCmd, args: []string{"claude"}},
		{name: "tools", cmd: newGatewayToolsCmd, args: []string{"claude"}},
		{name: "exclusions", cmd: newGatewayExclusionsCmd, args: []string{"claude"}},
		{name: "profile download", cmd: newGatewayProfileCmd, args: []string{"download", "claude"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)
			delete(h.server.policies, "claude")

			_, err := runGatewayAdminCmd(t, tc.cmd(), tc.args...)
			require.Error(t, err)
			assert.Equal(t, errGatewayUnknownProvider("claude", []string{"claude", "openai"}).Error(), err.Error(),
				"a provider listed but refused by its own route reads as unknown, not as a raw 404")
		})
	}
}

func TestGatewayProviders_ListsProvidersAndTheirTools(t *testing.T) {
	newGatewayAdminHarness(t)

	out, err := runGatewayAdminCmd(t, newGatewayProvidersCmd())
	require.NoError(t, err)
	assert.Equal(t,
		"ID      NAME    TOOLS\n"+
			"claude  Claude  claude-code, claude-desktop\n"+
			"openai  OpenAI  codex\n", out)
}

func TestGatewayPolicy_ShowsThePolicyWithToolNamesFromTheCatalog(t *testing.T) {
	newGatewayAdminHarness(t)

	out, err := runGatewayAdminCmd(t, newGatewayPolicyCmd(), "CLAUDE")
	require.NoError(t, err)

	row := func(label, value string) string { return fmt.Sprintf("%-19s%s\n", "  "+label, value) }
	assert.Equal(t, msgGatewayPolicyHeading("Claude", "alice")+"\n"+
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

			out, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), append([]string{"claude"}, tc.args...)...)
			require.NoError(t, err)

			require.Len(t, h.server.puts, 1)
			assert.Equal(t, tc.want, h.server.puts[0], "the PUT keeps enabled and credential_mode and sends only the optional fields passed")
			assert.Contains(t, out, msgGatewayPolicySaved("Claude", "alice")+"\n\n"+msgGatewayPolicyHeading("Claude", "alice")+"\n")
		})
	}
}

func TestGatewayPolicySet_RejectsBadInputBeforeCallingTheServer(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr error
	}{
		{name: "no flags", args: []string{"claude"}, wantErr: errGatewayPolicyNoChange()},
		{name: "unknown billing", args: []string{"claude", "--billing", "federated"}, wantErr: errGatewayUnknownBilling("federated", []string{"astropods", "subscription"})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)

			_, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), tc.args...)
			require.Error(t, err)
			assert.Equal(t, tc.wantErr.Error(), err.Error())
			assert.Empty(t, h.server.adminRequests, "a rejected command never calls the server")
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
		{name: "script without --yes", wantErr: errGatewayBillingSwitchNeedsYes("Claude", "alice")},
		{name: "script with --yes", args: []string{"--yes"}, wantSaved: true},
		{name: "person declines", interactive: true, answer: false, wantAsked: true},
		{name: "person accepts", interactive: true, answer: true, wantSaved: true, wantAsked: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)
			h.confirmAnswer = tc.answer
			interactiveTerminal = func() bool { return tc.interactive }

			out, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), append([]string{"claude", "--billing", "subscription"}, tc.args...)...)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.Equal(t, tc.wantErr.Error(), err.Error())
			} else {
				require.NoError(t, err)
			}

			title, _ := msgGatewayConfirmBillingSwitch("Claude", "alice")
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
	h.claude().CredentialMode = gatewayModePassthrough

	_, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), "claude", "--billing", "subscription")
	require.NoError(t, err)
	assert.Empty(t, h.confirmed)
	require.Len(t, h.server.puts, 1)
}

func TestGatewayPolicySet_SurfacesTheServersRejection(t *testing.T) {
	h := newGatewayAdminHarness(t)
	h.server.putRefusal = `{"error":"excluded_fields: unknown field"}`

	_, err := runGatewayAdminCmd(t, newGatewayPolicySetCmd(), "claude", "--collect-prompts")
	require.Error(t, err)
	assert.Equal(t, errGatewayRequestRejected("save the AI Gateway policy", "excluded_fields: unknown field").Error(), err.Error())
}

func TestGatewayTools_ListsTheProvidersToolsWithBillingAndProfileNotes(t *testing.T) {
	h := newGatewayAdminHarness(t)
	h.claude().CredentialMode = gatewayModePassthrough
	h.claude().Tools = []string{"claude-code", "claude-desktop"}

	out, err := runGatewayAdminCmd(t, newGatewayToolsCmd(), "claude")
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
			cmd: []string{"enable", "claude", "claude-desktop"}, wantTools: []any{"claude-code", "claude-desktop"},
			wantOut: msgGatewayToolChanged("Claude Desktop", true) + "\n",
		},
		{
			name: "enable a tool the billing leaves out of the profile", start: []string{"claude-code"}, mode: gatewayModePassthrough,
			cmd: []string{"enable", "claude", "claude-desktop"}, wantTools: []any{"claude-code", "claude-desktop"},
			wantOut: msgGatewayToolChanged("Claude Desktop", true) + "\n" + msgGatewayToolNotInProfile("Claude Desktop", "subscription") + "\n",
		},
		{
			name: "enable only what is not enabled", start: []string{"claude-code"}, mode: gatewayModeFederated,
			cmd: []string{"enable", "claude", "claude-code", "CLAUDE-DESKTOP", "claude-desktop"}, wantTools: []any{"claude-code", "claude-desktop"},
			wantOut: msgGatewayToolAlready("Claude Code", true) + "\n" + msgGatewayToolChanged("Claude Desktop", true) + "\n",
		},
		{
			name: "disable the last tool", start: []string{"claude-code"}, mode: gatewayModeFederated,
			cmd: []string{"disable", "claude", "claude-code"}, wantTools: []any{},
			wantOut: msgGatewayToolChanged("Claude Code", false) + "\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGatewayAdminHarness(t)
			h.claude().Tools = tc.start
			h.claude().CredentialMode = tc.mode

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
		{name: "enable an enabled tool", cmd: []string{"enable", "claude", "claude-code"}, wantOut: msgGatewayToolAlready("Claude Code", true) + "\n"},
		{name: "disable a disabled tool", cmd: []string{"disable", "claude", "claude-desktop"}, wantOut: msgGatewayToolAlready("Claude Desktop", false) + "\n"},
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

func TestGatewayToolsEnable_RejectsAToolOutsideTheProvider(t *testing.T) {
	h := newGatewayAdminHarness(t)

	_, err := runGatewayAdminCmd(t, newGatewayToolsCmd(), "enable", "claude", "claude-desktop", "codex")
	require.Error(t, err)
	assert.Equal(t, errGatewayUnknownTool("codex", "Claude", []string{"claude-code", "claude-desktop"}).Error(), err.Error(),
		"another provider's tool is not one of this provider's")
	assert.Equal(t, []string{"GET /api/v1/accounts/alice/devtool-gateway/providers"}, h.server.adminRequests,
		"one unknown tool stops the whole change before the policy is read")
}

func TestGatewayExclusions(t *testing.T) {
	t.Run("lists the excluded emails", func(t *testing.T) {
		newGatewayAdminHarness(t)
		out, err := runGatewayAdminCmd(t, newGatewayExclusionsCmd(), "claude")
		require.NoError(t, err)
		assert.Equal(t, "bob@example.com\n", out)
	})

	t.Run("says so when no one is excluded", func(t *testing.T) {
		newGatewayAdminHarness(t)
		out, err := runGatewayAdminCmd(t, newGatewayExclusionsCmd(), "openai")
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
			name: "add dedupes against the list and the arguments", cmd: []string{"add", "claude", "BOB@example.com", " carol@example.com", "Carol@example.com"},
			wantEmails: []any{"bob@example.com", "carol@example.com"},
			wantOut:    msgGatewayExclusionAlready("BOB@example.com", true) + "\n" + msgGatewayExclusionChanged("carol@example.com", true) + "\n",
		},
		{
			name: "remove matches regardless of case", cmd: []string{"remove", "claude", "Bob@Example.com"},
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

	out, err := runGatewayAdminCmd(t, newGatewayExclusionsCmd(), "remove", "claude", "dana@example.com")
	require.NoError(t, err)
	assert.Empty(t, h.server.puts)
	assert.Equal(t, msgGatewayExclusionAlready("dana@example.com", false)+"\n", out)
}

func TestGatewayProfileDownload(t *testing.T) {
	const file = "Astropods-Claude.mobileconfig"

	t.Run("writes the server's file name in the current directory", func(t *testing.T) {
		h := newGatewayAdminHarness(t)
		out, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "claude")
		require.NoError(t, err)

		data, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.Equal(t, "claude profile:mobileconfig", string(data))
		assert.Equal(t, []string{"format=mobileconfig"}, h.server.profileQueries, "mobileconfig is the default format")
		assert.Equal(t, msgGatewayProfileSaved(file)+"\n", out)
	})

	t.Run("honors -o and --format", func(t *testing.T) {
		newGatewayAdminHarness(t)
		path := filepath.Join(t.TempDir(), "setup.ps1")
		out, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "claude", "--format", "ps1", "-o", path)
		require.NoError(t, err)

		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "claude profile:ps1", string(data))
		assert.Equal(t, msgGatewayProfileSaved(path)+"\n", out)
	})

	t.Run("an -o directory gets the server's file name", func(t *testing.T) {
		newGatewayAdminHarness(t)
		dir := t.TempDir()
		_, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "openai", "--format", "reg", "-o", dir)
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(dir, "Astropods-OpenAI.reg"))
		assert.NoError(t, err, "the file base is the provider's, from Content-Disposition")
	})

	t.Run("-o - writes to stdout", func(t *testing.T) {
		newGatewayAdminHarness(t)
		out, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "claude", "-o", "-")
		require.NoError(t, err)
		assert.Equal(t, "claude profile:mobileconfig", out, "stdout carries only the profile, so it can be piped")
	})

	t.Run("refuses to overwrite without --force", func(t *testing.T) {
		newGatewayAdminHarness(t)
		require.NoError(t, os.WriteFile(file, []byte("mine"), 0o600))

		_, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "claude")
		require.Error(t, err)
		assert.Equal(t, errGatewayProfileExists(file).Error(), err.Error())
		data, _ := os.ReadFile(file)
		assert.Equal(t, "mine", string(data), "a refused download leaves the existing file as it was")

		_, err = runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "claude", "--force")
		require.NoError(t, err)
		data, _ = os.ReadFile(file)
		assert.Equal(t, "claude profile:mobileconfig", string(data), "--force replaces the file")
	})

	t.Run("rejects an unknown format before calling the server", func(t *testing.T) {
		h := newGatewayAdminHarness(t)
		_, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "claude", "--format", "pkg")
		require.Error(t, err)
		assert.Equal(t, errGatewayUnknownProfileFormat("pkg", gatewayProfileFormats).Error(), err.Error())
		assert.Empty(t, h.server.adminRequests)
	})

	t.Run("surfaces the server's rejection and writes nothing", func(t *testing.T) {
		h := newGatewayAdminHarness(t)
		h.server.profileRefusal = `{"error":"no enabled tool works with subscription billing"}`
		_, err := runGatewayAdminCmd(t, newGatewayProfileCmd(), "download", "claude")
		require.Error(t, err)
		assert.Equal(t, errGatewayRequestRejected("download the device profile", "no enabled tool works with subscription billing").Error(), err.Error())
		_, statErr := os.Stat(file)
		assert.True(t, os.IsNotExist(statErr), "a rejected download creates no file")
	})
}

func TestGatewayProfileFileName(t *testing.T) {
	const fallback = "Astropods-Claude.ps1"
	cases := []struct {
		disposition, want string
	}{
		{`attachment; filename="Astropods-Claude.reg"`, "Astropods-Claude.reg"},
		{`attachment; filename="../../etc/profile.reg"`, "profile.reg"},
		{`attachment; filename=".."`, fallback},
		{"", fallback},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, gatewayProfileFileName(tc.disposition, fallback), "Content-Disposition %q", tc.disposition)
	}
}
