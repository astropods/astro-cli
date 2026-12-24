package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/fatih/color"
	"github.com/joho/godotenv"
	"github.com/robfig/cron/v3"
	"github.com/spf13/cobra"

	deployspec "github.com/astropods/astro-spec/deploy"

	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/config"
	"github.com/astropods/astro-cli/internal/tui"
)

// deployTemplateRequest is the POST body for /agents/:account/:name/deployment-template.
type deployTemplateRequest struct {
	Build        string `json:"build,omitempty"`
	DeploymentID string `json:"deployment_id,omitempty"`
	// The URL account is the blueprint's publisher; this is where the agent runs.
	TargetAccount string                               `json:"target_account,omitempty"`
	Interfaces    *deployTemplateInterfaces            `json:"interfaces,omitempty"`
	Variables     map[string]deployVarInput            `json:"variables,omitempty"`
	Schedules     map[string]string                    `json:"schedules,omitempty"`
	Ingestion     map[string]deployspec.IngestionInput `json:"ingestion,omitempty"`
	Models        map[string]string                    `json:"models,omitempty"`
	Bindings      *deployspec.Bindings                 `json:"bindings,omitempty"`
	Provisioning  *deployspec.Provisioning             `json:"provisioning,omitempty"`
	Finalize      bool                                 `json:"finalize,omitempty"`
	ClusterID     string                               `json:"cluster_id,omitempty"`
}

type deployTemplateInterfaces struct {
	Adapters []string                   `json:"adapters"`
	Auth     *deployspec.InterfacesAuth `json:"auth,omitempty"`
}

type deployVarInput struct {
	Value string `json:"value,omitempty"`
	Ref   string `json:"ref,omitempty"`
}

type deployValidationError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type deployTemplateValidation struct {
	Valid  bool                    `json:"valid"`
	Errors []deployValidationError `json:"errors,omitempty"`
}

type deployTemplateResponse struct {
	Template   json.RawMessage                      `json:"template"`
	Validation deployTemplateValidation             `json:"validation"`
	Signature  string                               `json:"signature,omitempty"`
	Schedules  map[string]string                    `json:"schedules,omitempty"`
	Ingestion  map[string]deployspec.IngestionInput `json:"ingestion,omitempty"`
	Variables  map[string]struct {
		Secret bool `json:"secret,omitempty"`
	} `json:"variables,omitempty"`
	Models       []deployTemplateModel       `json:"models,omitempty"`
	Interfaces   deployTemplateInterfaceView `json:"interfaces"`
	Bindings     *deployTemplateBindings     `json:"bindings,omitempty"`
	Provisioning deployTemplateProvisioning  `json:"provisioning"`
}

type deployTemplateModel struct {
	Name     string `json:"name"`
	Selected string `json:"selected"`
}

type deployTemplateInterfaceView struct {
	Adapters []string `json:"adapters"`
	Auth     *struct {
		Web    *deployTemplatePublic `json:"web,omitempty"`
		Custom *deployTemplatePublic `json:"custom,omitempty"`
	} `json:"auth,omitempty"`
}

type deployTemplatePublic struct {
	Public bool `json:"public"`
}

type deployTemplateBindings struct {
	Knowledge map[string]struct {
		Name string `json:"name"`
		ARN  string `json:"arn"`
	} `json:"knowledge,omitempty"`
}

type deployTemplateProvisioning struct {
	Agent        *deployTemplateComponent           `json:"agent,omitempty"`
	Models       map[string]deployTemplateComponent `json:"models,omitempty"`
	Knowledge    map[string]deployTemplateComponent `json:"knowledge,omitempty"`
	Integrations map[string]deployTemplateComponent `json:"integrations,omitempty"`
	Ingestion    map[string]deployTemplateComponent `json:"ingestion,omitempty"`
}

