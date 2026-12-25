package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	evalspec "github.com/astropods/astro-spec/eval"
	"github.com/fatih/color"
	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/theme"
)

// Parity with the web UI:
//   - default: list recent traces (Agents → Monitor)
//   - --trace-id: single trace Overview

var agentTraceCmd = &cobra.Command{
	Use:   "trace",
	Short: "List traces or show a single trace",
	Args:  agentTargetArgs,
	RunE:  runAgentTrace,
}

func init() {
	agentCmd.AddCommand(agentTraceCmd)
	registerAgentTargetFlags(agentTraceCmd) // adds --name, --id
	agentTraceCmd.Flags().StringP("trace-id", "t", "", "Trace ID to show detail (Overview)")
	agentTraceCmd.Flags().Bool("json", false, "Print raw JSON output")
	agentTraceCmd.Flags().Int("limit", 50, "Number of traces to list")
	agentTraceCmd.Flags().Int("offset", 0, "Pagination offset for list")
	agentTraceCmd.Flags().String("start", "", "List window start (RFC3339)")
	agentTraceCmd.Flags().String("end", "", "List window end (RFC3339)")
	agentTraceCmd.Flags().String("evaluation", "", "Filter the list by evaluation: evaluated or not_evaluated")
}

type traceEntry struct {
	TraceID          string          `json:"trace_id"`
	Name             string          `json:"name"`
	Status           string          `json:"status"`
	LatencyMS        float64         `json:"latency_ms"`
	TotalTokens      int             `json:"total_tokens,omitempty"`
	TotalCost        float64         `json:"total_cost,omitempty"`
	EvaluationStatus *string         `json:"evaluation_status,omitempty"`
	Input            json.RawMessage `json:"input,omitempty"`
	Output           json.RawMessage `json:"output,omitempty"`
	Timestamp        string          `json:"timestamp"`
	UserID           string          `json:"user_id,omitempty"`
}

