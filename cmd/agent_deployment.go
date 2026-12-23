package cmd

import "github.com/spf13/cobra"

var agentDeploymentCmd = &cobra.Command{
	Use:   "deployment",
	Short: "List an agent's deployments, redeploy it, or cancel a deploy in progress",
	Args:  cobra.NoArgs,
	RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
}

var agentDeploymentListCmd = &cobra.Command{
	Use:   "list",
	Short: "List deployments in the active account",
	Args:  cobra.NoArgs,
	RunE:  runAgentDeploymentList,
}

func init() {
	agentCmd.AddCommand(agentDeploymentCmd)
	agentDeploymentCmd.AddCommand(agentDeploymentListCmd)
	agentDeploymentListCmd.Flags().Bool("json", false, "Print raw JSON output")
}
