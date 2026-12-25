package cmd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

// upsertEnvFile sets each named value in the .env file at path, in the order
// of names. A name the file has is overwritten in place, with a warning to
// warn. The other names are appended under a "# comment" line. The file has
// mode 0600 when this returns, also when it existed with a wider mode.
func upsertEnvFile(path, comment string, names []string, values map[string]string, warn io.Writer) error {
	existing, err := os.ReadFile(path) //nolint:gosec // the user names the file
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		// Narrow the mode before a secret goes into the file.
		if err := os.Chmod(path, 0o600); err != nil {
			return err
		}
	}

	lines := strings.Split(string(existing), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	replaced := map[string]bool{}
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		rest, exported := strings.CutPrefix(trimmed, "export ")
		k, _, ok := strings.Cut(rest, "=")
		if !ok || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k = strings.TrimSpace(k)
		if _, want := values[k]; want {
			lines[i] = envFileLine(k, values[k])
			if exported {
				// Keep the export, so a shell that sources the file still exports it.
				lines[i] = "export " + lines[i]
			}
			replaced[k] = true
			fmt.Fprintf(warn, "warning: overwrote existing %s in %s\n", k, path) //nolint:errcheck,gosec
		}
	}

	var appended []string
	for _, name := range names {
		if v, ok := values[name]; ok && !replaced[name] {
			appended = append(appended, envFileLine(name, v))
		}
	}
	if len(appended) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "# "+comment)
		lines = append(lines, appended...)
	}

	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600) //nolint:gosec // the user names the file
}

// envFileLine quotes the value as godotenv writes and reads it.
func envFileLine(name, value string) string {
	line, _ := godotenv.Marshal(map[string]string{name: value}) //nolint:errcheck // Marshal never fails
	return line
}