type tracesListResponse struct {
	Traces []traceEntry `json:"traces"`
	Total  int          `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
}

type traceObservation struct {
	ID            string          `json:"id"`
	ParentID      string          `json:"parent_id,omitempty"`
	Type          string          `json:"type"`
	Name          string          `json:"name"`
	StartTime     string          `json:"start_time"`
	EndTime       string          `json:"end_time,omitempty"`
	LatencyMS     float64         `json:"latency_ms"`
	Level         string          `json:"level,omitempty"`
	StatusMessage string          `json:"status_message,omitempty"`
	Input         json.RawMessage `json:"input,omitempty"`
	Output        json.RawMessage `json:"output,omitempty"`
	Model         string          `json:"model,omitempty"`
	Cost          float64         `json:"cost,omitempty"`
}

type traceScore struct {
	Name    string  `json:"name"`
	Value   float64 `json:"value"`
	Comment string  `json:"comment,omitempty"`
}

type traceDetail struct {
	TraceID   string          `json:"trace_id"`
	Name      string          `json:"name"`
	Timestamp string          `json:"timestamp"`
	LatencyMS float64         `json:"latency_ms"`
	TotalCost float64         `json:"total_cost"`
	Input     json.RawMessage `json:"input,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	SessionID string          `json:"session_id,omitempty"`
	UserID    string          `json:"user_id,omitempty"`
	Tags      []string        `json:"tags,omitempty"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
}

type traceDetailResponse struct {
	Trace        traceDetail        `json:"trace"`
	Observations []traceObservation `json:"observations"`
	Scores       []traceScore       `json:"scores"`
	InDataset    bool               `json:"in_dataset"`
}

type traceDetailOutput struct {
	traceDetailResponse
	Evaluation *traceEvaluation `json:"evaluation,omitempty"`
}

func runAgentTrace(cmd *cobra.Command, args []string) error {
	traceID, _ := cmd.Flags().GetString("trace-id")

	limit, _ := cmd.Flags().GetInt("limit")
	offset, _ := cmd.Flags().GetInt("offset")
	if err := validateListPagination(limit, offset); err != nil {
		return err
	}
	start, _ := cmd.Flags().GetString("start")
	end, _ := cmd.Flags().GetString("end")
	if err := validateTraceTimeWindow(start, end); err != nil {
		return err
	}

	if v, _ := cmd.Flags().GetString("evaluation"); v != "" && v != "evaluated" && v != "not_evaluated" {
		return errTraceEvaluationFilter(v)
	}

	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	target, err := resolveAgentOrDeployment(cmd, at, verbose)
	if err != nil {
		return err
	}

	if traceID != "" {
		return runAgentTraceDetail(cmd, target, traceID, at, verbose)
	}
	return runAgentTraceList(cmd, target, at, verbose)
}

// observabilityURL is a trace route of the deployment, or of the external
// agent, which serves the same shapes.
func (t evalTarget) observabilityURL(account string, parts ...string) string {
	escaped := make([]string, len(parts))
	for i, p := range parts {
		escaped[i] = url.PathEscape(p)
	}
	if t.external() {
		return apiPath(agentBaseURL(), account, "agents", append([]string{url.PathEscape(t.Name), "observability"}, escaped...)...)
	}
	return fmt.Sprintf("%s/api/v1/deployments/%s/observability/%s", agentBaseURL(), url.PathEscape(t.DeploymentID), strings.Join(escaped, "/"))
}

func validateListPagination(limit, offset int) error {
	if limit <= 0 {
		return errPositiveIntFlag("limit")
	}
	if offset < 0 {
		return errNonNegativeIntFlag("offset")
	}
	return nil
}

func validateTraceTimeWindow(start, end string) error {
	var startTime, endTime time.Time
	if start != "" {
		t, err := time.Parse(time.RFC3339, start)
		if err != nil {
			return errRFC3339TimeFlag("start", start)
		}
		startTime = t
	}
	if end != "" {
		t, err := time.Parse(time.RFC3339, end)
		if err != nil {
			return errRFC3339TimeFlag("end", end)
		}
		endTime = t
	}
	if !startTime.IsZero() && !endTime.IsZero() && !startTime.Before(endTime) {
		return errTraceStartAfterEnd()
	}
	return nil
}

func runAgentTraceList(cmd *cobra.Command, target evalTarget, at AccountToken, verbose bool) error {
	label := target.Label
	limit, _ := cmd.Flags().GetInt("limit")
	offset, _ := cmd.Flags().GetInt("offset")

	q := url.Values{}
	q.Set("limit", fmt.Sprintf("%d", limit))
	q.Set("offset", fmt.Sprintf("%d", offset))
	if v, _ := cmd.Flags().GetString("start"); v != "" {
		q.Set("start_time", v)
	}
	if v, _ := cmd.Flags().GetString("end"); v != "" {
		q.Set("end_time", v)
	}
	if v, _ := cmd.Flags().GetString("evaluation"); v != "" {
		q.Set("evaluation", v)
	}

	u := target.observabilityURL(at.Account, "traces") + "?" + q.Encode()
	var result tracesListResponse
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result)
	if isNotFound(status, err) {
		if !target.external() && flagString(cmd, "id") != "" {
			return errAgentDeploymentNotFoundForID(target.DeploymentID)
		}
		return target.notFound(at.Account)
	}
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, result)
	}

	if len(result.Traces) == 0 {
		fmt.Fprintf(w, "%s%s%s\n", colorDim, msgNoTracesForAgent(label), colorReset) //nolint:errcheck,gosec
		return nil
	}

	dim := color.New(color.Faint)
	cyan := color.New(theme.PrimaryFatihAttr)

	const traceIDWidth = 32
	const nameWidth = 24
	const latWidth = 9
	const evalWidth = 11
	dim.Fprintf(w, "%-*s  %-*s  %-*s  %-*s  %-*s  %s\n", //nolint:errcheck,gosec
		tableTimeWidth, "Time",
		traceIDWidth, "Trace ID",
		nameWidth, "Name",
		latWidth, "Latency",
		evalWidth, "Eval",
		"Cost")

	for _, t := range result.Traces {
		ts := truncate(t.Timestamp, tableTimeWidth)
		tid := truncate(t.TraceID, traceIDWidth)
		nm := truncate(t.Name, nameWidth)
		lat := fmt.Sprintf("%.0fms", t.LatencyMS)
		cost := ""
		if t.TotalCost > 0 {
			cost = fmt.Sprintf("$%.4f", t.TotalCost)
		}
		dim.Fprintf(w, "%-*s  ", tableTimeWidth, ts) //nolint:errcheck,gosec
		cyan.Fprintf(w, "%-*s  ", traceIDWidth, tid) //nolint:errcheck,gosec
		evalStatus := "-"
		if t.EvaluationStatus != nil && *t.EvaluationStatus != "" {
			evalStatus = *t.EvaluationStatus
		}
		fmt.Fprintf(w, "%-*s  %-*s  %-*s  %s\n", nameWidth, nm, latWidth, lat, evalWidth, evalStatus, cost) //nolint:errcheck,gosec
	}

	if result.Total > offset+len(result.Traces) {
		dim.Fprintf(w, "\nShowing %d–%d of %d. Page with --offset %d.\n", //nolint:errcheck,gosec
			offset+1, offset+len(result.Traces), result.Total, offset+limit)
	}
	return nil
}

func runAgentTraceDetail(cmd *cobra.Command, target evalTarget, traceID string, at AccountToken, verbose bool) error {
	var result traceDetailResponse
	status, err := apiCall(cmd.Context(), http.MethodGet, target.observabilityURL(at.Account, "traces", traceID), nil, at.Token, verbose, &result)
	if isNotFound(status, err) {
		return errAgentTraceNotFound(traceID, target.Label)
	}
	if err != nil {
		return err
	}

	evaluation, _, evalErr := fetchEvalTargetEvaluation(cmd, target, traceID, at, verbose)
	if evalErr != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), msgTraceEvaluationUnavailable(evalErr)) //nolint:errcheck,gosec
	}

	w := cmd.OutOrStdout()
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, traceDetailOutput{traceDetailResponse: result, Evaluation: evaluation})
	}

	dim := color.New(color.Faint)
	accent := color.New(theme.PrimaryFatihAttr)

	t := result.Trace
	accent.Fprintf(w, "%s\n", t.TraceID)                  //nolint:errcheck,gosec
	fmt.Fprintf(w, "  Name:       %s\n", t.Name)          //nolint:errcheck,gosec
	fmt.Fprintf(w, "  Time:       %s\n", t.Timestamp)     //nolint:errcheck,gosec
	fmt.Fprintf(w, "  Latency:    %.0fms\n", t.LatencyMS) //nolint:errcheck,gosec
	if t.TotalCost > 0 {
		fmt.Fprintf(w, "  Cost:       $%.4f\n", t.TotalCost) //nolint:errcheck,gosec
	}
	fmt.Fprintf(w, "  In dataset: %s\n", yesNo(result.InDataset)) //nolint:errcheck,gosec
	if t.SessionID != "" {
		fmt.Fprintf(w, "  Session:    %s\n", t.SessionID) //nolint:errcheck,gosec
	}
	if t.UserID != "" {
		fmt.Fprintf(w, "  User:       %s\n", t.UserID) //nolint:errcheck,gosec
	}
	if len(t.Tags) > 0 {
		fmt.Fprintf(w, "  Tags:       %s\n", strings.Join(t.Tags, ", ")) //nolint:errcheck,gosec
	}

	if len(t.Metadata) > 0 {
		dim.Fprintln(w, "\nMetadata:")                //nolint:errcheck,gosec
		fmt.Fprintln(w, indentJSON(t.Metadata, "  ")) //nolint:errcheck,gosec
	}

	if len(t.Input) > 0 {
		dim.Fprintln(w, "\nInput:")                //nolint:errcheck,gosec
		fmt.Fprintln(w, indentJSON(t.Input, "  ")) //nolint:errcheck,gosec
	}
	if len(t.Output) > 0 {
		dim.Fprintln(w, "\nOutput:")                //nolint:errcheck,gosec
		fmt.Fprintln(w, indentJSON(t.Output, "  ")) //nolint:errcheck,gosec
	}

	if len(result.Observations) > 0 {
		dim.Fprintf(w, "\nObservations (%d):\n", len(result.Observations)) //nolint:errcheck,gosec
		obs := append([]traceObservation(nil), result.Observations...)
		sort.SliceStable(obs, func(i, j int) bool { return obs[i].StartTime < obs[j].StartTime })
		for _, o := range obs {
			obsLabel := o.Name
			if o.Type != "" {
				obsLabel = fmt.Sprintf("[%s] %s", o.Type, o.Name)
			}
			line := fmt.Sprintf("  %s  %.0fms", obsLabel, o.LatencyMS)
			if o.Model != "" {
				line += "  " + o.Model
			}
			if o.Level != "" && o.Level != "DEFAULT" {
				line += "  " + o.Level
			}
			fmt.Fprintln(w, line) //nolint:errcheck,gosec
			if o.StatusMessage != "" {
				dim.Fprintf(w, "    %s\n", o.StatusMessage) //nolint:errcheck,gosec
			}
			if len(o.Input) > 0 {
				dim.Fprintln(w, "    Input:")                //nolint:errcheck,gosec
				fmt.Fprintln(w, indentJSON(o.Input, "    ")) //nolint:errcheck,gosec
			}
			if len(o.Output) > 0 {
				dim.Fprintln(w, "    Output:")                //nolint:errcheck,gosec
				fmt.Fprintln(w, indentJSON(o.Output, "    ")) //nolint:errcheck,gosec
			}
		}
	}

	if len(result.Scores) > 0 {
		dim.Fprintf(w, "\nScores (%d):\n", len(result.Scores)) //nolint:errcheck,gosec
		for _, s := range result.Scores {
			line := fmt.Sprintf("  %s: %.4f", s.Name, s.Value)
			if s.Comment != "" {
				line += "  — " + s.Comment
			}
			fmt.Fprintln(w, line) //nolint:errcheck,gosec
		}
	}

	if evaluation != nil {
		printTraceEvaluation(w, evaluation)
	}
	return nil
}

type traceEvaluatorResult struct {
	Key         string           `json:"key"`
	Label       string           `json:"label,omitempty"`
	Status      string           `json:"status"`
	Value       json.RawMessage  `json:"value"`
	Confidence  float64          `json:"confidence"`
	Explanation string           `json:"explanation"`
	Error       *string          `json:"error"`
	Output      *evalspec.Output `json:"output,omitempty"`
}

type traceEvaluationRun struct {
	ID         string                 `json:"id"`
	Status     string                 `json:"status"`
	Error      *string                `json:"error"`
	UpdatedAt  string                 `json:"updated_at"`
	Evaluators []traceEvaluatorResult `json:"evaluators"`
}

type traceHumanReviewOutput struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type traceHumanReview struct {
	UpdatedAt string                   `json:"updated_at"`
	Outputs   []traceHumanReviewOutput `json:"outputs"`
}

type traceEvaluation struct {
	EvaluationRef string              `json:"evaluation_ref"`
	Outdated      bool                `json:"outdated"`
	Status        string              `json:"status"`
	Run           *traceEvaluationRun `json:"run"`
	HumanReview   *traceHumanReview   `json:"human_review"`
}

type traceEvaluationResponse struct {
	Evaluation traceEvaluation `json:"evaluation"`
}

// fetchTraceEvaluation reads one trace's evaluation from a deployment and
// returns the response status so callers can map a 404.
func fetchTraceEvaluation(cmd *cobra.Command, depID, traceID string, at AccountToken, verbose bool) (*traceEvaluation, int, error) {
	u := fmt.Sprintf("%s/api/v1/deployments/%s/trace-evaluations/%s",
		agentBaseURL(), url.PathEscape(depID), url.PathEscape(traceID))
	var resp traceEvaluationResponse
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &resp)
	if err != nil {
		return nil, status, err
	}
	return &resp.Evaluation, status, nil
}

func printTraceEvaluation(w io.Writer, ev *traceEvaluation) {
	dim := color.New(color.Faint)
	dim.Fprintln(w, "\nEvaluation:") //nolint:errcheck,gosec

	if ev.Run == nil && ev.HumanReview == nil {
		fmt.Fprintln(w, "  Not evaluated") //nolint:errcheck,gosec
		return
	}

	status := ev.Status
	if ev.Outdated {
		status += " (outdated)"
	}
	fmt.Fprintf(w, "  Status:  %s\n", status) //nolint:errcheck,gosec

	if ev.Run != nil {
		if ev.Run.Error != nil && *ev.Run.Error != "" {
			fmt.Fprintf(w, "  Error:   %s\n", *ev.Run.Error) //nolint:errcheck,gosec
		}
		for _, r := range ev.Run.Evaluators {
			label := r.Label
			if label == "" {
				label = r.Key
			}
			line := fmt.Sprintf("  %s: %s", label, rawValue(r.Value))
			if r.Status != "" && r.Status != "completed" {
				line += fmt.Sprintf("  [%s]", r.Status)
			}
			if r.Confidence > 0 {
				line += fmt.Sprintf("  confidence %.2f", r.Confidence)
			}
			fmt.Fprintln(w, line) //nolint:errcheck,gosec
			if r.Explanation != "" {
				dim.Fprintf(w, "    %s\n", r.Explanation) //nolint:errcheck,gosec
			}
			if r.Error != nil && *r.Error != "" {
				dim.Fprintf(w, "    Error: %s\n", *r.Error) //nolint:errcheck,gosec
			}
		}
	}

	if ev.HumanReview != nil {
		dim.Fprintf(w, "\n  Human review (%s):\n", ev.HumanReview.UpdatedAt) //nolint:errcheck,gosec
		for _, o := range ev.HumanReview.Outputs {
			fmt.Fprintf(w, "    %s: %s\n", o.Key, rawValue(o.Value)) //nolint:errcheck,gosec
		}
	}
}

func rawValue(v json.RawMessage) string {
	if len(v) == 0 || string(v) == "null" {
		return "-"
	}
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		return s
	}
	return string(v)
}
