package cmd

import "github.com/spf13/cobra"

var agentDeploymentCmd = &cobra.Command{
	Use:   "deployment",
	Short: "Redeploy an agent or cancel its deploy in progress",
	Args:  cobra.NoArgs,
	RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
}

func init() {
	agentCmd.AddCommand(agentDeploymentCmd)
}
