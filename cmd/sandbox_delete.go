package cmd

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/spf13/cobra"
)

var sandboxDeleteCmd = &cobra.Command{
	Use:   "delete <name>",
	Short: "Delete one of a deployed agent's sandboxes",
	Long: `Stops and deletes one of a deployed agent's sandboxes. It needs --name, --id or --env
and operate access to the agent. It asks first, unless --confirm repeats the sandbox's name.`,
	Example: `  ast sandbox delete sb-1 --name support-bot --confirm sb-1`,
	Args:    cobra.ExactArgs(1),
	RunE:    runSandboxDelete,
}

func init() {
	addAgentTargetFlags(sandboxDeleteCmd)
	sandboxDeleteCmd.Flags().String("confirm", "", "Skip the prompt by passing the sandbox name as confirmation")
	sandboxCmd.AddCommand(sandboxDeleteCmd)
}

func runSandboxDelete(cmd *cobra.Command, args []string) error {
	if !targetsDeployment(cmd) {
		return errSandboxDeleteNeedsTarget()
	}
	at, err := getCurrentAccountToken(cmd.Context())
	if err != nil {
		return errSandboxRequiresLogin(err)
	}
	target, err := resolveSandboxTarget(cmd, at)
	if err != nil {
		return err
	}
	name := args[0]
	label := target.label()

	if !confirmDelete(cmd,
		fmt.Sprintf("Delete sandbox %q on %s?", name, label),
		"This stops the sandbox and deletes it. It cannot be undone.",
		name) {
		return nil
	}

	verbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")
	u := fmt.Sprintf("%s/api/v1/deployments/%s/sandboxes/%s", agentBaseURL(), url.PathEscape(target.deployment.ID), url.PathEscape(name))
	status, err := apiCall(cmd.Context(), http.MethodDelete, u, nil, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return errSandboxDeleteNotFound(name, label)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "  %s✓%s %s\n", colorGreen, colorReset, msgSandboxDeleted(name, label)) //nolint:errcheck,gosec
	return nil
}
