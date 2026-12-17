package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/huh"
	"gopkg.in/yaml.v3"

	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/buildinfo"
	gitmetadata "github.com/astropods/astro-cli/internal/git"
	"github.com/astropods/astro-cli/internal/theme"
	"github.com/astropods/astro-cli/internal/tui"
	spec "github.com/astropods/astro-spec"
)

// pushServerURLOverride is set in tests to redirect API calls to a test server.
var pushServerURLOverride string

// progressOut overrides where the human-readable push progress goes. nil means
// os.Stdout, resolved per call so tests that swap os.Stdout still capture it.
// --json points this at stderr so stdout carries the result object alone.
var progressOut io.Writer

// progressW resolves the current progress destination.
func progressW() io.Writer {
	if progressOut != nil {
		return progressOut
	}
	return os.Stdout
}

// redirectProgress points push progress at w and returns a restore func.
func redirectProgress(w io.Writer) func() {
	prev := progressOut
	progressOut = w
	return func() { progressOut = prev }
}

// pushResult is the --json payload: everything a caller needs to deploy what
// was just pushed, chiefly the build ID that otherwise only appears in the
// success box.
type pushResult struct {
	Account    string `json:"account"`
	Name       string `json:"name"`
	BuildID    string `json:"build_id"`
	Visibility string `json:"visibility,omitempty"`
}

// writePushResult emits the push result as JSON.
func writePushResult(w io.Writer, account, name, buildID, visibility string) error {
	return writeJSON(w, pushResult{
		Account:    account,
		Name:       name,
		BuildID:    buildID,
		Visibility: visibility,
	})
}

func pushBaseURL() string {
	if pushServerURLOverride != "" {
		return strings.TrimSuffix(pushServerURLOverride, "/")
	}
	return strings.TrimSuffix(buildinfo.DefaultServerURL, "/")
}

func pushRegistryURL() string {
	if pushServerURLOverride != "" {
		return auth.RegistryURLFromServerURL(pushServerURLOverride)
	}
	if buildinfo.DefaultRegistryURL != "" {
		return strings.TrimSuffix(buildinfo.DefaultRegistryURL, "/")
	}
	return auth.RegistryURLFromServerURL(buildinfo.DefaultServerURL)
}

func checkBlueprintPushPermission(ctx context.Context, serverURL string, at AccountToken, agentName string, verbose bool) error {
	reqURL := apiPath(serverURL, at.Account, "agents", agentName, "register") + "?dryrun=true"
	headers := http.Header{"X-Cli-Version": []string{buildinfo.Version}}
	status, err := apiCallWithHeaders(ctx, http.MethodPost, reqURL, nil, at.Token, headers, verbose, nil)
	if status == http.StatusNoContent && err == nil {
		return nil
	}
	if err != nil {
		var response *apiError
		if errors.As(err, &response) && response.StatusCode == http.StatusUpgradeRequired {
			return errCLIUpgradeRequired(response.Message)
		}
		if errors.As(err, &response) && response.isStructured() {
			return response
		}
		return errBlueprintPushPermissionCheck(at.Account, agentName, err)
	}
	return errBlueprintPushPermissionVerdict(at.Account, agentName, status)
}

