package cmd

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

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
	cmd.Flags().String("name", "", "Display name or blueprint name (from agent list; not a deployment ID)")
	cmd.Flags().String("id", "", "Deployment ID (from agent list)")
	cmd.Flags().String("env", "", "Environment the agent runs in")
	cmd.Flags().StringP("blueprint", "b", "", "Blueprint of the agent, with --env (default: the name in ./astropods.yml)")
	cmd.MarkFlagsMutuallyExclusive(agentTargetFlags...) //nolint:errcheck,gosec
	cmd.MarkFlagsMutuallyExclusive("name", "blueprint") //nolint:errcheck,gosec
	cmd.MarkFlagsMutuallyExclusive("id", "blueprint")   //nolint:errcheck,gosec
}

func resolveAgentTarget(cmd *cobra.Command, at AccountToken, verbose bool) (*agentDeployment, error) {
	if id, _ := cmd.Flags().GetString("id"); id != "" {
		return fetchAgentDeploymentSummary(cmd.Context(), id, at, verbose)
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
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized {
		return nil, err
	}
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
	var byBlueprint []*agentDeployment
	match := func(deployments []agentDeployment) *agentDeployment {
		for i := range deployments {
			d := &deployments[i]
			if d.DisplayName == target {
				return d
			}
			if d.Name == target {
				byBlueprint = append(byBlueprint, d)
			}
		}
		return nil
	}
	if envTokenModeActive() {
		d, err := scanAccountDeploymentPages(cmd.Context(), at, verbose, match)
		if d != nil || err != nil {
			return d, err
		}
	} else {
		result, err := listAccountDeployments(cmd.Context(), at, verbose)
		if err != nil {
			return nil, err
		}
		if d := match(result.Deployments); d != nil {
			return d, nil
		}
	}
	switch len(byBlueprint) {
	case 0:
		return nil, errAgentDeploymentNotFound(target)
	case 1:
		return byBlueprint[0], nil
	}
	matches := make([]string, len(byBlueprint))
	for i, d := range byBlueprint {
		matches[i] = agentTargetMatch(d)
	}
	return nil, errAgentTargetAmbiguous(target, matches)
}

const (
	accountDeploymentsPageSize = 100
	// The server refuses an offset above this.
	accountDeploymentsMaxOffset = 10000
)

type accountDeploymentsPage struct {
	Deployments []agentDeployment `json:"deployments"`
	HasMore     bool              `json:"has_more"`
}

// scanAccountDeploymentPages reads GET /accounts/:account/deployments a page
// at a time until visit returns a deployment or the pages run out.
func scanAccountDeploymentPages(ctx context.Context, at AccountToken, verbose bool, visit func([]agentDeployment) *agentDeployment) (*agentDeployment, error) {
	for offset := 0; offset <= accountDeploymentsMaxOffset; {
		query := url.Values{"limit": {strconv.Itoa(accountDeploymentsPageSize)}, "offset": {strconv.Itoa(offset)}}
		u := apiPath(agentBaseURL(), at.Account, "accounts", "deployments") + "?" + query.Encode()
		var page accountDeploymentsPage
		if _, err := apiCall(ctx, http.MethodGet, u, nil, at.Token, verbose, &page); err != nil {
			return nil, err
		}
		if d := visit(page.Deployments); d != nil {
			return d, nil
		}
		if !page.HasMore || len(page.Deployments) == 0 {
			return nil, nil
		}
		offset += len(page.Deployments)
	}
	return nil, nil
}

func agentTargetMatch(d *agentDeployment) string {
	label := deploymentLabel(d) + "  --id " + d.ID
	if d.EnvironmentName != "" {
		label += "  --env " + d.EnvironmentName
	}
	return label
}
