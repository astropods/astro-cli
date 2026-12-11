package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/huh"
	"github.com/fatih/color"
	"github.com/pkg/browser"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/theme"
	"github.com/astropods/astro-cli/internal/tui"
)

var loginCmd = &cobra.Command{
	Use:   "login",
	Short: "Authenticate with the Astropods platform",
	Long: `Authenticate with the Astropods platform using your browser.

This command initiates the OAuth device authorization flow:
1. A verification code is displayed in your terminal
2. Your browser opens to the authentication page
3. Enter the code and sign in with your account
4. The CLI automatically receives your credentials

Credentials are stored in your system's keychain when available,
otherwise in the CLI config directory with restricted permissions.`,
	Args: cobra.NoArgs,
	RunE: runLogin,
}

var stdoutIsTerminal = func() bool {
	return term.IsTerminal(int(os.Stdout.Fd())) //nolint:gosec
}

var stdoutWidth = func() int {
	w, _, err := term.GetSize(int(os.Stdout.Fd())) //nolint:gosec
	if err != nil {
		return 0
	}
	return w
}

func init() {
	rootCmd.AddCommand(loginCmd)
	loginCmd.Flags().Bool("no-browser", false, "Don't automatically open browser")
	loginCmd.Flags().String("account", "", "Switch to this account after login")
}

// A terminal narrower than the fixed-width box wraps every row and lands the
// borders mid-word. Width 0 means stdout is not a terminal, so there is no fit.
func printVerificationCode(code string, highlight *color.Color) {
	const (
		boxTop    = "  ┌────────────────────────────────────────┐"
		boxBottom = "  └────────────────────────────────────────┘"
		label     = "Your verification code is: "
	)
	if w := stdoutWidth(); w > 0 && w < utf8.RuneCountInString(boxTop) {
		fmt.Print("  " + label)
		highlight.Println(code) //nolint:errcheck,gosec
		return
	}
	fmt.Println(boxTop)
	fmt.Print("  │  " + label)
	highlight.Printf("%-11s", code) //nolint:errcheck,gosec
	fmt.Println("│")
	fmt.Println(boxBottom)
}

