package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const unsupportedVersionWarning = "spec: package/v1 is not a supported version and will stop working in a future release of ast; change it to spec: blueprint/v1"

func captureSpecWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	specWarnings.Lock()
	prevOut, prevShown := specWarnings.out, specWarnings.shown
	specWarnings.out, specWarnings.shown = &buf, map[string]bool{}
	specWarnings.Unlock()
	t.Cleanup(func() {
		specWarnings.Lock()
		specWarnings.out, specWarnings.shown = prevOut, prevShown
		specWarnings.Unlock()
	})
	return &buf
}

func specWithVersion(version string) string {
	return "spec: " + version + "\nname: demo\nagent:\n  image: demo:latest\n"
}

func TestParseSpec_Warnings(t *testing.T) {
	tests := []struct {
		name    string
		version string
		want    string
	}{
		{name: "supported version prints nothing", version: "blueprint/v1", want: ""},
		{name: "unsupported version prints the warning once", version: "package/v1", want: msgSpecWarning(unsupportedVersionWarning) + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := captureSpecWarnings(t)
			specPath := writeSpecFile(t, specWithVersion(tt.version))

			for range 2 {
				parsed, err := parseSpec(specPath)
				require.NoError(t, err, "an unsupported version is a warning, not an error")
				assert.Equal(t, "demo", parsed.Name)
			}
			assert.Equal(t, tt.want, out.String(), "a spec parsed twice in one command warns once")
		})
	}
}

func TestParseSpec_ErrorPrintsNoWarnings(t *testing.T) {
	out := captureSpecWarnings(t)
	specPath := writeSpecFile(t, "spec: package/v1\nname: demo\n")

	_, err := parseSpec(specPath)
	require.Error(t, err, "a spec with no agent is invalid")
	assert.Empty(t, out.String())
}

func TestCommandsThatReadTheSpecPrintItsWarnings(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T, specPath string) error
	}{
		{name: "ast spec validate", run: func(t *testing.T, specPath string) error {
			var err error
			captureStdout(t, func() { _, err = validateSpecFile(specPath) })
			return err
		}},
		{name: "ast spec explain", run: func(t *testing.T, specPath string) error {
			var err error
			captureStdout(t, func() { err = runExplain(specPath, filepath.Dir(specPath)) })
			return err
		}},
		// runChatTest runs in a directory of its own, whose spec has the same
		// unsupported version.
		{name: "ast chat with no target flag", run: func(t *testing.T, _ string) error {
			srv := &chatTestServer{streams: []string{chatConnected() + chatChunk("1", "delta", "Hello") + chatFinish("2")}}
			out, _, err := runChatTest(t, srv, chatRun{local: true}, "Say hello")
			assert.Equal(t, "Hello\n", out, "the warning stays off stdout")
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := captureSpecWarnings(t)
			specPath := writeSpecFile(t, "spec: package/v1\nname: demo\nmeta: {}\nagent:\n  image: demo:latest\n")

			require.NoError(t, tt.run(t, specPath))
			assert.Equal(t, msgSpecWarning(unsupportedVersionWarning)+"\n", out.String())
		})
	}
}

func TestOnlyParseSpecCallsTheSpecParser(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "spec_load.go" {
			continue
		}
		src, err := os.ReadFile(f) //nolint:gosec
		require.NoError(t, err)
		assert.NotContains(t, string(src), "spec.ParseSpec(",
			"%s calls spec.ParseSpec directly, which skips the spec's warnings; call parseSpec", f)
	}
}
