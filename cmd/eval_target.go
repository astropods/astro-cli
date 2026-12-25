package cmd

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/buildinfo"
)

// evalTarget is what an eval command works on: a deployed agent, or an
// external agent picked with --agent. An external agent has no deployment.
type evalTarget struct {
	// Name is the agent name in the account's agent routes.
	Name string
	// DeploymentID is empty for an external agent.
	DeploymentID string
	// Label is how errors and output name the target.
	Label string
}

func (t evalTarget) external() bool { return t.DeploymentID == "" }

// notFound is the error for a 404 on the agent's own routes. A deployment's
// 404 names the deployment, and an external agent has none.
func (t evalTarget) notFound(account string) error {
	if t.external() {
		return errExternalAgentNotFound(t.Name, account)
	}
	return errAgentDeploymentNotFound(t.Label)
}

// query is the deployment filter on the settings routes. An external agent sends none.
func (t evalTarget) query() string {
	if t.external() {
		return ""
	}
	return "?" + url.Values{"deployment_id": {t.DeploymentID}}.Encode()
}

// summaryURL is the run-count route: the deployment's, or the agent's own.
func (t evalTarget) summaryURL(account string) string {
	if t.external() {
		return apiPath(evalBaseURL(), account, "agents", t.Name, "evaluations", "summary")
	}
	return fmt.Sprintf("%s/api/v1/deployments/%s/evaluations/summary", agentBaseURL(), url.PathEscape(t.DeploymentID))
}

// statusCommand is the eval status command that finds this target's results.
func (t evalTarget) statusCommand() string {
	if t.external() {
		return "eval status --agent " + t.Name
	}
	return "eval status"
}

// checkCommand is the command that shows a trace's evaluation after a run.
func (t evalTarget) checkCommand(traceID string) string {
	if t.external() {
		return buildinfo.BinaryName + " " + t.statusCommand()
	}
	return fmt.Sprintf("%s agent trace --id %s -t %s", buildinfo.BinaryName, t.DeploymentID, traceID)
}

// registerEvalTargetFlags adds the deployment target flags and --agent, and
// requires one of them.
func registerEvalTargetFlags(cmd *cobra.Command) {
	addAgentTargetFlags(cmd)
	cmd.Flags().String("agent", "", "Name of an external agent, which has no deployment (from "+buildinfo.BinaryName+" agent create)")
	cmd.MarkFlagsOneRequired(append([]string{"agent"}, agentTargetFlags...)...) //nolint:errcheck,gosec
	// The marks stay for shell completion, which does not suggest a flag that
	// is exclusive with one already given.
	for _, f := range evalDeploymentFlags {
		cmd.MarkFlagsMutuallyExclusive("agent", f) //nolint:errcheck,gosec
	}
	// PreRunE runs before cobra checks flag groups, so this message replaces
	// cobra's generic "none of the others can be" error.
	cmd.PreRunE = rejectAgentWithDeploymentFlag
}

// evalDeploymentFlags are the flags for a deployed agent, which --agent cannot take.
var evalDeploymentFlags = append([]string{"blueprint"}, agentTargetFlags...)

// rejectAgentWithDeploymentFlag stops --agent with a flag for a deployed
// agent, and says which of the two to keep.
func rejectAgentWithDeploymentFlag(cmd *cobra.Command, _ []string) error {
	if !cmd.Flags().Changed("agent") {
		return nil
	}
	for _, f := range evalDeploymentFlags {
		if cmd.Flags().Changed(f) {
			return errEvalAgentWithDeploymentFlag(f)
		}
	}
	return nil
}

func resolveEvalTarget(cmd *cobra.Command, at AccountToken, verbose bool) (evalTarget, error) {
	if name := flagString(cmd, "agent"); name != "" {
		if err := validateAgentName(name); err != nil {
			return evalTarget{}, err
		}
		if err := requireExternalAgent(cmd, at, name, verbose); err != nil {
			return evalTarget{}, err
		}
		return evalTarget{Name: name, Label: name}, nil
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return evalTarget{}, err
	}
	return evalTarget{Name: dep.Name, DeploymentID: dep.ID, Label: deploymentLabel(dep)}, nil
}

// requireExternalAgent stops --agent on an agent that has a blueprint. Its
// traces are tagged with its deployments, so the agent routes find none and
// every command would report zero.
func requireExternalAgent(cmd *cobra.Command, at AccountToken, name string, verbose bool) error {
	var agent blueprintItem
	status, err := apiCall(cmd.Context(), http.MethodGet, apiPath(evalBaseURL(), at.Account, "agents", name), nil, at.Token, verbose, &agent)
	if status == http.StatusNotFound {
		return errExternalAgentNotFound(name, at.Account)
	}
	if err != nil {
		return err
	}
	if len(agent.Versions) > 0 {
		return errAgentHasBlueprint(name)
	}
	return nil
}

// fetchEvalTargetEvaluation reads one trace's evaluation, from the deployment
// or from the external agent.
func fetchEvalTargetEvaluation(cmd *cobra.Command, t evalTarget, traceID string, at AccountToken, verbose bool) (*traceEvaluation, int, error) {
	if !t.external() {
		return fetchTraceEvaluation(cmd, t.DeploymentID, traceID, at, verbose)
	}
	u := apiPath(evalBaseURL(), at.Account, "agents", t.Name, "evaluations", traceID)
	var resp traceEvaluationResponse
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &resp)
	if err != nil {
		return nil, status, err
	}
	return &resp.Evaluation, status, nil
}
