package cmd

import (
	"context"
	"encoding/json"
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
// An external agent is not a deployment, so for one it returns the error
// that says Astropods does not run it.
func resolveAgentTarget(cmd *cobra.Command, at AccountToken, verbose bool) (*agentDeployment, error) {
	dep, agent, err := resolveAgentOrExternal(cmd, at, verbose)
	if agent != nil {
		return nil, errExternalAgentNotRun(agent.Name)
	}
	return dep, err
}

// resolveAgentOrExternal is resolveAgentTarget for the commands that also
// read an external agent. When --name or --id names one, it returns the
// agent and no deployment.
func resolveAgentOrExternal(cmd *cobra.Command, at AccountToken, verbose bool) (*agentDeployment, *agentRecord, error) {
	if id, _ := cmd.Flags().GetString("id"); id != "" {
		dep, status, err := readAgentDeploymentSummary(cmd.Context(), id, at, verbose)
		if err == nil {
			return dep, nil, nil
		}
		// Only a 404 can mean that the id is an agent uid, not a deployment.
		if status == http.StatusNotFound && uuid.Validate(id) == nil {
			agent, lookupErr := findExternalAgentByUID(cmd.Context(), at, id, verbose)
			if lookupErr != nil {
				return nil, nil, lookupErr
			}
			if agent != nil {
				return nil, agent, nil
			}
		}
		return nil, nil, errAgentDeploymentNotFoundForID(id)
	}
	if env := flagString(cmd, "env"); env != "" {
		blueprint, err := resolveBlueprintName(flagString(cmd, "blueprint"))
		if err != nil {
			return nil, nil, err
		}
		e, err := findBlueprintEnvironment(cmd.Context(), at, at.Account, blueprint, env, verbose)
		if err != nil {
			return nil, nil, err
		}
		if e.DeploymentID == "" {
			return nil, nil, errEnvironmentHasNoAgent(env, blueprint)
		}
		dep, err := fetchAgentDeploymentSummary(cmd.Context(), e.DeploymentID, at, verbose)
		return dep, nil, err
	}

	name, _ := cmd.Flags().GetString("name")
	if name == "" {
		return nil, nil, errAgentTargetRequired()
	}

	return findDeploymentByTarget(cmd, name, at, verbose)
}

func fetchAgentDeploymentSummary(ctx context.Context, id string, at AccountToken, verbose bool) (*agentDeployment, error) {
	dep, _, err := readAgentDeploymentSummary(ctx, id, at, verbose)
	if err != nil {
		return nil, errAgentDeploymentNotFoundForID(id)
	}
	return dep, nil
}

// readAgentDeploymentSummary reads GET /deployments/:id and also returns the
// HTTP status, so that a caller can tell a 404 from other failures.
func readAgentDeploymentSummary(ctx context.Context, id string, at AccountToken, verbose bool) (*agentDeployment, int, error) {
	full, status, err := readAgentDeploymentFull(ctx, id, at, verbose)
	if err != nil {
		return nil, status, err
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
	}, status, nil
}

func findDeploymentByTarget(cmd *cobra.Command, target string, at AccountToken, verbose bool) (*agentDeployment, *agentRecord, error) {
	result, err := listAccountDeployments(cmd.Context(), at, verbose)
	if err != nil {
		return nil, nil, err
	}
	var byBlueprint []*agentDeployment
	for i := range result.Deployments {
		d := &result.Deployments[i]
		if d.DisplayName == target {
			return d, nil, nil
		}
		if d.Name == target {
			byBlueprint = append(byBlueprint, d)
		}
	}
	switch len(byBlueprint) {
	case 0:
		// The agent type comes from the server (agent_type), so an agent that
		// has a blueprint and no deployment yet keeps the not-found error.
		if validateAgentName(target) == nil {
			if agent, err := getExternalAgent(cmd.Context(), at, target, verbose); err == nil && agent != nil {
				return nil, agent, nil
			}
		}
		return nil, nil, errAgentDeploymentNotFound(target)
	case 1:
		return byBlueprint[0], nil, nil
	}
	matches := make([]string, len(byBlueprint))
	for i, d := range byBlueprint {
		matches[i] = agentTargetMatch(d)
	}
	return nil, nil, errAgentTargetAmbiguous(target, matches)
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
	UID         string            `json:"uid,omitempty"`
	Account     string            `json:"account"`
	Name        string            `json:"name"`
	AgentType   string            `json:"agent_type"`
	LastTraceAt *time.Time        `json:"last_trace_at,omitempty"`
	Versions    []json.RawMessage `json:"versions,omitempty"`
}

const agentTypeExternal = "external"

// resolveAgentOrDeployment resolves the target flags for a command that reads
// a deployment's routes or an external agent's own: trace, usage and alerts.
func resolveAgentOrDeployment(cmd *cobra.Command, at AccountToken, verbose bool) (evalTarget, error) {
	dep, agent, err := resolveAgentOrExternal(cmd, at, verbose)
	if err != nil {
		return evalTarget{}, err
	}
	if agent != nil {
		return evalTarget{Name: agent.Name, Label: agent.Name}, nil
	}
	return evalTarget{Name: dep.Name, DeploymentID: dep.ID, Label: deploymentLabel(dep)}, nil
}

// getAgentRecord reads GET /agents/:account/:name from baseURL. It returns
// nil and the status when the agent does not exist.
func getAgentRecord(ctx context.Context, baseURL string, at AccountToken, name string, verbose bool) (*agentRecord, int, error) {
	var agent agentRecord
	status, err := apiCall(ctx, http.MethodGet, apiPath(baseURL, at.Account, "agents", url.PathEscape(name)), nil, at.Token, verbose, &agent)
	if status == http.StatusNotFound {
		return nil, status, nil
	}
	if err != nil {
		return nil, status, err
	}
	return &agent, status, nil
}

// getExternalAgent reads one agent and returns it when it is external, or nil
// when it is not or does not exist.
func getExternalAgent(ctx context.Context, at AccountToken, name string, verbose bool) (*agentRecord, error) {
	agent, _, err := getAgentRecord(ctx, agentBaseURL(), at, name, verbose)
	if err != nil || agent == nil || agent.AgentType != agentTypeExternal {
		return nil, err
	}
	return agent, nil
}

// findExternalAgentByUID finds the external agent with this uid, or returns
// nil. The list comes in pages (the server's default page is 50), so every
// page is read.
func findExternalAgentByUID(ctx context.Context, at AccountToken, uid string, verbose bool) (*agentRecord, error) {
	for offset := 0; ; {
		var page struct {
			Agents  []agentRecord `json:"agents"`
			HasMore bool          `json:"has_more"`
		}
		q := url.Values{"limit": {strconv.Itoa(agentListPageSize)}, "offset": {strconv.Itoa(offset)}}
		u := apiPath(agentBaseURL(), at.Account, "agents") + "?" + q.Encode()
		if _, err := apiCall(ctx, http.MethodGet, u, nil, at.Token, verbose, &page); err != nil {
			return nil, err
		}
		for i := range page.Agents {
			if a := &page.Agents[i]; a.AgentType == agentTypeExternal && a.UID == uid {
				return a, nil
			}
		}
		if !page.HasMore || len(page.Agents) == 0 {
			return nil, nil
		}
		offset += len(page.Agents)
	}
}

// agentListPageSize is the largest page GET /agents/:account serves.
const agentListPageSize = 100
