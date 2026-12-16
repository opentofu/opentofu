// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package applying

import (
	"context"
	"fmt"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/checks"
	"github.com/opentofu/opentofu/internal/engine/internal/exec"
	"github.com/opentofu/opentofu/internal/engine/internal/execgraph"
	"github.com/opentofu/opentofu/internal/engine/plugins"
	"github.com/opentofu/opentofu/internal/lang/eval"
	"github.com/opentofu/opentofu/internal/lang/grapheval"
	"github.com/opentofu/opentofu/internal/plans"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// ApplyPlannedChanges is a temporary placeholder entrypoint for a new approach
// to applying based on an execution graph generated during the planning phase.
//
// The signature here is a little confusing because we're currently reusing
// our old-style plan and state models, even though their shape isn't quite
// right for what we need here. A future version of this function will hopefully
// have a signature more tailored to the needs of the new apply engine, once
// we have a stronger understanding of what those needs are.
func ApplyPlannedChanges(ctx context.Context, plan *plans.Plan, configInst *eval.ConfigInstance, plugins plugins.Plugins, persistState PersistState) (*states.State, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	// NOTE: The current runtime starts off with a copy of checks from
	// the plan. Since we visit each node and don't perform graph
	// surgery here, we can just start with a fresh set of check results
	checkReport := &checks.ReportedChecks{}
	ctx = checks.ContextWithCheckReporting(ctx, checkReport)
	ctx = checks.ContextWithSeverity(ctx, func(addr addrs.Checkable) tfdiags.Severity {
		switch addr.CheckableKind() {
		case addrs.CheckableOutputValue:
			if plan.Destroying {
				// The current runtime skips evaluating these all in the first place.
				// However, going from a NOP to a Warning in this edge case is probably fine?
				return tfdiags.Warning
			}
		case addrs.CheckableCheck:
			return tfdiags.Warning
		}
		return tfdiags.Error
	})
	ctx = grapheval.ContextWithRequestTracker(ctx, grapheval.NewRequestTracker())

	glue := &evalGlue{
		// graph field populated below before we actually use the oracle
		// during graph execution.
	}
	oracle, moreDiags := configInst.ApplyOracle(ctx, glue)
	diags = diags.Append(moreDiags)
	if moreDiags.HasErrors() {
		return nil, diags
	}

	execGraph, execOps, moreDiags := compileExecutionGraph(ctx, plan, oracle, plugins, persistState)
	diags = diags.Append(moreDiags)
	if moreDiags.HasErrors() {
		return nil, diags
	}
	glue.graph = execGraph
	glue.ops = execOps

	moreDiags = execGraph.Execute(ctx)
	diags = diags.Append(moreDiags)

	// We skip updating the output values for the new state when destroying
	// because after destroy output values would be in a confusing state due to
	// referring to resource instance objects that no longer exist.
	newState, moreDiags := execOps.Finish(ctx, !plan.Destroying)
	diags = diags.Append(moreDiags)

	// NOTE: The current runtime has a few scenarios where it copies
	// the checks from the plan (refresh-only), but that should not
	// be necessary due to how we structured the this runtime.
	newState.CheckResults = states.NewCheckResults(checkReport.State())

	return newState, diags
}

type evalGlue struct {
	graph *execgraph.CompiledGraph
	ops   *execOperations
}

// ResourceInstanceFinalState implements [eval.ApplyGlue].
func (e *evalGlue) ResourceInstanceFinalState(ctx context.Context, addr addrs.AbsResourceInstance) (cty.Value, tfdiags.Diagnostics) {
	if addr.Resource.Resource.Mode == addrs.EphemeralResourceMode {
		if e.ops.completedExecution {
			// Exec operations has completed and we are in CheckAll collection
			// This resource was not visited during the execops walk and is therefore
			// not needed.
			return cty.DynamicVal, nil
		}

		// TODO consider reworking ResourceInstanceFinalState to provide the DesiredResourceInstance like plan
		inst, configDiags := e.ops.configOracle.DesiredResourceInstance(ctx, addr)
		if configDiags.HasErrors() {
			// Already reported via CheckAll
			return cty.DynamicVal, nil
		}
		configMeta := e.ops.configOracle.ResourceInstanceObjectMeta(ctx, inst.Addr.CurrentObject())
		if configMeta == nil {
			// Should not happen: the evaluator is required to always produce
			// non-nil metadata for a desired object.
			panic(fmt.Sprintf("no metadata available for desired object %s", inst.Addr))
		}
		meta := exec.BuildResourceInstanceObjectMeta(inst.Addr.CurrentObject(), configMeta, (*states.ResourceInstanceObjectFull)(nil))

		providerInstUnmarked, providerInstMarks := meta.ProviderInstance.Unmark()
		// TODO: What should we do with these marks, if anything?
		_ = providerInstMarks
		providerInst, ok := providerInstUnmarked.ValueOk()
		if !ok {
			// If we don't even know which provider instance we're supposed to be
			// talking to then we can't proceed any further.
			return cty.DynamicVal, nil
		}

		val, diags := e.ops.providers.OpenEphemeralResourceInstance(ctx, inst.Addr, inst.ConfigVal, providerInst, contextTracer(ctx).Tracer)
		if val == cty.NilVal {
			val = cty.DynamicVal
		}
		return val, diags
	}
	return e.graph.ResourceInstanceValue(ctx, addr), nil
}

// ProviderFunction implements [eval.ApplyGlue].
func (e *evalGlue) ConfiguredFunction(ctx context.Context, pf addrs.ProviderFunction, providerInst addrs.AbsProviderInstanceCorrect, rng hcl.Range) (function.Function, tfdiags.Diagnostics) {
	return e.ops.providers.ConfiguredFunction(ctx, providerInst, pf, rng)
}
