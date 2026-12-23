// Package aigateway holds the Astro AI Gateway env that every CLI run path gives an agent.
package aigateway

import spec "github.com/astropods/astro-spec"

// DefaultModel must match astro-server's aigateway.DefaultModel.
const DefaultModel = "claude-sonnet-4-6"

// ModelEnv maps MODEL_<name> to the model the deployer selects by default.
func ModelEnv(s *spec.AstroSpec) map[string]string {
	env := map[string]string{}
	for name, model := range s.Models {
		if !model.IsGateway() {
			continue
		}
		v := DefaultModel
		if opts := model.ResolvedModels(); len(opts) > 0 {
			v = opts[0]
		}
		env["MODEL_"+spec.SanitizeEnvName(name)] = v
	}
	return env
}
