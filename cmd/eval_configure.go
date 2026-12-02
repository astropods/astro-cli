package cmd

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

var evalConfigureCmd = &cobra.Command{
	Use:   "configure",
	Short: "Show or change evaluation settings",
	Long: "With no setting flags, prints the deployment's evaluation settings. " +
		"Auto-add admits a trace to the deployment's dataset once its evaluation run completes and every evaluator " +
		"is at or above the minimum confidence. Auto-run runs the AI judge on a sample of the deployment's new traces, " +
		"up to a daily cap of runs per UTC day. Only the flags you pass change; the rest keep their current values. " +
		"Changing a setting needs permission to run the agent's evaluations.",
	Example: "  ast eval configure --name my-agent\n" +
		"  ast eval configure --name my-agent --auto-add on --auto-add-min-confidence 0.8 --auto-add-update-on-reevaluation\n" +
		"  ast eval configure --name my-agent --auto-add off\n" +
		"  ast eval configure --name my-agent --auto-run on --auto-run-sample-rate 0.1 --auto-run-daily-cap 200\n" +
		"  ast eval configure --name my-agent --auto-run off",
	Args: agentTargetArgs,
	RunE: runEvalConfigure,
}

func init() {
	evalCmd.AddCommand(evalConfigureCmd)
	registerAgentTargetFlags(evalConfigureCmd)
	evalConfigureCmd.Flags().String("auto-add", "", "Turn auto-add to the dataset on or off")
	evalConfigureCmd.Flags().String("auto-add-min-confidence", "", "Lowest evaluator confidence that adds a trace, from 0 to 1")
	evalConfigureCmd.Flags().Bool("auto-add-update-on-reevaluation", false, "Let a re-evaluation update an auto-added item (=false turns it off)")
	evalConfigureCmd.Flags().String("auto-run", "", "Turn auto-run of the AI judge on or off")
	evalConfigureCmd.Flags().String("auto-run-sample-rate", "", "Share of new traces to judge, greater than 0 and at most 1")
	evalConfigureCmd.Flags().String("auto-run-daily-cap", "", fmt.Sprintf("Most automatic runs per UTC day, at least 1 (default %d)", evalAutoRunDefaultDailyCap))
	evalConfigureCmd.Flags().Bool("json", false, "Print raw JSON output")
}

type datasetAutoAddSettings struct {
	Enabled              bool    `json:"enabled"`
	MinConfidence        float64 `json:"min_confidence"`
	UpdateOnReevaluation bool    `json:"update_on_reevaluation"`
}

const evalAutoRunDefaultDailyCap = 200

type evalAutoRunSettings struct {
	Enabled       bool    `json:"enabled"`
	SampleRate    float64 `json:"sample_rate,omitempty"`
	MaxRunsPerDay int     `json:"max_runs_per_day,omitempty"`
	RunsToday     int     `json:"runs_today"`
}

type evalSettings struct {
	datasetAutoAddSettings
	AutoRun evalAutoRunSettings `json:"auto_run"`
}

type evalConfigureChanges struct {
	autoAdd              string
	minConfidence        *float64
	updateOnReevaluation *bool
	autoRun              string
	sampleRate           *float64
	dailyCap             *int
}

func (c evalConfigureChanges) autoAddChanged() bool {
	return c.autoAdd != "" || c.settingsChanged()
}

func (c evalConfigureChanges) settingsChanged() bool {
	return c.minConfidence != nil || c.updateOnReevaluation != nil
}

func (c evalConfigureChanges) autoRunChanged() bool {
	return c.autoRun != "" || c.autoRunSettingsChanged()
}

func (c evalConfigureChanges) autoRunSettingsChanged() bool {
	return c.sampleRate != nil || c.dailyCap != nil
}

func parseMinConfidence(value string) (float64, error) {
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(parsed) || parsed < 0 || parsed > 1 {
		return 0, errEvalConfigureMinConfidence(value)
	}
	return parsed, nil
}

func parseSampleRate(value string) (float64, error) {
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(parsed) || parsed <= 0 || parsed > 1 {
		return 0, errEvalConfigureSampleRate(value)
	}
	return parsed, nil
}

func parseDailyCap(value string) (int, error) {
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 || parsed > math.MaxInt32 {
		return 0, errEvalConfigureDailyCap(value)
	}
	return parsed, nil
}