func runLogin(cmd *cobra.Command, args []string) error {
	if auth.UsesMachineCredentials() {
		return errNeedsPerson("login")
	}
	noBrowser := flagBool(cmd, "no-browser")
	loginAccount := flagString(cmd, "account")
	verbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")

	// Color definitions
	cyan := color.New(theme.PrimaryFatihAttr)
	green := color.New(color.FgGreen)
	yellow := color.New(color.FgYellow, color.Bold)
	bold := color.New(color.Bold)
	dim := color.New(color.Faint)

	// Set up context with cancellation
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Handle interrupt signals
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigChan
		fmt.Println()
		yellow.Println("Login canceled.") //nolint:errcheck,gosec
		cancel()
		os.Exit(1)
	}()

	// Create auth client
	client := auth.NewClient()

	// Request device authorization
	cyan.Print("→ ") //nolint:errcheck,gosec
	fmt.Println("Initiating authentication...")
	authResp, err := client.RequestDeviceAuthorization(ctx)
	if err != nil {
		return fmt.Errorf("failed to initiate authentication: %w", err)
	}

	// Display the user code prominently
	fmt.Println()
	printVerificationCode(authResp.UserCode, yellow)
	fmt.Println()

	// Determine verification URL to display/open
	verificationURL := authResp.VerificationURIComplete
	if verificationURL == "" {
		verificationURL = authResp.VerificationURI
	}

	// Open browser if not disabled
	if !noBrowser {
		cyan.Print("→ ") //nolint:errcheck,gosec
		fmt.Print("Opening browser to: ")
		dim.Println(verificationURL) //nolint:errcheck,gosec
		if openErr := browser.OpenURL(verificationURL); openErr != nil {
			yellow.Println("  Could not open browser automatically.") //nolint:errcheck,gosec
			fmt.Print("  Please visit: ")
			bold.Println(verificationURL) //nolint:errcheck,gosec
		}
	} else {
		fmt.Print("  Please visit: ")
		bold.Println(verificationURL) //nolint:errcheck,gosec
	}

	fmt.Println()
	const arrow, waitText = "→ ", "Waiting for authentication"
	waitLine := cyan.Sprint(arrow) + waitText

	// Piped output repeats the line once per \r frame instead of redrawing, and
	// \r rewinds only the current row, so a frame wider than the terminal stacks.
	frameWidth := utf8.RuneCountInString(arrow+waitText) + len("...")
	animate := stdoutIsTerminal() && stdoutWidth() >= frameWidth
	done := make(chan struct{})
	stopped := make(chan struct{})
	if animate {
		fmt.Print(waitLine)
		go func() {
			defer close(stopped)
			dots := []string{"", ".", "..", "..."}
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				case <-time.After(500 * time.Millisecond):
					fmt.Printf("\r%s%-4s", waitLine, dots[i%len(dots)])
				}
			}
		}()
	} else {
		fmt.Println(waitLine + "...")
		close(stopped)
	}

	tokenResp, err := client.PollForTokens(ctx, authResp.DeviceCode, authResp.Interval, authResp.ExpiresIn)
	close(done)
	<-stopped
	if animate {
		fmt.Println()
	}

	if err != nil {
		return fmt.Errorf("authentication failed: %w", err)
	}

	// Store credentials
	storage := auth.NewStorage(buildinfo.BinaryName)

	var priorCurrent, priorPrevious string
	var priorAccounts []auth.StoredAccount
	var priorUserAccountName, priorUserAccountID string
	if creds, loadErr := storage.LoadCredentials(); loadErr == nil {
		if old, ok := creds.Profiles["default"]; ok && old != nil {
			priorCurrent = old.CurrentAccount
			priorPrevious = old.PreviousAccount
			priorAccounts = append([]auth.StoredAccount(nil), old.Accounts...)
			if old.User != nil {
				priorUserAccountName = old.User.AccountName
				priorUserAccountID = old.User.AccountID
			}
		}
	}

	profile := &auth.Profile{
		AccessToken:  tokenResp.AccessToken,
		RefreshToken: tokenResp.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second),
	}

	if tokenResp.User != nil {
		profile.User = &auth.StoredUser{
			ID:        tokenResp.User.ID,
			Email:     tokenResp.User.Email,
			FirstName: tokenResp.User.FirstName,
			LastName:  tokenResp.User.LastName,
		}
	}

	// Fetch user accounts from the server
	serverURL := buildinfo.DefaultServerURL
	if verbose {
		fmt.Printf("  %s GET %s\n", cyan.Sprint("→"), dim.Sprint(serverURL+"/api/v1/me")) //nolint:errcheck,gosec
	}
	accounts, fetchErr := fetchUserAccounts(serverURL, profile.AccessToken)
	accountsFetched := fetchErr == nil
	if accountsFetched && len(accounts) > 0 {
		if verbose {
			fmt.Printf("  %s accounts: %s\n", cyan.Sprint("→"), dim.Sprintf("%d found (%s)", len(accounts), accounts[0].Name)) //nolint:errcheck,gosec
		}
		profile.Accounts = accounts
		// A personal account is required for login
		personalAcct := findPersonalAccount(accounts)
		if personalAcct != nil {
			profile.User.AccountName = personalAcct.Name
			profile.User.AccountID = personalAcct.ID
		} else {
			return errLoginNoPersonalAccount(onboardingURL(serverURL))
		}
	} else if fetchErr != nil {
		if verbose {
			red := color.New(color.FgRed)
			fmt.Printf("  %s accounts: %s\n", red.Sprint("✗"), dim.Sprintf("fetch failed: %v", fetchErr)) //nolint:errcheck,gosec
		}
		mergePriorAccountsOnFetchFailure(profile, priorAccounts, priorUserAccountName, priorUserAccountID)
		if len(profile.Accounts) == 0 {
			fmt.Println()
			yellow.Println(msgLoginFinishOnboarding(onboardingURL(serverURL))) //nolint:errcheck,gosec
		}
	}

	priorHasContext := priorCurrent != "" || len(priorAccounts) > 0
	if accountsFetched && len(accounts) == 0 && priorHasContext {
		return errLoginAccountsLoadEmpty()
	}

	// If no account exists, prompt the user to claim a username now
	if accountsFetched && len(profile.Accounts) == 0 {
		fmt.Println()
		yellow.Println("  No account found. Choose a username to get started.") //nolint:errcheck,gosec
		account, claimErr := claimUsernameInteractive(serverURL, profile.AccessToken, verbose)
		switch {
		case errors.Is(claimErr, tui.ErrCanceled):
			fmt.Println()
			yellow.Println("  Username selection skipped. Visit the dashboard to choose your username before pushing.") //nolint:errcheck,gosec
		case claimErr != nil:
			fmt.Println()
			yellow.Println("  Note: Username not set. Visit the dashboard to choose your username before pushing.") //nolint:errcheck,gosec
		default:
			profile.Accounts = []auth.StoredAccount{account}
			profile.User.AccountName = account.Name
			profile.User.AccountID = account.ID
		}
	}

	if loginAccount == "" {
		if unavailable := restorePriorLoginSelection(profile, priorCurrent, priorPrevious, priorAccounts, accountsFetched); unavailable != "" {
			yellow.Print(msgLoginPriorAccountUnavailable(unavailable)) //nolint:errcheck,gosec
		}
	}

	if err := storage.SaveProfile("default", profile); err != nil {
		return fmt.Errorf("failed to save credentials: %w", err)
	}

	// Optionally switch to a specific account after login.
	activeAccount := profile.User.AccountName
	if loginAccount != "" {
		if err := storage.SetCurrentAccount(loginAccount); err != nil {
			yellow.Printf("  Warning: could not switch to account %q: %v\n", loginAccount, err) //nolint:errcheck,gosec
		} else {
			activeAccount = loginAccount
		}
	} else if acct, err := storage.GetCurrentAccount(); err == nil {
		activeAccount = acct
	}

	// Success message
	fmt.Println()
	green.Print("✓ ")                          //nolint:errcheck,gosec
	bold.Println("Authentication successful!") //nolint:errcheck,gosec
	fmt.Println()

	if profile.User != nil {
		if profile.User.FirstName != "" || profile.User.LastName != "" {
			fmt.Printf("  Logged in as: %s %s ", profile.User.FirstName, profile.User.LastName)
			dim.Printf("(%s)\n", profile.User.Email) //nolint:errcheck,gosec
		} else {
			fmt.Printf("  Logged in as: %s\n", profile.User.Email)
		}
		if activeAccount != "" {
			fmt.Printf("  Account: %s\n", activeAccount)
		}

		// List organizations the user belongs to
		var orgs []auth.StoredAccount
		for _, acct := range profile.Accounts {
			if acct.Type == "organization" {
				orgs = append(orgs, acct)
			}
		}
		if len(orgs) > 0 {
			fmt.Printf("  Organizations: ")
			for i, org := range orgs {
				if i > 0 {
					fmt.Print(", ")
				}
				fmt.Print(org.Name)
			}
			fmt.Println()
		}
	}

	return nil
}

