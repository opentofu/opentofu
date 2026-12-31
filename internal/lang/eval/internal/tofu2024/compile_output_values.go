// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tofu2024

import (
	"context"
	"slices"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/configs"
	"github.com/opentofu/opentofu/internal/lang/eval/internal/configgraph"
	"github.com/opentofu/opentofu/internal/lang/evalchecks"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/lang/marks"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

func compileModuleInstanceOutputValues(
	_ context.Context,
	configs map[string]*configs.Output,
	declScope exprs.Scope,
	moduleInstAddr addrs.ModuleInstance,
	extraMarks cty.ValueMarks,
) map[addrs.OutputValue]*configgraph.OutputValue {
	ret := make(map[addrs.OutputValue]*configgraph.OutputValue, len(configs))
	for name, vc := range configs {
		addr := addrs.OutputValue{Name: name}
		instAddr := moduleInstAddr.OutputValue(name)

		dependsOn, _ := compileDependsOn(vc.DependsOn, declScope, extraMarks)

		value := configgraph.ValuerOnce(exprs.DerivedValuerContext(
			exprs.NewClosure(exprs.EvalableHCLExpression(vc.Expr), declScope),
			func(ctx context.Context, src exprs.Value, diags tfdiags.Diagnostics) (exprs.Value, tfdiags.Diagnostics) {
				v := src.Unwrap()
				_, vMarks := v.UnmarkDeep()

				// From node_output.go
				// For root module outputs in particular, an output value must be
				// statically declared as sensitive in order to dynamically return
				// a sensitive result, to help avoid accidental exposure in the state
				// of a sensitive value that the user doesn't want to include there.
				if moduleInstAddr.IsRoot() {
					if !vc.Sensitive && vMarks.Has(marks.Sensitive) {
						diags = diags.Append(src.Diagnostic(&hcl.Diagnostic{
							Severity: hcl.DiagError,
							Summary:  "Output refers to sensitive values",
							Detail: `To reduce the risk of accidentally exporting sensitive data that was intended to be only internal, OpenTofu requires that any root module output containing sensitive data be explicitly marked as sensitive, to confirm your intent.

If you do intend to export this data, annotate the output value as sensitive by adding the following argument:
    sensitive = true`,
							Extra: evalchecks.DiagnosticCausedByConfidentialValues(true),
						}))
					}
					if vc.Ephemeral {
						diags = diags.Append(src.Diagnostic(&hcl.Diagnostic{
							Severity: hcl.DiagError,
							Summary:  "Invalid output configuration",
							Detail:   "Root modules are not allowed to have outputs defined as ephemeral",
						}))
					}
				}

				if !vc.Ephemeral && vMarks.Has(marks.Ephemeral) {
					diags = diags.Append(src.Diagnostic(&hcl.Diagnostic{
						Severity: hcl.DiagError,
						Summary:  "Output does not allow ephemeral value",
						Detail:   "The value that was generated for the output is ephemeral, but it is not configured to allow one.",
						Extra:    evalchecks.DiagnosticCausedByConfidentialValues(true),
					}))
				}

				marks, markDiags := dependsOn.Marks(ctx)
				diags = diags.Append(markDiags)
				return src.Wrap(v.WithMarks(marks)), diags
			},
		), "Value of %s", instAddr)
		ret[addr] = &configgraph.OutputValue{
			Addr:     instAddr,
			RawValue: value,

			TargetType:     vc.ConstraintType,
			TargetDefaults: vc.TypeDefaults,

			ForceSensitive: vc.Sensitive,
			ForceEphemeral: vc.Ephemeral,
			Preconditions:  slices.Collect(compileCheckRules(vc.Preconditions, declScope)),
		}
	}
	return ret
}
