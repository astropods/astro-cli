package cmd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fatih/color"
	"github.com/spf13/cobra"

	deployspec "github.com/astropods/astro-spec/deploy"
)

// deployFileExcludedFlags set what the deploy file owns, so -f refuses them.
var deployFileExcludedFlags = []string{"adapter", "var", "var-from-file", "vars-file", "from-local", "schedule", "cluster", "name", "image", "secret", "secrets-file"}

func runDeployFile(cmd *cobra.Command, args []string, path string) error {
	if len(args) > 0 {
		return errDeployFileTakesNoName(args[0])
	}
	var excluded []string
	for _, name := range deployFileExcludedFlags {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
			excluded = append(excluded, "--"+name)
		}
	}
	if len(excluded) > 0 {
		return errDeployFileFlags(excluded)
	}

	data, err := os.ReadFile(path) //nolint:gosec
	if err != nil {
		return errReadDeployFile(path, err)
	}
	doc, err := deployspec.Parse(string(data))
	if err != nil {
		return errInvalidDeployFile(path, err)
	}

	dir := filepath.Dir(path)
	specPath, err := resolveSpecPath("", dir)
	if err != nil {
		return errDeployFileNoSpec(dir)
	}
	name, err := specFileBlueprintName(specPath)
	if err != nil {
		return err
	}

	selected, _ := cmd.Flags().GetStringArray("env")
	if len(selected) == 0 {
		selected = doc.Names()
	}
	for _, env := range selected {
		if _, ok := doc.Environments[env]; !ok {
			return errDeployFileUnknownEnv(env, path, doc.Names())
		}
	}

	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	existing, err := listBlueprintEnvironments(cmd.Context(), at, at.Account, name, verbose)
	if err != nil {
		return err
	}

	build, _ := cmd.Flags().GetString("build")
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	w := cmd.OutOrStdout()
	readFile := func(rel string) ([]byte, error) { return readDeployFileVariable(dir, rel) }
	var failed []string
	for _, env := range selected {
		if err := deployFileEnvironment(cmd, at, verbose, name, env, doc.Environments[env], readFile, existing, build, dryRun); err != nil {
			color.New(color.FgRed).Fprintf(w, "  ✗ %s\n", msgDeployFileEnvironmentFailed(env, err)) //nolint:errcheck,gosec
			failed = append(failed, env)
		}
	}
	if len(failed) > 0 {
		return errDeployFileFailed(failed, len(selected))
	}
	if dryRun {
		fmt.Fprintln(w, msgDeployFileNothingDeployed(len(selected))) //nolint:errcheck,gosec
	}
	return nil
}

func deployFileEnvironment(cmd *cobra.Command, at AccountToken, verbose bool, blueprint, envName string, entry deployspec.Environment, readFile func(string) ([]byte, error), existing []blueprintEnvironment, build string, dryRun bool) error {
	var environment *blueprintEnvironment
	if i := slices.IndexFunc(existing, func(e blueprintEnvironment) bool { return e.Name == envName }); i >= 0 {
		environment = &existing[i]
	}

	entry, err := readDeployFileVariables(cmd, at, verbose, blueprint, entry, environment, build, readFile)
	if err != nil {
		return err
	}

	req := deployFileTemplateRequest(entry)
	req.Build = build
	req.TargetAccount = at.Account

	displayName := generatedDisplayName(blueprint, envName)
	var target *blueprintEnvironment
	var created *blueprintEnvironment
	var stored *deployTemplateResponse
	var latestBuild string
	switch {
	case environment != nil && environment.DeploymentID != "":
		dep, err := getAgentDeploymentFull(cmd.Context(), environment.DeploymentID, at, verbose)
		if err != nil {
			return err
		}
		req.DeploymentID = dep.ID
		displayName = dep.DisplayName
		if stored, err = storedDeployTemplate(cmd, at, verbose, blueprint, dep.ID); err != nil {
			return err
		}
		if build == "" {
			if latest, err := storedDeployTemplate(cmd, at, verbose, blueprint, ""); err == nil {
				latestBuild = templateBuild(*latest)
			}
		}
	case environment != nil:
		target = environment
	case !dryRun:
		var err error
		created, err = createBlueprintEnvironment(cmd.Context(), at, blueprint, envName, verbose)
		if err != nil {
			return err
		}
		target = created
	default:
		target = &blueprintEnvironment{Name: envName}
	}

	err = runDeployWithRequest(cmd, at, verbose, at.Account, blueprint, displayName, target, req, dryRun, func(tmpl deployTemplateResponse) error {
		fmt.Fprint(cmd.OutOrStdout(), msgDeployFilePlan(buildDeployPlan(entry, stored, tmpl, build != "", latestBuild))) //nolint:errcheck,gosec
		for varName, v := range entry.Variables {
			if v.Value == "" || !tmpl.Variables[varName].Secret {
				continue
			}
			if v.File != "" {
				return errDeployFileSecretFile(varName)
			}
			return errDeployFileSecretLiteral(varName)
		}
		return nil
	})
	if err != nil && created != nil {
		if _, delErr := apiCallForAccount(cmd.Context(), http.MethodDelete, environmentPath(at, created.ID), nil, at.Account, verbose, nil); delErr != nil {
			return errors.Join(err, delErr)
		}
	}
	return err
}