// claimUsernameInteractive prompts the user to pick a username and creates the account.
func claimUsernameInteractive(serverURL, accessToken string, verbose bool) (auth.StoredAccount, error) {
	cyan := color.New(theme.PrimaryFatihAttr)
	dim := color.New(color.Faint)

	for {
		var username string
		form := huh.NewForm(
			huh.NewGroup(
				huh.NewInput().
					Title("Choose your username").
					Description("2-39 chars · lowercase letters, digits, hyphens · must start with a letter").
					Placeholder("your-username").
					Value(&username).
					Validate(func(v string) error {
						if err := validateUsernameLocal(v); err != nil {
							return err
						}
						if verbose {
							fmt.Printf("  %s GET %s\n", cyan.Sprint("→"), dim.Sprintf("%s/api/v1/accounts/check/%s", serverURL, v)) //nolint:errcheck,gosec
						}
						available, reason, err := checkAccountNameAvailability(serverURL, v)
						if verbose {
							if err != nil {
								red := color.New(color.FgRed)
								fmt.Printf("  %s check: %s\n", red.Sprint("✗"), dim.Sprintf("error: %v", err)) //nolint:errcheck,gosec
							} else {
								fmt.Printf("  %s check: %s\n", cyan.Sprint("→"), dim.Sprintf("available=%v reason=%q", available, reason)) //nolint:errcheck,gosec
							}
						}
						if err != nil {
							return fmt.Errorf("couldn't check availability: %w", err)
						}
						if !available {
							if reason != "" {
								return fmt.Errorf("%s", reason)
							}
							return fmt.Errorf("username is not available")
						}
						return nil
					}),
			),
		)

		if err := runForm(form); err != nil {
			return auth.StoredAccount{}, err
		}

		cyan.Print("→ ") //nolint:errcheck,gosec
		fmt.Println("Creating account...")
		if verbose {
			fmt.Printf("  %s POST %s\n", cyan.Sprint("→"), dim.Sprintf("%s/api/v1/accounts  name=%q", serverURL, username)) //nolint:errcheck,gosec
		}

		account, err := createAccount(serverURL, accessToken, username, verbose)
		if err != nil {
			fmt.Printf("  Failed to create account: %v. Please try a different username.\n", err)
			continue
		}

		return account, nil
	}
}

