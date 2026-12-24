// Package-level user-facing messages live here so that:
//   - callers never inline error strings (no invisible drift between command output and docs),
//   - tests can do exact-string assertions against the same function instead of
//     fragile substring checks, and
//   - copy changes happen in one place.
//
// Convention: functions that return an error are named errXxx; functions that
// return a plain string are named msgXxx.
package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/claudesettings"
	composeBuilder "github.com/astropods/astro-cli/internal/compose"
	"github.com/astropods/astro-cli/internal/envvar"
)

var errDirtyWorkingTree = errors.New(msgDirtyPushBlocked())

func msgDirtyPushBlockedHeadline() string {
	return "Push blocked: files used by this blueprint have uncommitted changes."
}

func msgDirtyPushBlockedRemediation() string {
	return "Commit them, or rerun this command with --allow-dirty to push anyway."
}

func msgDirtyPushBlocked() string {
	return msgDirtyPushBlockedHeadline() + " " + msgDirtyPushBlockedRemediation()
}

func msgDirtyPushWarning() string {
	return "Pushing with uncommitted blueprint changes; this build may not be reproducible."
}

func msgSpecWarning(warning string) string {
	return fmt.Sprintf("  %s⚠%s %s", colorYellow, colorReset, warning)
}

func msgIncompleteGitProvenanceWarning() string {
	return "Git provenance could not be fully verified; some files used by this blueprint may not be represented by the recorded commit."
}

func errAIGatewayRequiresLogin(err error) error {
	return fmt.Errorf("AI Gateway requires login: %w", err)
}

func errAIGatewayNotEnabled() error {
	return fmt.Errorf(
		"AI Gateway is not enabled in this environment; agents with agent.astro_ai_gateway: true can't run locally here",
	)
}

func msgAIGatewayKeyMinted(expiresAt string) string {
	return fmt.Sprintf("AI Gateway development key minted (expires %s)", expiresAt)
}

func errSandboxRequiresLogin(err error) error {
	return fmt.Errorf("a sandbox requires login: %w", err)
}

func errSandboxNeedsAgentName() error {
	return fmt.Errorf("a sandbox needs the agent's name, and the spec did not supply one")
}

func errSandboxNotEnabled(account string) error {
	return fmt.Errorf(
		"sandboxes are not enabled for %s, or no cluster there runs them",
		account,
	)
}

func errSandboxSessionFailed(err error) error {
	return fmt.Errorf("could not open a sandbox session: %w", err)
}

func msgSandboxSessionOpened(expiresAt string) string {
	return fmt.Sprintf("Sandbox session opened (expires %s)", expiresAt)
}

func msgConnectionsDevSessionOpened(expiresAt string) string {
	return fmt.Sprintf("Dev session opened for connections (expires %s)", expiresAt)
}

func msgConnectionsDevSessionFailed(err error) string {
	return fmt.Sprintf("Connections won't work in this session, because a dev session could not be opened: %v", err)
}

func msgSandboxSessionCloseFailed(err error) string {
	return fmt.Sprintf("Could not close the sandbox session: %v", err)
}

func errEnvFileNotFound(path string) error {
	return fmt.Errorf("env file %s not found; pass --env-file with the path to an existing file", path)
}

func errEnvFileUnreadable(path string, err error) error {
	return fmt.Errorf("could not read env file %s: %w", path, err)
}

func msgDevEnvFileLoaded(count int, path string) string {
	return fmt.Sprintf("%s→%s Environment: %d variable(s) from %s\n", colorCyan, colorReset, count, path)
}

func msgDevEnvStoreLoaded(count int) string {
	return fmt.Sprintf("%s→%s Config: %d variable(s) from project store\n", colorCyan, colorReset, count)
}

func errNoSpecFile() error {
	return fmt.Errorf(
		"astropods.yml not found in current directory, run '%s project create' to create a new agent harness or pass -f to specify a path to a valid spec",
		buildinfo.BinaryName,
	)
}

func errNoEvaluationFile() error {
	return fmt.Errorf("%s not found beside astropods.yml", strings.Join(evaluationFilenameAliases, " or "))
}

func errEvalPushNeedsName() error {
	return fmt.Errorf("with --evaluation-file there is no astropods.yml to name the agent: pass the agent name, for example `%s eval push <name> --evaluation-file EVALUATION.yaml`", buildinfo.BinaryName)
}

func errAgentTargetRequired() error {
	return fmt.Errorf(
		"required: --name <display-or-blueprint-name> or --id <deployment-id> (from %s agent list; IDs only with --id)",
		buildinfo.BinaryName,
	)
}

func errAgentUnexpectedArgument(arg string) error {
	return fmt.Errorf("unexpected argument %q — use --name or --id", arg)
}

func errAgentDeploymentNotFoundForID(id string) error {
	return fmt.Errorf("no deployment found for ID %q", id)
}

func errAgentDeploymentNotFound(target string) error {
	return fmt.Errorf("no deployment found for %q", target)
}

func errChatPromptRequired(commandPath string) error {
	return fmt.Errorf("required: a prompt, for example %s \"What changed today?\"", commandPath)
}

func errChatOnePrompt(count int) error {
	return fmt.Errorf("got %d arguments, expected one prompt: quote it so the shell passes it as one argument", count)
}

func errChatNoLocalSpec() error {
	return fmt.Errorf("no astropods.yml here, so there is no local agent to chat with: run this in the directory that holds your agent's astropods.yml while %s project start runs it, or name a deployed agent with --name, --id or --env", buildinfo.BinaryName)
}

func errChatBlueprintNeedsEnv() error {
	return errors.New("--blueprint picks an agent only with --env: add --env, or name a deployed agent with --name or --id")
}

func errChatNoLocalWorker(agent string) error {
	return fmt.Errorf("no local chat is running for %q: start it with %s project start, or name a deployed agent with --name, --id or --env", agent, buildinfo.BinaryName)
}

func errChatNoConversation(target string) error {
	return fmt.Errorf("%q did not return a conversation ID, so the message was not sent", target)
}

func errChatNotRunning(target string) error {
	return fmt.Errorf("%q is not running, so it cannot answer: see its status with %s agent get --name %q", target, buildinfo.BinaryName, target)
}

func errChatRefused(target string) error {
	return fmt.Errorf("you do not have access to chat with %q: its web chat access does not include you", target)
}

func errChatConnecting(target string) error {
	return fmt.Errorf("%q is still connecting: try again in a moment", target)
}

func errChatUnreachable(target string) error {
	return fmt.Errorf("the chat of %q is unreachable: its messaging service did not answer, so try again in a moment", target)
}

func errChatConversationFull() error {
	return errors.New("this conversation is full: leave out --conversation to start a new one")
}

func errChatConversationNotFound(id string) error {
	return fmt.Errorf("no conversation %q of yours found on this agent: leave out --conversation to start a new one", id)
}

func errChatTurnFailed(message string) error {
	if message == "" {
		return errors.New("the agent reported an error")
	}
	return fmt.Errorf("the agent reported an error: %s", message)
}

func errChatTurnNoReply() error {
	return errors.New("the agent ended the turn with no reply, which usually means it failed: see the conversation in web chat, named on stderr")
}

func errChatNeedsWebChat() error {
	return errors.New("the agent asked for input that only web chat can show: answer it there, in the conversation named on stderr")
}

func errChatSilent(window time.Duration) error {
	return fmt.Errorf("the connection to the agent went silent for %s before its reply finished: try again", window)
}

func errChatStalled(window time.Duration) error {
	return fmt.Errorf("the agent sent no reply text for %s, so the command stopped waiting: see the conversation in web chat, named on stderr", window)
}

func errChatEventTooLarge() error {
	return errors.New("the agent's stream sent an event over 1 MiB, which this command cannot read: see the reply in web chat, in the conversation named on stderr")
}

// msgChatConversation names the conversation a chat used, for a follow-up.
func msgChatConversation(id string) string {
	return fmt.Sprintf("Conversation %s. Send a follow-up with --conversation %s", id, id)
}

func errAgentUnknownRestartComponent(component string) error {
	return fmt.Errorf("unknown component %q — must be: agent", component)
}

func errAgentNoComponent(component, label string) error {
	return fmt.Errorf("no %q component found for %s — use 'agent get --name %s' to see available components", component, label, label)
}

func errAgentNoRunningPod(component, label string) error {
	return fmt.Errorf("the %q component of %s has no running pod to restart — use 'agent get --name %s' to check its status", component, label, label)
}

func errDeployNameConflict(displayName string) error {
	return fmt.Errorf(
		"deployment name %q is already in use — choose a different name:\n  %s deploy <blueprint> --name <new-name>",
		displayName, buildinfo.BinaryName,
	)
}

func msgSelectRegionDescription() string {
	return "Where this agent runs. To move it later, redeploy with --cluster."
}

func errClusterNotAvailable(requested string, available []string) error {
	if len(available) == 0 {
		return fmt.Errorf("cluster %q is not available to this account", requested)
	}
	return fmt.Errorf(
		"cluster %q is not available to this account (available: %s)",
		requested, strings.Join(available, ", "),
	)
}

func msgDeployURLNotReady(url, reason string) string {
	if reason != "" {
		return fmt.Sprintf("deployed — Launch URL not ready yet (%s): %s", url, reason)
	}
	return fmt.Sprintf("deployed — Launch URL not ready yet: %s", url)
}

func msgLaunchURLLine(url string) string {
	return fmt.Sprintf("Launch URL:  %s", url)
}

func msgLaunchURLPending(message string) string {
	if message != "" {
		return fmt.Sprintf("URL status:  not ready — %s", message)
	}
	return "URL status:  not ready"
}

func msgLaunchURLReady() string {
	return "URL status:  ready"
}

func errPromptNonInteractive() error {
	return fmt.Errorf("this command needs an answer to a prompt, but --%s turns prompts off; pass the value as a flag instead (see '%s <command> --help')", nonInteractiveFlag, buildinfo.BinaryName)
}

func errMachineAuthFailed(err error) error {
	if unreachable := asUnreachable(err); unreachable != nil {
		return errServerUnreachable(unreachable)
	}
	return newCLIError(
		"Signing in as an app failed",
		"Check both values, or add a new client secret to the app in Settings > OAuth apps.",
		err,
	)
}

func errMachineAccountLookup(err error) error {
	return newCLIError(
		"The app's account couldn't be found",
		"Check that the app still exists in Settings > OAuth apps.",
		err,
	)
}

func errMachineAccountMismatch(requested, bound string) error {
	return newCLIError(
		fmt.Sprintf("%s is %q, but the app in %s belongs to %q", envvar.Account, requested, envvar.ClientID, bound),
		fmt.Sprintf("Set %s to %q, or remove it.", envvar.Account, bound),
		nil,
	)
}

func msgMachineCommandUnsupported() string {
	return fmt.Sprintf("This command acts for a person, so an app can't run it. Unset %s and run it as yourself after '%s login'.", envvar.ClientID, buildinfo.BinaryName)
}

func errNeedsPerson(command string) error {
	return newCLIError(
		fmt.Sprintf("'%s %s' needs a person", buildinfo.BinaryName, command),
		fmt.Sprintf("Remove the command from the job, or unset %s to run it as yourself.", envvar.ClientID),
		nil,
	)
}

