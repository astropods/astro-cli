package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gitmetadata "github.com/astropods/astro-cli/internal/git"
	deployspec "github.com/astropods/astro-spec/deploy"
)

func writeBlueprintTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	return root
}

func blueprintFilePaths(files []blueprintFile) []string {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	return paths
}

func TestCollectBlueprintFiles(t *testing.T) {
	const specYAML = "name: my-agent\n"
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			name: "only the files Astropods reads, in a fixed order",
			files: map[string]string{
				"astropods.yml":         specYAML,
				"agent.md":              "# Agent",
				"EVALUATION.yaml":       "schema: evaluation/v1\nevaluators:\n  - key: quality\n    prompt_file: evaluation/quality.md\n  - key: tone\n    prompt: Be kind.\n",
				"evaluation/quality.md": "Rate the answer.",
				"astropods.deploy.yml":  "schema: deploy/v1\n",
				"README.md":             "# Readme",
				"CLAUDE.md":             "# Claude",
				"docs/guide.md":         "# Guide",
				"src/main.py":           "print('hi')",
			},
			want: []string{"astropods.yml", "agent.md", "EVALUATION.yaml", "astropods.deploy.yml", "evaluation/quality.md"},
		},
		{
			name: "a prompt_file outside the blueprint or gitignored is not sent",
			files: map[string]string{
				"astropods.yml":   specYAML,
				".gitignore":      "private.md\n",
				"EVALUATION.yaml": "evaluators:\n  - prompt_file: ../outside.md\n  - prompt_file: private.md\n  - prompt_file: missing.md\n",
				"private.md":      "# private",
			},
			want: []string{"astropods.yml", "EVALUATION.yaml"},
		},
		{
			name: "the root .gitignore applies to the root blueprint files",
			files: map[string]string{
				"astropods.yml":        specYAML,
				".gitignore":           "astropods.deploy.yml\nAGENT.md\n",
				"AGENT.md":             "# Agent",
				"astropods.deploy.yml": "spec: deploy/v1\n",
				"EVALUATION.yaml":      "schema: evaluation/v1\n",
			},
			want: []string{"astropods.yml", "EVALUATION.yaml"},
		},
		{
			name: "skips binary and oversized files",
			files: map[string]string{
				"astropods.yml":   specYAML,
				"EVALUATION.yaml": "evaluators:\n  - prompt_file: binary.md\n  - prompt_file: latin1.md\n  - prompt_file: big.md\n  - prompt_file: ok.md\n",
				"binary.md":       "a\x00b",
				"latin1.md":       "caf\xe9",
				"big.md":          strings.Repeat("a", maxBlueprintFileSize+1),
				"ok.md":           "# ok",
			},
			want: []string{"astropods.yml", "EVALUATION.yaml", "ok.md"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := writeBlueprintTree(t, tt.files)
			files := collectBlueprintFiles(filepath.Join(root, "astropods.yml"), false)
			assert.Equal(t, tt.want, blueprintFilePaths(files))
			for _, f := range files {
				assert.Equal(t, tt.files[f.Path], f.Content, f.Path)
			}
		})
	}
}

func TestCollectBlueprintFilesSendsACustomSpecNameAsAstropodsYml(t *testing.T) {
	for _, tt := range []struct {
		specName string
		want     string
	}{
		{"my-agent.yml", "astropods.yml"},
		{"astro.yml", "astropods.yml"},
		{"astropods.yml", "astropods.yml"},
		{"astropods.yaml", "astropods.yaml"},
	} {
		t.Run(tt.specName, func(t *testing.T) {
			root := writeBlueprintTree(t, map[string]string{
				tt.specName: "name: my-agent\n",
				"AGENT.md":  "# Agent",
			})
			files := collectBlueprintFiles(filepath.Join(root, tt.specName), false)
			assert.Equal(t, []string{tt.want, "AGENT.md"}, blueprintFilePaths(files), "the server keeps only astropods.yml or astropods.yaml as the spec")
			assert.Equal(t, "name: my-agent\n", files[0].Content)
		})
	}
}

func TestCollectBlueprintFilesStopsAtTheTotalSize(t *testing.T) {
	tree := map[string]string{"astropods.yml": "name: my-agent\n"}
	chunk := strings.Repeat("a", maxBlueprintFileSize)
	var evaluators strings.Builder
	evaluators.WriteString("evaluators:\n")
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
		tree["evaluation/"+name+".md"] = chunk
		evaluators.WriteString("  - prompt_file: evaluation/" + name + ".md\n")
	}
	tree["EVALUATION.yaml"] = evaluators.String()
	root := writeBlueprintTree(t, tree)

	files := collectBlueprintFiles(filepath.Join(root, "astropods.yml"), false)

	require.GreaterOrEqual(t, len(files), 2)
	assert.Equal(t, []string{"astropods.yml", "EVALUATION.yaml"}, blueprintFilePaths(files[:2]))
	total := 0
	for _, f := range files {
		total += len(f.Content)
	}
	assert.LessOrEqual(t, total, maxBlueprintTotalSize)
	assert.Len(t, files, 9, "the spec, the evaluation document and seven 256 KiB prompt files fit in 2 MiB")
}