// checkRegistrationPayload sends the register body as a dry run. The server
// answers a dry run before reading the body, so this checks nothing the
// permission check didn't. What it adds is the trip through the firewall: the
// commit message and AGENT.md are free text its firewall can take for an
// attack, and finding that out before the build saves building and pushing
// images a register call would then refuse.
//
// With --verbose it logs the URL and status but not the body: the body is the
// whole spec and AGENT.md, which the register call doesn't log either.
func checkRegistrationPayload(ctx context.Context, serverURL, account, token, agentName string, payload map[string]any, verbose bool) error {
	reqURL := apiPath(serverURL, account, "agents", agentName, "register") + "?dryrun=true"
	headers := http.Header{"X-Cli-Version": []string{buildinfo.Version}}
	if verbose {
		fmt.Fprintf(os.Stderr, "%s%s %s%s\n", colorDim, http.MethodPost, reqURL, colorReset) //nolint:errcheck,gosec
	}
	status, err := apiCallWithHeaders(ctx, http.MethodPost, reqURL, payload, token, headers, false, nil)
	if verbose {
		fmt.Fprintf(os.Stderr, "%s→ %d%s\n", colorDim, status, colorReset) //nolint:errcheck,gosec
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.isFirewallBlock() {
		return errRegistrationBlockedByFirewall(apiErr.FirewallID)
	}
	if err != nil {
		return err
	}
	// Anything but 204 means the server didn't answer this as a dry run: a 201
	// would be a registered build whose images don't exist yet.
	if status != http.StatusNoContent {
		return errRegistrationCheckVerdict(account, agentName, status)
	}
	return nil
}

// blueprintExistenceInfo is the subset of the GET /agents/:account/:name
// response blueprintExists needs to tell a free name from an existing one,
// and an existing one from an archived one.
type blueprintExistenceInfo struct {
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
}

// blueprintExists reports whether name exists at at.Account and, if so,
// whether it's archived, via a plain read — never the create-only
// endpoint, which un-archives and wipes an archived blueprint's versions
// as a side effect of probing it.
func blueprintExists(ctx context.Context, serverURL string, at AccountToken, name string, verbose bool) (exists, archived bool, err error) {
	u := apiPath(serverURL, at.Account, "agents", name)
	var info blueprintExistenceInfo
	status, err := apiCall(ctx, http.MethodGet, u, nil, at.Token, verbose, &info)
	switch status {
	case http.StatusOK:
		if err != nil {
			return false, false, err
		}
		return true, info.ArchivedAt != nil, nil
	case http.StatusNotFound:
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return false, false, errBlueprintExistenceCheckUnexpectedStatus(name, at.Account, status)
}

// errBlueprintAlreadyExists signals a 409 from createBlueprintShell; any
// other error is a real failure.
var errBlueprintAlreadyExists = errors.New("blueprint already exists")

// createBlueprintShell atomically reserves name at at.Account via the
// create-only endpoint. Call only when blueprintExists reported name
// free — its quota check has no exemption for a name that turns out to
// exist.
func createBlueprintShell(ctx context.Context, serverURL string, at AccountToken, name string, verbose bool) error {
	u := apiPath(serverURL, at.Account, "agents")
	status, err := apiCall(ctx, http.MethodPost, u, map[string]string{"name": name}, at.Token, verbose, nil)
	if status == http.StatusCreated {
		return nil
	}
	if status == http.StatusConflict {
		return errBlueprintAlreadyExists
	}
	if err != nil {
		var response *apiError
		if errors.As(err, &response) && response.isStructured() {
			return response
		}
		return errBlueprintCreateFailed(name, at.Account, err)
	}
	return errBlueprintCreateFailed(name, at.Account, fmt.Errorf("unexpected status %d", status))
}

// resolvePushName decides whether this push can go ahead as name, at
// at.Account.
//
// If name doesn't exist yet, this reserves it with createBlueprintShell and
// returns. If it does exist, this returns name unchanged for at.Account's
// own personalAccount, with --yes, or with a push link (see readPushLink)
// recorded by an earlier successful push of this exact specPath to this
// exact account and name. Any other existing name returns an error naming
// the account and blueprint.
//
// The existence check always runs, link or not, so a blueprint deleted
// server-side since the link was written still gets recreated.
//
// This does not write the link itself — the caller does that only once
// checkBlueprintPushPermission has actually authorized the push; see
// writePushLink's doc comment for why.
func resolvePushName(ctx context.Context, warnW io.Writer, serverURL string, at AccountToken, name, personalAccount, specPath string, yes, verbose bool) (string, error) {
	link := readPushLink(specPath)
	linked := link != nil && link.Account == at.Account && link.Name == name
	isPersonal := at.Account == personalAccount

	exists, archived, err := blueprintExists(ctx, serverURL, at, name, verbose)
	if err != nil {
		if !isPersonal && !yes && !linked {
			return "", errBlueprintExistenceCheckFailed(name, at.Account, err)
		}
		fmt.Fprintf(warnW, "%s⚠%s  %s\n", colorYellow, colorReset, msgBlueprintExistenceCheckInconclusive(name, at.Account, err)) //nolint:errcheck
		exists, archived = true, false
	}
	if !exists {
		if createErr := createBlueprintShell(ctx, serverURL, at, name, verbose); createErr == nil {
			return name, nil
		} else if !errors.Is(createErr, errBlueprintAlreadyExists) {
			return "", createErr
		}
		// Someone else won the race between the read above and this call.
	}
	if !isPersonal && !yes && !linked {
		return "", errBlueprintNameConflict(name, at.Account, archived)
	}
	if archived {
		fmt.Fprintf(warnW, "%s⚠%s  %s\n", colorYellow, colorReset, msgBlueprintWillUnarchive(name, at.Account)) //nolint:errcheck
	}
	return name, nil
}

// runPush assumes the spec in cfg.SpecPath is valid; callers must validate before invoking.
// w is the destination for human-readable output and errW its stderr counterpart
// (typically cmd.OutOrStdout() and cmd.ErrOrStderr()); tests can redirect by passing
// custom writers. Pipeline-internal prints go to progressOut.
//
// With cfg.JSON, every human line moves to errW and w receives only the
// result object, so `ast push --json | jq -r .build_id` is safe to pipe.
func runPush(ctx context.Context, w, errW io.Writer, at AccountToken, cfg PushPipelineConfig) error {
	serverURL := pushBaseURL()
	registryURL := pushRegistryURL()

	humanW := w
	if cfg.JSON {
		humanW = errW
		defer redirectProgress(errW)()
	}

	if cfg.Verbose {
		fmt.Fprintf(humanW, "%s→%s Server URL:   %s%s%s\n", colorCyan, colorReset, colorDim, serverURL, colorReset)   //nolint:errcheck,gosec
		fmt.Fprintf(humanW, "%s→%s Registry URL: %s%s%s\n", colorCyan, colorReset, colorDim, registryURL, colorReset) //nolint:errcheck,gosec
	}

	if registryURL == "" {
		return fmt.Errorf("registry URL required: run '%s login'", buildinfo.BinaryName)
	}
	if serverURL == "" {
		return fmt.Errorf("server URL required: run '%s login'", buildinfo.BinaryName)
	}
	if err := checkBlueprintPushPermission(ctx, serverURL, at, cfg.AgentName, cfg.Verbose); err != nil {
		return err
	}
	writePushLink(cfg.SpecPath, at.Account, cfg.AgentName)

	registryHost, err := getRegistryHost(registryURL)
	if err != nil {
		return fmt.Errorf("failed to parse registry URL: %w", err)
	}

	// Fill in fields resolved at push time
	cfg.RegistryHost = registryHost
	cfg.Account = at.Account

	pipeline := NewPushPipeline(ctx, cfg)

	fmt.Fprintf(humanW, "%s→%s Pushing %s%s%s to %s%s%s build %s\n\n", //nolint:errcheck,gosec
		colorCyan, colorReset, colorBold, cfg.AgentName, colorReset,
		colorCyan, at.Account, colorReset, pipeline.Tag())

	if err := pipeline.
		ParseSpec().
		CollectComponents().
		ResolveVisibility(). // prompt before any expensive work
		CollectGitMetadata().
		LoadReadme().
		CheckRegistration(). // before the build: a firewall block fails fast
		Build().
		Push().
		TransformSpec().
		StripSecrets().
		UploadReadmeAssets().
		Register().
		Err(); err != nil {
		// Surface the canonical dim "Canceled." line for both esc/ctrl+c and
		// explicit-"No" abort paths on the visibility prompt — exit 0 instead
		// of bubbling the raw sentinel out to cobra as a failure.
		if errors.Is(err, tui.ErrCanceled) {
			printCanceled(humanW)
			return nil
		}
		return err
	}

	if cfg.JSON {
		return writePushResult(w, cfg.Account, cfg.AgentName, pipeline.Tag(), string(pipeline.visibility))
	}

	pipeline.PrintSuccess()
	return nil
}

// Progress output helpers
func printStep(message string) {
	fmt.Fprintf(progressW(), "%s→%s %s", colorCyan, colorReset, message) //nolint:errcheck,gosec
}

func printStepDone(detail string) {
	if detail != "" {
		fmt.Fprintf(progressW(), " %s✓%s %s%s%s\n", colorGreen, colorReset, colorDim, detail, colorReset) //nolint:errcheck,gosec
	} else {
		fmt.Fprintf(progressW(), " %s✓%s\n", colorGreen, colorReset) //nolint:errcheck,gosec
	}
}

func printStepFail() {
	fmt.Fprintf(progressW(), " %s✗%s\n", colorRed, colorReset) //nolint:errcheck,gosec
}

func printPushStart(componentType, name string) {
	fmt.Fprintf(progressW(), "%s→%s %s%s%s [%s]\n", colorCyan, colorReset, colorBold, name, colorReset, componentType) //nolint:errcheck,gosec
}

func printPushComplete(success bool, _ int64) {
	if success {
		fmt.Fprintf(progressW(), "  %s✓%s done\n", colorGreen, colorReset) //nolint:errcheck,gosec
	} else {
		fmt.Fprintf(progressW(), "  %s✗%s failed\n", colorRed, colorReset) //nolint:errcheck,gosec
	}
}

// generateBuildID returns a random 8-character hex string (4 bytes).
func generateBuildID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("failed to generate build ID: %v", err))
	}
	return hex.EncodeToString(b)
}

