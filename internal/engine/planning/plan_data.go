// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package planning

import (
	"context"
	"fmt"
	"log"

	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/checks"
	"github.com/opentofu/opentofu/internal/engine/contextstop"
	"github.com/opentofu/opentofu/internal/engine/internal/exec"
	"github.com/opentofu/opentofu/internal/lang/eval"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/plans"
	"github.com/opentofu/opentofu/internal/plans/objchange"
	"github.com/opentofu/opentofu/internal/providers"
	"github.com/opentofu/opentofu/internal/resources"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

func (p *planGlue) planDesiredDataResourceInstance(ctx context.Context, inst *eval.DesiredResourceInstance) (ret *resourceInstanceObject, diags tfdiags.Diagnostics) {
	tracer := contextTracer(ctx)
	if cb := tracer.StartDataResourceInstancePlanning; cb != nil {
		ctx = cb(ctx, inst.Addr)
	}
	if cb := tracer.EndDataResourceInstancePlanning; cb != nil {
		defer func() { // closure to delay evaluating diags until we return
			cb(ctx, inst.Addr, diags)
		}()
	}

	configMeta := p.oracle.ResourceInstanceObjectMeta(ctx, inst.Addr.CurrentObject())
	if configMeta == nil {
		// Should not happen: the evaluator is required to always produce
		// non-nil metadata for a desired object.
		panic(fmt.Sprintf("no metadata available for desired object %s", inst.Addr))
	}
	// Data resource instances don't have meaningful prior state (we store it
	// only for ancillary uses like the "tofu console" command) and so the
	// metadata is always exclusively from the configuration.
	meta := exec.BuildResourceInstanceObjectMeta(inst.Addr.CurrentObject(), configMeta, (*states.ResourceInstanceObjectFullSrc)(nil))
	nestedCheck := meta.NestedCheckAddr != nil

	ret = &resourceInstanceObject{
		Addr:               inst.Addr.CurrentObject(),
		PrevRoundAddr:      inst.Addr.CurrentObject(),
		ConfigDependencies: addrs.MakeSet[addrs.AbsResourceInstanceObject](),
		Provider:           meta.Provider,

		// We'll start off with a completely-unknown placeholder value, but
		// we might refine this to be more specific as we learn more below.
		PlaceholderValue: cty.DynamicVal,

		// NOTE: PlannedChange remains nil until we actually produce a plan,
		// so early returns with errors are not guaranteed to have a valid
		// change object. Evaluation falls back on using PlaceholderValue
		// when no planned change is present.
	}

	// We need to determine whether an implicit move has been made on this data resource.
	// We do not move data resources otherwise
	// but some operations may depend on this functionality.
	// See TestContext2Apply_dataDependsOn
	prevStateInfo, moveDiags := p.locateStateForConfig(ctx, inst.Addr)
	diags = diags.Append(moveDiags)
	if diags.HasErrors() {
		return ret, diags
	}

	if prevStateInfo.isImplicit() {
		// due to a quirk in how moves are handled,
		// if it's an implied move, we save state
		// in the prevAddr instead of current.
		ret.PrevRoundAddr = prevStateInfo.from.CurrentObject()
	}

	for dep := range inst.RequiredResourceInstances.All() {
		ret.ConfigDependencies.Add(dep.CurrentObject())
	}

	// There are various reasons why we might need to defer final planning
	// of this to a later round. The following is not exhaustive but is a
	// placeholder to show where deferral might fit in.
	if p.desiredResourceInstanceMustBeDeferred(inst, meta) {
		// For now, we emulate the original engine, which treats
		// deferral as not-touching the resource at all.
		// See notes below for potential future enhancements.
		return &resourceInstanceObject{
			PlaceholderValue: deferredVal(cty.DynamicVal),
		}, diags
	}

	providerInstUnmarked, providerInstMarks := meta.ProviderInstance.Unmark()
	// TODO: What should we do with these marks, if anything?
	_ = providerInstMarks
	providerInstAddr, ok := providerInstUnmarked.ValueOk()
	if !ok {
		// TODO: Record that this was deferred because we don't yet know which
		// provider instance it belongs to.
		return ret, diags
	}

	if nestedCheck {
		defer func() {
			if diags.HasErrors() {
				// I don't love doing the check reporting in the engine.  It's weird and feels wrong.
				// However, given the design of the diags flow in the apply engine, this is currently
				// the only option.
				checks.ReportCheckInContext(ctx, meta.NestedCheckAddr, addrs.CheckDataResource, checks.StatusFail, diags.Err().Error())
				ret.PlaceholderValue = exprs.AsEvalError(ret.PlaceholderValue)
			} else {
				checks.ReportCheckInContext(ctx, meta.NestedCheckAddr, addrs.CheckDataResource, checks.StatusPass, "")
			}
			// We're just going to jump in here and hide away any errors for nested
			// data blocks.
			// NOTE: this only works because of named return values and I don't love it.
			diags = tfdiags.OverrideAll(diags, tfdiags.Warning, func() tfdiags.DiagnosticExtraWrapper {
				return &addrs.CheckRuleDiagnosticExtra{
					CheckRule: addrs.NewCheckRule(ret.Addr.InstanceAddr, addrs.CheckDataResource, 0),
				}
			})

			if ret.PlannedChange != nil || p.planCtx.refreshOnly {
				// Already planned
				return
			}
			// If we are a nested block, then we want to create a plannedChange that
			// tells OpenTofu to reload the data block during the apply stage even if
			// we managed to get the data now.
			// Another consideration is that if we failed to load the data, we need to
			// disguise that for a nested block. Nested blocks will report the overall
			// check as failed but won't affect the rest of the plan operation or block
			// an apply operation.

			ret.PlannedChange = &plans.ResourceInstanceChange{
				Addr:        ret.Addr.InstanceAddr,
				PrevRunAddr: ret.PrevRoundAddr.InstanceAddr,
				ProviderAddr: addrs.AbsProviderConfig{
					// FIXME: This is a lossy shim to the old-style provider instance
					// address representation, since our old models aren't yet updated
					// to support the modern one. It cannot handle a provider config
					// inside a module call that uses count or for_each.
					Module:   providerInstAddr.Config.Module.Module(),
					Provider: providerInstAddr.Config.Config.Provider,
					Alias:    providerInstAddr.Config.Config.Alias,
				},
				Change: plans.Change{
					Action: plans.Read,
					Before: cty.NullVal(ret.PlaceholderValue.Type()),
					After:  ret.PlaceholderValue,
				},
				ActionReason: plans.ResourceInstanceReadBecauseCheckNested,
			}
		}()
	}

	providerClient, moreDiags := p.providerClient(ctx, providerInstAddr)
	if providerClient == nil {
		moreDiags = moreDiags.Append(tfdiags.AttributeValue(
			tfdiags.Error,
			"Provider instance not available",
			fmt.Sprintf("Cannot plan %s because its associated provider instance %s cannot initialize.", inst.Addr, providerInstAddr),
			nil,
		))
	}
	diags = diags.Append(moreDiags)
	if moreDiags.HasErrors() {
		return ret, diags
	}

	resourceType := resources.NewDataResourceType(meta.Provider, meta.ResourceType, providerClient)

	requiredChanges := addrs.CollectSet(objchange.PrereqChangesForValue(inst.ConfigVal))
	depsPending := len(requiredChanges) != 0
	configKnown := inst.ConfigVal.IsWhollyKnown()
	if depsPending || !configKnown {
		var reason plans.ResourceInstanceChangeActionReason
		switch {
		case nestedCheck:
			// Check takes precedence
			reason = plans.ResourceInstanceReadBecauseCheckNested
		case !configKnown:
			// log.Printf("[TRACE] planDataSource: %s configuration not fully known yet, so deferring to apply phase", n.Addr)
			reason = plans.ResourceInstanceReadBecauseConfigUnknown
		case depsPending:
			// NOTE: depsPending can be true at the same time as configKnown
			// is false; configKnown takes precedence because it's more
			// specific.
			// log.Printf("[TRACE] planDataSource: %s configuration is fully known, at least one dependency has changes pending", n.Addr)
			reason = plans.ResourceInstanceReadBecauseDependencyPending
		}

		// The configuration for this data resource instance is relying on
		// values that won't be finalized until the apply phase, so we'll need
		// to delay reading this until the apply phase.
		// Note that this is not "deferral" in the sense of "deferred actions":
		// that terminology refers to skipping any actions for a particular
		// resource instance _even in the apply phase_ of this round, whereas
		// "delaying" here just means that it gets read in the apply phase
		// instead of during the plan phase.
		//
		// TODO: We should also used [derivedFromDeferredVal] somewhere in this
		// function to handle when this is derived from something that _is_
		// being completely deferred in this round, in which case we must also
		// defer reading this data resource instance to a future round.

		// We only do this if we're not in refresh-only mode!
		if !p.planCtx.refreshOnly {
			ret, moreDiags = p.planDelayedDataResourceInstance(ctx, inst, providerInstAddr, providerClient, reason, ret)
			diags = diags.Append(moreDiags)
		}
		return ret, diags
	}

	schema, moreDiags := resourceType.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return ret, diags
	}

	validateDiags := resourceType.ValidateConfig(ctx, inst.ConfigVal)
	// FIXME Needs that InConfigBody thing, see (*DataResourceType).Read
	// for more details, that's gotta be fixed too.
	diags = diags.Append(validateDiags)
	if diags.HasErrors() {
		return ret, diags
	}

	unmarkedConfigVal, _ := inst.ConfigVal.UnmarkDeepWithPaths()
	proposedNewVal, unkDiags := resourceType.UnknownValue(ctx, unmarkedConfigVal, inst.Addr)
	diags = diags.Append(unkDiags)
	if diags.HasErrors() {
		// This only happens when there's issues getting the schema
		return ret, diags
	}

	readCtx := ctx
	if cb := tracer.StartDataResourceInstanceRead; cb != nil {
		readCtx = cb(ctx, inst.Addr, proposedNewVal)
	}
	diags = diags.Append(contextstop.CheckStop(readCtx))
	if diags.HasErrors() {
		return ret, diags
	}

	resp, readDiags := resourceType.Read(readCtx, &resources.DataResourceReadRequest{
		ResourceAddress: inst.Addr,
		ConfigValue:     inst.ConfigVal,
	}, inst.Addr.CurrentObject())
	diags = diags.Append(readDiags)

	if cb := tracer.EndDataResourceInstanceRead; cb != nil {
		resultVal := cty.DynamicVal
		if resp.Result != cty.NilVal {
			// Note: resourceType.Read applies "sensitive" marks to Result
			resultVal = resp.Result
		}
		cb(readCtx, inst.Addr, resultVal, diags.Err())
	}
	diags = diags.Append(contextstop.CheckStop(readCtx))

	if diags.HasErrors() {
		return ret, diags
	}

	encodedVal, err := states.EncodeValueJSONWithMetadata(resp.Result, schema.Block.ImpliedType())
	if err != nil {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Failed to encode resource state",
			fmt.Sprintf("Failed to encode state for %s after data resource read: %s.", inst.Addr, tfdiags.FormatError(err)),
		))
		return ret, diags
	}

	dataResourceState := &states.ResourceInstanceObjectFullSrc{
		Value:                encodedVal,
		Status:               resp.Status,
		ProviderInstanceAddr: providerInstAddr,
		ResourceType:         meta.ResourceType,
		SchemaVersion:        uint64(schema.Version),
		// TODO: Populate these Dependencies based on the dependencies in the state
		// See plan_managed.go for a similar problem
		// Dependencies:         resp.Dependencies,
	}

	ret.RefreshedState = dataResourceState
	ret.UpgradedState = dataResourceState

	// Since we've already read the data source during the planning phase,
	// we don't need a PlannedChange here and can instead just use the result
	// as the PlaceholderValue.
	ret.PlaceholderValue = resp.Result

	return ret, diags
}

