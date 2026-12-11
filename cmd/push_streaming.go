package cmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

const maxPushRetries = 3

// getDockerRegistryAuth returns a base64-encoded registry auth string
// for use with the Docker Engine API.
//
// Sends Username/Password (not RegistryToken) so the Docker daemon honors the
// astro-registry WWW-Authenticate Bearer challenge and exchanges the WorkOS
// access token for a registry-scope token at /token. RegistryToken would
// short-circuit that flow and reuse the WorkOS bearer for every request,
// causing the manifest PUT to fail once the WorkOS TTL elapses mid-push.
// See docs/03-architecture/registry-token-auth.md.
func getDockerRegistryAuth(ctx context.Context, account string) (string, error) {
	// Skips the token cache: push retries reuse this token, so it needs its full lifetime.
	token, err := forceAccountToken(ctx, account)
	if err != nil {
		return "", err
	}

	authConfig := registry.AuthConfig{
		Username: "token",
		Password: token,
	}
	authBytes, err := json.Marshal(authConfig) //nolint:gosec // registry auth token, not a secret leak
	if err != nil {
		return "", fmt.Errorf("failed to marshal auth config: %w", err)
	}

	return base64.URLEncoding.EncodeToString(authBytes), nil
}

// dockerPushWithRetry pushes an image via Docker API with retry on transient errors (502, 503, etc).
// On retry, Docker skips already-pushed layers and only re-attempts the failed ones.
func dockerPushWithRetry(ctx context.Context, dockerCli *client.Client, imageRef, authStr string, label string) (int64, error) {
	var lastErr error
	for attempt := 1; attempt <= maxPushRetries; attempt++ {
		pushResp, err := dockerCli.ImagePush(ctx, imageRef, client.ImagePushOptions{
			RegistryAuth: authStr,
		})
		if err != nil {
			return 0, registryPushError(fmt.Errorf("failed to initiate push: %w", err))
		}

		totalBytes, err := streamDockerPushProgress(pushResp, label)
		_ = pushResp.Close()

		if err == nil {
			return totalBytes, nil
		}

		lastErr = err
		isRetryable := strings.Contains(err.Error(), "502") ||
			strings.Contains(err.Error(), "503") ||
			strings.Contains(err.Error(), "504") ||
			strings.Contains(err.Error(), "Bad Gateway") ||
			strings.Contains(err.Error(), "Service Unavailable") ||
			strings.Contains(err.Error(), "Gateway Timeout")

		if !isRetryable || attempt == maxPushRetries {
			break
		}

		wait := time.Duration(attempt*2) * time.Second
		fmt.Fprintf(os.Stderr, "\n  %sretrying in %s (attempt %d/%d)...%s\n", colorYellow, wait, attempt, maxPushRetries, colorReset)
		time.Sleep(wait)
	}

	return 0, registryPushError(lastErr)
}

// registryPushError says the env token expired when the registry refused it,
// since the CLI can't renew it. The daemon reports a refusal only as text.
func registryPushError(err error) error {
	if envTokenModeActive() && strings.Contains(strings.ToLower(err.Error()), "unauthorized") {
		return errEnvTokenExpired(err)
	}
	return err
}

// pushImageToRegistryStreaming pushes an image using Docker Engine API streaming.
// Image data flows directly from Docker daemon to registry without loading into Go memory.
func pushImageToRegistryStreaming(ctx context.Context, localImageName, remoteImageName, account string, skipAuth bool) (int64, error) {
	fmt.Fprintf(progressW(), "  %sstreaming...%s", colorDim, colorReset) //nolint:errcheck,gosec

	if ctx == nil {
		ctx = context.Background()
	}

	dockerCli, err := newDockerClient()
	if err != nil {
		fmt.Fprintln(progressW()) //nolint:errcheck,gosec
		return 0, err
	}

	// Tag image for remote registry
	if _, err := dockerCli.ImageTag(ctx, client.ImageTagOptions{Source: localImageName, Target: remoteImageName}); err != nil {
		fmt.Fprintln(progressW()) //nolint:errcheck,gosec
		return 0, fmt.Errorf("failed to tag image %s -> %s: %w", localImageName, remoteImageName, err)
	}

	// Get auth — fetch a fresh account-scoped token immediately before push so a long
	// build phase cannot leave us with an expired WorkOS bearer at registry /token exchange.
	var authStr string
	if !skipAuth {
		authStr, err = getDockerRegistryAuth(ctx, account)
		if err != nil {
			fmt.Fprintln(progressW()) //nolint:errcheck,gosec
			return 0, fmt.Errorf("failed to get registry auth: %w", err)
		}
	}

	fmt.Fprint(progressW(), "\r                    \r") //nolint:errcheck,gosec

	// Push with retry support for transient registry errors
	totalBytes, err := dockerPushWithRetry(ctx, dockerCli, remoteImageName, authStr, "pushing")
	if err != nil {
		return 0, fmt.Errorf("failed to push image: %w", err)
	}

	return totalBytes, nil
}

