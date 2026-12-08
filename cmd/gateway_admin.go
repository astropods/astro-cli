package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/tui"
)

const (
	gatewayModeFederated   = "federated"
	gatewayModePassthrough = "passthrough"
)

// gatewayBillingOptions maps each --billing value to the server's credential_mode.
var gatewayBillingOptions = []struct{ label, mode string }{
	{label: "astropods", mode: gatewayModeFederated},
	{label: "subscription", mode: gatewayModePassthrough},
}

var gatewayProfileFormats = []string{"mobileconfig", "ps1", "reg"}

type gatewayTool struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Billing []string `json:"billing"`
}

type gatewayProvider struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	Tools []gatewayTool `json:"tools"`
}

type gatewayProviderList struct {
	Providers []gatewayProvider `json:"providers"`
}

type gatewayPolicy struct {
	Provider         string          `json:"provider"`
	Enabled          bool            `json:"enabled"`
	CredentialMode   string          `json:"credential_mode"`
	CollectPrompts   bool            `json:"collect_prompts"`
	CollectToolCalls bool            `json:"collect_tool_calls"`
	ExcludedEmails   []string        `json:"excluded_emails"`
	RetainRawBodies  bool            `json:"retain_raw_bodies"`
	ExcludedFields   json.RawMessage `json:"excluded_fields"`
	BaseURL          string          `json:"base_url"`
	SignInURL        string          `json:"sign_in_url"`
	ManagedSettings  json.RawMessage `json:"managed_settings,omitempty"`
	Tools            []string        `json:"tools"`
	AvailableTools   []gatewayTool   `json:"available_tools"`
}

// gatewayPolicyUpdate is the PUT body. The server replaces the plain fields on
// every call and keeps its current value for an omitted pointer field.
type gatewayPolicyUpdate struct {
	Enabled          bool            `json:"enabled"`
	CredentialMode   string          `json:"credential_mode"`
	RetainRawBodies  bool            `json:"retain_raw_bodies"`
	ExcludedFields   json.RawMessage `json:"excluded_fields"`
	CollectPrompts   *bool           `json:"collect_prompts,omitempty"`
	CollectToolCalls *bool           `json:"collect_tool_calls,omitempty"`
	ExcludedEmails   *[]string       `json:"excluded_emails,omitempty"`
	Tools            *[]string       `json:"tools,omitempty"`
}

func (p *gatewayPolicy) update() gatewayPolicyUpdate {
	return gatewayPolicyUpdate{
		Enabled:         p.Enabled,
		CredentialMode:  p.CredentialMode,
		RetainRawBodies: p.RetainRawBodies,
		ExcludedFields:  p.ExcludedFields,
	}
}

func (p *gatewayPolicy) toolEnabled(id string) bool {
	return containsFold(p.Tools, id)
}

func (p *gatewayProvider) tool(id string) *gatewayTool {
	for i := range p.Tools {
		if strings.EqualFold(p.Tools[i].ID, id) {
			return &p.Tools[i]
		}
	}
	return nil
}

func (p *gatewayProvider) toolName(id string) string {
	if t := p.tool(id); t != nil && t.Name != "" {
		return t.Name
	}
	return id
}

func (p *gatewayProvider) toolIDs() []string {
	ids := make([]string, 0, len(p.Tools))
	for _, t := range p.Tools {
		ids = append(ids, t.ID)
	}
	return ids
}

func (t *gatewayTool) supports(mode string) bool {
	return slices.Contains(t.Billing, mode)
}

func gatewayModeForBilling(billing string) (string, error) {
	for _, o := range gatewayBillingOptions {
		if strings.EqualFold(billing, o.label) {
			return o.mode, nil
		}
	}
	return "", errGatewayUnknownBilling(billing, gatewayBillingLabels())
}

func gatewayBillingLabels() []string {
	labels := make([]string, 0, len(gatewayBillingOptions))
	for _, o := range gatewayBillingOptions {
		labels = append(labels, o.label)
	}
	return labels
}

