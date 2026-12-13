package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// projectConfigDir is the folder in a project directory that holds the
// agent's config files. A config file it lacks is read from the project
// directory itself, so root layouts keep working.
const projectConfigDir = "astropods"

// projectFiles is where a command finds the agent's config files.
type projectFiles struct {
	// SpecPath is the agent spec.
	SpecPath string
	// EvaluationPath is the evaluation document, or "" when there is none.
	EvaluationPath string
	// ProjectDir holds the astropods/ folder. Build contexts, Dockerfiles,
	// watch paths, AGENT.md and .env resolve from it.
	ProjectDir string
}

// resolveProjectFiles finds the spec and evaluation document for workingDir.
// A non-empty specFile names the spec, relative to workingDir unless it is
// absolute. Otherwise the first SpecFileAliases name in workingDir/astropods/
// wins, then the first in workingDir. The evaluation document is looked up the
// same way in the project directory, independently of where the spec was
// found. A root file that a file in astropods/ shadows gets one line on warnW.
func resolveProjectFiles(specFile, workingDir string, warnW io.Writer) (projectFiles, error) {
	var specPath string
	if specFile != "" {
		specPath = specFile
		if !filepath.IsAbs(specPath) {
			specPath = filepath.Join(workingDir, specPath)
		}
	} else {
		specPath = findConfigFile(workingDir, SpecFileAliases, warnW)
		if specPath == "" {
			return projectFiles{}, errNoSpecFile()
		}
	}
	projectDir := projectDirFor(specPath, workingDir)
	return projectFiles{
		SpecPath:       specPath,
		EvaluationPath: findConfigFile(projectDir, evaluationFilenameAliases, warnW),
		ProjectDir:     projectDir,
	}, nil
}

// projectDirFor returns the directory a spec's paths resolve from. A spec in
// workingDir/astropods/ belongs to workingDir; any other spec keeps its own
// folder.
func projectDirFor(specPath, workingDir string) string {
	specDir := filepath.Dir(filepath.Clean(specPath))
	if specDir == filepath.Join(workingDir, projectConfigDir) {
		return filepath.Clean(workingDir)
	}
	return specDir
}

// specProjectDir is projectDirFor with the current directory, for code that
// holds only a resolved spec path.
func specProjectDir(specPath string) string {
	workingDir, err := os.Getwd()
	if err != nil {
		return filepath.Dir(specPath)
	}
	return projectDirFor(specPath, workingDir)
}

// warnedRootConfigFiles holds each ignored root file already named, so a
// command that resolves its files twice warns once.
var warnedRootConfigFiles sync.Map

// findConfigFile returns the first of names in dir/astropods/, else the first
// in dir, else "". When it picks a file in astropods/ while dir also holds one
// of names, it names the ignored root file on warnW, once per process.
func findConfigFile(dir string, names []string, warnW io.Writer) string {
	inConfigDir := firstExisting(filepath.Join(dir, projectConfigDir), names)
	inRoot := firstExisting(dir, names)
	if inConfigDir == "" {
		return inRoot
	}
	if inRoot != "" && warnW != nil {
		if _, warned := warnedRootConfigFiles.LoadOrStore(inRoot, true); !warned {
			fmt.Fprintf(warnW, "%s⚠%s  %s\n", colorYellow, colorReset, //nolint:errcheck,gosec
				msgRootConfigFileIgnored(filepath.Base(inRoot), filepath.Join(projectConfigDir, filepath.Base(inConfigDir))))
		}
	}
	return inConfigDir
}

// firstExisting returns the path of the first of names that exists in dir.
func firstExisting(dir string, names []string) string {
	for _, name := range names {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return ""
}

// resolveProjectFilesFromCwd is resolveProjectFiles for the current directory,
// warning on stderr.
func resolveProjectFilesFromCwd(specFile string) (projectFiles, error) {
	workingDir, err := os.Getwd()
	if err != nil {
		return projectFiles{}, fmt.Errorf("failed to get working directory: %w", err)
	}
	return resolveProjectFiles(specFile, workingDir, os.Stderr)
}
