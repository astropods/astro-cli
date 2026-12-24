package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/moby/moby/client"
	"gopkg.in/yaml.v3"

	"github.com/astropods/astro-cli/internal/buildinfo"
	gitmetadata "github.com/astropods/astro-cli/internal/git"
	"github.com/astropods/astro-cli/internal/tui"
	spec "github.com/astropods/astro-spec"
	deployspec "github.com/astropods/astro-spec/deploy"
)

// PushPipelineConfig holds all parameters for a push pipeline.
type PushPipelineConfig struct {
	SpecPath     string
	AgentName    string
	Platform     string
	SkipBuild    bool
	SkipPush     bool
	AllowDirty   bool
	RegistryHost string
	Account      string
	Verbose      bool
	Yes          bool
	Visibility   Visibility
	JSON         bool
	Message      string
}

// PushPipeline orchestrates the build-push-register flow as a chainable sequence.
// Each public method is a pipeline step; the chain short-circuits on the first error.
//
// Usage:
//
//	err := NewPushPipeline(ctx, cfg).
//		ParseSpec().
//		CollectComponents().
//		ResolveVisibility().
//		CollectGitMetadata().
//		LoadReadme().
//		CheckRegistration().
//		Build().
//		Push().
//		TransformSpec().
//		StripSecrets().
//		UploadReadmeAssets().
//		Register().
//		Err()
type PushPipeline struct {
	ctx context.Context
	cfg PushPipelineConfig

	// State accumulated across steps
	astroSpec    *spec.AstroSpec
	specMap      map[string]any
	components   []spec.Component
	tag          string
	readme       string
	readmeAssets map[string]string
	visibility   Visibility
	gitMetadata  gitmetadata.Metadata

	err error
}

// CollectGitMetadata snapshots the repository state that produces a build.
// --no-build pushes have no reliable relationship to the current checkout, so
// they intentionally omit Git provenance. A --message replaces the commit
// message either way.
func (p *PushPipeline) CollectGitMetadata() *PushPipeline {
	return p.step(func() error {
		if !p.cfg.SkipBuild {
			p.gitMetadata = gitmetadata.CollectMetadata(filepath.Dir(p.cfg.SpecPath), p.relevantGitPaths()...)
			if err := p.validateDirtyPush(); err != nil {
				return err
			}
		}
		if p.cfg.Message != "" {
			p.gitMetadata.CommitMessage = p.cfg.Message
		}
		return nil
	})
}

func (p *PushPipeline) relevantGitPaths() []string {
	return relevantGitPaths(p.cfg.SpecPath, p.components)
}

func relevantGitPaths(specPath string, components []spec.Component) []string {
	workingDir := filepath.Dir(specPath)
	paths := []string{workingDir}
	for _, component := range components {
		paths = append(paths, filepath.Clean(filepath.Join(workingDir, component.Build.Context)))
	}
	return paths
}

func (p *PushPipeline) validateDirtyPush() error {
	if !p.gitMetadata.WorkingTreeDirty {
		if p.gitMetadata.CommitSHA != "" && !p.gitMetadata.WorkingTreeStatusKnown {
			printIncompleteGitProvenanceWarning(progressW())
		}
		return nil
	}
	if p.cfg.AllowDirty {
		printDirtyPushWarning()
		return nil
	}
	return errDirtyWorkingTree
}

func printDirtyPushWarning() {
	fmt.Fprintf(progressW(), "%s!%s %s\n", colorYellow, colorReset, msgDirtyPushWarning()) //nolint:errcheck,gosec
}

func printIncompleteGitProvenanceWarning(w io.Writer) {
	fmt.Fprintf(w, "%s!%s %s\n", colorYellow, colorReset, msgIncompleteGitProvenanceWarning()) //nolint:errcheck,gosec
}

// NewPushPipeline creates a pipeline ready for chaining.
func NewPushPipeline(ctx context.Context, cfg PushPipelineConfig) *PushPipeline {
	return &PushPipeline{
		ctx: ctx,
		cfg: cfg,
		tag: generateBuildID(),
	}
}

// Err returns the first error that occurred during the pipeline, or nil.
func (p *PushPipeline) Err() error {
	return p.err
}

// Tag returns the generated build ID.
func (p *PushPipeline) Tag() string {
	return p.tag
}

// step runs fn if no previous error has occurred; captures the error otherwise.
func (p *PushPipeline) step(fn func() error) *PushPipeline {
	if p.err != nil {
		return p
	}
	p.err = fn()
	return p
}