// readDeployFileVariables reads entry's { file } variables once the template has
// said which variables are secret, so a secret's file is never read or sent.
func readDeployFileVariables(cmd *cobra.Command, at AccountToken, verbose bool, blueprint string, entry deployspec.Environment, environment *blueprintEnvironment, build string, readFile func(string) ([]byte, error)) (deployspec.Environment, error) {
	if !slices.ContainsFunc(slices.Collect(maps.Values(entry.Variables)), func(v deployspec.Variable) bool { return v.File != "" }) {
		return entry, nil
	}
	req := deployFileTemplateRequest(entry)
	req.Build = build
	req.TargetAccount = at.Account
	if environment != nil {
		req.DeploymentID = environment.DeploymentID
	}
	tmpl, err := postDeployTemplate(cmd, at, verbose, at.Account, blueprint, req)
	if err != nil {
		return entry, err
	}
	for _, name := range slices.Sorted(maps.Keys(entry.Variables)) {
		if entry.Variables[name].File != "" && tmpl.Variables[name].Secret {
			return entry, errDeployFileSecretFile(name)
		}
	}
	return entry.ResolveFiles(readFile)
}

// readDeployFileVariable opens rel through an os.Root, which refuses a link
// that leads out of the deploy file's folder.
func readDeployFileVariable(dir, rel string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck
	f, err := root.Open(filepath.FromSlash(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, deployspec.ErrFileNotFound
	}
	if pathErr := (*fs.PathError)(nil); errors.As(err, &pathErr) {
		return nil, pathErr.Err
	}
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck
	if info, err := f.Stat(); err == nil && info.IsDir() {
		return nil, errDeployFileVariableIsDir()
	}
	return io.ReadAll(io.LimitReader(f, deployspec.MaxVariableFileBytes+1))
}

// deploymentDisplayNameMaxLength matches astro-server's display name limit.
const deploymentDisplayNameMaxLength = 42

// generatedDisplayName is <blueprint>-<environment>, cut to the display name limit.
func generatedDisplayName(blueprint, environment string) string {
	name := []rune(blueprint + "-" + environment)
	if len(name) > deploymentDisplayNameMaxLength {
		name = name[:deploymentDisplayNameMaxLength]
	}
	return strings.TrimRight(string(name), "- ")
}

func deployFileTemplateRequest(entry deployspec.Environment) deployTemplateRequest {
	tr := entry.TemplateRequest()
	req := deployTemplateRequest{
		ClusterID:    tr.ClusterID,
		Schedules:    tr.Schedules,
		Ingestion:    tr.Ingestion,
		Models:       tr.Models,
		Bindings:     tr.Bindings,
		Provisioning: tr.Provisioning,
	}
	if len(tr.Variables) > 0 {
		req.Variables = make(map[string]deployVarInput, len(tr.Variables))
		for name, v := range tr.Variables {
			req.Variables[name] = deployVarInput(v)
		}
	}
	if tr.Interfaces != nil {
		req.Interfaces = &deployTemplateInterfaces{Adapters: tr.Interfaces.Adapters, Auth: tr.Interfaces.Auth}
	}
	return req
}
