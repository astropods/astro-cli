package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/fatih/color"
	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/envvar"
	"github.com/astropods/astro-cli/internal/theme"
	"github.com/astropods/astro-cli/internal/tui"
)

// accountNewStorage is the storage constructor used by account commands. Overridable in tests.
var accountNewStorage = func() *auth.Storage { return auth.NewStorage(buildinfo.BinaryName) }

// accountServerURLOverride is set in tests to redirect API calls to a test server.
var accountServerURLOverride string

func accountBaseURL() string {
	if accountServerURLOverride != "" {
		return strings.TrimSuffix(accountServerURLOverride, "/")
	}
	return strings.TrimSuffix(buildinfo.DefaultServerURL, "/")
}

var accountCmd = &cobra.Command{
	Use:   "account",
	Short: "Manage accounts",
	Long:  "List accounts you belong to and switch the active account.",
	Args:  cobra.NoArgs,
	RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
}

var accountListCmd = &cobra.Command{
	Use:   "list",
	Short: "List accounts you belong to",
	Args:  cobra.NoArgs,
	RunE:  runAccountList,
}

var accountSwitchCmd = &cobra.Command{
	Use:   "switch [name]",
	Short: "Set the active account",
	Long: `Set the active account. All commands that operate on platform resources
(blueprints, agents, secrets) will be scoped to this account.

If no name is given, an interactive selector is shown. Use - to switch back
to the previously active account.`,
	Args: cobra.RangeArgs(0, 1),
	RunE: runAccountSwitch,
}

var accountTokenCmd = &cobra.Command{
	Use:   "token",
	Short: "Print an API token scoped to the active account",
	Long: `Print an access token scoped to the active account.

The token is scoped to that account's organization, so it carries the
permissions you hold there.`,
	Args: cobra.NoArgs,
	RunE: runAccountToken,
}

func init() {
	accountListCmd.Flags().Bool("json", false, "Print raw JSON output")
	accountCmd.AddCommand(accountListCmd)
	accountCmd.AddCommand(accountSwitchCmd)
	if buildinfo.BuildType == buildinfo.BuildTypeDev {
		accountCmd.AddCommand(accountTokenCmd)
	}
	rootCmd.AddCommand(accountCmd)
}

func runAccountList(cmd *cobra.Command, args []string) error {
	storage := accountNewStorage()

	accounts, err := accountsForSelection(cmd.Context(), storage)
	if err != nil {
		return err
	}

	currentAccount, err := storage.GetCurrentAccount()
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		entries := make([]accountListEntry, 0, len(accounts))
		for _, a := range accounts {
			entries = append(entries, accountListEntry{
				Name:        a.Name,
				DisplayName: a.DisplayName,
				Type:        a.Type,
				Current:     a.Name == currentAccount,
			})
		}
		return writeJSON(w, entries)
	}

	green := color.New(color.FgGreen)
	cyan := color.New(theme.PrimaryFatihAttr)

	labels := make([]string, len(accounts))
	width := 0
	for i, a := range accounts {
		labels[i] = a.Name
		if a.Type == "personal" {
			labels[i] = fmt.Sprintf("%s (personal)", a.Name)
		}
		width = max(width, len(labels[i]))
	}

	for i, a := range accounts {
		name := labels[i]
		if displayName := accountDisplayName(a); displayName != "" {
			name = fmt.Sprintf("%-*s  %s", width, name, displayName)
		}

		if a.Name == currentAccount {
			green.Fprint(w, "✓ ")  //nolint:errcheck,gosec
			cyan.Fprintln(w, name) //nolint:errcheck,gosec
		} else {
			fmt.Fprintf(w, "  %s\n", name) //nolint:errcheck,gosec
		}
	}

	return nil
}

