package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const deployFileTemplatePath = "POST /api/v1/agents/testaccount/mybot/deployment-template"

func writeDeployFileProject(t *testing.T, deployFile string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "astropods.yml"), []byte("name: \"@testaccount/mybot\"\n"), 0o600))
	path := filepath.Join(dir, "astropods.deploy.yml")
	require.NoError(t, os.WriteFile(path, []byte(deployFile), 0o600))
	return path
}

func setDeployFlags(t *testing.T, pairs ...string) {
	t.Helper()
	setDeployFlag(t, pairs[0], pairs[1])
	for i := 2; i < len(pairs); i += 2 {
		require.NoError(t, blueprintDeployCmd.Flags().Set(pairs[i], pairs[i+1]))
	}
}

func TestDeployFileDeploysEveryEnvironment(t *testing.T) {
	fake := setupEnvTest(t)
	setDeployFlags(t, "file", writeDeployFileProject(t, `
spec: deploy/v1
environments:
  main:
    interfaces: [web]
    public: { web: false }
    variables:
      REGION: eu
      API_KEY: { ref: API_KEY }
    models: { default: claude-sonnet-5-5 }
    knowledge: { docs: kb_docs }
    resources:
      agent: { sizing: fixed, cpu: "1", memory: 2Gi }
  staging: {}
  qa: {}
`))

	_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
	require.NoError(t, err)

	templates := finalizedTemplates(fake.bodyLog[deployFileTemplatePath])
	deploys := fake.bodyLog["POST /api/v1/deploy"]
	require.Len(t, templates, 3, "one signed template per environment, in sorted order: main, qa, staging")
	require.Len(t, deploys, 3)

	main := templates[0]
	assert.Equal(t, "dep-1", main["deployment_id"], "main holds dep-1, so it is a redeploy")
	assert.Equal(t, map[string]any{"adapters": []any{"web"}, "auth": map[string]any{"web": map[string]any{"public": false}}}, main["interfaces"],
		"public: false must be sent, or a stored true survives")
	assert.Equal(t, map[string]any{"REGION": map[string]any{"value": "eu"}, "API_KEY": map[string]any{"ref": "API_KEY"}}, main["variables"])
	assert.Equal(t, map[string]any{"default": "claude-sonnet-5-5"}, main["models"])
	assert.Equal(t, map[string]any{"knowledge": map[string]any{"docs": "kb_docs"}}, main["bindings"])
	assert.Equal(t, map[string]any{"agent": map[string]any{"compute": map[string]any{"cpu": "1", "memory": "2Gi"}, "sizing": map[string]any{"mode": "fixed"}}}, main["provisioning"])
	assert.Equal(t, map[string]any{"display_name": "Mybot"}, deploys[0]["target"], "a redeploy keeps the agent's name")

	assert.Equal(t, "qa", fake.bodies["POST /api/v1/agents/testaccount/mybot/environments"]["name"], "a missing environment is created")
	assert.Nil(t, templates[1]["deployment_id"])
	assert.Equal(t, map[string]any{"display_name": "mybot-qa", "environment_id": "env-new"}, deploys[1]["target"])

	assert.Nil(t, templates[2]["deployment_id"])
	assert.Nil(t, templates[2]["interfaces"], "an environment that names no interfaces must not send any, or the stored adapters are replaced")
	assert.Equal(t, map[string]any{"display_name": "mybot-staging", "environment_id": "env-staging"}, deploys[2]["target"])
}

// finalizedTemplates drops the plan's read-only template requests, keeping the signed ones /deploy uses.
func finalizedTemplates(bodies []map[string]any) []map[string]any {
	var out []map[string]any
	for _, b := range bodies {
		if b["finalize"] == true {
			out = append(out, b)
		}
	}
	return out
}

func TestDeployFileDeploysOnlyTheNamedEnvironments(t *testing.T) {
	fake := setupEnvTest(t)
	setDeployFlags(t, "file", writeDeployFileProject(t, "spec: deploy/v1\nenvironments: {main: {}, staging: {}, qa: {}}\n"),
		"env", "staging", "env", "qa")

	_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
	require.NoError(t, err)
	assert.Len(t, fake.bodyLog["POST /api/v1/deploy"], 2)
	assert.False(t, fake.called("GET /api/v1/deployments/dep-1"), "main was not named, so its agent is not touched")
}

