package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/huh"
	"github.com/fatih/color"
	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/theme"
)

// Table layout constants shared by list commands.
const (
	tableTimeFmt    = "2006-01-02T15:04:05"
	tableTimeWidth  = len(tableTimeFmt)
	tableBuildWidth = 8
)

// truncate clips s to at most width runes, appending "…" if trimmed.
// writeTable prints a dim header row and then the rows, padding every column
// but the last to its widest cell.
func writeTable(w io.Writer, header []string, rows [][]string) {
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	line := func(cells []string) string {
		var b strings.Builder
		for i, cell := range cells {
			if i == len(cells)-1 {
				b.WriteString(cell)
				break
			}
			fmt.Fprintf(&b, "%-*s  ", widths[i], cell)
		}
		return b.String()
	}
	color.New(color.Faint).Fprintln(w, line(header)) //nolint:errcheck,gosec
	for _, row := range rows {
		fmt.Fprintln(w, line(row)) //nolint:errcheck,gosec
	}
}

func truncate(s string, width int) string {
	runes := []rune(s)
	if len(runes) <= width {
		return s
	}
	if width <= 1 {
		return "…"
	}
	return string(runes[:width-1]) + "…"
}

// apiPath builds a full API URL: serverURL + /api/v1/ + operation + / + account + / + parts.
// e.g. apiPath(serverURL, "alice", "accounts", "variables", "MY_KEY") → "https://…/api/v1/accounts/alice/variables/MY_KEY"
func apiPath(serverURL, account string, operation string, parts ...string) string {
	base := strings.TrimSuffix(serverURL, "/") + "/api/v1/" + operation + "/" + account
	if len(parts) > 0 {
		base += "/" + strings.Join(parts, "/")
	}
	return base
}

// apiCall makes an authenticated JSON API request to reqURL.
// body is marshaled to JSON and sent as the request body, or nil for no body.
// dest is a pointer to decode the JSON response into for 2xx responses, or nil to ignore.
//
// Returns (statusCode, error):
//   - Network or marshaling failures: (-1, err)
//   - Non-2xx response: (statusCode, err) — err contains the status code and response body
//   - 2xx response: (statusCode, nil) — dest is populated if non-nil
func apiCall(ctx context.Context, method, reqURL string, body any, token string, verbose bool, dest any) (int, error) {
	return apiCallWithHeaders(ctx, method, reqURL, body, token, nil, verbose, dest)
}