// planDelayedDataResourceInstance deals with the situation where a data
// resource instance has a configuration that includes values that won't be
// finalized and known until the apply phase.
//
// In that case we produce a planned action to read the resource instance during
// the apply phase, and then use a marked placeholder for ongoing evaluation.
//
// This is called by [planDesiredDataResourceInstance] after it has already
// partially-constructed the [resourceInstanceObject] to return, so that's
// passed in as "ret" and then modified in-place before returning it. The
// caller is expected to then just return that result verbatim.
func (p *planGlue) planDelayedDataResourceInstance(ctx context.Context, inst *eval.DesiredResourceInstance, providerAddr addrs.AbsProviderInstanceCorrect, providerClient providers.Interface, reason plans.ResourceInstanceChangeActionReason, ret *resourceInstanceObject) (*resourceInstanceObject, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	resourceType := resources.NewDataResourceType(providerAddr.Config.Config.Provider, inst.Addr.Resource.Resource.Type, providerClient)

	unmarkedConfigVal, configMarkPaths := inst.ConfigVal.UnmarkDeepWithPaths()
	// Note: UnknownValue only returns diags when there are problems with the schema
	proposedNewVal, schemaDiags := resourceType.UnknownValue(ctx, unmarkedConfigVal, inst.Addr)
	proposedNewVal = proposedNewVal.MarkWithPaths(configMarkPaths)

	if schemaDiags.HasErrors() {
		// We don't return the schema-loading diagnostics directly here because
		// they should have already been returned by earlier code, but we do
		// return a more specific error to make it clear that this specific
		// resource instance was unplannable because of the problem.
		diags = diags.Append(tfdiags.AttributeValue(
			tfdiags.Error,
			"Resource type schema unavailable",
			fmt.Sprintf(
				"Cannot plan %s because provider %s failed to return the schema for its resource type %q.",
				inst.Addr, providerAddr.Config.Config.Provider, inst.Addr.Resource.Resource.Type,
			),
			nil, // this error belongs to the whole resource config
		))
		return ret, diags
	}

	prevState := p.planCtx.prevRoundState.SyncWrapper().ResourceInstanceObjectFull(inst.Addr.CurrentObject())

	// Apply detects that the data source will need to be read by the After
	// value containing unknowns from PlanDataResourceObject.
	ret.PlannedChange = &plans.ResourceInstanceChange{
		Addr:         inst.Addr,
		PrevRunAddr:  inst.Addr,
		ProviderAddr: providerAddr.Config.Module.ProviderConfigDefault(providerAddr.Config.Config.Provider),
		Action:       plans.Read,
		Before:       cty.NullVal(proposedNewVal.Type()), // this is provided to the execgraph_data during read as "priorStateRef"
		After:        proposedNewVal,
		ActionReason: reason,
	}
	ret.ProviderInst = providerAddr
	ret.RefreshedState = prevState
	ret.UpgradedState = prevState

	// TODO post-diff hook

	return ret, diags

	// TODO: It would be nice to also report the requiredChanges set in a way
	// that would allow us to enumerate in the UI exactly which managed
	// resource instances are blocking the reading of this data resource
	// instance, but that's less important than making sure the generated
	// execution graph respects those dependencies.
	//
	// When we do this note that there can be unknown values in the config
	// even when there aren't any required changes, such as if for some
	// reason the data resource configuration includes a call to an
	// impure function like "timestamp", so we should make sure the UI still
	// does something sensible when requiredChanges is empty.
}