func TestDeployFileDryRunCreatesAndDeploysNothing(t *testing.T) {
	fake := setupEnvTest(t)
	setDeployFlags(t, "file", writeDeployFileProject(t, "spec: deploy/v1\nenvironments: {qa: {}}\n"), "dry-run", "true")

	_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
	require.NoError(t, err)
	assert.True(t, fake.called(deployFileTemplatePath), "a dry run still validates the template")
	assert.False(t, fake.called("POST /api/v1/agents/testaccount/mybot/environments"))
	assert.False(t, fake.called("POST /api/v1/deploy"))
}

func TestDeployFileKeepsGoingPastAFailedEnvironment(t *testing.T) {
	fake := setupEnvTest(t)
	fake.templateVars = map[string]any{"API_KEY": map[string]any{"secret": true}}
	setDeployFlags(t, "file", writeDeployFileProject(t, `
spec: deploy/v1
environments:
  main:
    variables: { API_KEY: sk-live }
  staging:
    variables: { API_KEY: { ref: API_KEY } }
`))

	out, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
	require.EqualError(t, err, errDeployFileFailed([]string{"main"}, 2).Error())
	assert.Contains(t, out, msgDeployFileEnvironmentFailed("main", errDeployFileSecretLiteral("API_KEY")))
	deploys := fake.bodyLog["POST /api/v1/deploy"]
	require.Len(t, deploys, 1, "main stops before /deploy, and staging still deploys")
	assert.Equal(t, "env-staging", deploys[0]["target"].(map[string]any)["environment_id"])
}

func TestDeployFileSendsAVariableFileAsWritten(t *testing.T) {
	const cert = "-----BEGIN CERTIFICATE-----\r\nMIIBszCCAVmgAwIBAgIU\r\n-----END CERTIFICATE-----\r\n"
	fake := setupEnvTest(t)
	path := writeDeployFileProject(t, "spec: deploy/v1\nenvironments: {main: {variables: {TLS_CERT: {file: certs/tls.crt}}}}\n")
	require.NoError(t, os.Mkdir(filepath.Join(filepath.Dir(path), "certs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(path), "certs", "tls.crt"), []byte(cert), 0o600))
	setDeployFlags(t, "file", path)

	out, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
	require.NoError(t, err)
	templates := finalizedTemplates(fake.bodyLog[deployFileTemplatePath])
	require.Len(t, templates, 1)
	assert.Equal(t, map[string]any{"TLS_CERT": map[string]any{"value": cert}}, templates[0]["variables"],
		"the file is read beside the deploy file and sent byte for byte, CRLF and trailing newline included")
	assert.Contains(t, out, "TLS_CERT (file certs/tls.crt)", "the plan names the file, as it names a ref")
}

func TestDeployFileSendsClearForAClearedVariable(t *testing.T) {
	fake := setupEnvTest(t)
	fake.templateVars = map[string]any{"PAGER_KEY": map[string]any{"secret": true}}
	setDeployFlags(t, "file", writeDeployFileProject(t,
		"spec: deploy/v1\nenvironments: {main: {variables: {ONCALL_TEAM: {clear: true}, PAGER_KEY: {clear: true}}}}\n"))

	out, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
	require.NoError(t, err, "clearing a secret puts no secret in the file, so it isn't refused like a literal")
	templates := finalizedTemplates(fake.bodyLog[deployFileTemplatePath])
	require.Len(t, templates, 1)
	assert.Equal(t, map[string]any{
		"ONCALL_TEAM": map[string]any{"clear": true},
		"PAGER_KEY":   map[string]any{"clear": true},
	}, templates[0]["variables"], "the server drops a stored value only when the request names the variable with clear")
	assert.Contains(t, out, "ONCALL_TEAM (clear), PAGER_KEY (clear)", "the plan says which variables the deploy clears")
	assert.Len(t, fake.bodyLog["POST /api/v1/deploy"], 1)
}

func TestDeployFileReadsFilesOnlyForTheEnvironmentsItDeploys(t *testing.T) {
	fake := setupEnvTest(t)
	setDeployFlags(t, "file", writeDeployFileProject(t, `
spec: deploy/v1
environments:
  main: { variables: { REGION: eu } }
  staging: { variables: { TLS_CERT: { file: missing.crt } } }
`), "env", "main")

	_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
	require.NoError(t, err, "staging isn't deployed, so its missing file doesn't block main")
	assert.Len(t, fake.bodyLog["POST /api/v1/deploy"], 1)
}

func TestDeployFileRefusesAVariableFileForASecret(t *testing.T) {
	const key = "-----BEGIN KEY-----\n"
	cases := []struct {
		name  string
		write bool
	}{
		{name: "a secret's file is never sent", write: true},
		{name: "a missing secret file gets the secret error, not file not found", write: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := setupEnvTest(t)
			fake.templateVars = map[string]any{"TLS_KEY": map[string]any{"secret": true}}
			path := writeDeployFileProject(t, "spec: deploy/v1\nenvironments: {main: {variables: {TLS_KEY: {file: key.pem}}}}\n")
			if tc.write {
				require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(path), "key.pem"), []byte(key), 0o600))
			}
			setDeployFlags(t, "file", path)

			out, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
			require.EqualError(t, err, errDeployFileFailed([]string{"main"}, 1).Error())
			assert.Contains(t, out, msgDeployFileEnvironmentFailed("main", errDeployFileSecretFile("TLS_KEY")))
			assert.False(t, fake.called("POST /api/v1/deploy"))
			for _, body := range fake.bodyLog[deployFileTemplatePath] {
				assert.Nil(t, body["variables"], "the template is asked before the file is read, so TLS_KEY is never sent")
			}
		})
	}
}