func parseEvalConfigureFlags(cmd *cobra.Command) (evalConfigureChanges, error) {
	var changes evalConfigureChanges
	flags := cmd.Flags()
	if flags.Changed("auto-add") {
		changes.autoAdd, _ = flags.GetString("auto-add")
		if changes.autoAdd != "on" && changes.autoAdd != "off" {
			return changes, errEvalConfigureAutoAddValue(changes.autoAdd)
		}
	}
	if flags.Changed("auto-add-min-confidence") {
		raw, _ := flags.GetString("auto-add-min-confidence")
		value, err := parseMinConfidence(raw)
		if err != nil {
			return changes, err
		}
		changes.minConfidence = &value
	}
	if flags.Changed("auto-add-update-on-reevaluation") {
		value, _ := flags.GetBool("auto-add-update-on-reevaluation")
		changes.updateOnReevaluation = &value
	}
	if changes.autoAdd == "off" && changes.settingsChanged() {
		return changes, errEvalConfigureOffWithSettings()
	}
	if flags.Changed("auto-run") {
		changes.autoRun, _ = flags.GetString("auto-run")
		if changes.autoRun != "on" && changes.autoRun != "off" {
			return changes, errEvalConfigureAutoRunValue(changes.autoRun)
		}
	}
	if flags.Changed("auto-run-sample-rate") {
		raw, _ := flags.GetString("auto-run-sample-rate")
		value, err := parseSampleRate(raw)
		if err != nil {
			return changes, err
		}
		changes.sampleRate = &value
	}
	if flags.Changed("auto-run-daily-cap") {
		raw, _ := flags.GetString("auto-run-daily-cap")
		value, err := parseDailyCap(raw)
		if err != nil {
			return changes, err
		}
		changes.dailyCap = &value
	}
	if changes.autoRun == "off" && changes.autoRunSettingsChanged() {
		return changes, errEvalConfigureAutoRunOffWithSettings()
	}
	return changes, nil
}

func runEvalConfigure(cmd *cobra.Command, _ []string) error {
	changes, err := parseEvalConfigureFlags(cmd)
	if err != nil {
		return err
	}

	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}

	autoAddPath := evalSettingsPath(at, dep, "dataset-auto-add")
	autoRunPath := evalSettingsPath(at, dep, "auto-run")
	query := "?" + url.Values{"deployment_id": {dep.ID}}.Encode()

	var autoAdd datasetAutoAddSettings
	if err := callEvalSettings(cmd, at, verbose, dep, http.MethodGet, autoAddPath+query, nil, &autoAdd); err != nil {
		return err
	}
	var autoRun evalAutoRunSettings
	if err := callEvalSettings(cmd, at, verbose, dep, http.MethodGet, autoRunPath+query, nil, &autoRun); err != nil {
		return err
	}

	autoAddWrite, err := planDatasetAutoAdd(dep, autoAdd, changes, autoAddPath, query)
	if err != nil {
		return err
	}
	autoRunWrite, err := planEvalAutoRun(dep, autoRun, changes, autoRunPath, query)
	if err != nil {
		return err
	}

	if autoAddWrite != nil {
		var saved datasetAutoAddSettings
		if err := callEvalSettings(cmd, at, verbose, dep, autoAddWrite.method, autoAddWrite.url, autoAddWrite.body, &saved); err != nil {
			return err
		}
		autoAdd = saved
	}
	if autoRunWrite != nil {
		var saved evalAutoRunSettings
		if err := callEvalSettings(cmd, at, verbose, dep, autoRunWrite.method, autoRunWrite.url, autoRunWrite.body, &saved); err != nil {
			if autoAddWrite != nil {
				return errEvalConfigureAutoRunNotSaved(deploymentLabel(dep), err)
			}
			return err
		}
		saved.RunsToday = autoRun.RunsToday
		autoRun = saved
	}
	combined := evalSettings{datasetAutoAddSettings: autoAdd, AutoRun: autoRun}

	w := cmd.OutOrStdout()
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, combined)
	}
	writeEvalSettings(cmd, dep, combined)
	return nil
}

type evalSettingsWrite struct {
	method string
	url    string
	body   any
}

func evalSettingsPath(at AccountToken, dep *agentDeployment, setting string) string {
	return apiPath(evalBaseURL(), at.Account, "agents", dep.Name, "evaluations", setting)
}

func callEvalSettings(
	cmd *cobra.Command, at AccountToken, verbose bool, dep *agentDeployment, method, u string, body, dest any,
) error {
	status, err := apiCall(cmd.Context(), method, u, body, at.Token, verbose, dest)
	return evalConfigureError(status, err, dep)
}