// ParseSpec loads, validates, and unmarshals the spec file.
func (p *PushPipeline) ParseSpec() *PushPipeline {
	return p.step(func() error {
		astroSpec, err := parseSpec(p.cfg.SpecPath)
		if err != nil {
			return fmt.Errorf("failed to parse spec: %w", err)
		}
		p.astroSpec = astroSpec

		workingDir := filepath.Dir(p.cfg.SpecPath)
		warnDeprecatedMetaFields(p.cfg.SpecPath, workingDir)

		specData, err := os.ReadFile(p.cfg.SpecPath) //nolint:gosec
		if err != nil {
			return fmt.Errorf("failed to read spec file: %w", err)
		}
		var specMap map[string]any
		if err := yaml.Unmarshal(specData, &specMap); err != nil {
			return fmt.Errorf("failed to parse spec YAML: %w", err)
		}
		p.specMap = specMap

		return nil
	})
}

// CollectComponents enumerates buildable components from the spec.
func (p *PushPipeline) CollectComponents() *PushPipeline {
	return p.step(func() error {
		p.components = spec.CollectComponents(p.astroSpec, p.cfg.AgentName)
		return nil
	})
}

// Build runs Docker builds for each component. No-ops if SkipBuild is set.
func (p *PushPipeline) Build() *PushPipeline {
	return p.step(func() error {
		if p.cfg.SkipBuild {
			return nil
		}

		printStep("Building images")
		fmt.Fprintln(progressW()) //nolint:errcheck,gosec

		workingDir := filepath.Dir(p.cfg.SpecPath)
		cli, err := newDockerClient()
		if err != nil {
			return err
		}

		envVars := make(map[string]string)
		imagesBuilt := 0

		for _, comp := range p.components {
			contextPath := filepath.Join(workingDir, comp.Build.Context)
			dockerfile := comp.Build.Dockerfile
			if dockerfile == "" {
				dockerfile = "Dockerfile"
			}

			platTag := platformImageTag(comp.ImageName, p.tag, p.cfg.Platform)
			fmt.Fprintf(progressW(), "%s→%s Building %s[%s %s]%s %s%s%s", //nolint:errcheck,gosec
				colorCyan, colorReset, colorDim, comp.Kind, p.cfg.Platform, colorReset, colorBold, platTag, colorReset)

			if err := buildImageBuildKit(p.ctx, cli, contextPath, dockerfile, platTag,
				comp.Build.Args, comp.Build.Secrets, envVars,
				false, p.cfg.Verbose, false, p.cfg.Platform); err != nil {
				fmt.Fprintf(progressW(), " %s✗%s\n", colorRed, colorReset) //nolint:errcheck,gosec
				return fmt.Errorf("failed to build %s for %s: %w", comp.Suffix(), p.cfg.Platform, err)
			}
			imagesBuilt++
		}

		// Print skip messages for image-only components
		p.printSkippedComponents()

		fmt.Fprintf(progressW(), "%s✓%s Built %s%d%s image(s)\n", colorGreen, colorReset, colorBold, imagesBuilt, colorReset) //nolint:errcheck,gosec
		return nil
	})
}

// Push pushes images to the registry, or retags locally for local dev servers.
func (p *PushPipeline) Push() *PushPipeline {
	return p.step(func() error {
		if p.cfg.SkipPush {
			return p.retagLocal()
		}
		return p.pushToRegistry()
	})
}

func (p *PushPipeline) pushToRegistry() error {
	for _, comp := range p.components {
		localImageName := platformImageTag(comp.ImageName, p.tag, p.cfg.Platform)
		remoteImageName := fmt.Sprintf("%s/%s/%s:%s", p.cfg.RegistryHost, p.cfg.Account, comp.ImageName, p.tag)

		displayName := comp.Name
		if comp.Kind == spec.ComponentAgent {
			displayName = p.cfg.AgentName
		}
		printPushStart(string(comp.Kind), displayName)

		size, err := pushImageToRegistryStreaming(p.ctx, localImageName, remoteImageName, p.cfg.Account, false)
		if err != nil {
			printPushComplete(false, 0)
			return fmt.Errorf("failed to push %s: %w", comp.Suffix(), err)
		}
		printPushComplete(true, size)
	}
	return nil
}

func (p *PushPipeline) retagLocal() error {
	if p.cfg.SkipBuild {
		// Nothing to retag if we didn't build
		fmt.Fprintf(progressW(), "%s→%s Skipping image push %s(local dev server detected)%s\n", colorCyan, colorReset, colorDim, colorReset) //nolint:errcheck,gosec
		return nil
	}

	fmt.Fprintf(progressW(), "%s→%s Skipping image push %s(local dev server detected)%s\n", colorCyan, colorReset, colorDim, colorReset) //nolint:errcheck,gosec

	dockerCli, err := newDockerClient()
	if err != nil {
		return err
	}

	for _, comp := range p.components {
		local := platformImageTag(comp.ImageName, p.tag, p.cfg.Platform)
		remote := fmt.Sprintf("%s/%s/%s:%s", p.cfg.RegistryHost, p.cfg.Account, comp.ImageName, p.tag)
		if _, err := dockerCli.ImageTag(p.ctx, client.ImageTagOptions{Source: local, Target: remote}); err != nil {
			return fmt.Errorf("failed to retag %s → %s: %w", local, remote, err)
		}
		fmt.Fprintf(progressW(), "  %s✓%s %s%s%s\n", colorGreen, colorReset, colorDim, remote, colorReset) //nolint:errcheck,gosec
	}
	return nil
}