// getRegistryHost extracts the host from the registry URL for use as registry address.
func getRegistryHost(registryURL string) (string, error) {
	u, err := url.Parse(registryURL)
	if err != nil {
		return "", err
	}
	return u.Host, nil
}

// registerAgent registers the agent spec with the astro-server.
// It reads the spec from disk, transforms build→image, strips secrets, and POSTs.
// Kept for backward compatibility with existing tests; new code should use the PushPipeline.
func registerAgent(serverURL, agentName, buildID, registry, specPath, pushTag, readme, visibility string, verbose bool, skipAuth bool, account string) error {
	specData, err := os.ReadFile(specPath) //nolint:gosec
	if err != nil {
		return fmt.Errorf("failed to read spec file: %w", err)
	}
	var specObj map[string]any
	if err := yaml.Unmarshal(specData, &specObj); err != nil {
		return fmt.Errorf("failed to parse spec YAML: %w", err)
	}
	spec.TransformSpecForRegistry(specObj, agentName, func(imageName string) string {
		return fmt.Sprintf("%s/%s:%s", registry, imageName, pushTag)
	})
	spec.StripSecretDefaults(specObj)
	transformedSpecData, err := yaml.Marshal(specObj)
	if err != nil {
		return fmt.Errorf("failed to marshal transformed spec: %w", err)
	}
	return registerAgentWithServer(context.Background(), serverURL, agentName, buildID, registry, string(transformedSpecData), readme, nil, visibility, verbose, skipAuth, account, gitmetadata.Metadata{})
}