func errAccountNotLoggedIn() error {
	return newCLIError(
		"You're not signed in",
		fmt.Sprintf("Run '%s login' to sign in.", buildinfo.BinaryName),
		nil,
	)
}

func errAuthSessionEnded(cause error) error {
	return newCLIError(
		"Your session has ended",
		msgFixSignIn(),
		cause,
	)
}

func errAuthNoRefreshToken(cause error) error {
	return newCLIError(
		"Your session can't be renewed",
		msgFixSignIn(),
		cause,
	)
}

func errAuthFailed(cause error) error {
	if unreachable := asUnreachable(cause); unreachable != nil {
		return errServerUnreachable(unreachable)
	}
	return newCLIError(
		"Signing in failed",
		msgFixSignIn(),
		cause,
	)
}

func msgFixSignIn() string {
	return fmt.Sprintf("Run '%s login' to sign in again.", buildinfo.BinaryName)
}

func msgFixAddAppScope(action string) string {
	return fmt.Sprintf("Add the %s scope to the app in Settings > OAuth apps, then run the command again.", action)
}

func msgFixAskForPermission() string {
	return "Ask an account administrator for access."
}

func msgFixRetryLater() string {
	return "Wait a minute and run the command again. If it keeps failing, contact support."
}

func msgRequestFailedHeadline(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "Astropods didn't accept your sign-in"
	case status == http.StatusForbidden:
		return "You don't have permission to do this"
	case status == http.StatusNotFound:
		return "Astropods couldn't find what you asked for"
	case status == http.StatusConflict:
		return "The request conflicts with what's already there"
	case status == http.StatusTooManyRequests:
		return "Astropods is limiting requests"
	case status >= http.StatusInternalServerError:
		return "Astropods couldn't complete the request"
	case status >= http.StatusBadRequest:
		return "Astropods rejected the request"
	default:
		return "The request failed"
	}
}

func errServerUnreachable(cause *url.Error) *cliError {
	host := cause.URL
	if u, err := url.Parse(cause.URL); err == nil && u.Host != "" {
		host = u.Host
	}
	return newCLIError(
		fmt.Sprintf("Can't reach Astropods at %s", host),
		"Check your network connection and run the command again.",
		cause,
	)
}

func msgAppLacksScopeHeadline() string {
	return "This app isn't allowed to do this"
}

func msgAppCommandUnsupportedHeadline() string {
	return "This command can't run as an app"
}

func msgBillingSuspendedHeadline() string {
	return "This account is suspended for billing"
}

func errAccountMismatch(specAccount, currentAccount string) error {
	return fmt.Errorf(
		"spec account %q does not match current account %q\n\n"+
			"To push as %s, switch first:\n  %s account switch %s\n\n"+
			"To push under the current account (%s), use --allow-account-override",
		specAccount, currentAccount, specAccount, buildinfo.BinaryName, specAccount, currentAccount,
	)
}

func errBlueprintPushPermissionCheck(account, name string, cause error) error {
	return fmt.Errorf("could not check permission to push blueprint %q to account %q: %w", name, account, cause)
}

func errCLIUpgradeRequired(serverMsg string) error {
	if serverMsg != "" {
		return fmt.Errorf("%s\nRun '%s upgrade' to update", serverMsg, buildinfo.BinaryName)
	}
	return fmt.Errorf("CLI version %s is too old. Run '%s upgrade' to update", buildinfo.Version, buildinfo.BinaryName)
}

func errBlueprintPushPermissionVerdict(account, name string, status int) error {
	return fmt.Errorf(
		"could not check permission to push blueprint %q to account %q: server returned unexpected status %d",
		name, account, status,
	)
}

func msgBlueprintExistenceCheckInconclusive(name, account string, cause error) string {
	return fmt.Sprintf("could not confirm whether %q already exists in %q, treating it as if it does: %v", name, account, cause)
}

func msgBlueprintWillUnarchive(name, account string) string {
	return fmt.Sprintf("%q is archived in %q; this push will restore it", name, account)
}

// retryableCheckFailure reports whether retrying the existence check could
// plausibly succeed: a network error or a 5xx, not a 4xx that will fail the
// same way every time.
func retryableCheckFailure(cause error) bool {
	var apiErr *apiError
	return !errors.As(cause, &apiErr) || apiErr.StatusCode >= http.StatusInternalServerError
}

func errBlueprintExistenceCheckFailed(name, account string, cause error) error {
	if retryableCheckFailure(cause) {
		return fmt.Errorf("could not check whether %q already exists in %q, so the push stopped: %w\nRetry the push", name, account, cause)
	}
	return fmt.Errorf("could not check whether %q already exists in %q, so the push stopped: %w", name, account, cause)
}

func errBlueprintNameConflict(name, account string, archived bool) error {
	existsVerb := "already exists"
	yes := fmt.Sprintf("If %q in %q is yours, push to it anyway with --yes", name, account)
	if archived {
		existsVerb = "already exists (archived)"
		yes += " — this will restore it"
	}
	exists := fmt.Sprintf("%q %s in %q", name, existsVerb, account)
	return fmt.Errorf(
		"%s\n\nTo push under a different name, change name in astropods.yml, or run:\n  %s push <new blueprint name>\n\n%s",
		exists, buildinfo.BinaryName, yes,
	)
}

func errBlueprintExistenceCheckUnexpectedStatus(name, account string, status int) error {
	return fmt.Errorf("unexpected status %d checking whether %q already exists in %q", status, name, account)
}

func errBlueprintCreateFailed(name, account string, cause error) error {
	return fmt.Errorf("failed to reserve %q in %q: %w", name, account, cause)
}

// variableManageAction is the account permission that writes the account vault.
const variableManageAction = "variable:manage"

func msgVaultEnvironmentAlternative() string {
	return fmt.Sprintf("To keep the secret on one environment instead, run '%s secrets create --env <environment>'.", buildinfo.BinaryName)
}

func errVaultCreateDenied(cause *apiError) error {
	return fmt.Errorf("%w\n\n  %s", cause, msgVaultEnvironmentAlternative())
}

func errRegistrationFailed(cause error) error {
	return fmt.Errorf("registration failed: %w", cause)
}

func errServerStatus(status int, summary string) error {
	if summary == "" {
		return fmt.Errorf("server returned status %d", status)
	}
	return fmt.Errorf("server returned status %d: %s", status, summary)
}

// msgFirewallRefusal names a response the firewall sent in the server's place.
// Its page is HTML meant for a browser, so only the firewall ID is kept.
func msgFirewallRefusal(status int, firewallID string) string {
	if status == http.StatusForbidden {
		return fmt.Sprintf("Astropods blocked this request (firewall ID %s)", firewallID)
	}
	return fmt.Sprintf("Astropods answered with status %d (firewall ID %s)", status, firewallID)
}

func errRegistrationCheckVerdict(account, name string, status int) error {
	return fmt.Errorf(
		"could not check the registration of Blueprint %q in account %q: server returned unexpected status %d to a dry run",
		name, account, status,
	)
}

func msgFirewallBlockedHeadline() string {
	return "Astropods blocked this request"
}

func msgFixFirewallBlock(firewallID string) string {
	return fmt.Sprintf("If this keeps happening, send firewall ID %s to Astropods support.", firewallID)
}

// errRegistrationBlockedByFirewall explains a register call the firewall
// stopped. The free text in it is the commit message, AGENT.md and
// astropods.yml, and any of them can set the firewall off (shell commands in
// backticks do), so the hint names all three rather than guessing which. See
// astropods/astro#4318.
func errRegistrationBlockedByFirewall(firewallID string) error {
	return newCLIError(msgFirewallBlockedHeadline(), msgFixRegistrationFirewallBlock(firewallID), nil)
}

func msgFixRegistrationFirewallBlock(firewallID string) string {
	return fmt.Sprintf("Text sent with the build (the commit message, AGENT.md or astropods.yml) is a common cause. "+
		"Retry with a short message ('%s push -m \"<short message>\"'), or simplify AGENT.md or astropods.yml. "+
		"If it's still blocked, send firewall ID %s to Astropods support.",
		buildinfo.BinaryName, firewallID)
}

func errRegistrationUnauthorized(summary string) error {
	return newCLIError(msgRequestFailedHeadline(http.StatusUnauthorized), msgFixSignIn(), serverSentence(summary))
}

func msgPrivateVisibilityExistingDeploymentsWarning() string {
	return "Existing deployments retain their current access. People with permission to edit those deployments can continue to configure their deployed versions."
}

func msgMakeBlueprintPrivateDescription(current string) string {
	return fmt.Sprintf(
		"This will change the blueprint from %s to private. %s",
		current,
		msgPrivateVisibilityExistingDeploymentsWarning(),
	)
}

func errNoAgentWorkload(available []string) error {
	return fmt.Errorf("no agent workload found — pass --workload to pick another one (available: %s)", strings.Join(available, ", "))
}

func errWorkloadNotFound(requested string, available []string) error {
	return fmt.Errorf("no workload matches %q (available: %s)", requested, strings.Join(available, ", "))
}

func errWorkloadAmbiguous(requested string, matches []string) error {
	return fmt.Errorf("%q is ambiguous; pass the full workload name (matches: %s)", requested, strings.Join(matches, ", "))
}

func errContainerNotInWorkload(container, workload string, available []string) error {
	return fmt.Errorf("container %q not found in workload %q (available: %s)", container, workload, strings.Join(available, ", "))
}

func errNonNegativeIntFlag(name string) error {
	return fmt.Errorf("--%s must be zero or greater", name)
}

func errPositiveIntFlag(name string) error {
	return fmt.Errorf("--%s must be greater than zero", name)
}

func errRFC3339TimeFlag(name, value string) error {
	return fmt.Errorf("--%s %q is not a valid RFC3339 timestamp", name, value)
}

func errTraceStartAfterEnd() error {
	return fmt.Errorf("--start must be before --end")
}

func errAgentTraceNotFound(traceID, target string) error {
	return fmt.Errorf("no trace %q found for %q", traceID, target)
}

func errTraceEvaluationFilter(value string) error {
	return fmt.Errorf("--evaluation %q is not valid; use evaluated or not_evaluated", value)
}

func errEvalSetNotFound(name, account string) error {
	return fmt.Errorf("blueprint %q not found in account %q", name, account)
}

func errEvaluationNotConfigured() error {
	return fmt.Errorf("evaluation is not configured in this environment")
}

func msgTraceEvaluationUnavailable(err error) string {
	return fmt.Sprintf("Could not load the trace's evaluation: %v", err)
}

func errEvalRunTraceWithOutdated() error {
	return fmt.Errorf("--include-outdated applies to the batch run and can't be combined with --trace-id")
}

func errEvalRunAlreadyActive(traceID string) error {
	return fmt.Errorf("an evaluation is already running for trace %q", traceID)
}