// TransformSpec replaces build blocks with image references in the spec map.
func (p *PushPipeline) TransformSpec() *PushPipeline {
	return p.step(func() error {
		p.transformForRegistry(p.specMap)
		return nil
	})
}

func (p *PushPipeline) registryPath() string {
	return fmt.Sprintf("%s/%s", p.cfg.RegistryHost, p.cfg.Account)
}

func (p *PushPipeline) transformForRegistry(specMap map[string]any) {
	registry := p.registryPath()
	spec.TransformSpecForRegistry(specMap, p.cfg.AgentName, func(imageName string) string {
		return fmt.Sprintf("%s/%s:%s", registry, imageName, p.tag)
	})
}

// CheckRegistration sends the body Register will send, as a dry run, before
// anything is built. The spec in it is a copy put through the same
// TransformSpec and StripSecrets steps, so secret defaults never leave and the
// text matches the real call. README asset URLs aren't known yet; they're
// server URLs, not something a firewall flags.
func (p *PushPipeline) CheckRegistration() *PushPipeline {
	return p.step(func() error {
		data, err := yaml.Marshal(p.specMap)
		if err != nil {
			return fmt.Errorf("failed to marshal spec: %w", err)
		}
		var specCopy map[string]any
		if err := yaml.Unmarshal(data, &specCopy); err != nil {
			return fmt.Errorf("failed to copy spec: %w", err)
		}
		p.transformForRegistry(specCopy)
		spec.StripSecretDefaults(specCopy)
		specContent, err := yaml.Marshal(specCopy)
		if err != nil {
			return fmt.Errorf("failed to marshal transformed spec: %w", err)
		}

		token, err := getAccountToken(p.ctx, p.cfg.Account)
		if err != nil {
			return err
		}
		payload := registrationPayload(p.tag, p.registryPath(), string(specContent), p.readme, nil, string(p.visibility), p.gitMetadata)
		return checkRegistrationPayload(p.ctx, pushBaseURL(), p.cfg.Account, token, p.cfg.AgentName, payload, p.cfg.Verbose)
	})
}

// StripSecrets removes default values from secret inputs.
func (p *PushPipeline) StripSecrets() *PushPipeline {
	return p.step(func() error {
		spec.StripSecretDefaults(p.specMap)
		return nil
	})
}

// LoadReadme reads AGENT.md from the spec's working directory.
func (p *PushPipeline) LoadReadme() *PushPipeline {
	return p.step(func() error {
		workingDir := filepath.Dir(p.cfg.SpecPath)
		if readmePath := findAgentReadme(workingDir); readmePath != "" {
			if data, err := os.ReadFile(readmePath); err == nil { //nolint:gosec
				p.readme = string(data)
			}
		}
		return nil
	})
}

// findAgentReadme returns the path to the agent README in dir, matching
// spec.AgentReadmeFilename case-insensitively, or "" if none exists.
func findAgentReadme(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(e.Name(), spec.AgentReadmeFilename) {
			return filepath.Join(dir, e.Name())
		}
	}
	return ""
}

// UploadReadmeAssets vacuums local images referenced by AGENT.md, uploading them
// to the server so Register can rewrite the stored readme to their CDN URLs.
// Upload failures are non-fatal: the push proceeds with the original relative
// links rather than discarding an already-built, already-pushed image.
func (p *PushPipeline) UploadReadmeAssets() *PushPipeline {
	return p.step(func() error {
		if p.readme == "" {
			return nil
		}
		images := spec.ExtractMarkdownImages(p.readme)
		if len(images) == 0 {
			return nil
		}

		workingDir := filepath.Dir(p.cfg.SpecPath)
		printStep("Uploading AGENT.md images...")
		assets, err := uploadReadmeAssets(p.ctx, pushBaseURL(), p.cfg.Account, p.cfg.AgentName, workingDir, images, p.cfg.Verbose)
		if err != nil {
			printStepFail()
			fmt.Fprintf(progressW(), "  %s!%s could not upload images, continuing with relative links: %v\n", colorYellow, colorReset, err) //nolint:errcheck,gosec
			return nil
		}
		printStepDone(fmt.Sprintf("%d image(s)", len(assets)))
		p.readmeAssets = assets
		return nil
	})
}