// readmeAssetsResponse is the server's reply to a readme-assets upload: each
// repo-relative image path mapped to its CDN URL.
type readmeAssetsResponse struct {
	Assets map[string]string `json:"assets"`
}

const (
	// maxReadmeAssetSize mirrors the server's per-image cap (10 MB).
	maxReadmeAssetSize = 10 << 20
	// maxReadmeAssets mirrors the server's per-AGENT.md image cap.
	maxReadmeAssets = 20
)

// uploadReadmeAssets reads the given AGENT.md images from workingDir and uploads
// them to the server, returning the server's path→URL map. The repo-relative
// path travels as each part's form field name (multipart readers strip the
// filename to its basename). Images that cannot be read, are oversized, or
// resolve outside workingDir are skipped. Returns an empty map and makes no
// request when nothing is uploadable.
func uploadReadmeAssets(ctx context.Context, serverURL, account, agentName, workingDir string, images []spec.MarkdownImage, verbose bool) (map[string]string, error) {
	root, err := filepath.Abs(workingDir)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	count := 0
	for _, img := range images {
		if count >= maxReadmeAssets {
			break
		}
		full := filepath.Join(root, filepath.FromSlash(img.Path))
		// Defense in depth — the path is already cleaned, but ensure it stays
		// within the working directory before reading.
		if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
			continue
		}
		info, statErr := os.Stat(full)
		if statErr != nil || info.IsDir() {
			continue
		}
		if info.Size() > maxReadmeAssetSize {
			if verbose {
				log.Printf("   skipping oversized readme image: %s (%d bytes)", img.Path, info.Size())
			}
			continue
		}
		data, readErr := os.ReadFile(full) //nolint:gosec
		if readErr != nil {
			continue
		}
		part, partErr := mw.CreateFormFile(img.Path, filepath.Base(img.Path))
		if partErr != nil {
			return nil, partErr
		}
		if _, err := part.Write(data); err != nil {
			return nil, err
		}
		count++
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	if count == 0 {
		return map[string]string{}, nil
	}

	reqURL := fmt.Sprintf("%s/api/v1/agents/%s/%s/readme-assets",
		strings.TrimSuffix(serverURL, "/"),
		url.PathEscape(account),
		url.PathEscape(agentName),
	)

	token, err := getAccountToken(ctx, account)
	if err != nil {
		return nil, err
	}

	var resp readmeAssetsResponse
	if _, err := apiUpload(ctx, http.MethodPost, reqURL, mw.FormDataContentType(), &buf, token, verbose, &resp); err != nil {
		return nil, err
	}
	if resp.Assets == nil {
		resp.Assets = map[string]string{}
	}
	return resp.Assets, nil
}

