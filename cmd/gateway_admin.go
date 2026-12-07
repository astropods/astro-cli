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

type gatewayPolicy struct {
	Enabled          bool            `json:"enabled"`
	CredentialMode   string          `json:"credential_mode"`
	CollectPrompts   bool            `json:"collect_prompts"`
	CollectToolCalls bool            `json:"collect_tool_calls"`
	ExcludedEmails   []string        `json:"excluded_emails"`
	RetainRawBodies  bool            `json:"retain_raw_bodies"`
	ExcludedFields   json.RawMessage `json:"excluded_fields"`
	BaseURL          string          `json:"base_url"`
	SignInURL        string          `json:"sign_in_url"`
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

func (p *gatewayPolicy) tool(id string) *gatewayTool {
	for i := range p.AvailableTools {
		if strings.EqualFold(p.AvailableTools[i].ID, id) {
			return &p.AvailableTools[i]
		}
	}
	return nil
}

func (p *gatewayPolicy) toolEnabled(id string) bool {
	return slices.ContainsFunc(p.Tools, func(t string) bool { return strings.EqualFold(t, id) })
}

func (p *gatewayPolicy) toolName(id string) string {
	if t := p.tool(id); t != nil && t.Name != "" {
		return t.Name
	}
	return id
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

func gatewayPolicyURL(account string, parts ...string) string {
	return apiPath(gatewayBaseURL(), account, "accounts", append([]string{"devtool-gateway"}, parts...)...)
}

func gatewayAdminAPIError(action, account string, status int, err error) error {
	if status == http.StatusBadRequest {
		return errGatewayRequestRejected(action, apiErrorMessage(err))
	}
	return gatewayAPIError(action, account, status, err)
}

func fetchGatewayPolicy(ctx context.Context, account string, verbose bool) (*gatewayPolicy, error) {
	var policy gatewayPolicy
	status, err := apiCallForAccount(ctx, http.MethodGet, gatewayPolicyURL(account), nil, account, verbose, &policy)
	if err != nil {
		return nil, gatewayAdminAPIError("read the AI Gateway policy", account, status, err)
	}
	return &policy, nil
}

func saveGatewayPolicy(ctx context.Context, account string, update gatewayPolicyUpdate, verbose bool) (*gatewayPolicy, error) {
	var saved gatewayPolicy
	status, err := apiCallForAccount(ctx, http.MethodPut, gatewayPolicyURL(account), update, account, verbose, &saved)
	if err != nil {
		return nil, gatewayAdminAPIError("save the AI Gateway policy", account, status, err)
	}
	return &saved, nil
}

type gatewayAdminContext struct {
	account string
	verbose bool
	jsonOut bool
}

func gatewayAdmin(cmd *cobra.Command) (gatewayAdminContext, error) {
	verbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")
	account, err := gatewayAccountFromFlag(cmd.Context(), flagString(cmd, "account"))
	if err != nil {
		return gatewayAdminContext{}, err
	}
	return gatewayAdminContext{account: account, verbose: verbose, jsonOut: flagBool(cmd, "json")}, nil
}

func addGatewayAccountFlag(cmd *cobra.Command) {
	cmd.Flags().String("account", "", "Account to manage (default: the active account)")
}

func newGatewayPolicyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "policy",
		Short: "Show the account's AI Gateway policy",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := gatewayAdmin(cmd)
			if err != nil {
				return err
			}
			policy, err := fetchGatewayPolicy(cmd.Context(), c.account, c.verbose)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return writeJSON(cmd.OutOrStdout(), policy)
			}
			return renderGatewayPolicy(cmd.OutOrStdout(), c.account, policy)
		},
	}
	addGatewayAccountFlag(cmd)
	cmd.Flags().Bool("json", false, "Print the policy as JSON")
	cmd.AddCommand(newGatewayPolicySetCmd())
	return cmd
}

