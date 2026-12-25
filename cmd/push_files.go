package cmd

import (
	"bufio"
	"bytes"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/moby/patternmatcher"
	"gopkg.in/yaml.v3"

	spec "github.com/astropods/astro-spec"
	deployspec "github.com/astropods/astro-spec/deploy"
)

// The limits mirror astro-server's internal/blueprintfiles, which stores
// a file's content only below them and rejects a push with more files.
const (
	maxBlueprintFileSize  = 256 << 10
	maxBlueprintTotalSize = 2 << 20
	maxBlueprintFiles     = 500
)

// blueprintSkipDirs are never walked: dependencies, caches and build output.
// Hidden directories, such as .git, are skipped too.
var blueprintSkipDirs = map[string]bool{
	"node_modules": true,
	"__pycache__":  true,
	"vendor":       true,
	"venv":         true,
	"dist":         true,
	"build":        true,
	"target":       true,
}

// blueprintFile is one entry of the register request's files field, relative
// to the blueprint root (the directory that holds the spec).
type blueprintFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// collectBlueprintFiles reads the blueprint files the source page shows: the
// spec, AGENT.md, EVALUATION.yaml, the deploy file and every other markdown
// file under the spec's directory. It skips hidden files and directories,
// blueprintSkipDirs, paths the root .gitignore ignores, binary or non-UTF-8
// files and files over maxBlueprintFileSize, and stops at the total and count
// limits. The root blueprint files come first, so the limits never drop them.
//
// The spec is sent as written unless it sets a default on a secret input:
// then it is sent without those defaults, as spec_content is.
func collectBlueprintFiles(specPath string, verbose bool) []blueprintFile {
	root := filepath.Dir(specPath)
	ignore := loadGitignore(root)

	rootFiles := []string{filepath.Base(specPath)}
	if readme := findAgentReadme(root); readme != "" {
		rootFiles = append(rootFiles, filepath.Base(readme))
	}
	rootFiles = append(rootFiles, evaluationFilenameAliases...)
	rootFiles = append(rootFiles, deployspec.FileName)

	seen := map[string]bool{}
	var paths []string
	for _, name := range rootFiles {
		if !seen[name] {
			seen[name] = true
			paths = append(paths, name)
		}
	}

	var markdown []string
	_ = filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // unreadable entries are skipped, not fatal
		}
		rel, relErr := filepath.Rel(root, full)
		if relErr != nil || rel == "." {
			return nil //nolint:nilerr
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || blueprintSkipDirs[name] || ignored(ignore, rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || !strings.EqualFold(filepath.Ext(name), ".md") || ignored(ignore, rel) {
			return nil
		}
		if !seen[rel] {
			markdown = append(markdown, rel)
		}
		return nil
	})
	sort.Strings(markdown)
	paths = append(paths, markdown...)

	var files []blueprintFile
	var total int
	for _, rel := range paths {
		if len(files) == maxBlueprintFiles {
			logSkippedBlueprintFile(verbose, rel, "the push already carries the most files allowed")
			continue
		}
		full := filepath.Join(root, rel)
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > maxBlueprintFileSize {
			logSkippedBlueprintFile(verbose, rel, "it is over 256 KiB")
			continue
		}
		data, err := os.ReadFile(full) //nolint:gosec // full stays under root: WalkDir does not follow links
		if err != nil {
			continue
		}
		if rel == filepath.Base(specPath) {
			var ok bool
			if data, ok = specWithoutSecretDefaults(data); !ok {
				logSkippedBlueprintFile(verbose, rel, "its secret defaults could not be removed")
				continue
			}
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			logSkippedBlueprintFile(verbose, rel, "it is not UTF-8 text")
			continue
		}
		if total+len(data) > maxBlueprintTotalSize {
			logSkippedBlueprintFile(verbose, rel, "the push already carries 2 MiB of files")
			continue
		}
		total += len(data)
		files = append(files, blueprintFile{Path: filepath.ToSlash(rel), Content: string(data)})
	}
	return files
}

// specWithoutSecretDefaults returns data, or, when the spec sets a default on
// a secret input, the spec re-encoded without those defaults. The re-encoding
// drops comments and layout, so it happens only when a secret would leak.
// It returns false when the defaults cannot be removed: the caller must then
// not send the spec, rather than send it empty or with the secret.
func specWithoutSecretDefaults(data []byte) ([]byte, bool) {
	var original, stripped map[string]any
	if yaml.Unmarshal(data, &original) != nil || yaml.Unmarshal(data, &stripped) != nil {
		return data, true
	}
	spec.StripSecretDefaults(stripped)
	if reflect.DeepEqual(original, stripped) {
		return data, true
	}
	out, err := yaml.Marshal(stripped)
	if err != nil {
		return nil, false
	}
	return out, true
}

// loadGitignore reads the patterns of root's .gitignore. Nested .gitignore
// files are not read. A pattern with no inner slash matches at any depth, as
// in Git.
func loadGitignore(root string) *patternmatcher.PatternMatcher {
	f, err := os.Open(filepath.Join(root, ".gitignore")) //nolint:gosec
	if err != nil {
		return nil
	}
	defer f.Close() //nolint:errcheck

	var patterns []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		negate := strings.HasPrefix(line, "!")
		line = strings.TrimSuffix(strings.TrimPrefix(line, "!"), "/")
		if line == "" {
			continue
		}
		if strings.Contains(line, "/") {
			line = strings.TrimPrefix(line, "/")
		} else {
			line = "**/" + line
		}
		if negate {
			line = "!" + line
		}
		patterns = append(patterns, filepath.FromSlash(line))
	}
	pm, err := patternmatcher.New(patterns)
	if err != nil {
		return nil
	}
	return pm
}

func ignored(pm *patternmatcher.PatternMatcher, rel string) bool {
	if pm == nil {
		return false
	}
	match, err := pm.MatchesOrParentMatches(rel)
	return err == nil && match
}

func logSkippedBlueprintFile(verbose bool, rel, reason string) {
	if verbose {
		log.Printf("   skipping blueprint file %s: %s", filepath.ToSlash(rel), reason)
	}
}