// validateUsernameLocal mirrors the server-side account name validation rules.
func validateUsernameLocal(name string) error {
	reserved := map[string]bool{
		"admin": true, "api": true, "auth": true, "deploy": true, "health": true,
		"login": true, "logout": true, "new": true, "onboarding": true, "operator": true,
		"register": true, "settings": true, "status": true, "support": true, "system": true,
		"www": true, "hire": true, "dev": true, "agents": true, "deployments": true,
	}

	if len(name) < 2 {
		return fmt.Errorf("must be at least 2 characters")
	}
	if len(name) > 39 {
		return fmt.Errorf("must be at most 39 characters")
	}
	if name != strings.ToLower(name) {
		return fmt.Errorf("must be lowercase")
	}
	if !unicode.IsLetter(rune(name[0])) {
		return fmt.Errorf("must start with a letter")
	}
	if name[len(name)-1] == '-' {
		return fmt.Errorf("must not end with a hyphen")
	}
	prevHyphen := false
	for _, ch := range name {
		if ch == '-' {
			if prevHyphen {
				return fmt.Errorf("must not contain consecutive hyphens")
			}
			prevHyphen = true
			continue
		}
		prevHyphen = false
		if !unicode.IsLower(ch) && !unicode.IsDigit(ch) {
			return fmt.Errorf("only lowercase letters, digits, and hyphens allowed")
		}
	}
	if reserved[name] {
		return fmt.Errorf("%q is a reserved name", name)
	}
	return nil
}

// checkAccountNameAvailability calls GET /api/v1/accounts/check/:name.
// Returns (available, reason, error).
func checkAccountNameAvailability(serverURL, name string) (bool, string, error) {
	reqURL := fmt.Sprintf("%s/api/v1/accounts/check/%s", serverURL, name)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, reqURL, nil)
	if err != nil {
		return false, "", err
	}

	resp, err := http.DefaultClient.Do(req) //nolint:gosec
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close() //nolint:errcheck,gosec

	var result struct {
		Available bool   `json:"available"`
		Reason    string `json:"reason,omitempty"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return false, "", err
	}
	return result.Available, result.Reason, nil
}

// createAccount calls POST /api/v1/accounts to create a personal account.
func createAccount(serverURL, accessToken, name string, verbose bool) (auth.StoredAccount, error) {
	cyan := color.New(theme.PrimaryFatihAttr)
	dim := color.New(color.Faint)

	body, err := json.Marshal(map[string]string{"name": name, "type": "personal"})
	if err != nil {
		return auth.StoredAccount{}, fmt.Errorf("failed to encode request: %w", err)
	}
	reqURL := fmt.Sprintf("%s/api/v1/accounts", serverURL)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, reqURL, bytes.NewReader(body))
	if err != nil {
		return auth.StoredAccount{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := http.DefaultClient.Do(req) //nolint:gosec
	if err != nil {
		return auth.StoredAccount{}, err
	}
	defer resp.Body.Close() //nolint:errcheck,gosec

	if verbose {
		fmt.Printf("  %s status: %s\n", cyan.Sprint("→"), dim.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))) //nolint:errcheck,gosec
		if resp.Request.URL.String() != reqURL {
			fmt.Printf("  %s redirected to: %s\n", cyan.Sprint("→"), dim.Sprint(resp.Request.URL.String())) //nolint:errcheck,gosec
		}
	}

	// Accept 200 or 201 as success; anything else is an error.
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		var errBody struct {
			Error   string `json:"error"`
			Details string `json:"details,omitempty"`
		}
		if jsonErr := json.NewDecoder(resp.Body).Decode(&errBody); jsonErr == nil && errBody.Error != "" {
			if errBody.Details != "" {
				return auth.StoredAccount{}, fmt.Errorf("%s: %s", errBody.Error, errBody.Details)
			}
			return auth.StoredAccount{}, fmt.Errorf("%s", errBody.Error)
		}
		return auth.StoredAccount{}, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	var result struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return auth.StoredAccount{}, err
	}
	if result.ID == "" {
		return auth.StoredAccount{}, fmt.Errorf("invalid response from server")
	}
	return auth.StoredAccount{ID: result.ID, Name: result.Name, Type: result.Type, Role: "owner"}, nil
}

// fetchUserAccounts calls GET /api/v1/me on the server to get the user's accounts.
func fetchUserAccounts(serverURL, accessToken string) ([]auth.StoredAccount, error) {
	me, status, err := fetchMe(context.Background(), serverURL, accessToken)
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return nil, fmt.Errorf("server returned status %d", status)
	}
	if err != nil {
		return nil, err
	}
	return me.Accounts, nil
}

type meResponse struct {
	// Delegated is set for an agent or app token, which /me answers with an
	// agent or app field beside the person.
	Delegated bool
	Accounts  []auth.StoredAccount
}

// fetchMe calls GET /api/v1/me. A non-2xx response returns its status with an *apiError.
func fetchMe(ctx context.Context, serverURL, accessToken string) (meResponse, int, error) {
	reqURL := fmt.Sprintf("%s/api/v1/me", serverURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return meResponse{}, -1, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := http.DefaultClient.Do(req) //nolint:gosec
	if err != nil {
		return meResponse{}, -1, err
	}
	defer resp.Body.Close() //nolint:errcheck,gosec

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return meResponse{}, resp.StatusCode, newAPIError(resp.StatusCode, body)
	}

	var result struct {
		Agent    *struct{} `json:"agent"`
		App      *struct{} `json:"app"`
		Accounts []struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			DisplayName    string `json:"display_name"`
			Type           string `json:"type"`
			Role           string `json:"role"`
			OrganizationID string `json:"workos_org_id"`
		} `json:"accounts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return meResponse{}, resp.StatusCode, err
	}

	me := meResponse{Delegated: result.Agent != nil || result.App != nil}
	for _, a := range result.Accounts {
		me.Accounts = append(me.Accounts, auth.StoredAccount{
			ID:             a.ID,
			Name:           a.Name,
			DisplayName:    a.DisplayName,
			Type:           a.Type,
			Role:           a.Role,
			OrganizationID: a.OrganizationID,
		})
	}
	return me, resp.StatusCode, nil
}

