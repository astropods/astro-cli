package cmd

import (
	"fmt"
	"io"
	"os"
	"sync"

	spec "github.com/astropods/astro-spec"
)

// specWarnings goes to stderr so --json output on stdout stays parseable.
var specWarnings = struct {
	sync.Mutex
	out   io.Writer
	shown map[string]bool
}{out: os.Stderr, shown: map[string]bool{}}

// parseSpec is the CLI's only entry point to spec.ParseSpec, so every command
// that reads astropods.yml shows its warnings.
func parseSpec(path string) (*spec.AstroSpec, error) {
	parsed, err := spec.ParseSpec(path)
	if err != nil {
		return nil, err
	}
	printSpecWarnings(parsed)
	return parsed, nil
}

// printSpecWarnings prints each warning once per process, because one command
// can parse the same spec several times.
func printSpecWarnings(parsed *spec.AstroSpec) {
	specWarnings.Lock()
	defer specWarnings.Unlock()
	for _, w := range spec.DeprecationWarnings(parsed) {
		if specWarnings.shown[w] {
			continue
		}
		specWarnings.shown[w] = true
		fmt.Fprintln(specWarnings.out, msgSpecWarning(w)) //nolint:errcheck,gosec
	}
}