func TestDeployFileFailsAnEnvironmentWhoseFileCantBeRead(t *testing.T) {
	cases := []struct {
		name    string
		file    string
		setup   func(t *testing.T, dir string)
		wantMsg string
	}{
		{
			name:    "a missing file",
			file:    "certs/tls.crt",
			wantMsg: "variable TLS_CERT: certs/tls.crt: file not found",
		},
		{
			name:    "a directory",
			file:    "certs",
			setup:   func(t *testing.T, dir string) { require.NoError(t, os.Mkdir(filepath.Join(dir, "certs"), 0o750)) },
			wantMsg: "variable TLS_CERT: certs: is a directory, not a file",
		},
		{
			name: "a link out of the folder",
			file: "tls.crt",
			setup: func(t *testing.T, dir string) {
				outside := filepath.Join(t.TempDir(), "id_rsa")
				require.NoError(t, os.WriteFile(outside, []byte("private\n"), 0o600))
				require.NoError(t, os.Symlink(outside, filepath.Join(dir, "tls.crt")))
			},
			wantMsg: "variable TLS_CERT: tls.crt: path escapes from parent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := setupEnvTest(t)
			path := writeDeployFileProject(t, "spec: deploy/v1\nenvironments: {main: {variables: {TLS_CERT: {file: "+tc.file+"}}}}\n")
			if tc.setup != nil {
				tc.setup(t, filepath.Dir(path))
			}
			setDeployFlags(t, "file", path)

			out, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
			require.EqualError(t, err, errDeployFileFailed([]string{"main"}, 1).Error())
			assert.Contains(t, out, "main: "+tc.wantMsg)
			assert.Len(t, fake.bodyLog[deployFileTemplatePath], 1, "only the template call that checks for secrets")
			assert.False(t, fake.called("POST /api/v1/deploy"))
		})
	}
}

func TestDeployFileFollowsALinkInsideTheFolder(t *testing.T) {
	const cert = "-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIU\n-----END CERTIFICATE-----\n"
	fake := setupEnvTest(t)
	path := writeDeployFileProject(t, "spec: deploy/v1\nenvironments: {main: {variables: {TLS_CERT: {file: current.crt}}}}\n")
	dir := filepath.Dir(path)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls-2026.crt"), []byte(cert), 0o600))
	require.NoError(t, os.Symlink("tls-2026.crt", filepath.Join(dir, "current.crt")))
	setDeployFlags(t, "file", path)

	_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
	require.NoError(t, err)
	templates := finalizedTemplates(fake.bodyLog[deployFileTemplatePath])
	require.Len(t, templates, 1)
	assert.Equal(t, map[string]any{"TLS_CERT": map[string]any{"value": cert}}, templates[0]["variables"])
}