func runAccountSwitch(cmd *cobra.Command, args []string) error {
	if auth.UsesMachineCredentials() {
		return errNeedsPerson("account switch")
	}
	storage := accountNewStorage()
	w := cmd.OutOrStdout()
	green := color.New(color.FgGreen)

	name := ""
	if len(args) == 1 {
		name = args[0]
	}

	if name == "" {
		var err error
		name, err = selectAccountInteractive(cmd.Context(), storage)
		if err != nil {
			if errors.Is(err, tui.ErrCanceled) {
				printCanceled(w)
				return nil
			}
			return err
		}
	}

	if name == "-" {
		switched, err := storage.SwitchToPreviousAccount()
		if err != nil {
			return err
		}
		green.Fprint(w, "✓ ")                                //nolint:errcheck,gosec
		fmt.Fprintf(w, "Switched to account %q\n", switched) //nolint:errcheck,gosec
		return nil
	}

	refreshAccountsIfMissing(cmd.Context(), storage, name)
	if err := storage.SetCurrentAccount(name); err != nil {
		return err
	}

	green.Fprint(w, "✓ ")                            //nolint:errcheck,gosec
	fmt.Fprintf(w, "Switched to account %q\n", name) //nolint:errcheck,gosec
	return nil
}

// refreshAccounts fetches and persists the live account list, refreshing the
// access token first if it's close to expiry.
func refreshAccounts(ctx context.Context, storage *auth.Storage) ([]auth.StoredAccount, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	token, err := auth.NewTokenManager(buildinfo.BinaryName).GetValidAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := fetchUserAccounts(accountBaseURL(), token)
	if err != nil {
		return nil, err
	}
	if err := storage.SetAccounts(accounts); err != nil {
		return nil, err
	}
	return accounts, nil
}

// Best-effort: a failed refresh falls through to SetCurrentAccount's own error.
func refreshAccountsIfMissing(ctx context.Context, storage *auth.Storage, name string) {
	profile, err := storage.GetCurrentProfile()
	if err != nil || auth.HasAccount(profile.Accounts, name) {
		return
	}
	_, _ = refreshAccounts(ctx, storage)
}

// Unlike refreshAccountsIfMissing, always refreshes, falling back to the cache on failure.
func accountsForSelection(ctx context.Context, storage *auth.Storage) ([]auth.StoredAccount, error) {
	profile, err := storage.GetCurrentProfile()
	if err != nil {
		return nil, errAccountNotLoggedIn()
	}
	if accounts, err := refreshAccounts(ctx, storage); err == nil {
		return accounts, nil
	}
	return profile.Accounts, nil
}