// msgEvalRunQueued takes the eval status command to point at, since an
// external agent needs --agent to find its results.
func msgEvalRunQueued(queued, failed, limit int, statusCmd string) string {
	if queued == 0 && failed == 0 {
		return "No traces to evaluate"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Queued %d trace evaluations", queued)
	if failed > 0 {
		fmt.Fprintf(&b, ", %d failed to queue", failed)
	}
	fmt.Fprintf(&b, ". Check progress with `%s %s`.", buildinfo.BinaryName, statusCmd)
	if queued >= limit {
		fmt.Fprintf(&b, " Up to %d traces run per call, so more may remain: run it again.", limit)
	}
	return b.String()
}

func msgEvalRunTraceQueued(traceID, runID, status, checkCommand string) string {
	return fmt.Sprintf("Queued evaluation for trace %s (run %s, %s). Check the result with `%s`.",
		traceID, runID, status, checkCommand)
}

func errTraceIDRequired() error {
	return fmt.Errorf("--trace-id is required")
}

func errSetValueRequired() error {
	return fmt.Errorf("at least one --set or --set-string key=value is required")
}

func errEvalSetFlagFormat(flag, pair string) error {
	return fmt.Errorf("--%s %q must be key=value", flag, pair)
}

func errEvalSetFlagDuplicate(key string) error {
	return fmt.Errorf("--set %q is given more than once", key)
}

func errEvalReviewInvalid(message string) error {
	return fmt.Errorf("review rejected: %s", message)
}

func errEvalReviewConflict(message, traceID string) error {
	return fmt.Errorf("review rejected: %s. Run `%s eval run -t %s` to evaluate against the current evaluation set, then review again",
		message, buildinfo.BinaryName, traceID)
}

func msgEvalReviewSaved(traceID string, evaluators int, datasetRequested, datasetUpdated bool) string {
	msg := fmt.Sprintf("Saved review for trace %s (%d evaluators).", traceID, evaluators)
	switch {
	case datasetUpdated:
		msg += " Dataset item updated."
	case datasetRequested:
		msg += " Dataset item not updated."
	}
	return msg
}

func errEvalConfigureAutoAddValue(value string) error {
	return fmt.Errorf("--auto-add must be on or off, got %q", value)
}

func errEvalConfigureMinConfidence(value string) error {
	return fmt.Errorf("--auto-add-min-confidence must be a number from 0 to 1, got %q", value)
}

func errEvalConfigureOffWithSettings() error {
	return fmt.Errorf("--auto-add off can't be combined with other --auto-add-* flags")
}

func errEvalConfigureAutoAddIsOff(target string) error {
	return fmt.Errorf("auto-add is off for %s; add --auto-add on to turn it on with these settings", target)
}

func errEvalConfigureAutoRunValue(value string) error {
	return fmt.Errorf("--auto-run must be on or off, got %q", value)
}

func errEvalConfigureSampleRate(value string) error {
	return fmt.Errorf("--auto-run-sample-rate must be a number greater than 0 and at most 1, got %q", value)
}

func errEvalConfigureDailyCap(value string) error {
	return fmt.Errorf("--auto-run-daily-cap must be a whole number of at least 1, got %q", value)
}

func errEvalConfigureAutoRunOffWithSettings() error {
	return fmt.Errorf("--auto-run off can't be combined with other --auto-run-* flags")
}

func errEvalConfigureAutoRunIsOff(target string) error {
	return fmt.Errorf("auto-run is off for %s; add --auto-run on to turn it on with these settings", target)
}

func errEvalConfigureAutoRunNotSaved(target string, err error) error {
	return fmt.Errorf("auto-add was saved for %s, but auto-run was not: %w", target, err)
}

func errEvalConfigureAutoRunNeedsSampleRate(target string) error {
	return fmt.Errorf("auto-run has no sample rate for %s yet; add --auto-run-sample-rate, for example 0.1", target)
}

func errEvalConfigureInvalid(message string) error {
	return fmt.Errorf("settings rejected: %s", message)
}

func errDatasetNotFound(name string) error {
	return fmt.Errorf("dataset %q not found; run `%s dataset list` to see dataset names", name, buildinfo.BinaryName)
}

func errDatasetAmbiguous(name string, ids []string) error {
	return fmt.Errorf("more than one dataset is named %q (IDs: %s)", name, strings.Join(ids, ", "))
}

func errDatasetLimit(max int) error {
	return fmt.Errorf("--limit must be at most %d", max)
}

func errDatasetItemsOffset(limit int) error {
	return fmt.Errorf("--offset must be a multiple of --limit (%d)", limit)
}

func msgNoDatasetItems(name string) string {
	return fmt.Sprintf("No items in dataset %s", name)
}

func errDatasetTraceNotFound(traceID, dataset string) error {
	return fmt.Errorf("no trace %q found for dataset %q", traceID, dataset)
}

func errDatasetAddWrongDeployment(traceID, dataset string) error {
	return fmt.Errorf("trace %q belongs to a different deployment or agent than dataset %q", traceID, dataset)
}

func errDatasetAddAlreadyAdded(traceID, dataset string) error {
	return fmt.Errorf("trace %q is already in dataset %q", traceID, dataset)
}

func errDatasetAddNoInput(traceID string) error {
	return fmt.Errorf("trace %q has no input, so it can't be added to a dataset", traceID)
}

func errDatasetAddRejected(message string) error {
	return fmt.Errorf("add rejected: %s", message)
}

func msgDatasetAdded(traceID, dataset string) string {
	return fmt.Sprintf("Added trace %s to dataset %s", traceID, dataset)
}

func errDatasetEditRejected(message string) error {
	return fmt.Errorf("edit rejected: %s", message)
}

func errDatasetItemNotFound(traceID, dataset string) error {
	return fmt.Errorf("trace %q is not in dataset %q; run `%s dataset items %s` to see its items", traceID, dataset, buildinfo.BinaryName, dataset)
}

func errDatasetEditOutdated(traceID, dataset string) error {
	return fmt.Errorf("the item for trace %q does not use the active evaluation set; remove it from dataset %q and add it again to refresh it",
		traceID, dataset)
}

func msgDatasetEdited(traceID, dataset string, values int) string {
	return fmt.Sprintf("Updated trace %s in dataset %s (%d evaluator values)", traceID, dataset, values)
}

func msgDatasetRemoved(traceID, dataset string) string {
	return fmt.Sprintf("Removed trace %s from dataset %s", traceID, dataset)
}

func errDatasetDownloadFailed(err error) error {
	return fmt.Errorf("download failed: %w", err)
}

func msgDatasetDownloaded(dataset, path string, bytes int64) string {
	return fmt.Sprintf("Saved dataset %s to %s (%d bytes)", dataset, path, bytes)
}

func msgNoDatasets() string {
	return "No datasets in this account"
}

func msgNoEvaluators(name string) string {
	return fmt.Sprintf("No evaluators in the active evaluation set for %s", name)
}

func msgNoTracesForAgent(target string) string {
	return fmt.Sprintf("No traces found for %s", target)
}

func errNoLocalProjectVars() error {
	return fmt.Errorf("--from-local found no saved variables for this directory. Run '%s project configure' here first", buildinfo.BinaryName)
}

func msgDevPortsMoved(moved []string) string {
	if len(moved) == 0 {
		return ""
	}
	return fmt.Sprintf("%s→%s %sPorts in use, Docker assigns free ones instead: %s%s\n",
		colorCyan, colorReset, colorDim, strings.Join(moved, ", "), colorReset)
}

func errDevPortLookup(err error) error {
	return fmt.Errorf("containers started, but their published ports could not be read from Docker: %w. Run '%s project stop', then start again", err, buildinfo.BinaryName)
}

func errDevTriggerPortLookup(err error) error {
	return fmt.Errorf("could not read the running containers' ports from Docker: %w", err)
}

func msgDevChatUINotStarted(reason string) string {
	return fmt.Sprintf("%s!%s %sChat UI not started: %s%s\n", colorYellow, colorReset, colorDim, reason, colorReset)
}

func msgDevListEmpty() string {
	return fmt.Sprintf("No local agents running. Start one with '%s project start'.\n", buildinfo.BinaryName)
}

func msgStartupJobsSkipped(names []string) string {
	return fmt.Sprintf("Skipped startup jobs: %s", strings.Join(names, ", "))
}

func msgTriggeringJob(name string) string {
	return fmt.Sprintf("Triggering job: %s", name)
}

func msgJobCompleted(name string) string {
	return fmt.Sprintf("Job '%s' completed", name)
}

func msgLoginPriorAccountUnavailable(account string) string {
	return fmt.Sprintf("  Note: previous account %q is no longer available; using personal account.\n", account)
}

func errLoginNoPersonalAccount(onboardingURL string) error {
	return fmt.Errorf("no personal account found. Finish onboarding at %s to choose your username, then run '%s login' again", onboardingURL, buildinfo.BinaryName)
}

func msgLoginFinishOnboarding(onboardingURL string) string {
	return fmt.Sprintf("  Could not load your accounts. If you just signed up, finish onboarding at %s before pushing.", onboardingURL)
}

func errLoginAccountsLoadEmpty() error {
	return fmt.Errorf(
		"could not load your accounts from the server (empty response). Try again in a moment",
	)
}

func errAgentCoreRejected(name, reason string) error {
	return fmt.Errorf("cannot deploy %q to AgentCore Runtime: %s", name, reason)
}

func errAgentCoreMissingSecrets(names []string) error {
	return fmt.Errorf(
		"missing secret value(s) %s: supply them with --secret NAME=VALUE or --secrets-file",
		strings.Join(names, ", "),
	)
}

func errAgentCoreOnlyFlags(flags []string) error {
	return fmt.Errorf(
		"cannot honor %s: this deploy goes to Astro, and those flags apply only when the spec sets agent.annotations.runtime: agentcore",
		strings.Join(flags, ", "),
	)
}

func errAgentCoreDeployTakesNoName(name, specName string) error {
	return fmt.Errorf(
		"cannot deploy %q: this spec sets agent.annotations.runtime: agentcore, which deploys %q from the local spec. Drop the name, or run the deploy from the directory of the spec you want",
		name, specName,
	)
}

func errAgentCoreMissingImage() error {
	return fmt.Errorf("an agentcore deploy needs --image <ecr-uri> (use --dry-run to preview without it)")
}

func errAgentCoreMissingExecRole() error {
	return fmt.Errorf(
		"an agentcore deploy needs %s set to the execution role ARN (use --dry-run to preview without it)",
		execRoleEnv,
	)
}

func errAgentCoreInvalidSecret(pair string) error {
	return fmt.Errorf("invalid --secret %q: expected NAME=VALUE", pair)
}

func errAgentCoreSecretsFileLine(line int) error {
	return fmt.Errorf("secrets-file line %d: expected KEY=VALUE", line)
}

func errAgentCoreNoPort() error {
	return fmt.Errorf("the agent container publishes no port for :%d, so it likely exited on boot. Check its log: %s project logs agent",
		composeBuilder.AgentCorePort, buildinfo.BinaryName)
}

func errAgentCoreNotServing(hostPort string, wait time.Duration) error {
	const msg = `the agent never bound :%d, so no turn can be delivered

The spec sets agent.annotations.runtime: agentcore, so the agent must serve
POST /invocations and GET /ping on :%d. Nothing answered on localhost:%s
within %s. Containers are still running — check the agent's log first:

  %s project logs agent

Common causes, most likely first:
  1. @astropods/adapter-core in the image is too old to honor ASTRO_RUNTIME.
     It needs 0.9.1 or newer. Check with:
       docker exec <project>-agent-1 grep -m1 version node_modules/@astropods/adapter-core/package.json
  2. A cached build layer installed an older adapter. Rebuild without cache:
       %s project start --rebuild
  3. The agent crashed on boot, which its log will show.`
	return fmt.Errorf(msg, //nolint:staticcheck
		composeBuilder.AgentCorePort, composeBuilder.AgentCorePort, hostPort, wait,
		buildinfo.BinaryName, buildinfo.BinaryName)
}

func msgBillingUnavailable() string {
	return "Billing is not configured for this account"
}

func errBillingUnavailable() error {
	return fmt.Errorf("billing is not configured for this account")
}

func msgNoInvoices() string {
	return "No invoices yet"
}

func msgNoAgentSpend() string {
	return "No metered compute this period"
}

func msgNoModelSpend() string {
	return "No metered AI Gateway spend this period"
}

func msgNoModelAgentSpend(model string) string {
	return fmt.Sprintf("No metered spend on %s this period", model)
}

func msgNoFeatureSpend() string {
	return "No platform-feature AI Gateway spend this period"
}

func msgFeatureSpendUnavailable() string {
	return "Platform-feature spend is not available in this environment"
}

func errUnknownNetworkDirection(direction string) error {
	return fmt.Errorf("--direction %q is not a network direction; use inbound, outbound, or database", direction)
}

func msgNoNetworkFlows() string {
	return "No peers in this window"
}

func errBillingSetConflict(name string) error {
	return fmt.Errorf("--%s and --clear-%s cannot be used together", name, name)
}

func errBillingSetNoChange() error {
	return fmt.Errorf("specify --warning, --limit, --clear-warning, or --clear-limit")
}

func msgSpendControlsSaved() string {
	return "Spend controls saved"
}

func msgWorkloadIssueLine(workload, component, phase, message string) string {
	name := workload
	if component != "" && component != workload {
		name = fmt.Sprintf("%s (%s)", workload, component)
	}
	detail := message
	if detail == "" {
		detail = phase
	}
	if detail == "" {
		return name
	}
	return fmt.Sprintf("%s: %s", name, detail)
}

func msgRestartCount(restarts int32) string {
	if restarts == 1 {
		return "1 restart"
	}
	return fmt.Sprintf("%d restarts", restarts)
}

func msgContainerStateLine(container, state string, restarts int32, message string) string {
	parts := []string{container}
	if state != "" {
		parts = append(parts, state)
	}
	if restarts > 0 {
		parts = append(parts, msgRestartCount(restarts))
	}
	line := strings.Join(parts, ", ")
	if message != "" {
		return fmt.Sprintf("%s: %s", line, message)
	}
	return line
}

func msgContainerRestartWarning(container, state string, restarts int32, message string) string {
	line := fmt.Sprintf("! %s is %s", container, strings.ToLower(state))
	if restarts > 0 {
		line = fmt.Sprintf("! %s is %s after %s", container, strings.ToLower(state), msgRestartCount(restarts))
	}
	if message != "" {
		line = fmt.Sprintf("%s: %s", line, message)
	}
	return line + ". Earlier crashes may be missing from these logs."
}

func msgAlertLine(severity, title, workload, state string, since string) string {
	line := fmt.Sprintf("%s  %s  %s", severity, title, state)
	if workload != "" {
		line = fmt.Sprintf("%s  %s  %s  %s", severity, title, workload, state)
	}
	if since != "" {
		line = fmt.Sprintf("%s since %s", line, since)
	}
	return line
}

func msgUsageWindow(days int) string {
	if days <= 0 {
		return "No usage window reported"
	}
	return fmt.Sprintf("Last %d days", days)
}

func msgUsageDollars(amount float64) string {
	return fmt.Sprintf("$%.2f", amount)
}

func msgUsageComputeHours(cuHours float64) string {
	return fmt.Sprintf("%.3f CU-hours", cuHours)
}

func msgUsageLastTrace(at string) string {
	return fmt.Sprintf("Last trace %s", at)
}

func errInvalidSchedule(raw string) error {
	return fmt.Errorf(`invalid --schedule %q: expected <job>=<cron expression>, e.g. --schedule weekly-sync="0 3 * * *"`, raw)
}

func errDuplicateSchedule(name string) error {
	return fmt.Errorf("--schedule %s was given more than once", name)
}

func errInvalidCronExpression(name, cron string) error {
	return fmt.Errorf(`invalid cron expression %q for --schedule %s: expected five fields (minute hour day-of-month month day-of-week), e.g. "0 3 * * *"`, cron, name)
}

func errAgentNoJobs(label string) error {
	return fmt.Errorf("%s runs no jobs, so there is nothing to trigger", label)
}

func errAgentUnknownJob(name string, available []string) error {
	return fmt.Errorf("no job named %s (available: %s)", name, strings.Join(available, ", "))
}

func msgAgentTriggering(name, label string) string {
	return fmt.Sprintf("Triggering %s on %s", name, label)
}

func msgAgentTriggered(name string) string {
	return fmt.Sprintf("%s triggered", name)
}

func msgAgentJobsHeader(label string) string {
	return fmt.Sprintf("Jobs on %s:", label)
}

func msgAgentRenamed(from, to string) string {
	return fmt.Sprintf("Renamed %s to %s", from, to)
}

func msgAgentCanceling(label string) string {
	return fmt.Sprintf("Canceling the deploy of %s", label)
}

func msgAgentCanceled(label string) string {
	return fmt.Sprintf("%s deploy canceled", label)
}

func errAgentNothingDeploying(label string) error {
	return newCLIError(
		fmt.Sprintf("%s is not deploying, so there is nothing to cancel", label),
		fmt.Sprintf("Check its status with '%s agent get'.", buildinfo.BinaryName),
		nil,
	)
}

func msgAgentNoEvents(label string) string {
	return fmt.Sprintf("%s has no recent events.", label)
}

func msgAgentNoAlerts(label string, window time.Duration) string {
	return fmt.Sprintf("No alerts fired on %s in the last %s.", label, formatLogWindow(window))
}

func msgAgentNoConnections(label string) string {
	return fmt.Sprintf("%s uses no connections.", label)
}

func msgAgentNoConsents() string {
	return "You have not allowed any agent to use your connections."
}

func msgAgentConnectionAllowed(label, provider string, scopes []string, reason string) string {
	s := fmt.Sprintf("%s can use your %s connection", label, provider)
	if len(scopes) > 0 {
		s += " with scopes " + strings.Join(scopes, ", ")
	}
	if reason != "" {
		s += ". Reason: " + reason
	}
	return s
}

// consentDurationWords spells out each --for value the server accepts.
var consentDurationWords = map[string]string{"24h": "24 hours", "7d": "7 days", "30d": "30 days"}

func msgAgentConnectionAllowedFor(duration string) string {
	if words, ok := consentDurationWords[duration]; ok {
		duration = words
	}
	return fmt.Sprintf("Access ends in %s.", duration)
}

func msgAgentConnectionAllowedUntilRevoked() string {
	return fmt.Sprintf("Access lasts until you revoke it with '%s agent connections revoke <provider>'.", buildinfo.BinaryName)
}

func errAgentConnectionForInvalid(value string) error {
	return newCLIError(
		fmt.Sprintf("--for %s is not a length access can last", value),
		"Use 24h, 7d or 30d, or leave --for out to keep access until you revoke it.",
		nil,
	)
}

func errAgentAlertsWindowOutOfRange(value string) error {
	return newCLIError(
		fmt.Sprintf("--window %s is out of range", value),
		"Use a window longer than zero and at most 30d, such as 24h or 7d.",
		nil,
	)
}

func errAgentConnectionNoPersonalAccount() error {
	return newCLIError(
		"You have no personal account to hold your connections",
		"Sign in to the web app once to create it, then try again.",
		nil,
	)
}

func msgAgentConnectionRevoked(label, provider string) string {
	return fmt.Sprintf("%s can no longer use your %s connection", label, provider)
}

func errAgentConnectionNothingToRevoke(label, provider string) error {
	return fmt.Errorf("%s has no access to your %s connection to revoke", label, provider)
}

func errUnknownJobSchedule(unknown, available []string) error {
	if len(available) == 0 {
		return fmt.Errorf("this blueprint runs no job on a schedule, so --schedule %s has nothing to set", strings.Join(unknown, ", "))
	}
	return fmt.Errorf("no scheduled job named %s (available: %s)", strings.Join(unknown, ", "), strings.Join(available, ", "))
}

func msgAdapterSkipped(adapter, envVar string) string {
	return fmt.Sprintf(
		"⚠ %s adapter listed but %s not set, skipping (run '%s project configure' to add it)",
		adapter, envVar, buildinfo.BinaryName,
	)
}

func errRedeployLatestWithBuild() error {
	return fmt.Errorf("--latest and --build are mutually exclusive: --latest resolves the newest build, --build pins one")
}

func errBlueprintNotFound(name, account string) error {
	return fmt.Errorf("blueprint %q not found in account %q", name, account)
}

func errBlueprintNoPublishedBuild(name string) error {
	return fmt.Errorf("blueprint %q has no published build", name)
}

func msgNoBlueprintBuilds(name string) string {
	return fmt.Sprintf("No builds found for blueprint %s", name)
}

func errBlueprintBuildArgs(got int) error {
	return fmt.Errorf("expected <blueprint name> and an optional [build-id], but got %d arguments", got)
}

func errUnknownSeverity(value string) error {
	return fmt.Errorf("unknown severity %q: use critical, high, medium, low, or unknown", value)
}

func errBuildNotFound(name, buildID string, searched int) error {
	return fmt.Errorf("build %s not found in the last %d builds of blueprint %q (list them with: %s blueprint builds list %s)", buildID, searched, name, buildinfo.BinaryName, name)
}

func errBlueprintNoServerBuilds(name string) error {
	return fmt.Errorf("blueprint %q has no server-side builds; builds pushed with the CLI run on your machine, so their logs stay there", name)
}

func errBuildLogsNotFound(name, buildID string) error {
	return fmt.Errorf("no server-side logs for build %s of blueprint %q: builds pushed with the CLI run on your machine, so their logs stay there", buildID, name)
}

func msgNoBuildLogsYet(buildID, phase string) string {
	return fmt.Sprintf("No logs yet for build %s (%s)", buildID, phase)
}

func msgBuildFinished(buildID, phase string) string {
	return fmt.Sprintf("Build %s %s", buildID, phase)
}

func errBuildFailed(buildID string) error {
	return fmt.Errorf("build %s failed", buildID)
}

func errBuildCancelled(buildID string) error {
	return fmt.Errorf("build %s was cancelled", buildID)
}

func errRebuildCancelsRunningBuild(buildID, status string) error {
	return fmt.Errorf("build %s is still %s, and a rebuild cancels it; run again with --yes to rebuild anyway", buildID, status)
}

func errRebuildUnavailable(name, account string) error {
	return fmt.Errorf("blueprint %q in account %q has no connected GitHub repository or hosted source to rebuild", name, account)
}

func errRebuildGitHubNotConnected() error {
	return fmt.Errorf("your GitHub account is not connected in this organization, so the server cannot read the branch head; connect GitHub in the web app and try again")
}

func msgRebuildStarted(buildID, commitSHA, commitMessage string) string {
	return strings.TrimSpace(fmt.Sprintf("Rebuild started: build %s from commit %s %s", buildID, shortSHA(commitSHA), commitTitle(commitMessage)))
}

func msgTailBuildLogs(name, buildID string) string {
	return fmt.Sprintf("Stream its logs with: %s blueprint builds logs %s %s --tail", buildinfo.BinaryName, name, buildID)
}

func errConnectNeedsBlueprintName() error {
	return newCLIError(
		"Name the blueprint to connect",
		"Pass its name, or run this in a project directory with an astropods.yml.",
		nil,
	)
}

// errConnectNeedsNameWithTarget is for --repo or --path without a name: the
// flag points away from the current directory, so its astropods.yml may be
// another agent's.
func errConnectNeedsNameWithTarget(flag string, opts connectOptions) error {
	return newCLIError(
		"Name the blueprint to connect",
		fmt.Sprintf("Run '%s'. With %s, the name isn't read from astropods.yml.", msgConnectRetryCommand("<name>", opts), flag),
		nil,
	)
}

func errConnectNoRemote(cause error) error {
	return newCLIError(
		"There's no GitHub repository here to connect",
		"Run this in a clone with a GitHub origin remote, or pass --repo owner/repo.",
		cause,
	)
}

func errConnectNoSpecHere(dir string) error {
	return newCLIError(
		fmt.Sprintf("There's no astropods.yml in %s", dir),
		"Run this in the directory that holds astropods.yml, or pass --path with the directory to connect.",
		nil,
	)
}

func errConnectNotGitHub(remote string) error {
	return newCLIError(
		"Astropods builds only from GitHub repositories",
		"Pass --repo with a GitHub repository.",
		fmt.Errorf("%s isn't a github.com remote", remote),
	)
}

func errConnectUnreadableRepo(remote string) error {
	return newCLIError(
		fmt.Sprintf("Can't read a GitHub repository from %q", remote),
		"Pass --repo as owner/repo or a GitHub URL.",
		nil,
	)
}

func errConnectNeedsBranch(cause error) error {
	return newCLIError("Name a branch to build", "Check out a branch, or pass --branch.", cause)
}

func errConnectGitHubCheckFailed(err error) error {
	return fmt.Errorf("couldn't check your GitHub authorization: %w", err)
}

func errConnectGitHubAuthorizationRequired(authorizeURL string) error {
	return newCLIError(
		"GitHub isn't authorized for your account yet",
		fmt.Sprintf("Open %s to authorize GitHub, then run the command again.", authorizeURL),
		nil,
	)
}

func errConnectGitHubAuthorizationTimedOut(authorizeURL string) error {
	return newCLIError(
		"GitHub authorization didn't finish",
		fmt.Sprintf("Finish authorizing at %s, then run the command again.", authorizeURL),
		nil,
	)
}

func errConnectGitHubNotConnected() error {
	return newCLIError(
		"Astropods can't use your GitHub authorization",
		"Run the command again to authorize GitHub.",
		nil,
	)
}

func errConnectRepoNotFound(repo string) error {
	return newCLIError(
		fmt.Sprintf("Can't find %s on GitHub", repo),
		"Check the repository name and that your GitHub account can read it.",
		nil,
	)
}

func errConnectRepoAccessDenied(repo string) error {
	return newCLIError(
		fmt.Sprintf("GitHub denied access to %s", repo),
		"Check that the repository's GitHub organization allows Astropods and that you've signed in with its SSO, then run the command again.",
		nil,
	)
}

func errConnectRepoPushRequired(repo string) error {
	return newCLIError(
		fmt.Sprintf("You need push access to %s to connect it", repo),
		"Fork it and connect your fork instead.",
		nil,
	)
}

func errConnectWebhookPermission(repo string) error {
	return newCLIError(
		fmt.Sprintf("Astropods couldn't add its push webhook to %s", repo),
		"Ask someone who can manage the repository's webhooks to connect it once. After that, others can connect it without that permission.",
		errors.New("your GitHub account can't manage webhooks on this repository"),
	)
}

func errConnectWebhookUnavailable() error {
	return newCLIError("Astropods can't set up GitHub webhooks", "Contact support.", nil)
}

func errConnectGitHubRateLimited() error {
	return newCLIError("GitHub's rate limit was reached", "Wait a few minutes and run the command again.", nil)
}

func errConnectBranchNotOnGitHub(repo, branch string) error {
	return newCLIError(
		fmt.Sprintf("%s has no branch %s on GitHub", repo, branch),
		fmt.Sprintf("Push it first, for example with 'git push -u origin %s', or pass --branch with a branch that exists.", branch),
		nil,
	)
}

func errConnectSubdirNotOnGitHub(repo, subPath, branch string) error {
	return newCLIError(
		fmt.Sprintf("%s has no %s/astropods.yml on %s", repo, subPath, branch),
		fmt.Sprintf("Push it first, or pass --path with a directory that has an astropods.yml on %s.", branch),
		nil,
	)
}

func errConnectCreatedNotConnected(name, repo, retry string, cause error) error {
	return newCLIError(
		fmt.Sprintf("Created blueprint %s, but couldn't connect it to %s", name, repo),
		fmt.Sprintf("Fix that, then run '%s' to connect it.", retry),
		cause,
	)
}

// msgConnectRetryCommand repeats the target flags the user passed, because a
// bare connect infers them from the current directory and could pick another
// repository.
func msgConnectRetryCommand(name string, opts connectOptions) string {
	parts := []string{buildinfo.BinaryName, "blueprint", "connect", name}
	if opts.Repo != "" {
		parts = append(parts, "--repo", opts.Repo)
	}
	if opts.Branch != "" {
		parts = append(parts, "--branch", opts.Branch)
	}
	if opts.PathSet {
		path := opts.Path
		if path == "" {
			path = "''"
		}
		parts = append(parts, "--path", path)
	}
	return strings.Join(parts, " ")
}

func errConnectRepoAlreadyConnected(repo string, cause error) error {
	return newCLIError(
		fmt.Sprintf("%s is already connected to another blueprint", repo),
		"Connect a different repository or --path, or disconnect that blueprint in the web app first.",
		cause,
	)
}

func errConnectRepoConnectedTo(repo, blueprint string) error {
	return errConnectRepoAlreadyConnected(repo, fmt.Errorf("it's connected to %s", blueprint))
}

func msgConnectAuthorizeGitHub() string {
	return "Authorize GitHub in your browser to continue:"
}

func msgConnectBrowserFailed() string {
	return "Couldn't open a browser. Open the link above to continue."
}

func msgConnectWaitingForGitHub() string {
	return "Waiting for GitHub authorization…"
}

func msgConnectGitHubAuthorized(login string) string {
	if login == "" {
		return "GitHub authorized"
	}
	return fmt.Sprintf("GitHub authorized as %s", login)
}

func msgConnecting(name, repo, branch string) string {
	return fmt.Sprintf("Connecting %s to %s on %s", name, repo, branch)
}

func msgConnected(name, repo, branch string) string {
	return fmt.Sprintf("Connected %s to %s. Pushes to %s build it.", name, repo, branch)
}

// msgConnectBuildsUseLogin names whose GitHub authorization the server builds
// with, because the connection keeps using it after this command ends.
func msgConnectBuildsUseLogin(login string) string {
	return fmt.Sprintf("Builds read the repository with the GitHub account %s.", login)
}

func msgConnectBuildStarted(buildID, commitSHA, commitMessage string) string {
	return strings.TrimSpace(fmt.Sprintf("Build %s started from commit %s %s", buildID, shortSHA(commitSHA), commitTitle(commitMessage)))
}

func msgConnectBuildNotStarted(name string, err error) string {
	return fmt.Sprintf("The repository is connected, but the first build didn't start: %s Start it with '%s blueprint builds rebuild %s'.",
		sentence(err.Error()), buildinfo.BinaryName, name)
}

func msgConnectNoSpecOnBranch(repo, branch string) string {
	return fmt.Sprintf("%s has no astropods.yml on %s yet, so no build was started. The next push that adds one builds the blueprint.", repo, branch)
}

func errEnvironmentsUnavailable(blueprint string) error {
	return fmt.Errorf("blueprint %q is public; environments are only available for private blueprints", blueprint)
}

func errEnvironmentNotFound(name, blueprint string, available []string) error {
	if len(available) == 0 {
		return fmt.Errorf("blueprint %q has no environment %q; create one with:\n  %s env create %s --blueprint %s",
			blueprint, name, buildinfo.BinaryName, name, blueprint)
	}
	return fmt.Errorf("blueprint %q has no environment %q (environments: %s)", blueprint, name, strings.Join(available, ", "))
}

func errEnvironmentNameTaken(name, blueprint string) error {
	return fmt.Errorf("blueprint %q already has an environment named %q", blueprint, name)
}

func errEnvironmentHasAgent(name, blueprint string) error {
	return fmt.Errorf("environment %q has an agent; delete the agent first:\n  %s agent delete --blueprint %s --env %s",
		name, buildinfo.BinaryName, blueprint, name)
}

func errEnvironmentOccupied(name, blueprint string) error {
	return fmt.Errorf("environment %q already has an agent; redeploy it instead:\n  %s agent deployment redeploy --blueprint %s --env %s",
		name, buildinfo.BinaryName, blueprint, name)
}

func errPublishedEnvironmentNotFound(name, ref string, available []string) error {
	if len(available) == 0 {
		return fmt.Errorf("blueprint %q has no environment %q in the active account; omit --env to deploy into a new one", ref, name)
	}
	return fmt.Errorf("blueprint %q has no environment %q in the active account (environments: %s)", ref, name, strings.Join(available, ", "))
}

func errPublishedEnvironmentOccupied(name string) error {
	return fmt.Errorf("environment %q already has an agent; redeploy it instead, with its ID from %s agent list:\n  %s agent deployment redeploy --id <id>",
		name, buildinfo.BinaryName, buildinfo.BinaryName)
}

func errPublishedBuildNotFound(buildID, ref string) error {
	return fmt.Errorf("build %q not found for blueprint %q; omit --build to deploy its newest build", buildID, ref)
}

func errInvalidBlueprintAccount(ref string) error {
	return fmt.Errorf("blueprint %q: name it as <account>/<name>, where the account is lowercase letters, digits, and hyphens", ref)
}

func errEnvironmentHasNoAgent(name, blueprint string) error {
	return fmt.Errorf("environment %q has no agent; deploy into it with:\n  %s deploy %s --env %s",
		name, buildinfo.BinaryName, blueprint, name)
}

func errBlueprintRequired() error {
	return fmt.Errorf("name a blueprint, or run this in a project directory with an astropods.yml")
}

func errAgentTargetAmbiguous(target string, matches []string) error {
	return fmt.Errorf("%q matches %d agents; pick one with --id, or with --blueprint and --env:\n  %s",
		target, len(matches), strings.Join(matches, "\n  "))
}

func msgEnvironmentCreated(name, blueprint string) string {
	return fmt.Sprintf("Created environment %q for %s. Deploy into it with:\n  %s deploy %s --env %s",
		name, blueprint, buildinfo.BinaryName, blueprint, name)
}

func msgEnvironmentRenamed(from, to string) string {
	return fmt.Sprintf("Renamed environment %q to %q", from, to)
}

func msgEnvironmentDeleted(name string) string {
	return fmt.Sprintf("Deleted environment %q and its variables and secrets", name)
}

func msgNoEnvironments(blueprint string) string {
	return fmt.Sprintf("Blueprint %s has no environments yet. Deploying it creates one.", blueprint)
}

func errBlueprintNeedsEnvironment() error {
	return fmt.Errorf("--blueprint needs --env to say which environment to use")
}

func msgOverridesAccountValue() string {
	return "overrides the account value"
}

func msgDeployed(environment string) string {
	if environment == "" {
		return "deployed"
	}
	return "deployed into environment " + environment
}

func errPrivateLinkNeedsCluster() error {
	return fmt.Errorf("--private-link needs at least one --cluster to create an endpoint on")
}

// AI Gateway (ast gateway).

func errGatewayNotEnabled(account string) error {
	return fmt.Errorf("the AI Gateway isn't turned on for %s; an admin can turn it on in Settings → AI Gateway", account)
}

func errGatewayUnavailable() error {
	return fmt.Errorf("the AI Gateway isn't available in this environment")
}

func errGatewaySetupInProgress() error {
	return fmt.Errorf("another setup for this device is already running; wait a moment and retry")
}

func errGatewayConnectIncomplete(binary string, err error) error {
	return fmt.Errorf("couldn't finish connecting this device (%w); run `%s gateway connect` again", err, binary)
}

func errGatewayRequestFailed(action string, err error) error {
	return fmt.Errorf("could not %s: %w", action, err)
}

func errGatewayForeignBaseURL(path, current string) error {
	return fmt.Errorf(
		"%s already routes Claude Code to another gateway (%s); rerun with --replace-existing to replace it",
		path, current,
	)
}

func errGatewayOtherAccount(current, wanted string) error {
	return fmt.Errorf(
		"this machine reports to %s; a machine reports to one account, so rerun with --replace-existing to switch it to %s",
		current, wanted,
	)
}

func errGatewayKeyNotFound(key string) error {
	return fmt.Errorf("no device key matches %q; run '%s gateway devices' to list them", key, buildinfo.BinaryName)
}

func errGatewayKeyAmbiguous(key string, n int) error {
	return fmt.Errorf("%q matches %d device keys; use more of the key prefix or the full key id", key, n)
}

func msgGatewayConnecting(account string) string {
	return fmt.Sprintf("Connecting this machine to the AI Gateway for %s…", account)
}

func msgGatewayConfirmForeignBaseURL(path, current string) (title, description string) {
	return fmt.Sprintf("%s already routes Claude Code to another gateway. Replace it?", path),
		fmt.Sprintf("It points at %s. That gateway will stop receiving Claude Code traffic from this machine.", current)
}

func msgGatewayConfirmOtherAccount(current, wanted string) (title, description string) {
	return fmt.Sprintf("Switch this machine from %s to %s?", current, wanted),
		fmt.Sprintf("A machine reports to one account. Its usage will appear in %s from now on.", wanted)
}

func msgGatewayConnected(account, binary string) string {
	return fmt.Sprintf(
		"Claude Code keeps your current login and billing. Your usage now appears in %s's Insights.\n"+
			"Send any prompt in Claude Code, then run `%s gateway status` to confirm.",
		account, binary,
	)
}

func msgGatewayNotConnected(binary string) string {
	return fmt.Sprintf("This machine isn't connected to an AI Gateway. Run `%s gateway connect` to connect it.", binary)
}

func msgGatewaySwitchRevokeFailed(account, prefix, binary string, err error) string {
	return fmt.Sprintf(
		"! This device's old key on %s could not be revoked (%v).\n  Revoke it with `%s gateway revoke %s` while signed in to %s.",
		account, err, binary, prefix, account,
	)
}

func msgGatewayDisconnectRevokeFailed(prefix, binary string, err error) string {
	return fmt.Sprintf(
		"! Settings restored, but the key could not be revoked (%v).\n  Retry with `%s gateway revoke %s`.",
		err, binary, prefix,
	)
}

func msgGatewayRevokedThisDevice(binary string) string {
	return fmt.Sprintf("That was this machine's key. Run `%s gateway disconnect` to also remove it from your Claude Code settings.", binary)
}

func msgGatewayStatusConnected(account, device, prefix, lastUsed string) string {
	return fmt.Sprintf("AI Gateway: connected (%s)\n\n  This device   %s · %s… · last used %s", account, device, prefix, lastUsed)
}

func msgGatewayStatusUnreachable(account string, err error) string {
	return fmt.Sprintf("AI Gateway: connected to %s (could not reach the server: %v)\n", account, err)
}

func msgGatewayStatusKeyGone(account, binary string) string {
	return fmt.Sprintf("AI Gateway: this device's key no longer exists in %s. Run `%s gateway connect` to set it up again.\n", account, binary)
}

func msgGatewayStatusCollectionOff(account, binary string) string {
	return fmt.Sprintf("  ! %s turned off the AI Gateway, so it no longer collects this device's usage. Claude Code still routes through it until you run `%s gateway disconnect`.", account, binary)
}

func msgGatewayStatusRevoked(when, binary string) string {
	return fmt.Sprintf("AI Gateway: disconnected. This device's key was revoked %s. Run `%s gateway connect` to set it up again.\n", when, binary)
}

func msgGatewayStatusNoRouting(binary string) string {
	return fmt.Sprintf("  Routing       not set, so Claude Code talks to Anthropic directly. Run `%s gateway connect`.", binary)
}

func msgGatewayStatusOverridden(layer string) string {
	return fmt.Sprintf("  ! %s points somewhere else, so Claude Code here bypasses the gateway.", layer)
}

func msgGatewayStatusShellExport(key, value string) string {
	return fmt.Sprintf("  ! Your shell exports %s=%s, which may override the settings above.", key, value)
}

func msgGatewayStatusSettingsMissing(binary string) string {
	return fmt.Sprintf("  ! Your Claude Code settings no longer hold what connect wrote for this device. Run `%s gateway connect` to repair them.", binary)
}

func msgGatewayConnectTarget(device, goos, goarch, settingsPath string) string {
	return fmt.Sprintf("  Device     %s (%s %s)\n  Settings   %s\n", device, goos, goarch, settingsPath)
}

func msgGatewayKeyIssued(prefix string) string {
	return fmt.Sprintf("✓ Issued a key for this device (%s…)", prefix)
}

func msgGatewaySettingsUpdated(path string) string {
	return fmt.Sprintf("✓ Updated %s", path)
}

func msgGatewaySettingWritten(key, label string) string {
	return fmt.Sprintf("    %-26s %s", key, label)
}

func msgGatewaySettingHidden() string {
	return "(set)"
}

func msgGatewaySettingsRestored(path string) string {
	return fmt.Sprintf("✓ Restored %s to how it was before connect", path)
}

func msgGatewaySettingKept(key string) string {
	return fmt.Sprintf("  %s changed after connect, so it was left as it is", key)
}

func msgGatewayThisDeviceKeyRevoked(prefix string) string {
	return fmt.Sprintf("✓ Revoked this device's key (%s…)", prefix)
}

func msgGatewayNoDevices(account string) string {
	return fmt.Sprintf("No devices are connected to %s's AI Gateway.", account)
}

func msgGatewayDeviceKeyRevoked(device, prefix string) string {
	return fmt.Sprintf("✓ Revoked %s's key (%s…)", device, prefix)
}

func msgGatewayStatusRouting(url, setBy string, alsoIn []string) string {
	line := fmt.Sprintf("  Routing       %s\n  Set by        %s", url, setBy)
	if len(alsoIn) > 0 {
		line += ", also in " + strings.Join(alsoIn, ", ")
	}
	return line
}

func msgGatewaySettingsScope(scope claudesettings.Scope) string {
	switch scope {
	case claudesettings.ScopeManaged:
		return "managed settings (your organization)"
	case claudesettings.ScopeProjectLocal:
		return "this project's local settings"
	case claudesettings.ScopeProject:
		return "this project's shared settings"
	}
	return "your user settings"
}

// AI Gateway administration (ast gateway policy, tools, exclusions, profile).

func errGatewayRequestRejected(action, message string) error {
	return fmt.Errorf("could not %s: %s", action, message)
}

func errGatewayPolicyNoChange() error {
	return fmt.Errorf("nothing to change; pass at least one of --enabled, --billing, --collect-prompts, or --collect-tool-inputs")
}

func errGatewayUnknownBilling(value string, valid []string) error {
	return fmt.Errorf("unknown billing %q; use %s", value, strings.Join(valid, " or "))
}

func errGatewayBillingSwitchNeedsYes(provider, account string) error {
	return fmt.Errorf("switching %s in %s to subscription billing signs out everyone who signed in through Astropods; rerun with --yes to confirm", provider, account)
}

func msgGatewayConfirmBillingSwitch(provider, account string) (title, description string) {
	return fmt.Sprintf("Switch %s in %s to subscription billing?", provider, account),
		"Everyone who signed in through Astropods is signed out. Each developer then uses their own login and plan."
}

func errGatewayUnknownProvider(id string, valid []string) error {
	if len(valid) == 0 {
		return fmt.Errorf("unknown provider %q; the AI Gateway has no providers in this environment", id)
	}
	return fmt.Errorf("unknown provider %q; available providers: %s", id, strings.Join(valid, ", "))
}

func errGatewayUnknownTool(id, provider string, valid []string) error {
	return fmt.Errorf("unknown tool %q for %s; available tools: %s", id, provider, strings.Join(valid, ", "))
}

func errGatewayEmptyEmail() error {
	return fmt.Errorf("an email can't be empty")
}

func errGatewayUnknownProfileFormat(format string, valid []string) error {
	return fmt.Errorf("unknown profile format %q; use %s", format, strings.Join(valid, ", "))
}

func errGatewayProfileExists(path string) error {
	return fmt.Errorf("%s already exists; pass --force to replace it, or -o to write somewhere else", path)
}

func errGatewayProfileDownloadFailed(err error) error {
	return fmt.Errorf("could not save the device profile: %w", err)
}

func msgGatewayPolicyHeading(provider, account string) string {
	return fmt.Sprintf("AI Gateway policy for %s in %s", provider, account)
}

func msgGatewayOnOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func msgGatewayCollected(on bool) string {
	if on {
		return "collected"
	}
	return "not collected"
}

func msgGatewayYesNo(on bool) string {
	if on {
		return "yes"
	}
	return "no"
}

func msgGatewayToolNames(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func msgGatewayPolicySaved(provider, account string) string {
	return fmt.Sprintf("✓ Saved the AI Gateway policy for %s in %s", provider, account)
}

func msgGatewayToolNotInProfile(name, billing string) string {
	return fmt.Sprintf("! %s doesn't work with %s billing, so the device profile leaves it out until billing changes.", name, billing)
}

func msgGatewayToolChanged(name string, enabled bool) string {
	if enabled {
		return fmt.Sprintf("✓ Enabled %s", name)
	}
	return fmt.Sprintf("✓ Disabled %s", name)
}

func msgGatewayToolAlready(name string, enabled bool) string {
	if enabled {
		return fmt.Sprintf("%s is already enabled", name)
	}
	return fmt.Sprintf("%s is already disabled", name)
}

func msgGatewayNoExclusions(account string) string {
	return fmt.Sprintf("No one in %s is excluded from prompt and tool call collection.", account)
}

func msgGatewayExclusionChanged(email string, added bool) string {
	if added {
		return fmt.Sprintf("✓ Excluded %s", email)
	}
	return fmt.Sprintf("✓ Removed the exclusion for %s", email)
}

func msgGatewayExclusionAlready(email string, added bool) string {
	if added {
		return fmt.Sprintf("%s is already excluded", email)
	}
	return fmt.Sprintf("%s isn't excluded", email)
}

func msgGatewayProfileSaved(path string) string {
	return fmt.Sprintf("✓ Saved the device profile to %s\nDeploy it to your devices with your device management tool.", path)
}

func msgMCPServing(tools int, account string) string {
	if account == "" {
		return fmt.Sprintf("%s mcp: serving %d tools on stdio; not logged in, run '%s login' first", buildinfo.BinaryName, tools, buildinfo.BinaryName)
	}
	return fmt.Sprintf("%s mcp: serving %d tools on stdio for account %s", buildinfo.BinaryName, tools, account)
}

func msgMCPInstructions(account string) string {
	scope := "the user's current account"
	if account != "" {
		scope = "account " + account
	}
	return fmt.Sprintf("Each tool runs one %[1]s command as the signed-in user, in %[2]s. "+
		"Tools that read a project's astropods.yml or EVALUATION.yaml run in the directory given by their dir argument. Without dir, they run in the directory this server started in. "+
		"Tools return JSON when the command supports it. "+
		"A command that would prompt fails instead, so pass every value as an input. "+
		"If a tool says the user is not logged in, ask them to run '%[1]s login' in a terminal.", buildinfo.BinaryName, scope)
}

func msgMCPPositionalDescription(name string) string {
	return fmt.Sprintf("Positional argument <%s>", name)
}

func msgMCPDirDescription() string {
	return "Working directory for the command. Defaults to the MCP server's working directory."
}

func msgMCPTimeout(tool string, timeout time.Duration) string {
	return fmt.Sprintf("%s did not finish within %s and was stopped", tool, timeout)
}

func msgMCPNoOutput() string {
	return "The command finished with no output."
}

func errMCPUnknownInput(name string) error {
	return fmt.Errorf("unknown input %q; see this tool's input schema for the inputs it takes", name)
}

func errMCPInputAboveMax(name string, maxValue int) error {
	return fmt.Errorf("input %q must be at most %d", name, maxValue)
}

func errMCPInputType(name, want string) error {
	return fmt.Errorf("input %q must be %s", name, want)
}

func errMCPMissingInput(name string) error {
	return fmt.Errorf("input %q is required", name)
}

func errMCPInputNotObject() error {
	return errors.New("tool arguments must be a JSON object")
}

func errAccessInvalidSubject(iface, subject string) error {
	return fmt.Errorf("invalid --%s subject %q: expected anyone, user=<user id>, org=<account name>, or audience=<audience arn>", iface, subject)
}

func msgAccessNoGrants() string {
	return "members of the agent's account (no grants set)"
}

func errEnvRepeatNeedsDeployFile() error {
	return fmt.Errorf("--env names one environment; repeat it only with -f astropods.deploy.yml")
}

func errReadDeployFile(path string, err error) error {
	return fmt.Errorf("could not read %s: %w", path, err)
}

func errInvalidDeployFile(path string, err error) error {
	return fmt.Errorf("%s: %w", path, err)
}

func errDeployFileTakesNoName(name string) error {
	return fmt.Errorf(
		"-f deploys the blueprint in the astropods.yml beside the file, so it takes no name; remove %q", name,
	)
}

func errDeployFileFlags(flags []string) error {
	return fmt.Errorf(
		"cannot use %s with -f: the deploy file sets those; change them in the file",
		strings.Join(flags, ", "),
	)
}

func errDeployFileNoSpec(dir string) error {
	return fmt.Errorf("no astropods.yml beside the deploy file in %s; -f deploys the blueprint that file names", dir)
}

func errDeployFileUnknownEnv(env, path string, available []string) error {
	return fmt.Errorf("%s has no environment %q (environments: %s)", path, env, strings.Join(available, ", "))
}

func errDeployFileSecretLiteral(variable string) error {
	return fmt.Errorf("variable %s is a secret, so the deploy file must reference it: %s: { ref: NAME }", variable, variable)
}

func errDeployFileSecretFile(variable string) error {
	return fmt.Errorf("variable %s is a secret, so the deploy file can't read it from a file; reference it instead: %s: { ref: NAME }", variable, variable)
}

func errDeployFileVariableIsDir() error {
	return errors.New("is a directory, not a file")
}

func errDeployFileFailed(failed []string, total int) error {
	return fmt.Errorf("%d of %d environments failed to deploy: %s", len(failed), total, strings.Join(failed, ", "))
}

func msgDeployFileEnvironmentFailed(env string, err error) string {
	return fmt.Sprintf("%s: %v", env, err)
}

func msgDeployFilePlan(plan deployPlan) string {
	bold := func(s string) string { return colorBold + s + colorReset }
	faint := func(s string) string { return colorDim + s + colorReset }
	changed := func(before, after string) string {
		if before == "" {
			before = "none"
		}
		return faint(before+" →") + " " + bold(after)
	}
	kept := append([]string(nil), plan.Kept...)

	type line struct{ label, value string }
	var lines []line
	switch {
	case plan.New:
		lines = append(lines, line{"Build", bold(plan.Build.After) + "  " + faint("latest registered")})
	case plan.Build.Before == plan.Build.After && plan.Latest != "":
		lines = append(lines, line{"Build", faint(plan.Build.After) + "  " + faint("kept, "+plan.Latest+" is newer: use --build "+plan.Latest)})
	case plan.Build.Before == plan.Build.After && !plan.Pinned:
		lines = append(lines, line{"Build", faint(plan.Build.After) + "  " + faint("kept, the latest build")})
	case plan.Build.Before == plan.Build.After:
		lines = append(lines, line{"Build", faint(plan.Build.After) + "  " + faint("unchanged")})
	default:
		lines = append(lines, line{"Build", changed(plan.Build.Before, plan.Build.After)})
	}
	for _, r := range plan.Rows {
		after := r.After
		if after == "" {
			after = "none"
		}
		if !plan.New && !r.NotCompared && r.Before == r.After {
			kept = append(kept, strings.TrimSpace(strings.ToLower(r.Label)+" "+r.Key))
			continue
		}
		value := bold(after)
		if !plan.New && !r.NotCompared {
			value = changed(r.Before, after)
		}
		if r.Key != "" {
			value = r.Key + "  " + value
		}
		lines = append(lines, line{r.Label, value})
	}

	var resources []deployPlanResource
	for _, r := range plan.Resources {
		if r.Before != nil && *r.Before == r.After {
			kept = append(kept, r.Name+" sizing")
			continue
		}
		resources = append(resources, r)
	}

	width := 0
	for _, l := range lines {
		width = max(width, len(l.label))
	}
	width += 3
	pad := func(s string, w int) string { return s + strings.Repeat(" ", max(w-len(s), 0)) }

	var b strings.Builder
	for _, l := range lines {
		b.WriteString("    " + pad(l.label, width) + l.value + "\n")
	}

	if len(resources) > 0 {
		cell := func(before *deployPlanSizing, get func(deployPlanSizing) string, after deployPlanSizing) (plain, styled string) {
			a := get(after)
			if a == "" {
				a = "-"
			}
			if before == nil || get(*before) == get(after) {
				if a == "-" {
					return a, faint(a)
				}
				return a, bold(a)
			}
			bv := get(*before)
			if bv == "" {
				bv = "-"
			}
			return bv + " → " + a, faint(bv+" →") + " " + bold(a)
		}
		type column struct {
			title string
			get   func(deployPlanSizing) string
		}
		columns := []column{
			{"SIZING", func(s deployPlanSizing) string { return s.Mode }},
			{"CPU", func(s deployPlanSizing) string { return s.CPU }},
			{"MEMORY", func(s deployPlanSizing) string { return s.Memory }},
		}
		optional := []column{
			{"HA", func(s deployPlanSizing) string { return s.HA }},
			{"STORAGE", func(s deployPlanSizing) string { return s.Storage }},
		}
		for _, c := range optional {
			if slices.ContainsFunc(resources, func(r deployPlanResource) bool {
				return c.get(r.After) != "" || (r.Before != nil && c.get(*r.Before) != "")
			}) {
				columns = append(columns, c)
			}
		}
		nameWidth := len("NAME")
		for _, r := range resources {
			nameWidth = max(nameWidth, len(r.Name))
		}
		widths := make([]int, len(columns))
		cells := make([][][2]string, len(resources))
		for i, r := range resources {
			cells[i] = make([][2]string, len(columns))
			for j, c := range columns {
				plain, styled := cell(r.Before, c.get, r.After)
				cells[i][j] = [2]string{plain, styled}
				widths[j] = max(widths[j], len([]rune(plain)), len(c.title))
			}
		}
		const gap = "   "
		padTo := func(plain, styled string, w int) string {
			return styled + strings.Repeat(" ", max(w-len([]rune(plain)), 0)) + gap
		}
		b.WriteString("\n    " + pad("NAME", nameWidth) + gap)
		for j, c := range columns {
			b.WriteString(padTo(c.title, c.title, widths[j]))
		}
		b.WriteString("\n")
		for i, r := range resources {
			b.WriteString("    " + pad(r.Name, nameWidth) + gap)
			for j := range columns {
				b.WriteString(padTo(cells[i][j][0], cells[i][j][1], widths[j]))
			}
			b.WriteString("\n")
		}
	}

	if len(kept) > 0 {
		heading := "Kept: "
		if plan.New {
			heading = "Defaults: "
		}
		b.WriteString("\n    " + faint(heading+strings.Join(kept, ", ")) + "\n")
	}
	return strings.Join(trimLineEnds(strings.Split(b.String(), "\n")), "\n")
}

func trimLineEnds(lines []string) []string {
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return lines
}

func msgDeployFileNothingDeployed(total int) string {
	return fmt.Sprintf("Dry run: checked %s. Nothing was deployed.", plural(total, "environment"))
}

func errSandboxAgentUnknown(err error) error {
	return newCLIError(
		"No agent to find a dev session for",
		fmt.Sprintf("Run '%s sandbox' in your agent's directory, or pass --agent.", buildinfo.BinaryName),
		err,
	)
}

func errSandboxNoDevSession(agent string) error {
	return newCLIError(
		fmt.Sprintf("You have no dev session for %s", agent),
		fmt.Sprintf("Start one with '%s dev' in another terminal, then try again.", buildinfo.BinaryName),
		nil,
	)
}

func errSandboxListFailed(err error) error {
	return newCLIError("Listing the dev session's sandboxes failed", "", err)
}

func msgSandboxNoneYet(agent string) string {
	return fmt.Sprintf("%s has no sandboxes yet. The agent creates one when it first attaches.", agent)
}

func errSandboxShellNoSandbox(agent string) error {
	return newCLIError(
		fmt.Sprintf("%s has no open sandboxes", agent),
		"Use the agent until it attaches a sandbox, then try again.",
		nil,
	)
}

func errSandboxShellWhich(names []string) error {
	return newCLIError(
		"There is more than one sandbox",
		fmt.Sprintf("Name one: '%s sandbox shell <name>'. The sandboxes are %s.", buildinfo.BinaryName, strings.Join(names, ", ")),
		nil,
	)
}

func errSandboxShellNotFound() error {
	return newCLIError(
		"The shell could not open",
		fmt.Sprintf("Check the name with '%s sandbox list', and that '%s dev' is still running.", buildinfo.BinaryName, buildinfo.BinaryName),
		nil,
	)
}

func errSandboxShellConnect(err error) error {
	return newCLIError("Connecting to the sandbox's shell failed", "", err)
}

func msgSandboxListTruncated(shown, total int) string {
	return fmt.Sprintf("Showing the %d most recent of %d sandboxes.", shown, total)
}

func errDeploymentSandboxShellNotFound() error {
	return newCLIError(
		"The shell could not open",
		fmt.Sprintf("Check the name with '%s sandbox list' and the same agent flags.", buildinfo.BinaryName),
		nil,
	)
}

func errSandboxShellForbidden() error {
	return newCLIError(
		"You can't open a shell on this agent's sandboxes",
		"Ask an account admin for operate access to the agent.",
		nil,
	)
}

func msgSandboxDeleted(name, label string) string {
	return fmt.Sprintf("Deleted sandbox %s on %s", name, label)
}

func errSandboxDeleteNotFound(name, label string) error {
	return newCLIError(
		fmt.Sprintf("%s has no sandbox named %s", label, name),
		fmt.Sprintf("Check the name with '%s sandbox list' and the same agent flags.", buildinfo.BinaryName),
		nil,
	)
}

func errInsightsDays(days int) error {
	return fmt.Errorf("--days must be 7, 14, 30, or 90, not %d", days)
}

func errInsightsLimit(max int) error {
	return fmt.Errorf("--limit must be from 1 to %d", max)
}

func errInsightsOffset() error {
	return fmt.Errorf("--offset must not be negative")
}

func errInsightsNoRange(days int) error {
	return fmt.Errorf("the server returned no %d-day Insights range", days)
}

func errInsightsForbidden(account string) error {
	return newCLIError(
		fmt.Sprintf("You can't read Insights for %q", account),
		"Ask an account admin for access to Insights.",
		nil,
	)
}

func msgInsightsWindow(days int, from, to string) string {
	if from == "" || to == "" {
		return fmt.Sprintf("Last %d complete days", days)
	}
	return fmt.Sprintf("Last %d complete days, %s to %s", days, from, to)
}

// msgInsightsChange is the change from the period before, or "" when the
// server reports none.
func msgInsightsChange(pct *float64) string {
	if pct == nil {
		return ""
	}
	return fmt.Sprintf("  (%+.0f%% from the period before)", *pct)
}

func msgInsightsNoSpend() string {
	return "No spend in this period."
}

func msgInsightsDailyTopFive() string {
	return "Shows the five agents that spent the most in the period, as on the Insights chart."
}

func msgInsightsMore(shown, total int) string {
	return fmt.Sprintf("Showing %d of %d. Use --offset %d for the next page.", shown, total, shown)
}

// msgPushSuccess is the summary after a push: what was pushed, where to view
// it, and the command that deploys it.
func msgPushSuccess(name, build, visibility, url, deployCommand string) string {
	bold := func(s string) string { return colorBold + s + colorReset }
	var b strings.Builder
	fmt.Fprintf(&b, "\n%s✓%s Pushed %s\n\n", colorGreen, colorReset, bold(name))
	rows := [][2]string{{"Build", build}}
	if visibility != "" {
		rows = append(rows, [2]string{"Visibility", visibility})
	}
	rows = append(rows, [2]string{"View", url})
	for _, r := range rows {
		fmt.Fprintf(&b, "    %-13s%s\n", r[0], bold(r[1]))
	}
	fmt.Fprintf(&b, "\n    %sDeploy it:%s  %s\n\n", colorDim, colorReset, deployCommand)
	return b.String()
}

// msgNoLogsFound names the window as "the last" w.Last when it has one, else by its ends.
func msgNoLogsFound(w logWindow) string {
	if w.Last == 0 {
		return fmt.Sprintf("No logs found from %s to %s. Widen the window with --since.", formatLogTime(w.Start), formatLogEnd(w.End))
	}
	window := w.Last
	if window >= 24*time.Hour {
		return fmt.Sprintf("No logs found in the last %s.", formatLogWindow(window))
	}
	if window >= 2*time.Hour {
		return fmt.Sprintf("No logs found in the last %s. Widen the window with --since.", formatLogWindow(window))
	}
	return fmt.Sprintf("No logs found in the last %s. Widen the window with --since, for example --since 2h.", formatLogWindow(window))
}

// formatLogWindow drops the zero units Duration.String adds ("15m0s" becomes "15m") and writes whole days as days.
func formatLogWindow(window time.Duration) string {
	if window >= 24*time.Hour && window%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", window/(24*time.Hour))
	}
	s := window.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func msgTelemetryNotice(binary string) string {
	return "Notice: Astropods collects anonymous usage data to improve the CLI.\nRun `" + binary + " settings update --telemetry off` to opt out.\n"
}

// formatLogTime writes a time in the format --until and the server read.
func formatLogTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// formatLogEnd writes a window's end, which is now when --until is unset.
func formatLogEnd(until time.Time) string {
	if until.IsZero() {
		return "now"
	}
	return formatLogTime(until)
}

// msgLogsCapped names the window as "the last" w.Last when it has one, else by its ends.
// At the most --limit allows, it points to --until instead of a higher limit.
func msgLogsCapped(lines int, w logWindow, atMax bool) string {
	hint := "Raise --limit to read more."
	if atMax {
		hint = "To read older lines, narrow the window with --since and --until."
	}
	if w.Last != 0 {
		return fmt.Sprintf("Showed the newest %d lines, so older lines in the last %s may be missing. %s", lines, formatLogWindow(w.Last), hint)
	}
	return fmt.Sprintf("Showed the newest %d lines before %s, so older lines since %s may be missing. %s", lines, formatLogEnd(w.End), formatLogTime(w.Start), hint)
}

func msgNoLogsInPodLog() string {
	return "No logs found in the window. This cluster keeps only the pod's current log."
}

func msgLogsLimitUsage(maxLines int) string {
	return fmt.Sprintf("How many of the newest lines to print, up to %d", maxLines)
}

func msgLogsCannotPage(lines int) string {
	return fmt.Sprintf("Showed the newest %d lines. This cluster keeps only the pod's current log, so older lines can't be read.", lines)
}

func msgLogsInstantSkipped(at string) string {
	return fmt.Sprintf("Some lines at %s are missing: more lines share that instant than one read returns.", at)
}

func msgNoLogsServerCannotPage() string {
	return "No logs found in the window among the newest lines this server returned. It can't page logs, so older lines can't be read."
}

func msgNoLogsRaiseLimit() string {
	return "No logs found in the window among the newest lines this server returned. Raise --limit to read further back."
}

func msgLogsServerCannotPage(lines int) string {
	return fmt.Sprintf("Showed the newest %d lines. This server can't page logs, so older lines can't be read.", lines)
}

func msgMCPDescriptionWithDefault(usage, def string) string {
	return fmt.Sprintf("%s. Default %s; omit it to use the default.", strings.TrimSuffix(usage, "."), def)
}

func errLogsStoppedEarly(lines int, err error) error {
	return fmt.Errorf("stopped after the newest %d lines, so older lines in the window are missing: %w", lines, err)
}

func errLogsNoProgress(pages int) error {
	return fmt.Errorf("the server returned %d pages of logs in a row with no lines, so the CLI stopped; please report this", pages)
}

func errLogsPagingStalled() error {
	return errors.New("the server's logs cursor stopped moving back, so the CLI stopped; please report this")
}

func errLogsServerStoppedPaging() error {
	return errors.New("the server stopped paging partway through, which happens while it's being updated; try again in a few minutes")
}

func errLogsLimitWithTail() error {
	return errors.New("--limit cannot be used with --tail, which streams every new line")
}

func errLogsLimitOutOfRange(limit, maxLines int) error {
	return fmt.Errorf("--limit must be from 1 to %d, got %d", maxLines, limit)
}

func errLogTimeInvalid(flag, value string) error {
	return fmt.Errorf("--%s %q is neither a duration such as 2h or 7d nor an RFC3339 timestamp such as 2026-01-02T15:04:05Z", flag, value)
}

func errLogsUntilNegative(ago time.Duration) error {
	return fmt.Errorf("--until must not be a negative duration, got %s", formatLogWindow(ago))
}

func errLogsUntilWithTail() error {
	return errors.New("--until cannot be used with --tail, which streams from now")
}

func errLogsUntilNotAfterSince(start, until time.Time) error {
	return fmt.Errorf("--until %s is not after --since %s. Use an earlier --since, or omit it to read the %s before --until", formatLogTime(until), formatLogTime(start), formatLogWindow(agentLogsDefaultWindow))
}

func errLogsUntilInFuture(until time.Time) error {
	return fmt.Errorf("--until %s is in the future, so the %s before it holds no logs yet", formatLogTime(until), formatLogWindow(agentLogsDefaultWindow))
}

func errLogsSinceInFuture(start time.Time) error {
	return fmt.Errorf("--since %s is in the future", formatLogTime(start))
}

func errInvalidDuration(value string) error {
	return fmt.Errorf("invalid duration %q: use a number with a unit such as 90m, 2h, or 7d", value)
}

func errLogsSinceNotPositive(since time.Duration) error {
	return fmt.Errorf("--since must be a positive duration, got %s", formatLogWindow(since))
}

func errLogsSinceTooShort(since time.Duration) error {
	return fmt.Errorf("--since must be at least 1s, got %s", formatLogWindow(since))
}

func errLogsSinceWithTail() error {
	return errors.New("--since cannot be used with --tail, which streams from now")
}

func errAgentExists(name, account string) error {
	return fmt.Errorf("the name %q isn't available in account %q", name, account)
}

func errAgentHasBlueprint(name string) error {
	return fmt.Errorf("agent %q has a blueprint, and its traces belong to its deployments: use --name %s instead of --agent", name, name)
}

func errExternalAgentNotFound(name, account string) error {
	return fmt.Errorf("no agent %q found in account %q, or you cannot edit it", name, account)
}

func errAgentKeyNotFound(keyID, agent string) error {
	return fmt.Errorf("no ingest key %q found for agent %q", keyID, agent)
}

func msgAgentCreated(name, uid string) string {
	return fmt.Sprintf("Created agent %s (uid %s).", name, uid)
}

func msgAgentNoKeys(agent string) string {
	return fmt.Sprintf("No ingest keys for %s. Mint one with `%s agent keys create %s <key-name>`.", agent, buildinfo.BinaryName, agent)
}

func msgAgentKeyCreated(name, id string) string {
	return fmt.Sprintf("Created key %s (%s). It is shown once. Set these where the agent runs:", name, id)
}

func msgAgentKeyRevoked(keyID string) string {
	return fmt.Sprintf("Revoked key %s.", keyID)
}