func gatewayBillingLabel(mode string) string {
	for _, o := range gatewayBillingOptions {
		if o.mode == mode {
			return o.label
		}
	}
	return mode
}

func gatewayProvidersURL(account string, parts ...string) string {
	return apiPath(gatewayBaseURL(), account, "accounts", append([]string{"devtool-gateway", "providers"}, parts...)...)
}

func fetchGatewayProviders(ctx context.Context, account string, verbose bool) ([]gatewayProvider, error) {
	var list gatewayProviderList
	status, err := apiCallForAccount(ctx, http.MethodGet, gatewayProvidersURL(account), nil, account, verbose, &list)
	if err != nil {
		return nil, gatewayAdminAPIError("list the AI Gateway providers", account, status, err)
	}
	return list.Providers, nil
}

func gatewayAdminAPIError(action, account string, status int, err error) error {
	if status == http.StatusBadRequest {
		return errGatewayRequestRejected(action, apiErrorMessage(err))
	}
	return gatewayAPIError(action, account, status, err)
}

type gatewayAdminContext struct {
	account   string
	provider  *gatewayProvider
	providers []gatewayProvider
	verbose   bool
	jsonOut   bool
}

// gatewayAdmin resolves the account and, when providerID is set, checks it
// against the account's providers before any provider-scoped call.
func gatewayAdmin(cmd *cobra.Command, providerID string) (gatewayAdminContext, error) {
	verbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")
	account, err := gatewayAccountFromFlag(cmd.Context(), flagString(cmd, "account"))
	if err != nil {
		return gatewayAdminContext{}, err
	}
	c := gatewayAdminContext{account: account, verbose: verbose, jsonOut: flagBool(cmd, "json")}
	if c.providers, err = fetchGatewayProviders(cmd.Context(), account, verbose); err != nil {
		return gatewayAdminContext{}, err
	}
	if providerID == "" {
		return c, nil
	}
	for i := range c.providers {
		if strings.EqualFold(c.providers[i].ID, providerID) {
			c.provider = &c.providers[i]
			return c, nil
		}
	}
	return gatewayAdminContext{}, errGatewayUnknownProvider(providerID, c.providerIDs())
}

func (c gatewayAdminContext) providerIDs() []string {
	ids := make([]string, 0, len(c.providers))
	for _, p := range c.providers {
		ids = append(ids, p.ID)
	}
	return ids
}

func (c gatewayAdminContext) url(parts ...string) string {
	return gatewayProvidersURL(c.account, append([]string{c.provider.ID}, parts...)...)
}

func (c gatewayAdminContext) apiError(action string, status int, err error) error {
	if isNotFound(status, err) {
		return errGatewayUnknownProvider(c.provider.ID, c.providerIDs())
	}
	return gatewayAdminAPIError(action, c.account, status, err)
}

func (c gatewayAdminContext) fetchPolicy(ctx context.Context) (*gatewayPolicy, error) {
	var policy gatewayPolicy
	status, err := apiCallForAccount(ctx, http.MethodGet, c.url(), nil, c.account, c.verbose, &policy)
	if err != nil {
		return nil, c.apiError("read the AI Gateway policy", status, err)
	}
	return &policy, nil
}

func (c gatewayAdminContext) savePolicy(ctx context.Context, update gatewayPolicyUpdate) (*gatewayPolicy, error) {
	var saved gatewayPolicy
	status, err := apiCallForAccount(ctx, http.MethodPut, c.url(), update, c.account, c.verbose, &saved)
	if err != nil {
		return nil, c.apiError("save the AI Gateway policy", status, err)
	}
	return &saved, nil
}

func addGatewayAccountFlag(cmd *cobra.Command) {
	cmd.Flags().String("account", "", "Account to manage (default: the active account)")
}

func newGatewayProvidersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "providers",
		Short: "List the providers the AI Gateway supports and their developer tools",
		Long: `List the providers the AI Gateway supports. Each provider has its own gateway
switch, billing, data collection, tools, exclusions, and device profile. Pass a
provider's ID to the policy, tools, exclusions, and profile commands.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := gatewayAdmin(cmd, "")
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if c.jsonOut {
				return writeJSON(w, c.providers)
			}
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tTOOLS") //nolint:errcheck,gosec
			for i := range c.providers {
				p := &c.providers[i]
				fmt.Fprintf(tw, "%s\t%s\t%s\n", p.ID, p.Name, strings.Join(p.toolIDs(), ", ")) //nolint:errcheck,gosec
			}
			return tw.Flush()
		},
	}
	addGatewayAccountFlag(cmd)
	cmd.Flags().Bool("json", false, "Print the providers as JSON")
	return cmd
}

func newGatewayPolicyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "policy <provider>",
		Short:   "Show a provider's AI Gateway policy",
		Example: `  ast gateway policy claude`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := gatewayAdmin(cmd, args[0])
			if err != nil {
				return err
			}
			policy, err := c.fetchPolicy(cmd.Context())
			if err != nil {
				return err
			}
			if c.jsonOut {
				return writeJSON(cmd.OutOrStdout(), policy)
			}
			return renderGatewayPolicy(cmd.OutOrStdout(), c, policy)
		},
	}
	addGatewayAccountFlag(cmd)
	cmd.Flags().Bool("json", false, "Print the policy as JSON")
	cmd.AddCommand(newGatewayPolicySetCmd())
	return cmd
}

func renderGatewayPolicy(w io.Writer, c gatewayAdminContext, p *gatewayPolicy) error {
	names := make([]string, 0, len(p.Tools))
	for _, id := range p.Tools {
		names = append(names, c.provider.toolName(id))
	}
	fmt.Fprintln(w, msgGatewayPolicyHeading(c.provider.Name, c.account)) //nolint:errcheck,gosec
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	rows := [][2]string{
		{"Gateway", msgGatewayOnOff(p.Enabled)},
		{"Billing", gatewayBillingLabel(p.CredentialMode)},
		{"Prompts", msgGatewayCollected(p.CollectPrompts)},
		{"Tool inputs", msgGatewayCollected(p.CollectToolCalls)},
		{"Excluded users", fmt.Sprint(len(p.ExcludedEmails))},
		{"Tools", msgGatewayToolNames(names)},
	}
	for _, r := range rows {
		fmt.Fprintf(tw, "  %s\t%s\n", r[0], r[1]) //nolint:errcheck,gosec
	}
	return tw.Flush()
}

func newGatewayPolicySetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "set <provider>",
		Short: "Change a provider's AI Gateway policy",
		Long: `Change a provider's AI Gateway policy. Only the flags you pass change; the rest
of the policy stays as it is.

