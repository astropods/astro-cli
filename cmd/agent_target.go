package cmd

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

func agentTargetArgs(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return errAgentUnexpectedArgument(args[0])
	}
	return nil
}

func deploymentLabel(dep *agentDeployment) string {
	if dep.DisplayName != "" {
		return dep.DisplayName
	}
	return dep.Name
}

// agentTargetFlags are the flags that each pick one deployed agent. The
// blueprint flag only narrows --env, so it picks none on its own.
var agentTargetFlags = []string{"name", "id", "env"}

func registerAgentTargetFlags(cmd *cobra.Command) {
	addAgentTargetFlags(cmd)
	cmd.MarkFlagsOneRequired(agentTargetFlags...) //nolint:errcheck,gosec
}

// addAgentTargetFlags registers the deployment target flags without requiring one.
func addAgentTargetFlags(cmd *cobra.Command) {
	cmd.Flags().String("name", "", "Display name, blueprint name, or external agent name (from agent list; not a deployment ID)")
	cmd.Flags().String("id", "", "Deployment ID (from agent list), or an external agent's uid")
	cmd.Flags().String("env", "", "Environment the agent runs in")
	cmd.Flags().StringP("blueprint", "b", "", "Blueprint of the agent, with --env (default: the name in ./astropods.yml)")
	cmd.MarkFlagsMutuallyExclusive(agentTargetFlags...) //nolint:errcheck,gosec
	cmd.MarkFlagsMutuallyExclusive("name", "blueprint") //nolint:errcheck,gosec
	cmd.MarkFlagsMutuallyExclusive("id", "blueprint")   //nolint:errcheck,gosec
}

// resolveAgentTarget finds the deployment that --name, --id or --env picks.
// When --name or --id names an external agent instead, it returns an
// *externalAgentError: the commands that also read an agent's own routes take
// the agent from it, and the others print it.
func resolveAgentTarget(cmd *cobra.Command, at AccountToken, verbose bool) (*agentDeployment, error) {
	if id, _ := cmd.Flags().GetString("id"); id != "" {
		dep, err := fetchAgentDeploymentSummary(cmd.Context(), id, at, verbose)
		if err != nil {
			return nil, externalAgentByUIDOr(cmd.Context(), at, id, verbose, err)
		}
		return dep, nil
	}
	if env := flagString(cmd, "env"); env != "" {
		blueprint, err := resolveBlueprintName(flagString(cmd, "blueprint"))
		if err != nil {
			return nil, err
		}
		e, err := findBlueprintEnvironment(cmd.Context(), at, at.Account, blueprint, env, verbose)
		if err != nil {
			return nil, err
		}
		if e.DeploymentID == "" {
			return nil, errEnvironmentHasNoAgent(env, blueprint)
		}
		return fetchAgentDeploymentSummary(cmd.Context(), e.DeploymentID, at, verbose)
	}

	name, _ := cmd.Flags().GetString("name")
	if name == "" {
		return nil, errAgentTargetRequired()
	}

	return findDeploymentByTarget(cmd, name, at, verbose)
}

func fetchAgentDeploymentSummary(ctx context.Context, id string, at AccountToken, verbose bool) (*agentDeployment, error) {
	full, err := getAgentDeploymentFull(ctx, id, at, verbose)
	if err != nil {
		return nil, errAgentDeploymentNotFoundForID(id)
	}
	return &agentDeployment{
		ID:              full.ID,
		Name:            full.Name,
		DisplayName:     full.DisplayName,
		BuildID:         full.BuildID,
		Namespace:       full.Namespace,
		Status:          full.Status,
		CreatedAt:       full.CreatedAt,
		EnvironmentID:   full.EnvironmentID,
		EnvironmentName: full.EnvironmentName,
	}, nil
}

func findDeploymentByTarget(cmd *cobra.Command, target string, at AccountToken, verbose bool) (*agentDeployment, error) {
	result, err := listAccountDeployments(cmd.Context(), at, verbose)
	if err != nil {
		return nil, err
	}
	var byBlueprint []*agentDeployment
	for i := range result.Deployments {
		d := &result.Deployments[i]
		if d.DisplayName == target {
			return d, nil
		}
		if d.Name == target {
			byBlueprint = append(byBlueprint, d)
		}
	}
	switch len(byBlueprint) {
	case 0:
		return nil, externalAgentOr(cmd.Context(), at, target, verbose, errAgentDeploymentNotFound(target))
	case 1:
		return byBlueprint[0], nil
	}
	matches := make([]string, len(byBlueprint))
	for i, d := range byBlueprint {
		matches[i] = agentTargetMatch(d)
	}
	return nil, errAgentTargetAmbiguous(target, matches)
}

