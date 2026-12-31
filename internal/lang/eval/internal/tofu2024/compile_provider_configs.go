// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tofu2024

import (
	"context"

	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/configs"
	"github.com/opentofu/opentofu/internal/instances"
	"github.com/opentofu/opentofu/internal/lang/eval/internal/configgraph"
	"github.com/opentofu/opentofu/internal/lang/eval/internal/evalglue"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

func compileModuleInstanceProviderConfigs(
	ctx context.Context,
	configs map[string]*configs.Provider,
	declScope exprs.Scope,
	reqdProviders map[string]*configs.RequiredProvider,
	moduleInstanceAddr addrs.ModuleInstance,
	providers evalglue.Providers,
	extraMarks cty.ValueMarks,
) map[addrs.LocalProviderConfig]*configgraph.ProviderConfig {
	ret := make(map[addrs.LocalProviderConfig]*configgraph.ProviderConfig, len(configs))

	for _, config := range configs {
		localAddr := addrs.LocalProviderConfig{
			LocalName: config.Name,
			Alias:     config.Alias,
		}
		ret[localAddr] = compileProviderConfig(ctx, config, declScope, reqdProviders, moduleInstanceAddr, providers, extraMarks)
	}

	return ret
}

func compileProviderConfig(
	ctx context.Context,
	config *configs.Provider,
	declScope exprs.Scope,
	reqdProviders map[string]*configs.RequiredProvider,
	moduleInstanceAddr addrs.ModuleInstance,
	providers evalglue.Providers,
	extraMarks cty.ValueMarks,
) *configgraph.ProviderConfig {
	providerAddr := addrs.ImpliedProviderForUnqualifiedType(config.Name)
	if reqd, ok := reqdProviders[config.Name]; ok {
		providerAddr = reqd.Type
	}

	// Provider configuration blocks don't have an explicit depends_on argument,
	// but to make this as similar as possible to how we handle other similar
	// block types we'll use the depends_on compiler with an always-empty
	// traversal set as our vehicle for getting the extraMarks into the
	// instance selector and then into the CompileProviderInstance callback
	// below.
	sharedDeps, compileInstanceDeps := compileDependsOn(nil, declScope, extraMarks)

	var configEvalable exprs.Evalable
	configSchema, diags := providers.ProviderConfigSchema(ctx, providerAddr)
	if diags.HasErrors() {
		configEvalable = exprs.ForcedErrorEvalable(diags, tfdiags.SourceRangeFromHCL(config.DeclRange))
	} else if configSchema == nil {
		panic("Is this possible, do we need a diagnostic here?")
	} else if configSchema == evalglue.StaticProviderSchema {
		// Assumed static context, I don't love this sort of flagging though
		configEvalable = exprs.EvalableHCLExpression(&hclsyntax.LiteralValueExpr{Val: cty.DynamicVal})
	} else {
		spec := configSchema.Block.DecoderSpec()
		configEvalable = exprs.EvalableHCLBodyWithDynamicBlocks(config.Config, spec)
	}

	addr := addrs.AbsProviderConfigCorrect{
		Module: moduleInstanceAddr,
		Config: addrs.ProviderConfigCorrect{
			Provider: providerAddr,
			Alias:    config.Alias,
		},
	}

	return &configgraph.ProviderConfig{
		Addr:             addr,
		ProviderAddr:     providerAddr,
		InstanceSelector: compileInstanceSelector(ctx, addr, declScope, config.ForEach, nil, nil, sharedDeps),
		CompileProviderInstance: func(ctx context.Context, key addrs.InstanceKey, repData instances.RepetitionData) *configgraph.ProviderInstance {
			instanceScope := instanceLocalScope(declScope, repData)
			instanceDeps := compileInstanceDeps(instanceScope)

			// Note that repetitionMarks also incorporates any marks from the
			// depends_on argument, which got evaluated as part of the instance
			// selector just as a convenient once-per-resource evaluation hook.
			repetitionMarks := repData.AllValueMarks()
			configgraph.RemoveNonDependencyMarks(repetitionMarks)

			// Some language features related to resource blocks cause extra
			// transformations of the configuration value, so we'll deal
			// with those by transforming what we get from just evaluating
			// the main config body.
			configValuer := configgraph.ValuerOnce(exprs.DerivedValuerContext(
				exprs.NewClosure(configEvalable, instanceScope),
				func(ctx context.Context, src exprs.Value, diags tfdiags.Diagnostics) (exprs.Value, tfdiags.Diagnostics) {
					v := src.Unwrap()
					if len(repetitionMarks) != 0 {
						v = v.WithMarks(repetitionMarks)
					}
					instDepMarks, moreDiags := instanceDeps.Marks(ctx)
					diags = diags.Append(moreDiags)
					if len(instDepMarks) != 0 {
						v = v.WithMarks(instDepMarks)
					}

					if configSchema != nil {
						diags = diags.Append(configSchema.Block.ValidateEphemeralReferences(v))
					}

					return src.Wrap(v), diags
				},
			), "Value of %s", providerAddr)

			return &configgraph.ProviderInstance{
				Addr: addrs.AbsProviderInstanceCorrect{
					Config: addrs.AbsProviderConfigCorrect{
						Module: moduleInstanceAddr,
						Config: addrs.ProviderConfigCorrect{
							Provider: providerAddr,
							Alias:    config.Alias,
						},
					},
					Key: key,
				},
				ProviderAddr: providerAddr,
				ConfigValuer: configValuer,
				ValidateConfig: func(ctx context.Context, v cty.Value) tfdiags.Diagnostics {
					return providers.ValidateProviderConfig(ctx, providerAddr, v)
				},
			}
		},
	}
}