Billing decides who pays the provider. astropods bills usage to your
organization through Astropods sign-in. subscription keeps each developer's own
login and plan. Moving from astropods to subscription signs out everyone who
signed in through Astropods.`,
		Example: `  ast gateway policy set claude --enabled --billing astropods
  ast gateway policy set claude --collect-prompts=false`,
		Args: cobra.ExactArgs(1),
		RunE: runGatewayPolicySet,
	}
	addGatewayAccountFlag(cmd)
	cmd.Flags().Bool("enabled", false, "Turn the gateway on, or off with --enabled=false")
	cmd.Flags().String("billing", "", "Who pays the provider: astropods or subscription")
	cmd.Flags().Bool("collect-prompts", false, "Collect prompts and responses, or stop with --collect-prompts=false")
	cmd.Flags().Bool("collect-tool-inputs", false, "Collect tool inputs, or stop with --collect-tool-inputs=false")
	cmd.Flags().BoolP("yes", "y", false, "Change billing without asking, even when it signs people out")
	return cmd
}

func runGatewayPolicySet(cmd *cobra.Command, args []string) error {
	flags := cmd.Flags()
	if !flags.Changed("enabled") && !flags.Changed("billing") && !flags.Changed("collect-prompts") && !flags.Changed("collect-tool-inputs") {
		return errGatewayPolicyNoChange()
	}
	var mode string
	if flags.Changed("billing") {
		var err error
		if mode, err = gatewayModeForBilling(flagString(cmd, "billing")); err != nil {
			return err
		}
	}
	c, err := gatewayAdmin(cmd, args[0])
	if err != nil {
		return err
	}
	policy, err := c.fetchPolicy(cmd.Context())
	if err != nil {
		return err
	}

	update := policy.update()
	if flags.Changed("enabled") {
		update.Enabled = flagBool(cmd, "enabled")
	}
	if mode != "" {
		update.CredentialMode = mode
	}
	if flags.Changed("collect-prompts") {
		v := flagBool(cmd, "collect-prompts")
		update.CollectPrompts = &v
	}
	if flags.Changed("collect-tool-inputs") {
		v := flagBool(cmd, "collect-tool-inputs")
		update.CollectToolCalls = &v
	}

	w := cmd.OutOrStdout()
	if policy.CredentialMode == gatewayModeFederated && update.CredentialMode == gatewayModePassthrough && !flagBool(cmd, "yes") {
		if !interactiveTerminal() {
			return errGatewayBillingSwitchNeedsYes(c.provider.Name, c.account)
		}
		ok, err := gatewayConfirm(msgGatewayConfirmBillingSwitch(c.provider.Name, c.account))
		if errors.Is(err, tui.ErrCanceled) || (err == nil && !ok) {
			printCanceled(w)
			return nil
		}
		if err != nil {
			return err
		}
	}

	saved, err := c.savePolicy(cmd.Context(), update)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, msgGatewayPolicySaved(c.provider.Name, c.account)) //nolint:errcheck,gosec
	fmt.Fprintln(w)                                                    //nolint:errcheck,gosec
	return renderGatewayPolicy(w, c, saved)
}

func newGatewayToolsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tools <provider>",
		Short: "List a provider's developer tools",
		Long: `List a provider's developer tools, whether each is enabled for the account, and
which billing each works with. The device profile includes an enabled tool only
when it works with the provider's billing.`,
		Example: `  ast gateway tools claude`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := gatewayAdmin(cmd, args[0])
			if err != nil {
				return err
			}
			policy, err := c.fetchPolicy(cmd.Context())
			if err != nil {
				return err
			}
			if c.jsonOut {
				return writeJSON(cmd.OutOrStdout(), c.provider.Tools)
			}
			return renderGatewayTools(cmd.OutOrStdout(), c.provider, policy)
		},
	}
	addGatewayAccountFlag(cmd)
	cmd.Flags().Bool("json", false, "Print the tools as JSON")
	cmd.AddCommand(newGatewayToolsChangeCmd(true), newGatewayToolsChangeCmd(false))
	return cmd
}

func renderGatewayTools(w io.Writer, provider *gatewayProvider, p *gatewayPolicy) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tENABLED\tBILLING") //nolint:errcheck,gosec
	var excluded []string
	for i := range provider.Tools {
		t := &provider.Tools[i]
		labels := make([]string, 0, len(t.Billing))
		for _, mode := range t.Billing {
			labels = append(labels, gatewayBillingLabel(mode))
		}
		enabled := p.toolEnabled(t.ID)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.ID, t.Name, msgGatewayYesNo(enabled), strings.Join(labels, ", ")) //nolint:errcheck,gosec
		if enabled && !t.supports(p.CredentialMode) {
			excluded = append(excluded, t.Name)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, name := range excluded {
		fmt.Fprintln(w, msgGatewayToolNotInProfile(name, gatewayBillingLabel(p.CredentialMode))) //nolint:errcheck,gosec
	}
	return nil
}

func newGatewayToolsChangeCmd(enable bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "enable <provider> <tool>...",
		Short:   "Enable a provider's developer tools for the account",
		Example: `  ast gateway tools enable claude claude-code`,
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := gatewayAdmin(cmd, args[0])
			if err != nil {
				return err
			}
			return changeGatewayTools(cmd.Context(), cmd.OutOrStdout(), c, args[1:], enable)
		},
	}
	if !enable {
		cmd.Use = "disable <provider> <tool>..."
		cmd.Short = "Disable a provider's developer tools for the account"
		cmd.Example = `  ast gateway tools disable claude claude-code`
	}
	addGatewayAccountFlag(cmd)
	return cmd
}

