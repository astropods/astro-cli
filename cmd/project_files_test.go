package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	spec "github.com/astropods/astro-spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveProjectFiles(t *testing.T) {
	ignored := func(rootFile, used string) string {
		return fmt.Sprintf("%s⚠%s  %s\n", colorYellow, colorReset, msgRootConfigFileIgnored(rootFile, used))
	}
	tests := []struct {
		name           string
		files          []string
		specFile       string
		wantSpec       string
		wantEvaluation string
		wantProject    string
		wantWarnings   string
	}{
		{
			name:           "spec and evaluation in astropods/ only",
			files:          []string{"astropods/astropods.yml", "astropods/EVALUATION.yaml"},
			wantSpec:       "astropods/astropods.yml",
			wantEvaluation: "astropods/EVALUATION.yaml",
			wantProject:    ".",
		},
		{
			name:           "spec and evaluation at the root only",
			files:          []string{"astropods.yml", "EVALUATION.yml"},
			wantSpec:       "astropods.yml",
			wantEvaluation: "EVALUATION.yml",
			wantProject:    ".",
		},
		{
			name:           "both places hold each file, so astropods/ wins and each root file gets a warning",
			files:          []string{"astropods.yml", "EVALUATION.yaml", "astropods/astropods.yml", "astropods/EVALUATION.yaml"},
			wantSpec:       "astropods/astropods.yml",
			wantEvaluation: "astropods/EVALUATION.yaml",
			wantProject:    ".",
			wantWarnings: ignored("astropods.yml", "astropods/astropods.yml") +
				ignored("EVALUATION.yaml", "astropods/EVALUATION.yaml"),
		},
		{
			name:           "spec in astropods/ and evaluation at the root",
			files:          []string{"astropods/astropods.yml", "EVALUATION.yaml"},
			wantSpec:       "astropods/astropods.yml",
			wantEvaluation: "EVALUATION.yaml",
			wantProject:    ".",
		},
		{
			name:         "any alias in astropods/ wins over the root",
			files:        []string{"astropods.yml", "astropods/astro.yml"},
			wantSpec:     "astropods/astro.yml",
			wantProject:  ".",
			wantWarnings: ignored("astropods.yml", "astropods/astro.yml"),
		},
		{
			name:        "-f inside astropods/ takes the current directory as the project",
			files:       []string{"astropods/my-spec.yml", "astropods/EVALUATION.yaml"},
			specFile:    "astropods/my-spec.yml",
			wantSpec:    "astropods/my-spec.yml",
			wantProject: ".",

			wantEvaluation: "astropods/EVALUATION.yaml",
		},
		{
			name:           "-f elsewhere keeps its folder as the project",
			files:          []string{"agent/astropods.yml", "agent/EVALUATION.yaml", "astropods/EVALUATION.yaml"},
			specFile:       "agent/astropods.yml",
			wantSpec:       "agent/astropods.yml",
			wantEvaluation: "agent/EVALUATION.yaml",
			wantProject:    "agent",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range tt.files {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755))
				require.NoError(t, touch(filepath.Join(dir, name)))
			}
			var warnings bytes.Buffer

			got, err := resolveProjectFiles(tt.specFile, dir, &warnings)

			require.NoError(t, err)
			assert.Equal(t, filepath.Join(dir, tt.wantSpec), got.SpecPath)
			wantEvaluation := ""
			if tt.wantEvaluation != "" {
				wantEvaluation = filepath.Join(dir, tt.wantEvaluation)
			}
			assert.Equal(t, wantEvaluation, got.EvaluationPath)
			assert.Equal(t, filepath.Join(dir, tt.wantProject), got.ProjectDir)
			assert.Equal(t, tt.wantWarnings, warnings.String())
		})
	}
}

func TestResolveProjectFilesWithNoSpecNamesBothPlaces(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "astropods"), 0o755))

	_, err := resolveProjectFiles("", dir, &bytes.Buffer{})

	assert.Equal(t, errNoSpecFile(), err)
}

func TestABuildContextOfDotInAstropodsDirIsTheProjectDirectory(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "astropods"), 0o755))
	require.NoError(t, touch(filepath.Join(dir, "astropods", "astropods.yml")))
	chdirInto(t, dir)
	workingDir, err := os.Getwd()
	require.NoError(t, err)

	files, err := resolveProjectFilesFromCwd("")
	require.NoError(t, err)
	paths := relevantGitPaths(files.SpecPath, []spec.Component{{Build: &spec.BuildConfig{Context: "."}}})

	assert.Equal(t, []string{workingDir, workingDir}, paths)
	assert.Equal(t, workingDir, specProjectDir(files.SpecPath))
}

func TestAnIgnoredRootFileIsNamedOncePerProcess(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "astropods"), 0o755))
	require.NoError(t, touch(filepath.Join(dir, "astropods.yml")))
	require.NoError(t, touch(filepath.Join(dir, "astropods", "astropods.yml")))
	var warnings bytes.Buffer

	_, err := resolveProjectFiles("", dir, &warnings)
	require.NoError(t, err)
	_, err = resolveProjectFiles("", dir, &warnings)
	require.NoError(t, err)

	want := fmt.Sprintf("%s⚠%s  %s\n", colorYellow, colorReset, msgRootConfigFileIgnored("astropods.yml", "astropods/astropods.yml"))
	assert.Equal(t, want, warnings.String())
}
