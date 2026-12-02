package cmd

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/spf13/cobra"
)

const ingestionComponentPrefix = "ingestion-"

var agentTriggerCmd = &cobra.Command{
	Use:   "trigger [job]",
	Short: "Run a job now",
	Long: `Run a job now, without waiting for its explicit trigger.

Omit the job name to list the available jobs for this agent.`,
	Args: agentTriggerArgs,
	RunE: runAgentTrigger,
}

func agentTriggerArgs(_ *cobra.Command, args []string) error {
	if len(args) > 1 {
		return errAgentUnexpectedArgument(args[1])
	}
	return nil
}

// ingestionJob is a deployed ingestion workload, keyed by the name the trigger
// endpoint expects rather than the workload name.
type ingestionJob struct {
	name     string
	schedule string
}

func ingestionJobsFromWorkloads(workloads []workloadDetail, manual []string) []ingestionJob {
	jobs := []ingestionJob{}
	seen := map[string]bool{}
	for _, wl := range workloads {
		if !strings.HasPrefix(wl.Component, ingestionComponentPrefix) {
			continue
		}
		name := strings.TrimPrefix(wl.Component, ingestionComponentPrefix)
		seen[name] = true
		jobs = append(jobs, ingestionJob{name: name, schedule: wl.Schedule})
	}
	for _, name := range manual {
		if !seen[name] {
			jobs = append(jobs, ingestionJob{name: name})
		}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].name < jobs[j].name })
	return jobs
}

func ingestionJobNames(jobs []ingestionJob) []string {
	names := make([]string, 0, len(jobs))
	for _, j := range jobs {
		names = append(names, j.name)
	}
	return names
}

func runAgentTrigger(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	detail, err := getDeploymentDetail(cmd, dep.ID, at, verbose)
	if err != nil {
		return fmt.Errorf("fetching deployment detail: %w", err)
	}

	var manual []string
	runtime, runtimeErr := getDeploymentRuntime(cmd.Context(), dep.ID, at, verbose)
	if runtimeErr == nil {
		manual = runtime.ManualIngestions
	}

	jobs := ingestionJobsFromWorkloads(detail.Workloads, manual)
	if len(jobs) == 0 {
		if runtimeErr != nil {
			return errAgentFetchingRuntime(runtimeErr)
		}
		return errAgentNoJobs(label)
	}

	w := cmd.OutOrStdout()

	if len(args) == 0 {
		fmt.Fprintf(w, "%s\n\n", msgAgentJobsHeader(label)) //nolint:errcheck,gosec
		for _, j := range jobs {
			cadence := ""
			if j.schedule != "" {
				cadence = fmt.Sprintf("  %s(%s)%s", colorDim, j.schedule, colorReset)
			}
			fmt.Fprintf(w, "  %s%s%s%s\n", colorBold, j.name, colorReset, cadence) //nolint:errcheck,gosec
		}
		fmt.Fprintf(w, "\nRun %s%s agent trigger <job>%s to run one now.\n", colorBold, buildinfo.BinaryName, colorReset) //nolint:errcheck,gosec
		if runtimeErr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s%s%s\n", colorDim, msgAgentManualJobsUnlisted(runtimeErr), colorReset) //nolint:errcheck,gosec
		}
		return nil
	}

	name := args[0]
	found := false
	for _, j := range jobs {
		if j.name == name {
			found = true
			break
		}
	}
	if !found {
		if runtimeErr != nil {
			return errAgentUnknownJobRuntimeUnread(name, ingestionJobNames(jobs), runtimeErr)
		}
		return errAgentUnknownJob(name, ingestionJobNames(jobs))
	}

	fmt.Fprintf(w, "%s→%s %s\n", colorCyan, colorReset, msgAgentTriggering(name, label)) //nolint:errcheck,gosec

	u := fmt.Sprintf("%s/api/v1/deployments/%s/ingestion/%s/trigger",
		agentBaseURL(), url.PathEscape(dep.ID), url.PathEscape(name))

	status, err := apiCall(cmd.Context(), http.MethodPost, u, nil, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "  %s✓%s %s\n", colorGreen, colorReset, msgAgentTriggered(name)) //nolint:errcheck,gosec
	return nil
}