func renderGatewayPolicy(w io.Writer, account string, p *gatewayPolicy) error {
	names := make([]string, 0, len(p.Tools))
	for _, id := range p.Tools {
		names = append(names, p.toolName(id))
	}
	fmt.Fprintln(w, msgGatewayPolicyHeading(account)) //nolint:errcheck,gosec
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
		Use:   "set",
		Short: "Change the account's AI Gateway policy",
		Long: `Change the account's AI Gateway policy. Only the flags you pass change; the rest
of the policy stays as it is.

Billing decides who pays the model provider. astropods bills usage to your
organization through Astropods sign-in. subscription keeps each developer's own
login and plan. Moving from astropods to subscription signs out everyone who
signed in through Astropods.`,
		Example: `  ast gateway policy set --enabled --billing astropods
  ast gateway policy set --collect-prompts=false`,
		Args: cobra.NoArgs,
		RunE: runGatewayPolicySet,
	}
	addGatewayAccountFlag(cmd)
	cmd.Flags().Bool("enabled", false, "Turn the gateway on, or off with --enabled=false")
	cmd.Flags().String("billing", "", "Who pays the model provider: astropods or subscription")
	cmd.Flags().Bool("collect-prompts", false, "Collect prompts and responses, or stop with --collect-prompts=false")
	cmd.Flags().Bool("collect-tool-inputs", false, "Collect tool inputs, or stop with --collect-tool-inputs=false")
	cmd.Flags().BoolP("yes", "y", false, "Change billing without asking, even when it signs people out")
	return cmd
}

func runGatewayPolicySet(cmd *cobra.Command, _ []string) error {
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
	c, err := gatewayAdmin(cmd)
	if err != nil {
		return err
	}
	policy, err := fetchGatewayPolicy(cmd.Context(), c.account, c.verbose)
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
			return errGatewayBillingSwitchNeedsYes(c.account)
		}
		ok, err := gatewayConfirm(msgGatewayConfirmBillingSwitch(c.account))
		if errors.Is(err, tui.ErrCanceled) || (err == nil && !ok) {
			printCanceled(w)
			return nil
		}
		if err != nil {
			return err
		}
	}

	saved, err := saveGatewayPolicy(cmd.Context(), c.account, update, c.verbose)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, msgGatewayPolicySaved(c.account)) //nolint:errcheck,gosec
	fmt.Fprintln(w)                                   //nolint:errcheck,gosec
	return renderGatewayPolicy(w, c.account, saved)
}

func newGatewayToolsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tools",
		Short: "List the developer tools the AI Gateway supports",
		Long: `List the developer tools the AI Gateway supports, whether each is enabled for
the account, and which billing each works with. The device profile includes an
enabled tool only when it works with the account's billing.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := gatewayAdmin(cmd)
			if err != nil {
				return err
			}
			policy, err := fetchGatewayPolicy(cmd.Context(), c.account, c.verbose)
			if err != nil {
				return err
			}
			if c.jsonOut {
				return writeJSON(cmd.OutOrStdout(), policy.AvailableTools)
			}
			return renderGatewayTools(cmd.OutOrStdout(), policy)
		},
	}
	addGatewayAccountFlag(cmd)
	cmd.Flags().Bool("json", false, "Print the tools as JSON")
	cmd.AddCommand(newGatewayToolsChangeCmd(true), newGatewayToolsChangeCmd(false))
	return cmd
}

func renderGatewayTools(w io.Writer, p *gatewayPolicy) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tENABLED\tBILLING") //nolint:errcheck,gosec
	var excluded []string
	for i := range p.AvailableTools {
		t := &p.AvailableTools[i]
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
		Use:   "enable <tool>...",
		Short: "Enable developer tools for the account",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := gatewayAdmin(cmd)
			if err != nil {
				return err
			}
			return changeGatewayTools(cmd.Context(), cmd.OutOrStdout(), c, args, enable)
		},
	}
	if !enable {
		cmd.Use = "disable <tool>..."
		cmd.Short = "Disable developer tools for the account"
	}
	addGatewayAccountFlag(cmd)
	return cmd
}

func changeGatewayTools(ctx context.Context, w io.Writer, c gatewayAdminContext, ids []string, enable bool) error {
	policy, err := fetchGatewayPolicy(ctx, c.account, c.verbose)
	if err != nil {
		return err
	}
	var requested []*gatewayTool
	for _, id := range ids {
		t := policy.tool(id)
		if t == nil {
			valid := make([]string, 0, len(policy.AvailableTools))
			for _, a := range policy.AvailableTools {
				valid = append(valid, a.ID)
			}
			return errGatewayUnknownTool(id, valid)
		}
		if !slices.Contains(requested, t) {
			requested = append(requested, t)
		}
	}

	tools := slices.Clone(policy.Tools)
	var changed, unchanged []*gatewayTool
	for _, t := range requested {
		if policy.toolEnabled(t.ID) == enable {
			unchanged = append(unchanged, t)
			continue
		}
		changed = append(changed, t)
		if enable {
			tools = append(tools, t.ID)
		} else {
			tools = slices.DeleteFunc(tools, func(id string) bool { return strings.EqualFold(id, t.ID) })
		}
	}
	for _, t := range unchanged {
		fmt.Fprintln(w, msgGatewayToolAlready(t.Name, enable)) //nolint:errcheck,gosec
	}
	if len(changed) == 0 {
		return nil
	}

	update := policy.update()
	if tools == nil {
		tools = []string{}
	}
	update.Tools = &tools
	saved, err := saveGatewayPolicy(ctx, c.account, update, c.verbose)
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
		Use:   "exclusions",
		Short: "List the people whose prompts and tool calls the AI Gateway doesn't collect",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := gatewayAdmin(cmd)
			if err != nil {
				return err
			}
			policy, err := fetchGatewayPolicy(cmd.Context(), c.account, c.verbose)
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
		Use:   "add <email>...",
		Short: "Stop collecting prompts and tool calls from people, by email",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := gatewayAdmin(cmd)
			if err != nil {
				return err
			}
			return changeGatewayExclusions(cmd.Context(), cmd.OutOrStdout(), c, args, add)
		},
	}
	if !add {
		cmd.Use = "remove <email>..."
		cmd.Short = "Collect prompts and tool calls from people again, by email"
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
	policy, err := fetchGatewayPolicy(ctx, c.account, c.verbose)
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
	if _, err := saveGatewayPolicy(ctx, c.account, update, c.verbose); err != nil {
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
		Short: "Get the device profile that sets up developer tools on managed devices",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	download := &cobra.Command{
		Use:   "download",
		Short: "Download the device profile for your device management tool",
		Long: `Download the device profile for your device management tool. It configures each