type deployTemplateComponent struct {
	Compute          *deployTemplateSize `json:"compute,omitempty"`
	HighAvailability *bool               `json:"high_availability,omitempty"`
	Sizing           *struct {
		Mode string              `json:"mode"`
		Min  *deployTemplateSize `json:"min,omitempty"`
		Max  *deployTemplateSize `json:"max,omitempty"`
	} `json:"sizing,omitempty"`
	Volume *struct {
		Storage *struct {
			Size string `json:"size"`
		} `json:"storage,omitempty"`
	} `json:"volume,omitempty"`
}

type deployTemplateSize struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

type agentDeployResult struct {
	Status          string `json:"status"`
	DeploymentID    string `json:"deployment_id"`
	Name            string `json:"name"`
	BuildID         string `json:"build_id"`
	EnvironmentID   string `json:"environment_id,omitempty"`
	EnvironmentName string `json:"environment_name,omitempty"`
}

var blueprintDeployCmd = &cobra.Command{
	Use:   "deploy [<account>/]<name>",
	Short: "Deploy a blueprint",
	Long: `Deploy a blueprint as an agent in the active account.

Name a blueprint that another account publishes as <account>/<name>. A bare
<name> is a blueprint in the active account. With no argument, deploy the
blueprint in the current directory's astropods.yml.

With -f astropods.deploy.yml, deploy each environment the file declares, for
the blueprint in the astropods.yml beside it. An environment that holds an
agent is redeployed, and a missing one is created. --env picks environments
from the file and can repeat.

A redeploy keeps the agent's build, and a new agent gets the latest registered
build. --build sets the build for every environment. Each environment prints
its plan: the build, what the file changes, and what it leaves as is.
--dry-run prints the plans and deploys nothing.`,
	Args: optionalBlueprintRef,
	RunE: runBlueprintDeploy,
}

// registerDeployCommonFlags registers adapter/var/build/dry-run/json flags shared by deploy and redeploy.
func registerDeployCommonFlags(cmd *cobra.Command) {
	cmd.Flags().StringArray("adapter", nil, "Adapter to enable: web or slack (default: web; repeatable). insecure-web is accepted as web")
	cmd.Flags().StringArray("var", nil, "Variable: KEY=VALUE, KEY=@SECRET_NAME, or KEY=@ (secret named KEY); escape literal @ with \\@ (repeatable)")
	cmd.Flags().StringArray("var-from-file", nil, "Variable set to a file's contents, such as a PEM key: KEY=PATH; text up to 256 KB (repeatable)")
	cmd.Flags().String("vars-file", "", "Load variables from a .env file")
	cmd.Flags().Bool("from-local", false, "Load variables saved by 'project configure' in the current directory as plaintext values, not secret references; --var, --var-from-file, and --vars-file take precedence")
	cmd.Flags().StringArray("schedule", nil, "Job schedule: <job>=<cron expression> (repeatable)")
	cmd.Flags().String("build", "", "Pin to a specific build ID")
	cmd.Flags().String("cluster", "", "Cluster to deploy to (default: the account default, or the agent's current cluster on redeploy)")
	cmd.Flags().Bool("dry-run", false, "Validate inputs without deploying")
	cmd.Flags().Bool("json", false, "Print JSON output on success")
	cmd.Flags().Bool("wait", false, "Wait until the public Launch URL is ready")
}

func registerDeployFlags(cmd *cobra.Command) {
	cmd.Flags().StringP("name", "n", "", "Display name for the deployment")
	cmd.Flags().StringArray("env", nil, "Environment to deploy into; it must have no agent (default: a free environment, or a new one). With -f, an environment from the file (repeatable)")
	cmd.Flags().StringP("file", "f", "", "Deploy the environments in an astropods.deploy.yml")
	registerDeployCommonFlags(cmd)
	registerAgentCoreDeployFlags(cmd)
}

func init() {
	blueprintCmd.AddCommand(blueprintDeployCmd)
	registerDeployFlags(blueprintDeployCmd)

	topLevelDeployCmd := &cobra.Command{
		Use:   blueprintDeployCmd.Use,
		Short: blueprintDeployCmd.Short,
		Long:  blueprintDeployCmd.Long,
		Args:  optionalBlueprintRef,
		RunE:  runBlueprintDeploy,
	}
	registerDeployFlags(topLevelDeployCmd)
	rootCmd.AddCommand(topLevelDeployCmd)
}

