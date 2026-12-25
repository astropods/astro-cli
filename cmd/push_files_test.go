package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gitmetadata "github.com/astropods/astro-cli/internal/git"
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
			name: "blueprint files first, then markdown in path order",
			files: map[string]string{
				"astropods.yml":        specYAML,
				"agent.md":             "# Agent",
				"EVALUATION.yaml":      "schema: evaluation/v1\n",
				"astropods.deploy.yml": "schema: deploy/v1\n",
				"README.md":            "# Readme",
				"docs/guide.md":        "# Guide",
				"src/main.py":          "print('hi')",
				"package.json":         "{}",
			},
			want: []string{"astropods.yml", "agent.md", "EVALUATION.yaml", "astropods.deploy.yml", "README.md", "docs/guide.md"},
		},
		{
			name: "skips hidden, dependency and gitignored paths",
			files: map[string]string{
				"astropods.yml":              specYAML,
				".gitignore":                 "# build output\nout/\nnotes.md\n/private\n!keep/notes.md\n",
				".env":                       "KEY=value",
				".github/PULL_REQUEST.md":    "# PR",
				"node_modules/pkg/README.md": "# pkg",
				"venv/lib/README.md":         "# lib",
				"out/report.md":              "# report",
				"notes.md":                   "# notes",
				"docs/notes.md":              "# nested notes",
				"keep/notes.md":              "# kept notes",
				"private/plan.md":            "# plan",
				"docs/private/plan.md":       "# nested plan",
			},
			want: []string{"astropods.yml", "docs/private/plan.md", "keep/notes.md"},
		},
		{
			name: "skips binary and oversized files",
			files: map[string]string{
				"astropods.yml": specYAML,
				"binary.md":     "a\x00b",
				"latin1.md":     "caf\xe9",
				"big.md":        strings.Repeat("a", maxBlueprintFileSize+1),
				"ok.md":         "# ok",
			},
			want: []string{"astropods.yml", "ok.md"},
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

func TestCollectBlueprintFilesStopsAtTheLimits(t *testing.T) {
	t.Run("total size keeps the root blueprint files", func(t *testing.T) {
		tree := map[string]string{"astropods.yml": "name: my-agent\n"}
		chunk := strings.Repeat("a", maxBlueprintFileSize)
		for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} {
			tree["docs/"+name+".md"] = chunk
		}
		root := writeBlueprintTree(t, tree)

		files := collectBlueprintFiles(filepath.Join(root, "astropods.yml"), false)

		require.NotEmpty(t, files)
		assert.Equal(t, "astropods.yml", files[0].Path)
		total := 0
		for _, f := range files {
			total += len(f.Content)
		}
		assert.LessOrEqual(t, total, maxBlueprintTotalSize)
		assert.Len(t, files, 8, "the spec and seven 256 KiB files fit in 2 MiB")
	})

	t.Run("file count", func(t *testing.T) {
		tree := map[string]string{"astropods.yml": "name: my-agent\n"}
		for i := range maxBlueprintFiles + 5 {
			tree[fmt.Sprintf("docs/f%03d.md", i)] = "#"
		}
		root := writeBlueprintTree(t, tree)

		files := collectBlueprintFiles(filepath.Join(root, "astropods.yml"), false)

		assert.Len(t, files, maxBlueprintFiles)
		assert.Equal(t, "astropods.yml", files[0].Path)
	})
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

func TestRegisterAgentSendsBlueprintFiles(t *testing.T) {
	var received map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&received))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	root := writeBlueprintTree(t, map[string]string{"astropods.yml": "name: test-agent\n", "AGENT.md": "# Test"})

	err := registerAgent(srv.URL, "test-agent", "abc123", "registry.example.com", filepath.Join(root, "astropods.yml"), "", "", "", false, true, "")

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