// apiCallWithHeaders is apiCall plus caller-supplied request headers (e.g.
// X-Template-Signature for the deploy endpoint).
func apiCallWithHeaders(ctx context.Context, method, reqURL string, body any, token string, headers http.Header, verbose bool, dest any) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var bodyReader *bytes.Reader
	var bodyBytes []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return -1, fmt.Errorf("failed to marshal request body: %w", err)
		}
		bodyBytes = b
		bodyReader = bytes.NewReader(b)
	} else {
		bodyReader = bytes.NewReader(nil)
	}

	if verbose {
		fmt.Fprintf(os.Stderr, "%s%s %s%s\n", colorDim, method, reqURL, colorReset)
		if len(bodyBytes) > 0 {
			fmt.Fprintf(os.Stderr, "%sbody: %s%s\n", colorDim, string(bodyBytes), colorReset)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		return -1, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	addHeaders(req, headers)

	resp, err := http.DefaultClient.Do(req) //nolint:gosec
	if err != nil {
		return -1, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck,gosec

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, fmt.Errorf("failed to read response: %w", err)
	}

	if verbose {
		fmt.Fprintf(os.Stderr, "%s→ %d%s\n", colorDim, resp.StatusCode, colorReset)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, apiResponseError(resp.StatusCode, respBody)
	}

	if dest != nil {
		if err := json.Unmarshal(respBody, dest); err != nil {
			return resp.StatusCode, fmt.Errorf("failed to decode response: %w", err)
		}
	}
	return resp.StatusCode, nil
}

// apiUpload performs an authenticated request with a caller-supplied body and
// Content-Type (e.g. multipart/form-data), mirroring apiCall's auth header,
// verbose logging, status handling, and JSON response decoding. Use this for
// binary uploads, where apiCall's JSON marshaling does not apply.
func apiUpload(ctx context.Context, method, reqURL, contentType string, body io.Reader, token string, verbose bool, dest any) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if verbose {
		fmt.Fprintf(os.Stderr, "%s%s %s%s\n", colorDim, method, reqURL, colorReset)
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return -1, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := http.DefaultClient.Do(req) //nolint:gosec
	if err != nil {
		return -1, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck,gosec

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, fmt.Errorf("failed to read response: %w", err)
	}

	if verbose {
		fmt.Fprintf(os.Stderr, "%s→ %d%s\n", colorDim, resp.StatusCode, colorReset)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, apiResponseError(resp.StatusCode, respBody)
	}

	if dest != nil {
		if err := json.Unmarshal(respBody, dest); err != nil {
			return resp.StatusCode, fmt.Errorf("failed to decode response: %w", err)
		}
	}
	return resp.StatusCode, nil
}

// apiCallForAccount fetches a fresh account-scoped token, performs the request, and on 401
// forces a token refresh and retries once.
func apiCallForAccount(ctx context.Context, method, reqURL string, body any, account string, verbose bool, dest any) (int, error) {
	token, err := getAccountToken(ctx, account)
	if err != nil {
		return -1, err
	}
	status, err := apiCall(ctx, method, reqURL, body, token, verbose, dest)
	if status != http.StatusUnauthorized {
		return status, err
	}
	token, refreshErr := forceAccountToken(ctx, account)
	if refreshErr != nil {
		return status, err
	}
	return apiCall(ctx, method, reqURL, body, token, verbose, dest)
}

// apiStream makes an authenticated GET request and returns the response body for streaming.
// The caller must close the returned ReadCloser. Returns (statusCode, body, error).
func apiStream(ctx context.Context, reqURL string, token string, verbose bool) (int, io.ReadCloser, error) {
	status, resp, err := apiStreamResponse(ctx, reqURL, token, nil, verbose)
	if err != nil {
		return status, nil, err
	}
	return status, resp.Body, nil
}

// apiStreamForAccount is apiStreamResponse with apiCallForAccount's token
// handling: a fresh account-scoped token, refreshed and retried once on 401.
func apiStreamForAccount(ctx context.Context, reqURL, account string, verbose bool) (int, *http.Response, error) {
	token, err := getAccountToken(ctx, account)
	if err != nil {
		return -1, nil, err
	}
	status, resp, err := apiStreamResponse(ctx, reqURL, token, nil, verbose)
	if status != http.StatusUnauthorized {
		return status, resp, err
	}
	token, refreshErr := forceAccountToken(ctx, account)
	if refreshErr != nil {
		return status, resp, err
	}
	return apiStreamResponse(ctx, reqURL, token, nil, verbose)
}

// apiStreamResponse is apiStream returning the whole response, for callers that
// read its headers, plus caller-supplied request headers such as Last-Event-ID.
// The caller must close resp.Body.
func apiStreamResponse(ctx context.Context, reqURL string, token string, headers http.Header, verbose bool) (int, *http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if verbose {
		fmt.Fprintf(os.Stderr, "%sGET %s%s\n", colorDim, reqURL, colorReset)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return -1, nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	addHeaders(req, headers)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec
	if err != nil {
		return -1, nil, fmt.Errorf("request failed: %w", err)
	}
	if verbose {
		fmt.Fprintf(os.Stderr, "%s→ %d%s\n", colorDim, resp.StatusCode, colorReset)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close() //nolint:errcheck,gosec
		return resp.StatusCode, nil, apiResponseError(resp.StatusCode, body)
	}
	return resp.StatusCode, resp, nil
}

// addHeaders adds each caller-supplied header to req, keeping any already set.
func addHeaders(req *http.Request, headers http.Header) {
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
}

// indentJSON pretty-prints a JSON blob with a caller-supplied line prefix;
// falls back to the raw bytes (as a string) if the input is not valid JSON.
func indentJSON(raw json.RawMessage, prefix string) string {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, raw, prefix, "  "); err != nil {
		return prefix + string(raw)
	}
	return prefix + pretty.String()
}

// writeJSON encodes v as indented JSON to w.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v) //nolint:errcheck,gosec
}

// flagString returns the string value of a flag, or "" if the flag is not defined on cmd.
func flagString(cmd *cobra.Command, name string) string {
	s, _ := cmd.Flags().GetString(name)
	return s
}

// flagBool returns the boolean value of a flag
func flagBool(cmd *cobra.Command, name string) bool {
	b, _ := cmd.Flags().GetBool(name)
	return b
}

// cliHuhTheme returns a huh theme styled to match the CLI's primary color.
func cliHuhTheme() *huh.Theme {
	t := huh.ThemeCharm()
	t.Focused.Title = t.Focused.Title.Foreground(theme.Primary)
	return t
}

// cmdAuth returns the current account token and the verbose flag for a command.
func cmdAuth(cmd *cobra.Command) (AccountToken, bool, error) {
	at, err := getCurrentAccountToken(cmd.Context())
	if err != nil {
		return AccountToken{}, false, err
	}
	verbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")
	return at, verbose, nil
}