// mergePriorAccountsOnFetchFailure keeps the last known account list and personal
// account metadata when GET /api/v1/me fails so re-login does not drop org context.
func mergePriorAccountsOnFetchFailure(profile *auth.Profile, priorAccounts []auth.StoredAccount, priorUserAccountName, priorUserAccountID string) {
	if len(priorAccounts) > 0 {
		profile.Accounts = priorAccounts
	}
	if profile.User == nil {
		return
	}
	if profile.User.AccountName == "" && priorUserAccountName != "" {
		profile.User.AccountName = priorUserAccountName
		profile.User.AccountID = priorUserAccountID
		return
	}
	if profile.User.AccountName == "" {
		if personal := findPersonalAccount(priorAccounts); personal != nil {
			profile.User.AccountName = personal.Name
			profile.User.AccountID = personal.ID
		}
	}
}

// restorePriorLoginSelection reapplies the last active account after login.
// When accountsFetched is false (transient /api/v1/me failure), the prior selection
// is copied only if it exists in the stored account list (avoids orphan CurrentAccount
// without org metadata). When true, applyPriorLoginAccount validates against
// the non-empty fresh list so removed org members fall back to personal.
func restorePriorLoginSelection(profile *auth.Profile, priorCurrent, priorPrevious string, priorAccounts []auth.StoredAccount, accountsFetched bool) string {
	if priorCurrent == "" {
		return ""
	}
	if !accountsFetched {
		if !auth.HasAccount(priorAccounts, priorCurrent) {
			return ""
		}
		profile.CurrentAccount = priorCurrent
		if priorPrevious != "" && auth.HasAccount(priorAccounts, priorPrevious) {
			profile.PreviousAccount = priorPrevious
		}
		return ""
	}
	if len(profile.Accounts) == 0 {
		return ""
	}
	return applyPriorLoginAccount(profile, priorCurrent, priorPrevious)
}

// applyPriorLoginAccount restores the last active account on re-login when it still
// exists in the freshly fetched account list. Returns the prior account name when it
// is no longer available (caller may warn and fall back to personal).
func applyPriorLoginAccount(profile *auth.Profile, priorCurrent, priorPrevious string) string {
	if priorCurrent == "" {
		return ""
	}
	if !auth.HasAccount(profile.Accounts, priorCurrent) {
		return priorCurrent
	}
	profile.CurrentAccount = priorCurrent
	if priorPrevious != "" && auth.HasAccount(profile.Accounts, priorPrevious) {
		profile.PreviousAccount = priorPrevious
	}
	return ""
}

// findPersonalAccount returns the first account with type "personal", or nil.
func findPersonalAccount(accounts []auth.StoredAccount) *auth.StoredAccount {
	for i := range accounts {
		if accounts[i].Type == "personal" {
			return &accounts[i]
		}
	}
	return nil
}

func onboardingURL(serverURL string) string {
	return strings.TrimSuffix(serverURL, "/") + "/onboarding"
}