func registerAgentWithServer(ctx context.Context, serverURL, agentName, buildID, registry, specContent, readme string, readmeAssets map[string]string, visibility string, verbose bool, skipAuth bool, account string, metadata gitmetadata.Metadata) error {
	err := postAgentRegistration(ctx, serverURL, agentName, buildID, registry, specContent, readme, readmeAssets, visibility, verbose, skipAuth, account, metadata)
	if err == nil {
		return nil
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.isStructured() {
		return apiErr
	}
	var cliErr *cliError
	if errors.As(err, &cliErr) {
		return err
	}
	return errRegistrationFailed(err)
}

// registrationPayload is the body of a register call. The dry run in
// checkRegistrationPayload sends the same body, so a firewall that would stop
// the real call stops the dry run first, before any image is built.
func registrationPayload(buildID, registry, specContent, readme string, readmeAssets map[string]string, visibility string, metadata gitmetadata.Metadata) map[string]any {
	payload := map[string]any{
		"build_id":     buildID,
		"registry":     registry,
		"spec_content": specContent,
		"readme":       readme,
	}
	if visibility != "" {
		payload["visibility"] = visibility
	}
	if len(readmeAssets) > 0 {
		payload["readme_assets"] = readmeAssets
	}
	if metadata.CommitSHA != "" {
		payload["commit_sha"] = metadata.CommitSHA
	}
	if metadata.CommitMessage != "" {
		payload["commit_message"] = metadata.CommitMessage
	}
	if metadata.WorkingTreeDirty {
		payload["working_tree_dirty"] = true
	} else if metadata.WorkingTreeStatusKnown {
		payload["working_tree_dirty"] = false
	}
	return payload
}

func postAgentRegistration(ctx context.Context, serverURL, agentName, buildID, registry, specContent, readme string, readmeAssets map[string]string, visibility string, verbose bool, skipAuth bool, account string, metadata gitmetadata.Metadata) error {
	if ctx == nil {
		ctx = context.Background()
	}
	accountName := ""
	registryParts := strings.Split(registry, "/")
	if len(registryParts) >= 2 {
		accountName = registryParts[len(registryParts)-1]
	}

	payload := registrationPayload(buildID, registry, specContent, readme, readmeAssets, visibility, metadata)
	jsonData, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal request: %w", err)
	}

	reqURL := fmt.Sprintf("%s/api/v1/agents/%s/%s/register",
		strings.TrimSuffix(serverURL, "/"),
		url.PathEscape(accountName),
		url.PathEscape(agentName),
	)
	if verbose {
		log.Printf("   Register URL: %s", reqURL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewBuffer(jsonData))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Cli-Version", buildinfo.Version)

	if !skipAuth {
		token, err := getAccountToken(ctx, account)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
	}
	if verbose {
		authHeader := req.Header.Get("Authorization")
		if authHeader != "" {
			token := strings.TrimPrefix(authHeader, "Bearer ")
			if len(token) > 20 {
				log.Printf("   Auth: Bearer %s...%s (len=%d)", token[:10], token[len(token)-5:], len(token)) //nolint:gosec
			} else {
				log.Printf("   Auth: Bearer <short token, len=%d>", len(token)) //nolint:gosec
			}
		} else {
			log.Printf("   Auth: WARNING - no Authorization header set!") //nolint:gosec
		}
	}

	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req) //nolint:gosec
	if err != nil {
		return fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		location := resp.Header.Get("Location")
		hint := ""
		if strings.HasPrefix(reqURL, "http://") && strings.HasPrefix(location, "https://") {
			hint = ". The server requires HTTPS, so update your server URL to use https://"
		}
		return fmt.Errorf("server returned redirect (%d) to %q%s", resp.StatusCode, location, hint)
	}

	if resp.StatusCode == http.StatusUpgradeRequired {
		body, _ := io.ReadAll(resp.Body)
		return errCLIUpgradeRequired(newAPIError(resp.StatusCode, body).Message)
	}

	var unauthorizedBody []byte
	if resp.StatusCode == http.StatusUnauthorized && !skipAuth {
		unauthorizedBody, _ = io.ReadAll(resp.Body)
		resp.Body.Close() //nolint:errcheck,gosec
		retryReq, retryErr := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewBuffer(jsonData))
		if retryErr == nil {
			retryReq.Header.Set("Content-Type", "application/json")
			retryReq.Header.Set("X-Cli-Version", buildinfo.Version)
			if token, refreshErr := forceAccountToken(ctx, account); refreshErr == nil {
				retryReq.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
				if retryResp, doErr := client.Do(retryReq); doErr == nil { //nolint:gosec
					resp = retryResp
					defer resp.Body.Close() //nolint:errcheck,gosec
				}
			}
		}
	}

	if resp.StatusCode != http.StatusCreated {
		body, readErr := io.ReadAll(resp.Body)
		if unauthorizedBody != nil && (readErr != nil || len(body) == 0) {
			body, readErr = unauthorizedBody, nil
		}
		if readErr != nil {
			return fmt.Errorf("server returned status %d (failed to read response body: %w)", resp.StatusCode, readErr)
		}
		if verbose {
			log.Printf("Registration failed with status %d. Response body: %s", resp.StatusCode, string(body)) //nolint:gosec
		}

		apiErr := newAPIError(resp.StatusCode, body)
		if apiErr.isFirewallBlock() {
			return errRegistrationBlockedByFirewall(apiErr.FirewallID)
		}
		if apiErr.FirewallID != "" {
			// Another status from the firewall, such as a 502 when the server
			// is down: its Error() names the status and keeps the firewall ID,
			// which summary() leaves out.
			return apiErr
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return errRegistrationUnauthorized(apiErr.summary())
		}
		if apiErr.isStructured() {
			return apiErr
		}
		return errServerStatus(resp.StatusCode, apiErr.summary())
	}

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err == nil {
		if verbose {
			log.Printf("   Server response: %v", result) //nolint:gosec
		}
		if hints, ok := result["hints"].([]interface{}); ok {
			for _, h := range hints {
				if s, ok := h.(string); ok {
					fmt.Fprintf(os.Stderr, "%s⚠%s  %s\n", colorYellow, colorReset, s)
				}
			}
		}
	}

	return nil
}