func TestDeployFileRemovesOnlyTheEnvironmentItCreatedWhenTheDeployFails(t *testing.T) {
	cases := []struct {
		name        string
		env         string
		wantDeleted bool
	}{
		{name: "a created environment", env: "qa", wantDeleted: true},
		{name: "an existing free environment", env: "staging", wantDeleted: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := setupEnvTest(t)
			fake.templateVars = map[string]any{"API_KEY": map[string]any{"secret": true}}
			setDeployFlags(t, "file", writeDeployFileProject(t, "spec: deploy/v1\nenvironments: {"+tc.env+": {variables: {API_KEY: sk-live}}}\n"))

			_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
			require.Error(t, err)
			assert.Equal(t, tc.wantDeleted, fake.called("DELETE /api/v1/accounts/testaccount/environments/env-new"),
				"an environment created for a deploy that never happened is removed, and nothing else is")
			assert.False(t, fake.called("DELETE /api/v1/accounts/testaccount/environments/env-staging"), "an existing environment stays")
		})
	}
}

func TestGeneratedDisplayName(t *testing.T) {
	cases := []struct {
		name, blueprint, environment, want string
	}{
		{"a short name", "mybot", "qa", "mybot-qa"},
		{"a name over the limit", "customer-support-assistant", "production-eu-west", "customer-support-assistant-production-eu-w"},
		{"a cut that ends on a dash", "customer-support-assistant-x", "production-------eu", "customer-support-assistant-x-production"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := generatedDisplayName(tc.blueprint, tc.environment)
			assert.Equal(t, tc.want, got)
			assert.LessOrEqual(t, len([]rune(got)), deploymentDisplayNameMaxLength, "astro-server refuses a longer display name")
		})
	}
}

func TestDeployFileRefusals(t *testing.T) {
	const twoEnvs = "spec: deploy/v1\nenvironments: {main: {}, staging: {}}\n"

	t.Run("a blueprint name", func(t *testing.T) {
		setupEnvTest(t)
		setDeployFlags(t, "file", writeDeployFileProject(t, twoEnvs))
		_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy, "mybot")
		require.EqualError(t, err, errDeployFileTakesNoName("mybot").Error())
	})

	t.Run("flags the file sets", func(t *testing.T) {
		setupEnvTest(t)
		setDeployFlags(t, "file", writeDeployFileProject(t, twoEnvs), "var", "X=1", "cluster", "c1")
		_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
		require.EqualError(t, err, errDeployFileFlags([]string{"--var", "--cluster"}).Error())
	})

	t.Run("an environment the file does not declare", func(t *testing.T) {
		fake := setupEnvTest(t)
		path := writeDeployFileProject(t, twoEnvs)
		setDeployFlags(t, "file", path, "env", "qa")
		_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
		require.EqualError(t, err, errDeployFileUnknownEnv("qa", path, []string{"main", "staging"}).Error())
		assert.Empty(t, fake.requests, "nothing is called before the file checks out")
	})

	t.Run("no astropods.yml beside the file", func(t *testing.T) {
		setupEnvTest(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "astropods.deploy.yml")
		require.NoError(t, os.WriteFile(path, []byte(twoEnvs), 0o600))
		setDeployFlags(t, "file", path)
		_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy)
		require.EqualError(t, err, errDeployFileNoSpec(dir).Error())
	})

	t.Run("a repeated --env without -f", func(t *testing.T) {
		setupEnvTest(t)
		setDeployFlags(t, "env", "main", "env", "staging")
		_, err := runWithOutput(t, blueprintDeployCmd, runBlueprintDeploy, "mybot")
		require.EqualError(t, err, errEnvRepeatNeedsDeployFile().Error())
	})
}