func planDatasetAutoAdd(
	dep *agentDeployment, current datasetAutoAddSettings, changes evalConfigureChanges, path, query string,
) (*evalSettingsWrite, error) {
	switch {
	case !changes.autoAddChanged():
		return nil, nil
	case changes.autoAdd == "off" && !current.Enabled:
		return nil, nil
	case changes.autoAdd == "off":
		return &evalSettingsWrite{method: http.MethodDelete, url: path + query}, nil
	}

	if !current.Enabled && changes.autoAdd != "on" {
		return nil, errEvalConfigureAutoAddIsOff(deploymentLabel(dep))
	}
	body := map[string]any{
		"deployment_id":          dep.ID,
		"min_confidence":         current.MinConfidence,
		"update_on_reevaluation": current.UpdateOnReevaluation,
	}
	if changes.minConfidence != nil {
		body["min_confidence"] = *changes.minConfidence
	}
	if changes.updateOnReevaluation != nil {
		body["update_on_reevaluation"] = *changes.updateOnReevaluation
	}
	return &evalSettingsWrite{method: http.MethodPut, url: path, body: body}, nil
}

func planEvalAutoRun(
	dep *agentDeployment, current evalAutoRunSettings, changes evalConfigureChanges, path, query string,
) (*evalSettingsWrite, error) {
	switch {
	case !changes.autoRunChanged():
		return nil, nil
	case changes.autoRun == "off" && !current.Enabled:
		return nil, nil
	case changes.autoRun == "off":
		return &evalSettingsWrite{method: http.MethodDelete, url: path + query}, nil
	}

	if !current.Enabled && changes.autoRun != "on" {
		return nil, errEvalConfigureAutoRunIsOff(deploymentLabel(dep))
	}
	sampleRate, dailyCap := current.SampleRate, current.MaxRunsPerDay
	if !current.Enabled {
		sampleRate, dailyCap = 0, evalAutoRunDefaultDailyCap
	}
	if changes.sampleRate != nil {
		sampleRate = *changes.sampleRate
	}
	if changes.dailyCap != nil {
		dailyCap = *changes.dailyCap
	}
	if sampleRate == 0 {
		return nil, errEvalConfigureAutoRunNeedsSampleRate(deploymentLabel(dep))
	}
	body := map[string]any{
		"deployment_id":    dep.ID,
		"sample_rate":      sampleRate,
		"max_runs_per_day": dailyCap,
	}
	return &evalSettingsWrite{method: http.MethodPut, url: path, body: body}, nil
}

func evalConfigureError(status int, err error, dep *agentDeployment) error {
	if isConcealed(err) {
		return err
	}
	switch status {
	case http.StatusNotFound:
		return errAgentDeploymentNotFound(deploymentLabel(dep))
	case http.StatusBadRequest:
		return errEvalConfigureInvalid(apiErrorMessage(err))
	case http.StatusServiceUnavailable:
		return errEvaluationNotConfigured()
	}
	return err
}

func writeEvalSettings(cmd *cobra.Command, dep *agentDeployment, settings evalSettings) {
	w := cmd.OutOrStdout()
	dim := color.New(color.Faint)
	dim.Fprintf(w, "Evaluation settings for %s\n", deploymentLabel(dep))          //nolint:errcheck,gosec
	fmt.Fprintln(w, "\n  Auto-add to dataset")                                    //nolint:errcheck,gosec
	fmt.Fprintf(w, "    Status:                   %s\n", onOff(settings.Enabled)) //nolint:errcheck,gosec
	if settings.Enabled {
		fmt.Fprintf(w, "    Minimum confidence:       %s\n", formatPercent(settings.MinConfidence)) //nolint:errcheck,gosec
		fmt.Fprintf(w, "    Update on re-evaluation:  %s\n", onOff(settings.UpdateOnReevaluation))  //nolint:errcheck,gosec
	}
	autoRun := settings.AutoRun
	fmt.Fprintln(w, "\n  Auto-run AI judge")                                     //nolint:errcheck,gosec
	fmt.Fprintf(w, "    Status:                   %s\n", onOff(autoRun.Enabled)) //nolint:errcheck,gosec
	if !autoRun.Enabled {
		return
	}
	fmt.Fprintf(w, "    Sample rate:              %s\n", formatPercent(autoRun.SampleRate))    //nolint:errcheck,gosec
	fmt.Fprintf(w, "    Daily cap:                %s\n", plural(autoRun.MaxRunsPerDay, "run")) //nolint:errcheck,gosec
	fmt.Fprintf(w, "    Runs today:               %d\n", autoRun.RunsToday)                    //nolint:errcheck,gosec
}

func formatPercent(v float64) string {
	whole, frac, _ := strings.Cut(strconv.FormatFloat(v, 'f', -1, 64), ".")
	frac += "00"
	whole = strings.TrimLeft(whole+frac[:2], "0")
	if whole == "" {
		whole = "0"
	}
	if rest := strings.TrimRight(frac[2:], "0"); rest != "" {
		whole += "." + rest
	}
	return whole + "%"
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}