func runAccountToken(cmd *cobra.Command, args []string) error {
	at, err := getCurrentAccountToken(cmd.Context())
	if err != nil {
		return err
	}

	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{
		"account":    at.Account,
		"token":      at.Token,
		"expires_at": at.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

type accountListEntry struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Type        string `json:"type"`
	Current     bool   `json:"current"`
}

// accountDisplayName is the name the dashboard shows, or empty when it adds
// nothing to the account name.
func accountDisplayName(a auth.StoredAccount) string {
	if a.DisplayName == a.Name {
		return ""
	}
	return a.DisplayName
}

// accountLabel names an account for display, with its dashboard name when it
// differs. Accounts cached before display names were stored show the name alone.
func accountLabel(accounts []auth.StoredAccount, name string) string {
	for _, a := range accounts {
		if a.Name == name {
			if displayName := accountDisplayName(a); displayName != "" {
				return fmt.Sprintf("%s (%s)", name, displayName)
			}
			break
		}
	}
	return name
}

// AccountToken holds the resolved account name, its scoped API token, and expiry.
type AccountToken struct {
	Account   string
	Token     string
	ExpiresAt time.Time
}

func getCurrentAccountToken(ctx context.Context) (AccountToken, error) {
	if account, err := envTokenModeAccount(ctx); err != nil || account != "" {
		return envTokenAccountToken(account, err)
	}
	if auth.UsesMachineCredentials() {
		return machineAccountToken(ctx)
	}
	account, err := accountNewStorage().GetCurrentAccount()
	if err != nil {
		return AccountToken{}, errAccountNotLoggedIn()
	}
	token, err := getAccountToken(ctx, account)
	if err != nil {
		return AccountToken{}, err
	}
	expiresAt, _ := auth.ParseJWTExpiry(token)
	return AccountToken{Account: account, Token: token, ExpiresAt: expiresAt}, nil
}

func getAccountToken(ctx context.Context, account string) (string, error) {
	return accountToken(ctx, account, false)
}

func forceAccountToken(ctx context.Context, account string) (string, error) {
	return accountToken(ctx, account, true)
}

func accountOrgID(accounts []auth.StoredAccount, account string) string {
	for _, a := range accounts {
		if strings.EqualFold(a.Name, account) {
			return a.OrganizationID
		}
	}
	return ""
}

func accountToken(ctx context.Context, account string, force bool) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if account, err := envTokenModeAccount(ctx); err != nil {
		return "", err
	} else if account != "" {
		return auth.GetEnvAccessToken(), nil
	}
	if auth.UsesMachineCredentials() {
		return machineToken(ctx, force)
	}
	storage := accountNewStorage()
	profile, err := storage.GetCurrentProfile()
	if err != nil {
		return "", errAccountNotLoggedIn()
	}
	orgID := accountOrgID(profile.Accounts, account)
	tokenManager := auth.NewTokenManager(buildinfo.BinaryName)
	var token string
	switch {
	case orgID != "" && force:
		token, err = tokenManager.ForceRefreshOrgScopedAccessToken(ctx, orgID)
	case orgID != "":
		token, err = tokenManager.GetOrgScopedAccessToken(ctx, orgID)
	case force:
		token, err = tokenManager.ForceRefreshAccessToken(ctx)
	default:
		token, err = tokenManager.GetValidAccessToken(ctx)
	}
	if err != nil {
		return "", authFailure(err)
	}
	return token, nil
}

func authFailure(err error) error {
	var ce *cliError
	switch {
	case errors.As(err, &ce):
		return err
	case auth.IsSessionEnded(err):
		return errAuthSessionEnded(err)
	case errors.Is(err, auth.ErrNoRefreshToken):
		return errAuthNoRefreshToken(err)
	default:
		return errAuthFailed(err)
	}
}

func selectAccountInteractive(ctx context.Context, storage *auth.Storage) (string, error) {
	accounts, err := accountsForSelection(ctx, storage)
	if err != nil {
		return "", err
	}

	currentAccount, _ := storage.GetCurrentAccount()

	options := make([]huh.Option[string], 0, len(accounts))
	for _, a := range accounts {
		label := a.Name
		if a.Type == "personal" {
			label = fmt.Sprintf("%s (personal)", a.Name)
		}
		if a.Name == currentAccount {
			label = fmt.Sprintf("%s ✓", label)
		}
		options = append(options, huh.NewOption(label, a.Name))
	}

	var selected string
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Select account").
				Options(options...).
				Value(&selected),
		),
	)
	if err := runForm(form); err != nil {
		return "", err
	}
	return selected, nil
}

var (
	machineAccountMu sync.Mutex
	machineAccount   string
)

// machineAccountToken resolves the account an app is bound to from GET /api/v1/me.
func machineAccountToken(ctx context.Context) (AccountToken, error) {
	token, err := machineToken(ctx, false)
	if err != nil {
		return AccountToken{}, err
	}
	machineAccountMu.Lock()
	defer machineAccountMu.Unlock()
	if machineAccount == "" {
		accounts, err := fetchUserAccounts(accountBaseURL(), token)
		if err != nil {
			return AccountToken{}, errMachineAccountLookup(err)
		}
		if len(accounts) != 1 {
			return AccountToken{}, errMachineAccountLookup(fmt.Errorf("expected one account, got %d", len(accounts)))
		}
		machineAccount = accounts[0].Name
	}
	if override := strings.TrimSpace(os.Getenv(envvar.Account)); override != "" && !strings.EqualFold(override, machineAccount) {
		return AccountToken{}, errMachineAccountMismatch(override, machineAccount)
	}
	expiresAt, _ := auth.ParseJWTExpiry(token)
	return AccountToken{Account: machineAccount, Token: token, ExpiresAt: expiresAt}, nil
}