// streamDockerPushProgress reads Docker push progress events and displays
// per-layer progress lines that update in place, similar to `docker push`.
func streamDockerPushProgress(reader io.ReadCloser, label string) (int64, error) {
	decoder := json.NewDecoder(reader)

	if label == "" {
		label = "pushing"
	}

	// Per-layer tracking
	type layerInfo struct {
		status  string
		current int64
		total   int64
	}
	layers := make(map[string]*layerInfo)
	layerOrder := []string{}
	numPrinted := 0 // number of lines currently on screen

	const barWidth = 20

	// render redraws all layer lines in place
	render := func() {
		// Move cursor up to the first layer line
		if numPrinted > 0 {
			fmt.Fprintf(os.Stderr, "\033[%dA", numPrinted)
		}

		for _, id := range layerOrder {
			l := layers[id]
			shortID := id
			if len(shortID) > 12 {
				shortID = shortID[:12]
			}

			// Clear line and write layer status
			fmt.Fprintf(os.Stderr, "\033[K")

			switch {
			case l.status == "Pushing" && l.total > 0:
				// Show progress bar
				pct := float64(l.current) / float64(l.total)
				filled := int(pct * float64(barWidth))
				if filled > barWidth {
					filled = barWidth
				}
				bar := strings.Repeat("=", filled)
				if filled < barWidth {
					bar += ">"
					bar += strings.Repeat(" ", barWidth-filled-1)
				}
				fmt.Fprintf(os.Stderr, "  %s: Pushing  [%s] %s/%s\n",
					shortID, bar, formatBytes(l.current), formatBytes(l.total))

			case l.status == "Pushed":
				fmt.Fprintf(os.Stderr, "  %s: %s%s%s\n", shortID, colorGreen, l.status, colorReset)

			case l.status == "Layer already exists":
				fmt.Fprintf(os.Stderr, "  %s: %s%s%s\n", shortID, colorGreen, l.status, colorReset)

			case strings.HasPrefix(l.status, "Retrying"):
				fmt.Fprintf(os.Stderr, "  %s: %s%s%s\n", shortID, colorYellow, l.status, colorReset)

			default:
				fmt.Fprintf(os.Stderr, "  %s: %s%s%s\n", shortID, colorDim, l.status, colorReset)
			}
		}

		numPrinted = len(layerOrder)
	}

	// Print label
	fmt.Fprintf(os.Stderr, "  %s%s%s\n", colorDim, label, colorReset)
	numPrinted = 0

	for {
		var event struct {
			Status         string `json:"status"`
			ID             string `json:"id"`
			Progress       string `json:"progress"`
			ProgressDetail struct {
				Current int64 `json:"current"`
				Total   int64 `json:"total"`
			} `json:"progressDetail"`
			Aux   json.RawMessage `json:"aux"`
			Error string          `json:"error"`
		}

		if err := decoder.Decode(&event); err != nil {
			if err == io.EOF {
				break
			}
			return 0, fmt.Errorf("error reading push progress: %w", err)
		}

		if event.Error != "" {
			render() // Final render before error
			if event.ID != "" {
				return 0, fmt.Errorf("[layer %s] %s", event.ID, event.Error)
			}
			return 0, fmt.Errorf("%s", event.Error)
		}

		if event.ID == "" {
			continue
		}

		// Register new layer
		if _, exists := layers[event.ID]; !exists {
			layers[event.ID] = &layerInfo{}
			layerOrder = append(layerOrder, event.ID)
		}

		l := layers[event.ID]
		if event.Status != "" {
			l.status = event.Status
		}
		if event.ProgressDetail.Total > 0 {
			l.current = event.ProgressDetail.Current
			l.total = event.ProgressDetail.Total
		}

		// Reset progress on retry
		if strings.HasPrefix(event.Status, "Retrying") {
			l.current = 0
		}

		render()
	}

	// Calculate total bytes pushed
	var totalBytes int64
	for _, l := range layers {
		if l.total > 0 {
			totalBytes += l.total
		}
	}

	return totalBytes, nil
}

// formatBytes formats bytes into a human-readable string
func formatBytes(b int64) string {
	const (
		kb = 1024
		mb = kb * 1024
		gb = mb * 1024
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.1fGB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.1fMB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1fKB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%dB", b)
	}
}