func changeGatewayTools(ctx context.Context, w io.Writer, c gatewayAdminContext, ids []string, enable bool) error {
	var requested []*gatewayTool
	for _, id := range ids {
		t := c.provider.tool(id)
		if t == nil {
			return errGatewayUnknownTool(id, c.provider.Name, c.provider.toolIDs())
		}
		if !slices.Contains(requested, t) {
			requested = append(requested, t)
		}
	}
	policy, err := c.fetchPolicy(ctx)
	if err != nil {
		return err
	}

	tools := slices.Clone(policy.Tools)
	var changed []*gatewayTool
	for _, t := range requested {
		if policy.toolEnabled(t.ID) == enable {
			fmt.Fprintln(w, msgGatewayToolAlready(t.Name, enable)) //nolint:errcheck,gosec
			continue
		}
		changed = append(changed, t)
		if enable {
			tools = append(tools, t.ID)
		} else {
			tools = slices.DeleteFunc(tools, func(id string) bool { return strings.EqualFold(id, t.ID) })
		}
	}
	if len(changed) == 0 {
		return nil
	}

	update := policy.update()
	if tools == nil {
		tools = []string{}
	}
	update.Tools = &tools
	saved, err := c.savePolicy(ctx, update)
	if err != nil {
		return err
	}
	for _, t := range changed {
		fmt.Fprintln(w, msgGatewayToolChanged(t.Name, enable)) //nolint:errcheck,gosec
		if enable && !t.supports(saved.CredentialMode) {
			fmt.Fprintln(w, msgGatewayToolNotInProfile(t.Name, gatewayBillingLabel(saved.CredentialMode))) //nolint:errcheck,gosec
		}
	}
	return nil
}

func newGatewayExclusionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "exclusions <provider>",
		Short:   "List the people whose prompts and tool calls the AI Gateway doesn't collect",
		Example: `  ast gateway exclusions claude`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := gatewayAdmin(cmd, args[0])
			if err != nil {
				return err
			}
			policy, err := c.fetchPolicy(cmd.Context())
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			emails := policy.ExcludedEmails
			if emails == nil {
				emails = []string{}
			}
			if c.jsonOut {
				return writeJSON(w, emails)
			}
			if len(emails) == 0 {
				fmt.Fprintln(w, msgGatewayNoExclusions(c.account)) //nolint:errcheck,gosec
				return nil
			}
			for _, e := range emails {
				fmt.Fprintln(w, e) //nolint:errcheck,gosec
			}
			return nil
		},
	}
	addGatewayAccountFlag(cmd)
	cmd.Flags().Bool("json", false, "Print the emails as JSON")
	cmd.AddCommand(newGatewayExclusionsChangeCmd(true), newGatewayExclusionsChangeCmd(false))
	return cmd
}

func newGatewayExclusionsChangeCmd(add bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "add <provider> <email>...",
		Short:   "Stop collecting prompts and tool calls from people, by email",
		Example: `  ast gateway exclusions add claude dana@example.com`,
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := gatewayAdmin(cmd, args[0])
			if err != nil {
				return err
			}
			return changeGatewayExclusions(cmd.Context(), cmd.OutOrStdout(), c, args[1:], add)
		},
	}
	if !add {
		cmd.Use = "remove <provider> <email>..."
		cmd.Short = "Collect prompts and tool calls from people again, by email"
		cmd.Example = `  ast gateway exclusions remove claude dana@example.com`
	}
	addGatewayAccountFlag(cmd)
	return cmd
}