func TestCollectBlueprintFilesStripsSecretDefaultsFromTheSpec(t *testing.T) {
	tests := []struct {
		name     string
		spec     string
		wantSame bool
	}{
		{
			name:     "a spec without secret defaults is sent as written",
			spec:     "# my agent\nname: my-agent\nagent:\n  inputs:\n    - name: API_KEY\n      secret: true\n",
			wantSame: true,
		},
		{
			name: "a secret default is removed",
			spec: "# my agent\nname: my-agent\nagent:\n  inputs:\n    - name: API_KEY\n      secret: true\n      default: sk-live-123\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := writeBlueprintTree(t, map[string]string{"astropods.yml": tt.spec})

			files := collectBlueprintFiles(filepath.Join(root, "astropods.yml"), false)

			require.Len(t, files, 1)
			if tt.wantSame {
				assert.Equal(t, tt.spec, files[0].Content)
				return
			}
			assert.NotContains(t, files[0].Content, "sk-live-123")
			assert.Contains(t, files[0].Content, "API_KEY")
		})
	}
}

func TestCollectBlueprintFilesRemovesLiteralDeployValues(t *testing.T) {
	const deploy = "spec: deploy/v1\nenvironments:\n  production:\n    branch: main\n    variables:\n      LOG_LEVEL: info\n      OPENAI_API_KEY: sk-live-123\n      DB_URL: { ref: DB_URL }\n      TLS_CERT: { file: certs/tls.pem }\n"
	root := writeBlueprintTree(t, map[string]string{"astropods.yml": "name: my-agent\n", deployspec.FileName: deploy})

	files := collectBlueprintFiles(filepath.Join(root, "astropods.yml"), false)

	require.Equal(t, []string{"astropods.yml", deployspec.FileName}, blueprintFilePaths(files))
	got := files[1].Content
	assert.NotContains(t, got, "sk-live-123")
	assert.NotContains(t, got, "info")
	assert.Contains(t, got, deployValueOmitted)
	assert.Contains(t, got, "ref: DB_URL")
	assert.Contains(t, got, "file: certs/tls.pem")
	assert.Contains(t, got, "branch: main")
}

func TestDeployWithoutLiteralValues(t *testing.T) {
	tests := []struct {
		name   string
		in     string
		wantOK bool
		same   bool
	}{
		{"refs only are sent as written", "# deploy\nspec: deploy/v1\nenvironments:\n  a:\n    variables:\n      X: { ref: X }\n", true, true},
		{"no environments", "spec: deploy/v1\n", true, true},
		{"invalid YAML is not sent", "spec: [\n", false, false},
		{"an anchor is not sent", "spec: deploy/v1\nkeys: &k sk-live-123\nenvironments:\n  a:\n    variables:\n      X: *k\n", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, ok := deployWithoutLiteralValues([]byte(tt.in))
			assert.Equal(t, tt.wantOK, ok)
			if tt.same {
				assert.Equal(t, tt.in, string(out))
			}
			if !ok {
				assert.Nil(t, out)
			}
		})
	}
}

func TestPushPipelineRegisterSendsBlueprintFiles(t *testing.T) {
	var received map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&received))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	pushServerURLOverride = srv.URL
	t.Cleanup(func() { pushServerURLOverride = "" })
	t.Setenv("HOME", t.TempDir())
	writeAccountTestCredentials(t, accountTestCreds("alice"))
	root := writeBlueprintTree(t, map[string]string{"astropods.yml": "name: test-agent\n", "AGENT.md": "# Test"})
	var progress strings.Builder
	t.Cleanup(redirectProgress(&progress))

	p := NewPushPipeline(context.Background(), PushPipelineConfig{
		Account:      "alice",
		AgentName:    "test-agent",
		RegistryHost: "registry.example.com",
		SpecPath:     filepath.Join(root, "astropods.yml"),
	})
	err := p.CollectFiles().Register().Err()

	require.NoError(t, err)
	assert.Equal(t, []any{
		map[string]any{"path": "astropods.yml", "content": "name: test-agent\n"},
		map[string]any{"path": "AGENT.md", "content": "# Test"},
	}, received["files"])
}

func TestRegisterAgentWithServerOmitsAnEmptyFileList(t *testing.T) {
	var received map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&received))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	err := registerAgentWithServer(context.Background(), srv.URL, "daily-driver", "build-id", "registry.example.com/acme",
		"spec: blueprint/v1", "", nil, []blueprintFile{}, "private", false, true, "acme", gitmetadata.Metadata{})

	require.NoError(t, err)
	assert.NotContains(t, received, "files", "an absent field keeps the build's stored files")
}

func TestPushPipelineCollectFiles(t *testing.T) {
	root := writeBlueprintTree(t, map[string]string{"astropods.yml": "name: my-agent\n", "AGENT.md": "# Agent"})
	var progress strings.Builder
	t.Cleanup(redirectProgress(&progress))

	p := NewPushPipeline(context.Background(), PushPipelineConfig{SpecPath: filepath.Join(root, "astropods.yml")})
	require.NoError(t, p.CollectFiles().Err())

	assert.Equal(t, []string{"astropods.yml", "AGENT.md"}, blueprintFilePaths(p.files))
	assert.Contains(t, progress.String(), "2 file(s)")
}