// ANSI color codes
const (
	colorReset  = "\033[0m"
	colorBold   = "\033[1m"
	colorDim    = "\033[2m"
	colorRed    = "\033[31m"
	colorGreen  = "\033[32m"
	colorYellow = "\033[33m"
	colorBlue   = "\033[34m"
)

// colorCyan uses the primary accent color from the theme (teal in prod, pink in preview).
var colorCyan = theme.PrimaryANSI

// warnDeprecatedMetaFields reads a spec file and prints deprecation warnings
// for meta.description and meta.tags that have moved to AGENT.md frontmatter.
// It also warns if AGENT.md is missing, or contains fields that were dropped
// or truncated by the lenient parser.
func warnDeprecatedMetaFields(specPath, workingDir string) {
	data, err := os.ReadFile(specPath) //nolint:gosec
	if err != nil {
		return
	}
	for _, msg := range spec.DeprecatedMetaFields(data) {
		fmt.Fprintf(os.Stderr, "%s⚠%s  %s\n", colorYellow, colorReset, msg)
	}

	agentMdPath := findAgentReadme(workingDir)
	if agentMdPath == "" {
		fmt.Fprintf(os.Stderr, "%s⚠%s  No AGENT.md found — create one next to your astropods.yml to make your agent more discoverable\n", colorYellow, colorReset)
		return
	}

	card, err := spec.ParseAgentCardFile(agentMdPath)
	if err != nil {
		return
	}
	for _, msg := range card.Warnings {
		fmt.Fprintf(os.Stderr, "%s⚠%s  AGENT.md: %s\n", colorYellow, colorReset, msg)
	}
}

