package cmd

import (
	"bufio"
	"bytes"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/moby/patternmatcher"
	"gopkg.in/yaml.v3"

	spec "github.com/astropods/astro-spec"
	deployspec "github.com/astropods/astro-spec/deploy"
)

// The limits mirror astro-server's internal/blueprintfiles, which stores
// a file's content only below them.
const (
	maxBlueprintFileSize  = 256 << 10
	maxBlueprintTotalSize = 2 << 20
)

// blueprintFile is one entry of the register request's files field, relative
// to the blueprint root (the directory that holds the spec).
type blueprintFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// collectBlueprintFiles reads the files Astropods reads, which the Source page
// shows: the spec, AGENT.md, EVALUATION.yaml, the deploy file and each
// prompt_file the evaluation document names. It skips paths the root
// .gitignore ignores, binary or non-UTF-8 files and files over
// maxBlueprintFileSize, and stops at the total limit.
//
// The spec is sent as astropods.yml when its file has another name
// (storedSpecName). It is sent as written unless it sets a default on a
// secret input:
// then it is sent without those defaults, as spec_content is. The deploy file
// is sent without its literal variable values, which can hold keys.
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
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
			continue
		}
		if ignored(ignore, name) {
			logSkippedBlueprintFile(verbose, name, "the root .gitignore ignores it")
			continue
		}
		paths = append(paths, name)
	}

	// Each prompt_file the evaluation document names is an Astropods file too.
	// Other files in the directory are not sent: the Source page shows only
	// the files Astropods reads.
	for _, rel := range evaluationPromptFiles(root) {
		if seen[rel] {
			continue
		}
		seen[rel] = true
		if ignored(ignore, rel) {
			logSkippedBlueprintFile(verbose, rel, "the root .gitignore ignores it")
			continue
		}
		paths = append(paths, rel)
	}

	var files []blueprintFile
	var total int
	for _, rel := range paths {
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
		if rel == deployspec.FileName {
			var ok bool
			if data, ok = deployWithoutLiteralValues(data); !ok {
				logSkippedBlueprintFile(verbose, rel, "its variable values could not be removed")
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
		sent := filepath.ToSlash(rel)
		if rel == filepath.Base(specPath) {
			sent = storedSpecName(rel)
		}
		files = append(files, blueprintFile{Path: sent, Content: string(data)})
	}
	return files
}

// storedSpecName is the name the spec is sent under. astro-server stores and
// serves only astropods.yml or astropods.yaml as the spec (blueprintfiles in
// astro-server), so a spec read from another name, such as push -f
// my-agent.yml or an astro.yml alias, is sent as astropods.yml.
func storedSpecName(name string) string {
	if strings.EqualFold(name, "astropods.yml") || strings.EqualFold(name, "astropods.yaml") {
		return name
	}
	return "astropods.yml"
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

// deployValueOmitted replaces each literal variable value in the deploy file.
const deployValueOmitted = "value not sent by ast push"

// deployWithoutLiteralValues returns data, or, when an environment sets a
// variable to a literal value, the deploy file re-encoded with each literal
// value emptied and marked with a comment. Refs and file paths stay, so the
// Source page still shows where each value comes from. A literal value can be
// a key, and the server stores the file as text. It returns false when the
// file cannot be parsed or uses YAML anchors: the caller must then not send it.
func deployWithoutLiteralValues(data []byte) ([]byte, bool) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false
	}
	if len(doc.Content) == 0 {
		return data, true
	}
	// An alias can copy a literal value from a node this walk does not visit.
	if hasYAMLAnchor(&doc) {
		return nil, false
	}
	changed := false
	if envs := mappingValue(doc.Content[0], "environments"); envs != nil && envs.Kind == yaml.MappingNode {
		for i := 1; i < len(envs.Content); i += 2 {
			vars := mappingValue(envs.Content[i], "variables")
			if vars == nil || vars.Kind != yaml.MappingNode {
				continue
			}
			for j := 1; j < len(vars.Content); j += 2 {
				v := vars.Content[j]
				if v.Kind == yaml.ScalarNode && v.Tag != "!!null" {
					*v = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "", Style: yaml.DoubleQuotedStyle, LineComment: "# " + deployValueOmitted}
					changed = true
				}
			}
		}
	}
	if !changed {
		return data, true
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if enc.Encode(&doc) != nil || enc.Close() != nil {
		return nil, false
	}
	return out.Bytes(), true
}

func hasYAMLAnchor(n *yaml.Node) bool {
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return true
	}
	for _, c := range n.Content {
		if hasYAMLAnchor(c) {
			return true
		}
	}
	return false
}

// mappingValue returns the value of key in a mapping node, or nil.
func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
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

// evaluationPromptFiles returns the prompt_file paths the blueprint's
// evaluation document names, relative to root. A path that leaves root is
// left out. A missing or unparsable document gives none: eval push reports
// those errors, and a push still sends the other files.
func evaluationPromptFiles(root string) []string {
	path, err := resolveEvaluationPath(root)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // path is the evaluation document beside the spec
	if err != nil {
		return nil
	}
	var doc struct {
		Evaluators []struct {
			PromptFile string `yaml:"prompt_file"`
		} `yaml:"evaluators"`
	}
	if yaml.Unmarshal(data, &doc) != nil {
		return nil
	}
	var out []string
	for _, e := range doc.Evaluators {
		if e.PromptFile == "" {
			continue
		}
		rel := filepath.Clean(filepath.FromSlash(e.PromptFile))
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		out = append(out, rel)
	}
	return out
}