func (p *planGlue) planOrphanDataResourceInstance(ctx context.Context, addr addrs.AbsResourceInstance, state *states.ResourceInstanceObjectFullSrc) (*resourceInstanceObject, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	ret := &resourceInstanceObject{
		Addr:               addr.CurrentObject(),
		PrevRoundAddr:      addr.CurrentObject(),
		ConfigDependencies: addrs.MakeSet[addrs.AbsResourceInstanceObject](),
		Provider:           state.ProviderInstanceAddr.Config.Config.Provider,
		PlaceholderValue:   cty.NullVal(cty.DynamicPseudoType),
		RefreshedState:     state,
		UpgradedState:      state,
	}

	currentRunAddr := addr
	movedToAddress := p.locateExecutedMove(currentRunAddr)

	if movedToAddress != nil {
		// We were part of a move already and can safely be ignored
		// For data resources, moves only happen implicitly, and so
		// we don't have to worry if there's already a state here.
		log.Printf("[TRACE] Potentially orphaned resource %s was recorded as being moved to %s and is therefore not orphaned", currentRunAddr, *movedToAddress)
		return ret, diags
	}

	// TODO: during destroy, we need to do an early read here.
	// See TestContext2Apply_destroyDataCycle

	providerConfig := state.ProviderInstanceAddr.Config

	providerClient, moreDiags := p.providerClient(ctx, state.ProviderInstanceAddr)
	if providerClient == nil {
		moreDiags = moreDiags.Append(tfdiags.AttributeValue(
			tfdiags.Error,
			"Provider instance not available",
			fmt.Sprintf("Cannot plan %s because its associated provider instance %s cannot initialize.", addr, state.ProviderInstanceAddr),
			nil,
		))
	}
	diags = diags.Append(moreDiags)
	if moreDiags.HasErrors() {
		return ret, diags
	}

	resourceType := resources.NewDataResourceType(providerConfig.Config.Provider, addr.Resource.Resource.Type, providerClient)
	schema, schemaDiags := resourceType.LoadSchema(ctx)
	diags = diags.Append(schemaDiags)
	if schemaDiags.HasErrors() {
		return ret, diags
	}

	ty := schema.Block.ImpliedType().WithoutOptionalAttributesDeep()

	prevVal, err := state.Value.Decode(ty)
	if err != nil {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Failed to decode data resource from state",
			fmt.Sprintf("Failed to decode state for %s, this is probably a bug in the runtime: %s.", addr, tfdiags.FormatError(err)),
		))
	}
	ret.PlannedChange = &plans.ResourceInstanceChange{
		Addr:        addr,
		PrevRunAddr: addr,
		DeposedKey:  addrs.NotDeposed,
		ProviderAddr: addrs.AbsProviderConfig{
			// FIXME: This is a lossy shim to the old-style provider instance
			// address representation, since our old models aren't yet updated
			// to support the modern one. It cannot handle a provider config
			// inside a module call that uses count or for_each.
			Module:   providerConfig.Module.Module(),
			Provider: providerConfig.Config.Provider,
			Alias:    providerConfig.Config.Alias,
		},
		Private: state.Private,
		Action:  plans.Delete,
		Before:  prevVal,
		After:   cty.NullVal(cty.DynamicPseudoType),
	}
	return ret, diags
}
