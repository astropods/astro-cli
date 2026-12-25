package cmd

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"text/tabwriter"
	"time"

	spec "github.com/astropods/astro-spec"
	"github.com/spf13/cobra"
)

// agentNameArgs wants n arguments, the first an agent name. The name goes into
// URL paths, so a bad one fails here instead of changing the route.
func agentNameArgs(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(n)(cmd, args); err != nil {
			return err
		}
		return validateAgentName(args[0])
	}
}

func validateAgentName(name string) error {
	if err := spec.ValidateName(name); err != nil {
		return fmt.Errorf("agent name %q: %w", name, err)
	}
	return nil
}

// An external agent runs outside Astropods. It has no blueprint or deployment:
// it sends traces with an ingest key, and Astropods evaluates them.

var agentCreateCmd = &cobra.Command{
	Use:   "create <name>",
	Short: "Create an agent with no blueprint",
	Long: "Creates an agent in the account with no blueprint. A blueprint pushed with the same name attaches to it. " +
		"An agent that runs outside Astropods sends traces with an ingest key from `agent keys create`.",
	Args: agentNameArgs(1),
	RunE: runAgentCreate,
}

var agentKeysCmd = &cobra.Command{
	Use:   "keys",
	Short: "Manage an external agent's ingest keys",
	Args:  subcommandArgs,
	RunE:  runGroupHelp,
}

var agentKeysListCmd = &cobra.Command{
	Use:   "list <agent>",
	Short: "List an external agent's ingest keys",
	Args:  agentNameArgs(1),
	RunE:  runAgentKeysList,
}

var agentKeysCreateCmd = &cobra.Command{
	Use:   "create <agent> <key-name>",
	Short: "Mint an ingest key and print the OTEL_* settings that use it",
	Long: "Mints an ingest key. The key and the settings are shown once, so save them. " +
		"An agent that sends OTLP traces with these settings gets its traces tagged with the agent.",
	Args: agentNameArgs(2),
	RunE: runAgentKeysCreate,
}

var agentKeysRevokeCmd = &cobra.Command{
	Use:   "revoke <agent> <key-id>",
	Short: "Revoke an ingest key",
	Args:  agentNameArgs(2),
	RunE:  runAgentKeysRevoke,
}

func init() {
	agentCmd.AddCommand(agentCreateCmd)
	agentCmd.AddCommand(agentKeysCmd)
	agentKeysCmd.AddCommand(agentKeysListCmd)
	agentKeysCmd.AddCommand(agentKeysCreateCmd)
	agentKeysCmd.AddCommand(agentKeysRevokeCmd)
	agentCreateCmd.Flags().Bool("json", false, "Print raw JSON output")
	agentKeysListCmd.Flags().Bool("json", false, "Print raw JSON output")
	agentKeysCreateCmd.Flags().Bool("json", false, "Print raw JSON output")
}

type createExternalAgentResponse struct {
	Account string `json:"account"`
	Name    string `json:"name"`
	UID     string `json:"uid"`
}

func runAgentCreate(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	var resp createExternalAgentResponse
	u := apiPath(agentBaseURL(), at.Account, "agents")
	status, err := apiCall(cmd.Context(), http.MethodPost, u, map[string]any{"name": args[0]}, at.Token, verbose, &resp)
	if status == http.StatusConflict {
		return errAgentExists(args[0], at.Account)
	}
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, resp)
	}
	fmt.Fprintln(w, msgAgentCreated(resp.Name, resp.UID)) //nolint:errcheck,gosec
	return nil
}

type agentIngestKey struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"token_prefix"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
}

func runAgentKeysList(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	var resp struct {
		Keys     []agentIngestKey `json:"keys"`
		Endpoint string           `json:"endpoint,omitempty"`
	}
	status, err := apiCall(cmd.Context(), http.MethodGet, apiPath(agentBaseURL(), at.Account, "agents", args[0], "ingest-keys"), nil, at.Token, verbose, &resp)
	if status == http.StatusNotFound {
		return errExternalAgentNotFound(args[0], at.Account)
	}
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, resp)
	}
	if len(resp.Keys) == 0 {
		fmt.Fprintln(w, msgAgentNoKeys(args[0])) //nolint:errcheck,gosec
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tPREFIX\tLAST USED") //nolint:errcheck,gosec
	for _, k := range resp.Keys {
		used := "never"
		if k.LastUsedAt != nil {
			used = k.LastUsedAt.Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.ID, k.Name, k.TokenPrefix, used) //nolint:errcheck,gosec
	}
	return tw.Flush()
}

type createAgentIngestKeyResponse struct {
	agentIngestKey
	Token    string            `json:"token"`
	Endpoint string            `json:"endpoint,omitempty"`
	OtelEnv  map[string]string `json:"otel_env,omitempty"`
}

func runAgentKeysCreate(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	var resp createAgentIngestKeyResponse
	u := apiPath(agentBaseURL(), at.Account, "agents", args[0], "ingest-keys")
	status, err := apiCall(cmd.Context(), http.MethodPost, u, map[string]any{"name": args[1]}, at.Token, verbose, &resp)
	if status == http.StatusNotFound {
		return errExternalAgentNotFound(args[0], at.Account)
	}
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, resp)
	}
	fmt.Fprintln(w, msgAgentKeyCreated(resp.Name, resp.ID)) //nolint:errcheck,gosec
	if len(resp.OtelEnv) == 0 {
		fmt.Fprintf(w, "Key: %s\n", resp.Token) //nolint:errcheck,gosec
		return nil
	}
	keys := make([]string, 0, len(resp.OtelEnv))
	for k := range resp.OtelEnv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "%s=%s\n", k, resp.OtelEnv[k]) //nolint:errcheck,gosec
	}
	return nil
}

func runAgentKeysRevoke(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	u := apiPath(agentBaseURL(), at.Account, "agents", args[0], "ingest-keys", url.PathEscape(args[1]))
	status, err := apiCall(cmd.Context(), http.MethodDelete, u, nil, at.Token, verbose, nil)
	if status == http.StatusNotFound {
		return errAgentKeyNotFound(args[1], args[0])
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), msgAgentKeyRevoked(args[1])) //nolint:errcheck,gosec
	return nil
}