enabled tool that works with the account's billing.

Formats: mobileconfig for macOS, ps1 (a PowerShell script) or reg (a registry
file) for Windows.`,
		Example: `  ast gateway profile download
  ast gateway profile download --format ps1 -o gateway.ps1`,
		Args: cobra.NoArgs,
		RunE: runGatewayProfileDownload,
	}
	addGatewayAccountFlag(download)
	download.Flags().String("format", "mobileconfig", "Profile format: mobileconfig, ps1, or reg")
	download.Flags().StringP("output", "o", "", "File or directory to write to, or - for stdout (default: the server's file name)")
	download.Flags().Bool("force", false, "Replace the file if it already exists")
	cmd.AddCommand(download)
	return cmd
}

func runGatewayProfileDownload(cmd *cobra.Command, _ []string) error {
	format := flagString(cmd, "format")
	if !slices.Contains(gatewayProfileFormats, format) {
		return errGatewayUnknownProfileFormat(format, gatewayProfileFormats)
	}
	output := flagString(cmd, "output")
	c, err := gatewayAdmin(cmd)
	if err != nil {
		return err
	}

	u := gatewayPolicyURL(c.account, "profile") + "?format=" + url.QueryEscape(format)
	status, resp, err := apiStreamForAccount(cmd.Context(), u, c.account, c.verbose)
	if err != nil {
		return gatewayAdminAPIError("download the device profile", c.account, status, err)
	}
	defer resp.Body.Close() //nolint:errcheck

	w := cmd.OutOrStdout()
	if output == "-" {
		if _, err := io.Copy(w, resp.Body); err != nil {
			return errGatewayProfileDownloadFailed(err)
		}
		return nil
	}

	path := gatewayProfilePath(output, gatewayProfileFileName(resp.Header.Get("Content-Disposition"), format))
	if _, err := os.Stat(path); err == nil && !flagBool(cmd, "force") {
		return errGatewayProfileExists(path)
	}
	if _, err := writeFileAtomically(path, resp.Body); err != nil {
		return errGatewayProfileDownloadFailed(err)
	}
	fmt.Fprintln(w, msgGatewayProfileSaved(path)) //nolint:errcheck,gosec
	return nil
}

func gatewayProfileFileName(disposition, format string) string {
	if _, params, err := mime.ParseMediaType(disposition); err == nil {
		if name := filepath.Base(params["filename"]); name != "." && name != ".." && name != string(filepath.Separator) {
			return name
		}
	}
	return "Astropods-AI-Gateway." + format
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