// ResolveVisibility queries the server for the current agent state and resolves
// the target visibility, prompting for confirmation if needed.
func (p *PushPipeline) ResolveVisibility() *PushPipeline {
	return p.step(func() error {
		p.visibility = VisibilityPrivate
		if p.cfg.Visibility != VisibilityUnset {
			p.visibility = p.cfg.Visibility
		}

		serverAgent := getAgentFromServer(p.ctx, pushBaseURL(), p.cfg.Account, p.cfg.AgentName, false)

		if serverAgent.Exists && serverAgent.Visibility == string(VisibilityPublic) && p.cfg.Visibility != VisibilityPrivate {
			p.visibility = VisibilityPublic
		}

		needsConfirm := (p.visibility == VisibilityPublic && (!serverAgent.Exists || serverAgent.Visibility != string(VisibilityPublic))) ||
			(p.cfg.Visibility == VisibilityPrivate && serverAgent.Exists && serverAgent.Visibility == string(VisibilityPublic))
		if needsConfirm && !p.cfg.Yes {
			confirmed, err := confirmVisibilityChange(serverAgent.Visibility, string(p.visibility))
			if err != nil {
				// Propagate tui.ErrCanceled (and any other prompt error) so
				// callers can branch on errors.Is(err, tui.ErrCanceled) for a clean exit.
				return err
			}
			if !confirmed {
				// Explicit "No" — collapse onto the same sentinel as esc/ctrl+c
				// so runPush surfaces a single dim "Canceled." line with exit 0
				// for both abort paths instead of a raw "push canceled" error.
				return tui.ErrCanceled
			}
		}

		return nil
	})
}

func (p *PushPipeline) Register() *PushPipeline {
	return p.step(func() error {
		registryPath := p.registryPath()

		transformedSpecData, err := yaml.Marshal(p.specMap)
		if err != nil {
			return fmt.Errorf("failed to marshal transformed spec: %w", err)
		}

		printStep("Registering agent with server...")
		if err := registerAgentWithServer(p.ctx, pushBaseURL(), p.cfg.AgentName, p.tag, registryPath,
			string(transformedSpecData), p.readme, p.readmeAssets, string(p.visibility), p.cfg.Verbose, false, p.cfg.Account, p.gitMetadata); err != nil {
			printStepFail()
			return err
		}
		printStepDone("")

		return nil
	})
}

// printSkippedComponents prints skip messages for components that use pre-built images.
func (p *PushPipeline) printSkippedComponents() {
	if p.astroSpec.Agent.Build == nil && p.astroSpec.Agent.Image != "" {
		fmt.Fprintf(progressW(), "%s→%s Skipping %s[agent]%s using image: %s%s%s\n", //nolint:errcheck,gosec
			colorCyan, colorReset, colorDim, colorReset, colorDim, p.astroSpec.Agent.Image, colorReset)
	}
	for name, knowledge := range p.astroSpec.Knowledge {
		container := knowledge.ResolvedContainer()
		if container.Build == nil && container.Image != "" {
			fmt.Fprintf(progressW(), "%s→%s Skipping %s[knowledge: %s]%s using image: %s%s%s\n", //nolint:errcheck,gosec
				colorCyan, colorReset, colorDim, name, colorReset, colorDim, container.Image, colorReset)
		}
	}
	for name, ingestion := range p.astroSpec.Ingestion {
		if ingestion.Container.Build == nil && ingestion.Container.Image != "" {
			fmt.Fprintf(progressW(), "%s→%s Skipping %s[ingestion: %s]%s using image: %s%s%s\n", //nolint:errcheck,gosec
				colorCyan, colorReset, colorDim, name, colorReset, colorDim, ingestion.Container.Image, colorReset)
		}
	}
}

// PrintSuccess prints the push summary and the command that deploys the build.
func (p *PushPipeline) PrintSuccess() {
	agentURL := fmt.Sprintf("%s/%s/%s",
		strings.TrimSuffix(buildinfo.DefaultServerURL, "/"), p.cfg.Account, p.cfg.AgentName)
	fmt.Fprint(progressW(), msgPushSuccess(p.cfg.AgentName, p.tag, string(p.visibility), agentURL, p.deployCommand())) //nolint:errcheck,gosec
}

// deployCommand deploys this build: from the project's deploy file when it
// has one, otherwise directly.
func (p *PushPipeline) deployCommand() string {
	dir := filepath.Dir(p.cfg.SpecPath)
	file := filepath.Join(dir, deployspec.FileName)
	if _, err := os.Stat(file); err != nil {
		return fmt.Sprintf("%s deploy --build %s", buildinfo.BinaryName, p.tag)
	}
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, file); err == nil && !strings.HasPrefix(rel, "..") {
			file = rel
		}
	}
	return fmt.Sprintf("%s deploy -f %s --build %s", buildinfo.BinaryName, file, p.tag)
}