func agentTargetMatch(d *agentDeployment) string {
	label := deploymentLabel(d) + "  --id " + d.ID
	if d.EnvironmentName != "" {
		label += "  --env " + d.EnvironmentName
	}
	return label
}

// agentRecord is the part of GET /agents/:account/:name that tells a hosted
// agent from an external one. An external agent has no build or deployment:
// Astropods does not run it, and its traces come from its ingest keys.
type agentRecord struct {
	UID         string     `json:"uid,omitempty"`
	Account     string     `json:"account"`
	Name        string     `json:"name"`
	AgentType   string     `json:"agent_type"`
	LastTraceAt *time.Time `json:"last_trace_at,omitempty"`
}

const agentTypeExternal = "external"

// externalAgentError is the target of --name or --id when it is an external
// agent, not a deployment.
type externalAgentError struct{ agent *agentRecord }

func (e *externalAgentError) Error() string { return msgExternalAgentNotRun(e.agent.Name) }

// asExternalAgent returns the external agent that err names, or nil.
func asExternalAgent(err error) *agentRecord {
	var ext *externalAgentError
	if errors.As(err, &ext) {
		return ext.agent
	}
	return nil
}

// resolveAgentOrDeployment resolves the target flags for a command that reads
// a deployment's routes or an external agent's own: trace, usage and alerts.
func resolveAgentOrDeployment(cmd *cobra.Command, at AccountToken, verbose bool) (evalTarget, error) {
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if agent := asExternalAgent(err); agent != nil {
		return evalTarget{Name: agent.Name, Label: agent.Name}, nil
	}
	if err != nil {
		return evalTarget{}, err
	}
	return evalTarget{Name: dep.Name, DeploymentID: dep.ID, Label: deploymentLabel(dep)}, nil
}

// externalAgentOr returns an *externalAgentError when name is an external
// agent of the account, and notFound otherwise. The agent type comes from the
// server (agent_type), so an agent that has a blueprint and no deployment yet
// keeps the not-found error.
func externalAgentOr(ctx context.Context, at AccountToken, name string, verbose bool, notFound error) error {
	if validateAgentName(name) != nil {
		return notFound
	}
	if agent, err := getExternalAgent(ctx, at, name, verbose); err == nil && agent != nil {
		return &externalAgentError{agent: agent}
	}
	return notFound
}

// externalAgentByUIDOr is externalAgentOr for --id, which takes an agent's uid.
func externalAgentByUIDOr(ctx context.Context, at AccountToken, uid string, verbose bool, notFound error) error {
	if uuid.Validate(uid) != nil {
		return notFound
	}
	if agent := findExternalAgentByUID(ctx, at, uid, verbose); agent != nil {
		return &externalAgentError{agent: agent}
	}
	return notFound
}

// getExternalAgent reads one agent and returns it when it is external, or nil
// when it is not or does not exist.
func getExternalAgent(ctx context.Context, at AccountToken, name string, verbose bool) (*agentRecord, error) {
	var agent agentRecord
	status, err := apiCall(ctx, http.MethodGet, apiPath(agentBaseURL(), at.Account, "agents", url.PathEscape(name)), nil, at.Token, verbose, &agent)
	if status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if agent.AgentType != agentTypeExternal {
		return nil, nil
	}
	return &agent, nil
}

// findExternalAgentByUID finds the external agent with this uid. The agent
// list has no uid, so each external agent on it is read once. Accounts have
// few external agents. The list comes in pages (the server's default page is
// 50), so every page is read.
func findExternalAgentByUID(ctx context.Context, at AccountToken, uid string, verbose bool) *agentRecord {
	for offset := 0; ; {
		var page struct {
			Agents  []agentRecord `json:"agents"`
			HasMore bool          `json:"has_more"`
		}
		q := url.Values{"limit": {strconv.Itoa(agentListPageSize)}, "offset": {strconv.Itoa(offset)}}
		u := apiPath(agentBaseURL(), at.Account, "agents") + "?" + q.Encode()
		if _, err := apiCall(ctx, http.MethodGet, u, nil, at.Token, verbose, &page); err != nil {
			return nil
		}
		for _, a := range page.Agents {
			if a.AgentType != agentTypeExternal {
				continue
			}
			agent, err := getExternalAgent(ctx, at, a.Name, verbose)
			if err == nil && agent != nil && agent.UID == uid {
				return agent
			}
		}
		if !page.HasMore || len(page.Agents) == 0 {
			return nil
		}
		offset += len(page.Agents)
	}
}

// agentListPageSize is the largest page GET /agents/:account serves.
const agentListPageSize = 100