// agentServerInfo holds metadata about an agent fetched from the server.
type agentServerInfo struct {
	Exists     bool
	Visibility string
}

// getAgentFromServer checks if an agent exists on the server and returns its metadata.
func getAgentFromServer(ctx context.Context, serverURL, accountName, agentName string, skipAuth bool) agentServerInfo {
	if ctx == nil {
		ctx = context.Background()
	}
	reqURL := fmt.Sprintf("%s/api/v1/agents/%s/%s",
		strings.TrimSuffix(serverURL, "/"),
		url.PathEscape(accountName),
		url.PathEscape(agentName),
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s⚠%s  Could not check agent status: %v\n", colorYellow, colorReset, err)
		return agentServerInfo{}
	}

	if !skipAuth {
		token, err := getAccountToken(ctx, accountName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s⚠%s  Could not check agent status: auth error\n", colorYellow, colorReset)
			return agentServerInfo{}
		}
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
	}

	resp, err := http.DefaultClient.Do(req) //nolint:gosec
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s⚠%s  Could not check agent status: %v\n", colorYellow, colorReset, err)
		return agentServerInfo{}
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		return agentServerInfo{}
	}

	var body struct {
		Visibility string `json:"visibility"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return agentServerInfo{Exists: true}
	}
	return agentServerInfo{Exists: true, Visibility: body.Visibility}
}

// confirmVisibilityChange asks the user to confirm the target visibility.
// current may be empty when the agent does not yet exist on the server.
// Returns (false, tui.ErrCanceled) when the user presses esc / ctrl+c, so
// callers can distinguish cancellation from an explicit "No".
func confirmVisibilityChange(current, desired string) (bool, error) {
	title, description := visibilityChangePrompt(current, desired)

	var confirmed bool
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewConfirm().
				Title(title).
				Description(description).
				Value(&confirmed),
		),
	)

	if err := runForm(form); err != nil {
		return false, err
	}

	return confirmed, nil
}

func visibilityChangePrompt(current, desired string) (string, string) {
	var title, description string
	if desired == string(VisibilityPublic) {
		title = "Make blueprint public?"
		description = "This will make the blueprint available to everyone."
		if current == string(VisibilityPrivate) {
			description = "This will change the blueprint from private to public, making it available to everyone."
		}
	} else {
		title = "Make blueprint private?"
		description = msgMakeBlueprintPrivateDescription(current)
	}
	return title, description
}