// parseDeployVars parses --var flags into a variables map.
// KEY=VALUE sets an inline value.
// KEY=@SECRET sets a reference to an account variable named SECRET.
// KEY=@ sets a self-referencing secret reference using KEY as the secret name.
// KEY=\@VALUE sets an inline literal value starting with @.
func parseDeployVars(varFlags []string) (map[string]deployVarInput, error) {
	result := make(map[string]deployVarInput)
	for _, v := range varFlags {
		key, val, ok := strings.Cut(v, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid --var %q: must be KEY=VALUE or KEY=@SECRET_NAME", v)
		}
		switch {
		case strings.HasPrefix(val, `\@`):
			result[key] = deployVarInput{Value: strings.TrimPrefix(val, `\`)}
		case val == "@":
			result[key] = deployVarInput{Ref: key}
		case strings.HasPrefix(val, "@"):
			result[key] = deployVarInput{Ref: strings.TrimPrefix(val, "@")}
		default:
			result[key] = deployVarInput{Value: val}
		}
	}
	return result, nil
}

// buildDeployInterfaces translates CLI adapter names to the server-side interfaces request.
// Valid names: web, insecure-web, slack. insecure-web is the same as web.
// When no adapters are given, defaults to web.
func buildDeployInterfaces(adapters []string) (*deployTemplateInterfaces, error) {
	if len(adapters) == 0 {
		return &deployTemplateInterfaces{Adapters: []string{"web"}}, nil
	}

	serverAdapters := make([]string, 0, len(adapters))
	webVariants := 0
	for _, a := range adapters {
		switch a {
		case "web", "insecure-web":
			serverAdapters = append(serverAdapters, "web")
			webVariants++
		case "slack":
			serverAdapters = append(serverAdapters, "slack")
		default:
			return nil, fmt.Errorf("unknown adapter %q: must be one of: web, insecure-web, slack", a)
		}
	}

	if webVariants > 1 {
		return nil, fmt.Errorf("--adapter web and --adapter insecure-web are mutually exclusive")
	}
	return &deployTemplateInterfaces{Adapters: serverAdapters}, nil
}

// maxVarFileSize matches the web deploy form's attachment limit, so a file
// that attaches there is accepted here too.
const maxVarFileSize = 256 * 1024

// readVarFiles reads --var-from-file KEY=PATH flags into KEY → the file's
// contents, byte for byte. Only text is accepted: the value travels as a JSON
// string, and encoding/json swaps bytes that aren't UTF-8 for U+FFFD without
// an error, so a binary file would reach the agent corrupted.
func readVarFiles(flags []string) (map[string]string, error) {
	result := make(map[string]string, len(flags))
	for _, raw := range flags {
		key, path, ok := strings.Cut(raw, "=")
		if !ok || key == "" || path == "" {
			return nil, errInvalidVarFromFile(raw)
		}
		value, err := readVarFile(key, path)
		if err != nil {
			return nil, err
		}
		result[key] = value
	}
	return result, nil
}

func readVarFile(key, path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // the user names the file to read
	if errors.Is(err, fs.ErrNotExist) {
		return "", errVarFromFileNotFound(key, path)
	}
	if err != nil {
		return "", errReadVarFromFile(key, err)
	}
	defer f.Close() //nolint:errcheck
	info, err := f.Stat()
	if err != nil {
		return "", errReadVarFromFile(key, err)
	}
	if info.IsDir() {
		return "", errVarFromFileIsDir(key, path)
	}
	// Read past the cap rather than trust info.Size(): a pipe such as <(...)
	// reports size 0.
	data, err := io.ReadAll(io.LimitReader(f, maxVarFileSize+1))
	if err != nil {
		return "", errReadVarFromFile(key, err)
	}
	if len(data) > maxVarFileSize {
		return "", errVarFromFileTooLarge(key, path, maxVarFileSize)
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", errVarFromFileNotText(key, path)
	}
	// Editors on Windows can add a byte-order mark, and PEM parsers then can't find
	// the BEGIN line. The web deploy form drops it too.
	data = bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
	return string(data), nil
}

// parseDeployVarsFromCmd reads --var, --var-from-file, --vars-file, and
// --from-local and merges them. For the same key, --var and --var-from-file
// win over --vars-file, which wins over --from-local. A key given to both --var
// and --var-from-file is an error: the two arrays keep no order between them.
func parseDeployVarsFromCmd(cmd *cobra.Command) (map[string]deployVarInput, error) {
	varFlags, _ := cmd.Flags().GetStringArray("var")
	vars, err := parseDeployVars(varFlags)
	if err != nil {
		return nil, err
	}

	varFileFlags, _ := cmd.Flags().GetStringArray("var-from-file")
	fileValues, err := readVarFiles(varFileFlags)
	if err != nil {
		return nil, err
	}
	for k, v := range fileValues {
		if _, exists := vars[k]; exists {
			return nil, errVarAndVarFromFile(k)
		}
		vars[k] = deployVarInput{Value: v}
	}

	varsFile, _ := cmd.Flags().GetString("vars-file")
	if varsFile != "" {
		f, err := os.Open(varsFile) //nolint:gosec
		if err != nil {
			return nil, fmt.Errorf("opening vars file: %w", err)
		}
		defer f.Close() //nolint:errcheck,gosec
		fileVars, err := godotenv.Parse(f)
		if err != nil {
			return nil, fmt.Errorf("parsing vars file: %w", err)
		}
		for k, v := range fileVars {
			if _, exists := vars[k]; !exists {
				vars[k] = deployVarInput{Value: v}
			}
		}
	}

	if fromLocal, _ := cmd.Flags().GetBool("from-local"); fromLocal {
		workingDir, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("failed to get working directory: %w", err)
		}
		localVars := config.GetProjectVars(buildinfo.BinaryName, workingDir)
		if len(localVars) == 0 {
			return nil, errNoLocalProjectVars()
		}
		for k, v := range localVars {
			if _, exists := vars[k]; !exists {
				vars[k] = deployVarInput{Value: v}
			}
		}
	}

	return vars, nil
}

// scheduleCronParser matches the server's parser, so a cron the CLI accepts is
// one the server accepts.
var scheduleCronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

func parseDeploySchedules(values []string) (map[string]string, error) {
	result := make(map[string]string, len(values))
	for _, raw := range values {
		name, cron, ok := strings.Cut(raw, "=")
		name = strings.TrimSpace(name)
		cron = strings.TrimSpace(cron)
		if !ok || name == "" || cron == "" {
			return nil, errInvalidSchedule(raw)
		}
		if _, exists := result[name]; exists {
			return nil, errDuplicateSchedule(name)
		}
		if _, err := scheduleCronParser.Parse(cron); err != nil {
			return nil, errInvalidCronExpression(name, cron)
		}
		result[name] = cron
	}
	return result, nil
}

func parseDeploySchedulesFromCmd(cmd *cobra.Command) (map[string]string, error) {
	values, _ := cmd.Flags().GetStringArray("schedule")
	return parseDeploySchedules(values)
}

// The server ignores a schedule aimed at an unknown job silently.
func checkScheduleTargets(requested, available map[string]string) error {
	if len(requested) == 0 {
		return nil
	}
	unknown := make([]string, 0, len(requested))
	for name := range requested {
		if _, ok := available[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	names := make([]string, 0, len(available))
	for name := range available {
		names = append(names, name)
	}
	slices.Sort(unknown)
	slices.Sort(names)
	return errUnknownJobSchedule(unknown, names)
}

// deployValidationSubject splits a template validation field into the label to
// print and the subject to emphasize. Only variables.* names read as a
// variable; every other field is an API path, so it stays intact.
func deployValidationSubject(field string) (label, subject string) {
	if name, ok := strings.CutPrefix(field, "variables."); ok {
		return "variable ", strings.ReplaceAll(name, ".", " ")
	}
	return "", field
}

func runBlueprintDeploy(cmd *cobra.Command, args []string) error {
	if file := flagString(cmd, "file"); file != "" {
		return runDeployFile(cmd, args, file)
	}
	// The spec picks the runtime: a local astropods.yml with
	// agent.annotations.runtime: agentcore deploys to AWS Bedrock AgentCore
	// instead of taking the server-mediated path. There is no target flag.
	if handled, err := maybeAgentCoreDeploy(cmd, args); handled || err != nil {
		return err
	}
	if err := rejectAgentCoreOnlyFlags(cmd); err != nil {
		return err
	}
	envs, _ := cmd.Flags().GetStringArray("env")
	if len(envs) > 1 {
		return errEnvRepeatNeedsDeployFile()
	}
	var arg string
	if len(args) > 0 {
		arg = args[0]
	}
	ref, err := resolveBlueprintName(arg)
	if err != nil {
		return err
	}

	schedules, err := parseDeploySchedulesFromCmd(cmd)
	if err != nil {
		return err
	}

	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	publisher, name := splitBlueprintRef(ref)
	if publisher == "" {
		publisher = at.Account
	}

	adapters, _ := cmd.Flags().GetStringArray("adapter")
	build, _ := cmd.Flags().GetString("build")
	displayName, _ := cmd.Flags().GetString("name")
	if displayName == "" {
		displayName = name
	}
	dryRun, _ := cmd.Flags().GetBool("dry-run")

	vars, err := parseDeployVarsFromCmd(cmd)
	if err != nil {
		return err
	}

	iface, err := buildDeployInterfaces(adapters)
	if err != nil {
		return err
	}

	var environment *blueprintEnvironment
	if len(envs) == 1 && envs[0] != "" {
		env := envs[0]
		environment, err = findBlueprintEnvironment(cmd.Context(), at, publisher, name, env, verbose)
		if err != nil {
			return err
		}
		if environment.DeploymentID != "" {
			return environmentOccupiedErr(at, env, publisher, name)
		}
	}

	clusterID, err := resolveDeployCluster(cmd, at, verbose)
	if err != nil {
		if errors.Is(err, tui.ErrCanceled) {
			printCanceled(cmd.OutOrStdout())
			return nil
		}
		return err
	}

	req := deployTemplateRequest{Build: build, TargetAccount: at.Account, Interfaces: iface, ClusterID: clusterID}
	if len(vars) > 0 {
		req.Variables = vars
	}
	if len(schedules) > 0 {
		req.Schedules = schedules
	}

	return runDeployWithRequest(cmd, at, verbose, publisher, name, displayName, environment, req, dryRun, nil)
}

func postDeployTemplate(cmd *cobra.Command, at AccountToken, verbose bool, publisher, name string, req deployTemplateRequest) (deployTemplateResponse, error) {
	u := apiPath(blueprintBaseURL(), publisher, "agents", name, "deployment-template")
	var tmplResp deployTemplateResponse
	if status, err := apiCall(cmd.Context(), http.MethodPost, u, req, at.Token, verbose, &tmplResp); err != nil {
		if isNotFound(status, err) {
			return tmplResp, notFoundFromTemplateErr(err, publisher, name, req.Build, publisher == at.Account)
		}
		if status == http.StatusForbidden {
			if clusterErr := clusterNotAvailableFromErr(err); clusterErr != nil {
				return tmplResp, clusterErr
			}
		}
		return tmplResp, err
	}
	return tmplResp, nil
}

// runDeployWithRequest handles the template POST → validation → deploy POST flow.
// Shared by blueprint deploy and agent deployment redeploy; set req.DeploymentID to retarget an existing deployment.
// displayName is patched into template.target.display_name before the deploy POST when non-empty,
// and environment's id into template.target.environment_id when non-nil.
func runDeployWithRequest(cmd *cobra.Command, at AccountToken, verbose bool, publisher, name, displayName string, environment *blueprintEnvironment, req deployTemplateRequest, dryRun bool, checkTemplate func(deployTemplateResponse) error) error {
	w := cmd.OutOrStdout()
	verb := "Deploying"
	if req.DeploymentID != "" {
		verb = "Redeploying"
	}
	into := ""
	if environment != nil {
		into = fmt.Sprintf(" into environment %s%s%s", colorBold, environment.Name, colorReset)
	}
	label := name
	if publisher != at.Account {
		label = publisher + "/" + name
	}
	fmt.Fprintf(w, "%s→%s %s blueprint %s%s%s as agent %s%s%s%s\n", colorCyan, colorReset, verb, colorBold, label, colorReset, colorBold, displayName, colorReset, into) //nolint:errcheck,gosec

	// finalize=true asks the server to sign the template; the signature is
	// the only deploy-time integrity check, so we always request it here.
	req.Finalize = true

	tmplResp, err := postDeployTemplate(cmd, at, verbose, publisher, name, req)
	if err != nil {
		return err
	}

	if err := checkScheduleTargets(req.Schedules, tmplResp.Schedules); err != nil {
		return err
	}

	if !tmplResp.Validation.Valid {
		fmt.Fprintf(w, "  %s✗%s validation failed:\n", colorRed, colorReset) //nolint:errcheck,gosec
		for _, e := range tmplResp.Validation.Errors {
			label, subject := deployValidationSubject(e.Field)
			fmt.Fprintf(w, "    %s%s%s%s%s%s:%s %s\n", colorDim, label, colorReset, colorBold, subject, colorDim, colorReset, e.Message) //nolint:errcheck,gosec
		}
		return fmt.Errorf("deployment validation failed")
	}

	if checkTemplate != nil {
		if err := checkTemplate(tmplResp); err != nil {
			return err
		}
	}

	if dryRun {
		fmt.Fprintf(w, "  %s✓%s template valid\n", colorGreen, colorReset) //nolint:errcheck,gosec
		return nil
	}

	template := tmplResp.Template
	target := map[string]string{}
	if displayName != "" {
		target["display_name"] = displayName
	}
	if environment != nil {
		target["environment_id"] = environment.ID
	}
	if len(target) > 0 {
		patched, err := patchTemplateTarget(template, target)
		if err != nil {
			return fmt.Errorf("patching deploy target: %w", err)
		}
		template = patched
	}

	deployURL := blueprintBaseURL() + "/api/v1/deploy"
	deployHeaders := http.Header{"X-Template-Signature": []string{tmplResp.Signature}}
	var result agentDeployResult
	if status, err := apiCallWithHeaders(cmd.Context(), http.MethodPost, deployURL, template, at.Token, deployHeaders, verbose, &result); err != nil {
		if isNotFound(status, err) {
			// A 404 here is not only a deleted deployment: the server conceals a
			// denied deployment or source blueprint as one too. Lead with the
			// server's own message so a permission problem is not reported as a
			// deployment that no longer exists.
			return fmt.Errorf("could not deploy %q: %w (the deployment may have been deleted, or your access may not cover it or its blueprint)", displayName, err)
		}
		if status == http.StatusConflict {
			if code, _ := apiErrorCodeAndBody(err); code == errCodeEnvironmentTaken && environment != nil {
				return environmentOccupiedErr(at, environment.Name, publisher, name)
			}
			return errDeployNameConflict(displayName)
		}
		return err
	}

	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, result)
	}

	dim := color.New(color.Faint)
	green := color.New(color.FgGreen)
	green.Fprintf(w, "  ✓ %s", msgDeployed(result.EnvironmentName)) //nolint:errcheck,gosec
	if result.DeploymentID != "" {
		dim.Fprintf(w, "  %s\n", result.DeploymentID) //nolint:errcheck,gosec
	} else {
		fmt.Fprintln(w) //nolint:errcheck,gosec
	}

	if wait, _ := cmd.Flags().GetBool("wait"); wait && result.DeploymentID != "" {
		if err := pollDeploymentPublicURL(cmd.Context(), result.DeploymentID, at, verbose, w); err != nil {
			return err
		}
	}
	return nil
}

// Server-side error_code values returned by /deployment-template on 404.
// Kept in sync with the astro-server deploy handler.
const (
	errCodeAccountNotFound   = "account_not_found"
	errCodeBlueprintNotFound = "blueprint_not_found"
	errCodeBuildNotFound     = "build_not_found"
	errCodeEnvironmentTaken  = "environment_taken"
)

// notFoundFromTemplateErr maps the deployment-template 404 body to a more
// actionable CLI error. The endpoint returns 404 for three distinct reasons
// (unknown account, unknown blueprint or private+non-member, blueprint exists
// but the requested build is missing), each tagged with a typed error_code on
// the response. The legacy text-based fallback runs only if the server is too
// old to populate error_code so older deploy clients still get a useful
// message.
func notFoundFromTemplateErr(err error, account, name, buildID string, own bool) error {
	code, body := apiErrorCodeAndBody(err)
	switch code {
	case errCodeBuildNotFound:
		return missingBuildErr(account, name, buildID, own)
	case errCodeAccountNotFound:
		return fmt.Errorf("account %q not found", account)
	case errCodeBlueprintNotFound:
		return fmt.Errorf("blueprint %q not found in account %q", name, account)
	}
	switch {
	case strings.Contains(body, "no builds found for agent"):
		return missingBuildErr(account, name, buildID, own)
	case strings.Contains(body, "account not found"):
		return fmt.Errorf("account %q not found", account)
	case strings.Contains(body, "agent not found"):
		return fmt.Errorf("blueprint %q not found in account %q", name, account)
	default:
		return fmt.Errorf("blueprint %q not found", name)
	}
}

// Only the publisher can push, so only it is told to run ast push.
func missingBuildErr(account, name, buildID string, own bool) error {
	switch {
	case !own && buildID != "":
		return errPublishedBuildNotFound(buildID, account+"/"+name)
	case !own:
		return errBlueprintNoPublishedBuild(account + "/" + name)
	case buildID != "":
		return fmt.Errorf("build %q not found for blueprint %q (run `ast push %s` or pick an existing build with `ast blueprint builds %s`)", buildID, name, name, name)
	default:
		return fmt.Errorf("blueprint %q has no builds yet (run `ast push %s` first)", name, name)
	}
}

// agent deployment redeploy --blueprint looks only in the active account, so name --id.
func environmentOccupiedErr(at AccountToken, env, publisher, name string) error {
	if publisher != at.Account {
		return errPublishedEnvironmentOccupied(env)
	}
	return errEnvironmentOccupied(env, name)
}

// apiErrorCodeAndBody parses the embedded JSON body in an apiCall error
// (format "server returned status N: <body>") and returns its error_code
// field plus the raw body. Empty error_code means the server response is too
// old to carry a typed code so callers should fall back to message inspection.
func apiErrorCodeAndBody(err error) (code, body string) {
	if err == nil {
		return "", ""
	}
	// A typed error carries the body already parsed, so the text split below is
	// only for an error that did not come from the API helpers.
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return errorCodeFromBody(apiErr.Body), apiErr.Body
	}
	msg := err.Error()
	idx := strings.Index(msg, ": ")
	if idx == -1 {
		body = msg
	} else {
		body = msg[idx+2:]
	}
	return errorCodeFromBody(body), body
}

// errorCodeFromBody reads the typed error_code the deployment-template endpoint
// tags its 404s with. An empty result means the server is too old to send one.
func errorCodeFromBody(body string) string {
	var parsed struct {
		ErrorCode string `json:"error_code"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return ""
	}
	return parsed.ErrorCode
}

// patchTemplateTarget sets fields of target in the deployment template JSON.
// The server leaves them out of the template signature.
func patchTemplateTarget(template json.RawMessage, fields map[string]string) (json.RawMessage, error) {
	var tmpl map[string]any
	if err := json.Unmarshal(template, &tmpl); err != nil {
		return nil, err
	}
	target, _ := tmpl["target"].(map[string]any)
	if target == nil {
		target = make(map[string]any)
	}
	for k, v := range fields {
		target[k] = v
	}
	tmpl["target"] = target
	return json.Marshal(tmpl)
}