func machineToken(ctx context.Context, force bool) (string, error) {
	tokenManager := auth.NewTokenManager(buildinfo.BinaryName)
	var token string
	var err error
	if force {
		token, err = tokenManager.ForceRefreshAccessToken(ctx)
	} else {
		token, err = tokenManager.GetValidAccessToken(ctx)
	}
	if err != nil {
		return "", errMachineAuthFailed(err)
	}
	return token, nil
}

var (
	envTokenMu       sync.Mutex
	envTokenResolved bool
	envTokenAccount  string
	envTokenErr      error
)

// envTokenModeAccount returns the one account an agent or app token in
// ASTRO_ACCESS_TOKEN is bound to, or "" when the variable is unset or holds a
// person's token.
func envTokenModeAccount(ctx context.Context) (string, error) {
	token := auth.GetEnvAccessToken()
	if token == "" {
		return "", nil
	}
	envTokenMu.Lock()
	defer envTokenMu.Unlock()
	if !envTokenResolved {
		envTokenAccount, envTokenErr = resolveEnvTokenAccount(ctx, token)
		envTokenResolved = true
	}
	return envTokenAccount, envTokenErr
}

// envTokenModeActive reports whether an earlier envTokenModeAccount found an
// agent or app token. It never calls the server.
func envTokenModeActive() bool {
	envTokenMu.Lock()
	defer envTokenMu.Unlock()
	return envTokenResolved && envTokenAccount != ""
}

// A /me failure, a 401 included, leaves a person's token on today's path. An
// agent's token fails instead, so it never falls back to the saved profile.
func resolveEnvTokenAccount(ctx context.Context, token string) (string, error) {
	me, status, err := fetchMe(ctx, accountBaseURL(), token)
	if status == http.StatusUnauthorized && auth.LooksLikeAgentToken(token) {
		return "", errEnvTokenExpired(err)
	}
	if err == nil && !me.Delegated && auth.LooksLikeAgentToken(token) {
		err = errors.New("the server did not recognize the agent token")
	}
	if err != nil && auth.LooksLikeAgentToken(token) {
		return "", errEnvTokenAccountLookup(err)
	}
	if err != nil || !me.Delegated {
		return "", nil
	}
	if len(me.Accounts) != 1 {
		return "", errEnvTokenAccountLookup(fmt.Errorf("expected one account, got %d", len(me.Accounts)))
	}
	return me.Accounts[0].Name, nil
}

func envTokenAccountToken(account string, err error) (AccountToken, error) {
	if err != nil {
		return AccountToken{}, err
	}
	if override := strings.TrimSpace(os.Getenv(envvar.Account)); override != "" && !strings.EqualFold(override, account) {
		return AccountToken{}, errEnvTokenAccountMismatch(override, account)
	}
	token := auth.GetEnvAccessToken()
	expiresAt, _ := auth.ParseJWTExpiry(token)
	return AccountToken{Account: account, Token: token, ExpiresAt: expiresAt}, nil
}

// apiResponseError is the error for a non-2xx response. In env-token mode a
// 401 means the token expired, since the CLI can't renew it.
func apiResponseError(status int, body []byte) error {
	apiErr := newAPIError(status, body)
	if status == http.StatusUnauthorized && envTokenModeActive() {
		return errEnvTokenExpired(apiErr)
	}
	return apiErr
}

func isEnvTokenExpired(err error) bool {
	var apiErr *apiError
	return envTokenModeActive() && errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized
}