func changeGatewayExclusions(ctx context.Context, w io.Writer, c gatewayAdminContext, args []string, add bool) error {
	var requested []string
	for _, a := range args {
		e := strings.TrimSpace(a)
		if e == "" {
			return errGatewayEmptyEmail()
		}
		if !containsFold(requested, e) {
			requested = append(requested, e)
		}
	}
	policy, err := c.fetchPolicy(ctx)
	if err != nil {
		return err
	}

	emails := slices.Clone(policy.ExcludedEmails)
	var changed []string
	for _, e := range requested {
		if containsFold(emails, e) == add {
			fmt.Fprintln(w, msgGatewayExclusionAlready(e, add)) //nolint:errcheck,gosec
			continue
		}
		changed = append(changed, e)
		if add {
			emails = append(emails, e)
		} else {
			emails = slices.DeleteFunc(emails, func(x string) bool { return strings.EqualFold(x, e) })
		}
	}
	if len(changed) == 0 {
		return nil
	}

	update := policy.update()
	if emails == nil {
		emails = []string{}
	}
	update.ExcludedEmails = &emails
	if _, err := c.savePolicy(ctx, update); err != nil {
		return err
	}
	for _, e := range changed {
		fmt.Fprintln(w, msgGatewayExclusionChanged(e, add)) //nolint:errcheck,gosec
	}
	return nil
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

func newGatewayProfileCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Get the device profile that sets up a provider's developer tools on managed devices",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	download := &cobra.Command{
		Use:   "download <provider>",
		Short: "Download a provider's device profile for your device management tool",
		Long: `Download a provider's device profile for your device management tool. It
configures each of the provider's enabled tools that works with its billing.

Formats: mobileconfig for macOS, ps1 (a PowerShell script) or reg (a registry
file) for Windows.`,
		Example: `  ast gateway profile download claude
  ast gateway profile download claude --format ps1 -o gateway.ps1`,
		Args: cobra.ExactArgs(1),
		RunE: runGatewayProfileDownload,
	}
	addGatewayAccountFlag(download)
	download.Flags().String("format", "mobileconfig", "Profile format: mobileconfig, ps1, or reg")
	download.Flags().StringP("output", "o", "", "File or directory to write to, or - for stdout (default: the server's file name)")
	download.Flags().Bool("force", false, "Replace the file if it already exists")
	cmd.AddCommand(download)
	return cmd
}

func runGatewayProfileDownload(cmd *cobra.Command, args []string) error {
	format := flagString(cmd, "format")
	if !slices.Contains(gatewayProfileFormats, format) {
		return errGatewayUnknownProfileFormat(format, gatewayProfileFormats)
	}
	output := flagString(cmd, "output")
	c, err := gatewayAdmin(cmd, args[0])
	if err != nil {
		return err
	}

	u := c.url("profile") + "?format=" + url.QueryEscape(format)
	status, resp, err := apiStreamForAccount(cmd.Context(), u, c.account, c.verbose)
	if err != nil {
		return c.apiError("download the device profile", status, err)
	}
	defer resp.Body.Close() //nolint:errcheck

	w := cmd.OutOrStdout()
	if output == "-" {
		if _, err := io.Copy(w, resp.Body); err != nil {
			return errGatewayProfileDownloadFailed(err)
		}
		return nil
	}

	fallback := "Astropods-" + strings.ReplaceAll(c.provider.Name, " ", "-") + "." + format
	path := gatewayProfilePath(output, gatewayProfileFileName(resp.Header.Get("Content-Disposition"), fallback))
	if _, err := os.Stat(path); err == nil && !flagBool(cmd, "force") {
		return errGatewayProfileExists(path)
	}
	if _, err := writeFileAtomically(path, resp.Body); err != nil {
		return errGatewayProfileDownloadFailed(err)
	}
	fmt.Fprintln(w, msgGatewayProfileSaved(path)) //nolint:errcheck,gosec
	return nil
}

func gatewayProfileFileName(disposition, fallback string) string {
	if _, params, err := mime.ParseMediaType(disposition); err == nil {
		if name := filepath.Base(params["filename"]); name != "." && name != ".." && name != string(filepath.Separator) {
			return name
		}
	}
	return fallback
}

func gatewayProfilePath(output, file string) string {
	if output == "" {
		return file
	}
	if info, err := os.Stat(output); err == nil && info.IsDir() {
		return filepath.Join(output, file)
	}
	return output
}
