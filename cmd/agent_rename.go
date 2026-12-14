package cmd

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/spf13/cobra"
)

var agentRenameCmd = &cobra.Command{
	Use:   "rename <display-name>",
	Short: "Change an agent's display name",
	Long: `Changes only the agent's display name: the name 'agent list' shows and --name matches.
The blueprint, the deployment ID and the running agent stay the same.`,
	Example: `  ast agent rename "Support bot" --name support-bot`,
	Args:    cobra.ExactArgs(1),
	RunE:    runAgentRename,
}

func init() {
	agentCmd.AddCommand(agentRenameCmd)
	registerAgentTargetFlags(agentRenameCmd)
}

func runAgentRename(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	u := fmt.Sprintf("%s/api/v1/deployments/%s", agentBaseURL(), url.PathEscape(dep.ID))
	var result struct {
		DisplayName string `json:"display_name"`
	}
	status, err := apiCall(cmd.Context(), http.MethodPatch, u, map[string]string{"display_name": args[0]}, at.Token, verbose, &result)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(cmd.OutOrStdout(), "  %s✓%s %s\n", colorGreen, colorReset, msgAgentRenamed(label, result.DisplayName)) //nolint:errcheck,gosec
	return nil
}
