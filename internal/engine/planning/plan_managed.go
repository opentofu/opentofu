// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package planning

import (
	"context"
	"fmt"
	"log"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/engine/internal/exec"
	"github.com/opentofu/opentofu/internal/lang/eval"
	"github.com/opentofu/opentofu/internal/lang/evalchecks"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/lang/marks"
	"github.com/opentofu/opentofu/internal/plans"
	"github.com/opentofu/opentofu/internal/plans/objchange"
	"github.com/opentofu/opentofu/internal/providers"
	"github.com/opentofu/opentofu/internal/resources"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

func (p *planGlue) planDesiredManagedResourceInstance(
	ctx context.Context,
	inst *eval.DesiredResourceInstance,
) (ret *resourceInstanceObject, diags tfdiags.Diagnostics) {
	ret = &resourceInstanceObject{
		Addr:               inst.Addr.CurrentObject(),
		UnmovedStateAddr:   inst.Addr.CurrentObject(),
		ConfigDependencies: addrs.MakeSet[addrs.AbsResourceInstanceObject](),
		StateDependencies:  addrs.MakeSet[addrs.AbsResourceInstanceObject](),

		// We'll start off with a completely-unknown placeholder value, but
		// we might refine this to be more specific as we learn more below.
		PlaceholderValue: cty.DynamicVal,

		// NOTE: PlannedChange remains nil until we actually produce a plan,
		// so early returns with errors are not guaranteed to have a valid
		// change object. Evaluation falls back on using PlaceholderValue
		// when no planned change is present.
	}
	for dep := range inst.RequiredResourceInstances.All() {
		ret.ConfigDependencies.Add(dep.CurrentObject())
	}

	prevStateInfo, moveDiags := p.locateStateForConfig(ctx, inst.Addr)
	diags = diags.Append(moveDiags)
	if diags.HasErrors() {
		return ret, diags
	}

	configMeta := p.oracle.ResourceInstanceObjectMeta(ctx, inst.Addr.CurrentObject())
	if configMeta == nil {
		// Should not happen: the evaluator is required to always produce
		// non-nil metadata for a desired object.
		panic(fmt.Sprintf("no metadata available for desired object %s", inst.Addr))
	}
	diags = diags.Append(validateDesiredResourceInstanceMeta(inst.Addr, configMeta))
	if diags.HasErrors() {
		// If the metadata isn't valid then we'll halt here to avoid returning
		// potentially-confusing errors in the remaining logic below.
		return ret, diags
	}

	// Inject import command address if applicable
	for _, stmt := range p.planCtx.importCommandTargets {
		if stmt.Addr.Equal(inst.Addr) {
			configMeta = append(configMeta, eval.ModuleConfiguredResourceInstanceObjectMeta{
				ConfiguredResourceInstanceObjectMeta: &eval.ConfiguredResourceInstanceObjectMeta{
					ImportStatement: stmt,
					// DeclRange is intentionally nil
				},
			})
		}
	}

	meta := exec.BuildResourceInstanceObjectMeta(inst.Addr.CurrentObject(), configMeta, prevStateInfo.state)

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
		// We intentionally continue anyway, because we'll make a best effort
		// to produce a speculative plan based on the information we _do_ know
		// in case that allows us to detect a problem sooner. The important
		// thing is that in the deferred case we won't actually propose any
		// planned changes for this resource instance.
		/*defer func() {
			// Our result must be marked as deferred, whichever return path
			// we leave through.
			if ret != nil && ret.PlannedChange != nil && ret.PlannedChange.After != cty.NilVal {
				ret.PlannedChange.After = deferredVal(ret.PlannedChange.After)
			}
			if ret != nil && ret.PlaceholderValue != cty.NilVal {
				ret.PlaceholderValue = deferredVal(ret.PlaceholderValue)
			}
		}()*/
	}

	tracer := contextTracer(ctx)
	if cb := tracer.StartManagedResourceInstanceObjectPlanning; cb != nil {
		ctx = cb(ctx, inst.Addr.CurrentObject())
	}
	if cb := tracer.EndManagedResourceInstanceObjectPlanning; cb != nil {
		defer func() { // closure to delay evaluating diags until we return
			cb(ctx, inst.Addr.CurrentObject(), diags)
		}()
	}

	ret.Provider = meta.Provider
	replaceOrder, ok := meta.ReplaceOrder.ValueOk()
	if ok {
		ret.ReplaceOrder = replaceOrder
		if replaceOrder == resources.ReplaceDeleteFirst {
			// TODO: For now the downstream logic only allows for an object
			// to have "create first" ordering or "don't care" ordering, so
			// we'll reject any attempt to force "delete first" ordering at
			// least until we decide how that would be handled by the code
			// that finalizes all of the "don't care" orderings based on
			// any rigid constraints in the same dependency chains.
			// Once we resolve this, we'll need to update either the
			// configgraph package to deny setting "delete first" in the first
			// place or the [findEffectiveReplaceOrders] function to accept
			// that ordering constraint as valid input.
			ret.ReplaceOrder = resources.ReplaceAnyOrder // to allow the remaining planning logic to still complete below
			diags = diags.Append(tfdiags.AttributeValue(
				tfdiags.Error,
				"Unsupported object replacement order",
				// As usual this diagnostic message violates the separation of
				// concerns slightly by talking about surface-level syntax
				// even though we're supposed to be abstracted away from that,
				// but also as usual we'll accept that out of pragmatism.
				"If present, the create_before_destroy argument may be set only to true to force creation-first replacement ordering. Forcing deletion-first is not allowed.",
				nil,
			))
		}
	} else {
		// TODO: Decide what we ought to do in this case. Perhaps we can
		// continue with planning and then treat the change as deferred, but
		// not sure yet if that's actually acceptable since replace order
		// is "infectious" through dependencies and affects the ordering even
		// of non-replace actions between different resource instance objects.
		ret.ReplaceOrder = resources.ReplaceAnyOrder
	}

	if prevStateInfo.state == nil && p.planCtx.refreshOnly && meta.ImportStatement == nil {
		// Nothing to do here, improve the guess and return
		schema, moreDiags := p.planCtx.providers.ResourceTypeSchema(ctx, meta.Provider, inst.Addr.Resource.Resource.Mode, inst.Addr.Resource.Resource.Type)
		diags = diags.Append(moreDiags)
		if diags.HasErrors() {
			return ret, diags
		}
		ret.PlaceholderValue = cty.UnknownVal(schema.Block.ImpliedType())
		return ret, diags
	}

	resourceType, providerInst, moreDiags := p.managedResourceType(ctx, meta)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return ret, diags
	}
	if resourceType == nil {
		// If we don't even know which provider instance we're supposed to be
		// talking to then we can't proceed any further.
		return ret, diags
	}

	ret.ProviderInst = providerInst

	// Improve what we know about the potential value
	ret.PlaceholderValue, moreDiags = resourceType.NullValue(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return ret, diags
	}

	if exprs.IsEvalError(inst.ConfigVal) {
		// Early return due to error, we have done as much as we reasonably can here
		return ret, diags
	}

	isGeneratingConfiguration := PlaceholderForGeneratedConfigImport.Type().Equals(inst.ConfigVal.Type())
	if !isGeneratingConfiguration {
		validateDiags := resourceType.ValidateConfig(ctx, inst.ConfigVal)
		diags = diags.Append(validateDiags)
		if diags.HasErrors() {
			return ret, diags
		}
	}

	configVal := inst.ConfigVal

	var prevState *resources.ManagedResourceStateWithIdentity
	if prevStateInfo.state != nil {
		// Include dependencies from the previous stateInfo
		for instAddr := range prevStateInfo.state.FlattenedDependencies(p.planCtx.prevRoundState) {
			ret.StateDependencies.Add(instAddr.CurrentObject())
		}

		var prevStateFull *states.ResourceInstanceObjectFullSrc
		prevState, prevStateFull, moreDiags = p.processMoveOrUpgrade(
			ctx,
			inst.Addr.CurrentObject(),
			meta.Provider,
			resourceType,
			prevStateInfo.state,
			prevStateInfo.isMove() && !prevStateInfo.isImplicit(),
		)
		diags = diags.Append(moreDiags)
		if diags.HasErrors() {
			return ret, diags
		}
		ret.UpgradedState = prevStateFull
		ret.UpgradedValue = prevState.Value
		ret.UpgradedIdentity = prevState.Identity

		// Prior to refresh, we need to set the refresh fields here
		// This handles the case where Refresh never happens (errors or flag)
		ret.RefreshedState = ret.UpgradedState
		ret.RefreshedValue = ret.UpgradedValue
		ret.RefreshedIdentity = ret.UpgradedIdentity

		if prevStateInfo.isMove() {
			ret.UnmovedStateAddr = prevStateInfo.from.CurrentObject()
		}

		// Improve what we know about the potential value
		ret.PlaceholderValue = prevState.Value
	}

	importing := !p.planCtx.skipImport && meta.ImportStatement != nil
	if importing && prevState != nil {
		if !meta.ImportStatement.FromConfig() {
			// CLI import statement conflict
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Resource already managed by OpenTofu",
				fmt.Sprintf("OpenTofu is already managing a remote object for %s. To import to this address you must first remove the existing object from the state.", inst.Addr),
			))
			return ret, diags
		}
		importing = false
	}

	var planImport *plans.Importing
	var planGenConfig string
	if importing {
		prevState, ret.UpgradedState, moreDiags = processImport(
			ctx,
			inst.Addr.CurrentObject(),
			providerInst,
			resourceType,
			meta.ImportStatement,
			configVal,
		)
		diags = diags.Append(moreDiags)
		if diags.HasErrors() {
			return ret, diags
		}
		if prevState != nil {
			ret.PlaceholderValue = prevState.Value
			ret.UpgradedValue = prevState.Value
			ret.UpgradedIdentity = prevState.Identity

			if isGeneratingConfiguration {
				// Pretend the configuration always was the imported value.
				configVal = prevState.Value

				planGenConfig, moreDiags = resourceType.GenerateConfigFor(ctx, prevState.Value, providerInst, inst.Addr)
				diags = diags.Append(moreDiags)
				if diags.HasErrors() {
					return ret, diags
				}

				defer func() {
					// A quirk of config generation is that we still need a planned change even in planning fails:
					// TestContext2Plan_importResourceConfigGenWithError
					if ret.PlannedChange != nil {
						return
					}
					// Inject fallback planned change if we have exited without setting a planned change
					ret.PlannedChange = &plans.ResourceInstanceChange{
						Addr:        inst.Addr,
						PrevRunAddr: prevStateInfo.from,
						ProviderAddr: addrs.AbsProviderConfig{
							// FIXME: This is a lossy shim to the old-style provider instance
							// address representation, since our old models aren't yet updated
							// to support the modern one. It cannot handle a provider config
							// inside a module call that uses count or for_each.
							Module:   providerInst.Config.Module.Module(),
							Provider: providerInst.Config.Config.Provider,
							Alias:    providerInst.Config.Config.Alias,
						},

						Importing:       planImport,
						GeneratedConfig: planGenConfig,

						Action:         plans.Update,
						Before:         prevState.Value,
						BeforeIdentity: prevState.Identity,
						After:          prevState.Value,
						AfterIdentity:  prevState.Identity,
					}
				}()
			}

			planImport = &plans.Importing{
				ID:       meta.ImportStatement.ID,
				Identity: meta.ImportStatement.Identity,
			}
		}
	}

	if !p.planCtx.skipRefresh {
		prevState, ret.RefreshedState, moreDiags = p.processRefresh(
			ctx,
			inst.Addr.CurrentObject(),
			providerInst,
			resourceType,
			inst.RequiredResourceInstances,
			prevState,
			ret.UpgradedState,
		)
		diags = diags.Append(moreDiags)
		if diags.HasErrors() {
			return ret, diags
		}
		if prevState != nil {
			// Update refreshed and config value before we mess with drift marks
			ret.RefreshedValue = prevState.Value
			ret.RefreshedIdentity = prevState.Identity
			if isGeneratingConfiguration {
				// Pretend the configuration always was the refreshed value.
				configVal = prevState.Value
			}

			schema, moreDiags := resourceType.LoadSchema(ctx)
			diags = diags.Append(moreDiags)

			var driftMarks []cty.PathValueMarks
			prevState.Value = objchange.MarkChanges(schema.Block, ret.UpgradedValue, prevState.Value, func(path cty.Path) any {
				// NOTE: The path given here is mutable and must be copied if it is to be saved.
				path = path.Copy()

				dm := newDriftMark(inst.Addr, path)
				driftMarks = append(driftMarks, cty.PathValueMarks{
					Path:  path,
					Marks: cty.ValueMarks{dm: struct{}{}},
				})
				return dm
			})

			// Also apply the drift marks to the incoming config
			// This is a bit weird, but is needed due to marks handling in rt.PlanChanges
			configVal = configVal.MarkWithPaths(driftMarks)

			// Improve what we know about the potential value
			ret.PlaceholderValue = prevState.Value
		}

		// verify the existence of the imported resource
		if importing && (prevState == nil || prevState.Value.IsNull()) {
			var diags tfdiags.Diagnostics
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Cannot import non-existent remote object",
				fmt.Sprintf(
					"While attempting to import an existing object to %q, "+
						"the provider detected that no object exists with the given id or identity. "+
						"Only pre-existing objects can be imported; check that the id or identity "+
						"is correct and that it is associated with the provider's "+
						"configured region or endpoint, or use \"tofu apply\" to "+
						"create a new remote object for this resource.",
					inst.Addr,
				),
			))
			return ret, diags
		}
	}

	if p.planCtx.refreshOnly {
		if ret.PlaceholderValue.IsNull() {
			ret.PlaceholderValue = cty.UnknownVal(ret.PlaceholderValue.Type())
		}
		return ret, diags
	}

	// Our best guess as to what the current value is (probably cty.NullVal)
	current := resources.ManagedResourceStateWithIdentity{ValueWithPrivate: resources.ValueWithPrivate{Value: ret.PlaceholderValue}}
	if prevState != nil {
		current = *prevState
	}

	planChangesCtx := ctx
	if cb := tracer.StartManagedResourceInstanceObjectPlanChanges; cb != nil {
		planChangesCtx = cb(ctx, inst.Addr.CurrentObject(), current.Value, configVal)
	}
	planResp, planDiags := resourceType.PlanChanges(planChangesCtx, &resources.ManagedResourcePlanRequest{
		Current:            current,
		DesiredValue:       configVal,
		IgnoreChangesPaths: inst.IgnoreChangesPaths,
	}, ret.Addr)
	diags = diags.Append(planDiags)
	if planDiags.HasErrors() {
		if cb := tracer.EndManagedResourceInstanceObjectPlanChanges; cb != nil {
			cb(planChangesCtx, inst.Addr.CurrentObject(), plans.NoOp, current.Value, cty.DynamicVal, diags)
		}
		return ret, diags
	}

	if !meta.IfUnwanted.ActionFromConfig.IsKnown() || !meta.IfUnwanted.ActionFromTombstone.IsKnown() {
		// FIXME: We should defer changes for this object to the next round
		// then, since we don't yet know what "SkipDestroy" is supposed to
		// be updated to and so the apply phase wouldn't be able to populate it.
		// However, we might find that we can refine this a little and only
		// defer if the unknown result is marked as "deferred" itself, since
		// presumably otherwise the value would be known by the time we need it
		// during the apply phase anyway. Need to think about this a little
		// more before deciding how to proceed.
		diags = diags.Append(fmt.Errorf("unknown 'destroy' value not handled yet; this is a bug in OpenTofu"))
	}

	// Incomplete
	// The ordering here is designed to match the existing runtime where possible,
	// but some of the priorities (replaceRequest vs replaceTaint) are
	// somewhat arbitrary.
	actionReason := plans.ResourceInstanceChangeNoReason

	// Check for if replacement is required
	forceReplace := false
	for _, tb := range inst.ReplaceTriggeredBy {
		replaceAddr, replaceDiags := p.evaluateReplaceTriggeredBy(tb)
		diags = diags.Append(replaceDiags)
		if replaceDiags.HasErrors() {
			return ret, diags
		}

		if replaceAddr != nil {
			log.Printf("[DEBUG] ReplaceTriggeredBy forcing replacement of %s due to change in %s", inst.Addr, replaceAddr)
			forceReplace = true
			actionReason = plans.ResourceInstanceReplaceByTriggers
		}
	}

	// The user might also ask us to force replacing a particular resource
	// instance, regardless of whether the provider thinks it needs replacing.
	// For example, users typically do this if they learn a particular object
	// has become degraded in an immutable infrastructure scenario and so
	// replacing it with a new object is a viable repair path.
	for _, addr := range p.planCtx.forceReplace {
		if addr.Equal(inst.Addr) {
			log.Printf("[DEBUG] Forcing replacement of %s per user request", inst.Addr)
			forceReplace = true
			actionReason = plans.ResourceInstanceReplaceByRequest
		}

		// For "force replace" purposes we require an exact resource instance
		// address to match. If a user forgets to include the instance key
		// for a multi-instance resource then it won't match here, but we
		// have an earlier check in ????? that should
		// prevent us from getting here in that case.
	}

	if !planResp.RequiresReplace.Empty() {
		forceReplace = true
		actionReason = plans.ResourceInstanceReplaceBecauseCannotUpdate
	}

	if meta.Status == states.ObjectTainted {
		forceReplace = true
		actionReason = plans.ResourceInstanceReplaceBecauseTainted
	}

	// TODO: Check for resp.Deferred once we've updated package providers to
	// include it. If that's set then the _provider_ is telling us we must
	// defer planning any action for this resource instance. We'd still
	// return the planned new state as a placeholder for downstream planning in
	// that case, but we would need to mark it as deferred and _not_ record a
	// proposed change for it.

	plannedAction := plans.Update
	if current.Value.IsNull() {
		plannedAction = plans.Create
	} else if forceReplace {
		// For "replace" actions the execution graph will include two separate
		// plan and apply operations, where one handles deletion and the other
		// handles creation. There is therefore an implicit third intermediate
		// state between those two, but in our plan model we have a convention
		// to model it as if it were just a direct transition from the old
		// object to the new object.
		//
		// Our current planResp.Planned.Value describes the situation as if
		// we were performing an in-place update though, so we need to now
		// ask the provider to plan each of the parts separately so that we
		// can match how the apply engine will ask the provider these questions.
		createPlanResp, planDiags := resourceType.PlanChanges(ctx, &resources.ManagedResourcePlanRequest{
			// "Current" is intentionally not set here, because we're asking
			// for a plan to create a new object matching the configuration.
			DesiredValue: configVal,
		}, ret.Addr)
		diags = diags.Append(planDiags)
		if planDiags.HasErrors() {
			return ret, diags
		}
		deletePlanResp, planDiags := resourceType.PlanChanges(ctx, &resources.ManagedResourcePlanRequest{
			Current: current,
			// DesiredValue is intentionally not set here, because we're asking
			// asking for a plan to just destroy what currently exists.
		}, ret.Addr)
		diags = diags.Append(planDiags)
		if planDiags.HasErrors() {
			return ret, diags
		}
		// Now we'll update the original plan response with these newly-chosen
		// before/after values, to match what the rest of the system expects.
		planResp.Current = deletePlanResp.Current
		planResp.DesiredValue = createPlanResp.DesiredValue
		planResp.Planned = createPlanResp.Planned

		// We'll select a reasonable initial planned action here but this
		// might be overridden later once we propagate ordering constraints
		// through the dependency graph.
		if replaceOrder == resources.ReplaceCreateFirst {
			plannedAction = plans.CreateThenDelete
		} else {
			plannedAction = plans.DeleteThenCreate
		}
	} else if eq, _ := planResp.Planned.Value.Equals(current.Value).Unmark(); eq.IsKnown() && eq.True() {
		ret.PlaceholderValue = current.Value
		plannedAction = plans.NoOp
	}

	if plannedAction.IsReplace() {
		// If we've planned a "replace" action but the metadata for this object
		// says it its "if unwanted" action is forget instead of delete then
		// we'll plan to do a "forget"-based replace instead.
		actionIfUnwanted := resolveActionIfUnwanted(true, &meta.IfUnwanted, false)
		if unwantedAction, known := actionIfUnwanted.ValueOk(); known {
			switch unwantedAction {
			case resources.IfUnwantedDelete:
				// We'll just keep the action we already planned then.
			case resources.IfUnwantedForget:
				plannedAction = plans.ForgetThenCreate
			default:
				// We expect that the function which builds "meta" should not
				// generate any other values here. In particular if the
				// configuration did not express an opinion then that function
				// should provide a default fallback opinion.
				panic(fmt.Sprintf("unsupported ActionIfUnwanted %s", unwantedAction))
			}
		} else {
			// TODO: The resource instance object should be treated as "deferred"
			// in this case, but we haven't fully implemented that yet so this
			// is just a placeholder stub until we have a real way to handle that.
			// This error message is using terminology from the current surface
			// language edition out of pragmatism, even though internally we use
			// different words to describe this setting.
			diags = diags.Append(&hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Invalid value for \"destroy\" argument",
				Detail:   fmt.Sprintf("The \"destroy\" value for %s is derived from other values that won't be known until the apply phase, which is not allowed.", inst.Addr),
				Subject:  meta.PrimaryDeclRangeHCL(),
			})
		}
	}

	if plannedAction == plans.NoOp {
		// Check to see if the encodable marks (sensitive, etc...) have changed
		_, currentPVM := planResp.Current.Value.UnmarkDeepWithPaths()
		_, plannedPVM := planResp.Planned.Value.UnmarkDeepWithPaths()
		currentPVM = states.FilterEncodableMarks(currentPVM)
		plannedPVM = states.FilterEncodableMarks(plannedPVM)
		if !marks.MarksEqual(currentPVM, plannedPVM) {
			plannedAction = plans.Update
		}
	}

	// (a "desired" object cannot have a Delete action; we handle those cases
	// in planOrphanManagedResourceInstance and planDeposedManagedResourceInstanceObject below.)
	ret.PlannedChange = &plans.ResourceInstanceChange{
		Addr:        inst.Addr,
		PrevRunAddr: prevStateInfo.from,
		ProviderAddr: addrs.AbsProviderConfig{
			// FIXME: This is a lossy shim to the old-style provider instance
			// address representation, since our old models aren't yet updated
			// to support the modern one. It cannot handle a provider config
			// inside a module call that uses count or for_each.
			Module:   providerInst.Config.Module.Module(),
			Provider: providerInst.Config.Config.Provider,
			Alias:    providerInst.Config.Config.Alias,
		},
		RequiredReplace: planResp.RequiresReplace,
		Private:         planResp.Planned.Private,
		Action:          plannedAction,
		Before:          planResp.Current.Value,
		BeforeIdentity:  planResp.Current.Identity,
		After:           planResp.Planned.Value,
		AfterIdentity:   planResp.Planned.Identity,

		Importing:       planImport,
		GeneratedConfig: planGenConfig,

		// TODO: ActionReason, but need to figure out how to get the information
		// we'd need for that into here since most of the reasons are
		// configuration-related and so would need to be driven by stuff in
		// [eval.DesiredResourceInstance].
		ActionReason: actionReason,
	}

	// Determine if any of the planned changes are due to drift
	if plannedAction != plans.NoOp {
		// TODO examine the performance impact of this precise marks wrangling for every change
		// the previous implementation of this was a lot more coarse and only checked
		// for NoOp.
		changeMark := objchange.NewPendingChange(inst.Addr)
		for path, v := range cty.DeepValues(planResp.Planned.Value) {
			if v.HasMark(changeMark) {
				configV, err := path.Apply(inst.ConfigVal)
				if err == nil {
					// path exists, copy all drift marks into the ongoing collection
					for mark := range cty.ValueMarksOfTypeDeep[driftMark](configV) {
						p.planCtx.driftCausingChanges[mark] = struct{}{}
					}
				}
			}
		}
	}

	diags = diags.Append(checkPreventDestroy(ctx, meta, ret))

	if cb := tracer.EndManagedResourceInstanceObjectPlanChanges; cb != nil {
		plannedVal := cty.DynamicVal
		if planResp.Planned.Value != cty.NilVal {
			plannedVal = planResp.Planned.Value
		}
		cb(planChangesCtx, inst.Addr.CurrentObject(), plannedAction, current.Value, plannedVal, diags)
	}

	return ret, diags
}

func (p *planGlue) planOrphanManagedResourceInstance(
	ctx context.Context,
	addr addrs.AbsResourceInstance,
	stateSrc *states.ResourceInstanceObjectFullSrc,
	forceDelete bool,
) (*resourceInstanceObject, tfdiags.Diagnostics) {
	return p.planUnwantedManagedResourceInstanceObject(ctx, addr.CurrentObject(), stateSrc, forceDelete)
}

func (p *planGlue) planDeposedManagedResourceInstanceObject(
	ctx context.Context,
	addr addrs.AbsResourceInstanceObject,
	stateSrc *states.ResourceInstanceObjectFullSrc,
	forceDelete bool,
) (*resourceInstanceObject, tfdiags.Diagnostics) {
	return p.planUnwantedManagedResourceInstanceObject(ctx, addr, stateSrc, forceDelete)
}

func (p *planGlue) planUnwantedManagedResourceInstanceObject(
	ctx context.Context,
	addr addrs.AbsResourceInstanceObject,
	stateSrc *states.ResourceInstanceObjectFullSrc,
	forceDelete bool,
) (*resourceInstanceObject, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	// TODO: This currently has a lot of inline logic that's quite similar to
	// what's in [planGlue.planDesiredManagedResourceInstance]. Once we're
	// satisfied that this set of methods is feature-complete we should consider
	// how to factor out as much of this logic as possible into shared functions
	// so that this'll be easier to maintain in future as requirements change.

	// TODO: Resolve any relevant moves up front here and then use
	// p.ResourceInstanceObjectMeta directly to request the aggregate metadata.
	//
	// Now that we've reworked the main planning flow to complete all of the
	// "desired" objects first and only then begin handling unwanted objects,
	// we should be able to handle this all in one step instead of re-fetching
	// a different metadata conditionally below based on whether there was
	// a moved statement or not. In particular this'll make it easier to support
	// the situation where a chain of moves ends at a "removed" statement, and
	// thus we need to use metadata from that statement to decide how to delete
	// the unwanted object.
	configMeta := p.oracle.ResourceInstanceObjectMeta(ctx, addr)
	diags = diags.Append(validateUnwantedResourceInstanceObjectMeta(addr, configMeta, forceDelete))
	meta := exec.BuildResourceInstanceObjectMeta(addr, configMeta, stateSrc)

	ret := &resourceInstanceObject{
		Addr:              addr,
		UnmovedStateAddr:  addr,
		StateDependencies: addrs.MakeSet[addrs.AbsResourceInstanceObject](),
		Provider:          meta.Provider,

		// Orphan and deposed objects are always planned for deletion, so we can
		// assume the result will be always be some kind of null.
		PlaceholderValue: cty.NullVal(cty.DynamicPseudoType),

		// NOTE: PlannedChange remains nil until we actually produce a plan,
		// so early returns with errors are not guaranteed to have a valid
		// change object. Evaluation falls back on using PlaceholderValue
		// when no planned change is present.

		// Start with unchanged stateSrc
		UpgradedState:  stateSrc,
		RefreshedState: stateSrc,
	}
	if diags.HasErrors() {
		// If we get here then the configured metadata was invalid. We wait
		// until here to return so that we can still return the
		// partially-constructed ret, but we're not reporting that any change
		// is needed for this resource instance because the error diagnostics
		// will make the plan unapplyable anyway.
		return ret, diags
	}

	// TODO: Populate ret.Dependencies based on the dependencies in the state,
	// but to do that we'll need to correlate the [addrs.ConfigResource]-based
	// dependencies with the actual resource instance objects in the prior state
	// to get a comprehensive set of everything we ought to depend on.
	for instAddr := range stateSrc.FlattenedDependencies(p.planCtx.prevRoundState) {
		ret.StateDependencies.Add(instAddr.CurrentObject())
	}

	currentRunAddr := addr.InstanceAddr
	movedToAddress := p.locateExecutedMove(currentRunAddr)
	if movedToAddress != nil {
		if addr.IsCurrent() {
			// We were part of a move already and can safely be ignored
			log.Printf("[TRACE] Potentially orphaned resource %s was recorded as being moved to %s and is therefore not orphaned", currentRunAddr, *movedToAddress)
			return nil, diags
		}
	} else {
		var movedDiags tfdiags.Diagnostics
		movedToAddress, movedDiags = p.locateConfigForState(ctx, currentRunAddr, addr.IsCurrent())
		diags = diags.Append(movedDiags)
		if diags.HasErrors() {
			return ret, diags
		}
	}
	if movedToAddress != nil {
		log.Printf("[TRACE] Orphaned resource %s is moved to %s", currentRunAddr, *movedToAddress)

		// Update the currentRunAddress to match the move
		currentRunAddr = *movedToAddress
		ret.Addr = currentRunAddr.Object(addr.DeposedKey)

		// Discover true configMeta based on state moves
		movedObj := movedToAddress.Object(addr.DeposedKey)
		configMeta = p.oracle.ResourceInstanceObjectMeta(ctx, movedObj)
		meta = exec.BuildResourceInstanceObjectMeta(movedObj, configMeta, stateSrc)

		// Update fields that rely on meta
		ret.Provider = meta.Provider
	}

	// FIXME: Currently this fails if the only mention of a particular provider
	// instance is in the state, because this function relies on provider
	// config information from the evaluator and thus only from the config.
	// If you get the error about the provider not being able to initialize
	// then you might currently need to add an explicit empty provider config
	// block for the provider, if you were testing with a provider like
	// hashicorp/null where an explicit configuration is not normally required.
	//
	// There's another FIXME comment further down the callstack beneath this
	// function identifying the main location of the problem.
	resourceType, providerInstAddr, moreDiags := p.managedResourceType(ctx, meta)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return ret, diags
	}
	if resourceType == nil {
		// TODO: Is there anything sensible to do here? It should only be
		// possible to get into this situation if the unwanted object still
		// has configuration, but we specify the provider instance using a
		// per-resource-instance config setting and so presumably there should
		// never be a provider instance specified in the configuration if a
		// resource instance is "unwanted".
		panic(fmt.Sprintf("unknown provider instance address for %s", providerInstAddr))
	}
	ret.ProviderInst = providerInstAddr

	var prevState *resources.ManagedResourceStateWithIdentity
	prevState, ret.UpgradedState, moreDiags = p.processMoveOrUpgrade(ctx, addr, meta.Provider, resourceType, stateSrc, movedToAddress != nil)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return ret, diags
	}
	ret.PlaceholderValue = prevState.Value
	ret.UpgradedValue = prevState.Value
	ret.UpgradedIdentity = prevState.Identity

	// Prior to refresh, we need to set the refresh fields here
	// This handles the case where Refresh never happens (errors or flag)
	ret.RefreshedState = ret.UpgradedState
	ret.RefreshedValue = ret.UpgradedValue
	ret.RefreshedIdentity = ret.UpgradedIdentity

	// Include destroy provisioner dependencies
	for _, p := range meta.PostCreateProvisioners {
		// We intentionally ignore the diagnostics here because we expect they
		// will be collected by the concurrent "CheckAll" walk. We'll just make
		// a best effort to collect whatever dependencies the configuration is
		// valid enough for us to collect.
		cfg, _ := p.BuildConfig(ctx, prevState.Value)
		for _, ri := range cfg.RequiredResourceInstances {
			ret.ConfigDependencies.Add(ri.CurrentObject())
		}
	}

	if !p.planCtx.skipRefresh {
		prevState, ret.RefreshedState, moreDiags = p.processRefresh(
			ctx,
			addr,
			providerInstAddr,
			resourceType,
			nil,
			prevState,
			ret.UpgradedState,
		)
		diags = diags.Append(moreDiags)
		if diags.HasErrors() {
			return ret, diags
		}
		ret.PlaceholderValue = prevState.Value
		ret.RefreshedValue = prevState.Value
		ret.RefreshedIdentity = prevState.Identity
	}

	if prevState.Value.IsNull() {
		// The orphan object seems to have already been deleted outside of
		// OpenTofu, so we've got nothing more to do here.
		return ret, diags
	}

	if p.planCtx.refreshOnly {
		// TODO: We may still want to produce a NoOp Change in this scenario, it depends
		// on what the expectations are for refresh only plans as we get deeper into
		// integration and e2e testing
		return ret, diags
	}

	planResp, planDiags := resourceType.PlanChanges(ctx, &resources.ManagedResourcePlanRequest{
		Current:      *prevState,
		DesiredValue: cty.NilVal, // we want to destroy this object
	}, addr)
	diags = diags.Append(planDiags)
	if planDiags.HasErrors() {
		return ret, diags
	}

	var action plans.Action
	// Unfortunately in the special "destroy" planning mode the rules for
	// deciding the action to take for an unwanted object vary depending on
	// whether a normal plan would've considered it desired or not. We send
	// all objects into this "unwanted" codepath in destroy mode, but we need
	// to make a little exception here to stay consistent with a quirky
	// inconsistency from the original runtime.
	p.planCtx.desiredMu.Lock()
	wouldBeDesired := !addr.IsDeposed() && p.planCtx.wouldBeDesired.Has(meta.Addr.InstanceAddr)
	p.planCtx.desiredMu.Unlock()
	actionIfUnwanted := resolveActionIfUnwanted(false, &meta.IfUnwanted, wouldBeDesired)
	if unwantedAction, known := actionIfUnwanted.ValueOk(); known {
		switch unwantedAction {
		case resources.IfUnwantedDelete:
			action = plans.Delete
		case resources.IfUnwantedForget:
			action = plans.Forget
		default:
			// We expect that resolveActionifUnwanted should not
			// generate any other values here. In particular if the
			// configuration did not express an opinion then that function
			// should provide a default fallback opinion.
			panic(fmt.Sprintf("unsupported actionIfUnwanted %s", unwantedAction))
		}
	} else {
		// TODO: The resource instance object should be treated as "deferred"
		// in this case, but we haven't fully implemented that yet so this
		// is just a placeholder stub until we have a real way to handle that.
		// This error message is using terminology from the current surface
		// language edition out of pragmatism, even though internally we use
		// different words to describe this setting.
		diags = diags.Append(&hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Invalid value for \"destroy\" argument",
			Detail:   fmt.Sprintf("The \"destroy\" value for %s is derived from other values that won't be known until the apply phase, which is not allowed.", addr),
			Subject:  meta.PrimaryDeclRangeHCL(),
		})
		action = plans.Delete // just to make the result valid enough to be inspected with commands like "tofu show -json", despite the error
	}
	reason := meta.OrphanActionReason

	ret.PlannedChange = &plans.ResourceInstanceChange{
		Addr:        currentRunAddr,
		PrevRunAddr: addr.InstanceAddr,
		DeposedKey:  addr.DeposedKey,
		ProviderAddr: addrs.AbsProviderConfig{
			// FIXME: This is a lossy shim to the old-style provider instance
			// address representation, since our old models aren't yet updated
			// to support the modern one. It cannot handle a provider config
			// inside a module call that uses count or for_each.
			Module:   providerInstAddr.Config.Module.Module(),
			Provider: providerInstAddr.Config.Config.Provider,
			Alias:    providerInstAddr.Config.Config.Alias,
		},
		RequiredReplace: planResp.RequiresReplace,
		Private:         planResp.Planned.Private,
		Action:          action,
		Before:          planResp.Current.Value,
		BeforeIdentity:  planResp.Current.Identity,
		After:           planResp.Planned.Value,
		AfterIdentity:   planResp.Planned.Identity,

		// TODO: ActionReason, but need to figure out how to get the information
		// we'd need for that into here. For example, to report that the
		// instance address is no longer in the configuration we need to be
		// able to refer to the configuration in here. Or maybe our caller
		// should just pass in a reason as an additonal argument to this
		// function, since it presumably already knows how it concluded that
		// this address is "orphaned".
		ActionReason: reason,
	}

	diags = diags.Append(checkPreventDestroy(ctx, meta, ret))

	return ret, diags
}

func (p *planGlue) managedResourceType(ctx context.Context, meta *exec.ResourceInstanceObjectMeta) (*resources.ManagedResourceType, addrs.AbsProviderInstanceCorrect, tfdiags.Diagnostics) {
	providerInstUnmarked, providerInstMarks := meta.ProviderInstance.Unmark()
	// TODO: What should we do with these marks, if anything?
	_ = providerInstMarks
	providerInst, ok := providerInstUnmarked.ValueOk()
	if !ok {
		// If we don't even know which provider instance we're supposed to be
		// talking to then we can't proceed any further.
		return nil, providerInst, nil
	}

	providerClient, diags := p.providerClient(ctx, providerInst)
	if providerClient == nil {
		diags = diags.Append(tfdiags.AttributeValue(
			tfdiags.Error,
			"Provider instance not available",
			fmt.Sprintf("Cannot plan %s because its associated provider instance %s cannot initialize.", meta.Addr, providerInst),
			nil,
		))
	}
	if diags.HasErrors() {
		return nil, providerInst, diags
	}

	return resources.NewManagedResourceType(meta.Provider, meta.ResourceType, providerClient), providerInst, diags

}

type managedProcessResult struct {
	value *resources.ManagedResourceStateWithIdentity
	state *states.ResourceInstanceObjectFullSrc
}

func (p *planGlue) processMoveOrUpgrade(
	ctx context.Context,
	addr addrs.AbsResourceInstanceObject,
	provider addrs.Provider,
	resourceType *resources.ManagedResourceType,
	prevRoundState *states.ResourceInstanceObjectFullSrc,
	isMove bool,
) (*resources.ManagedResourceStateWithIdentity, *states.ResourceInstanceObjectFullSrc, tfdiags.Diagnostics) {
	p.planCtx.upgradeCacheMu.Lock()
	cached, ok := p.planCtx.upgradeCache.GetOk(addr)
	p.planCtx.upgradeCacheMu.Unlock()
	if ok {
		return cached.value, cached.state, nil
	}

	var diags tfdiags.Diagnostics
	tracer := contextTracer(ctx)

	var updatedState *resources.ManagedResourceStateWithIdentity
	var action string
	isMoveToNewType := isMove && (resourceType.ResourceTypeName() != prevRoundState.ResourceType || !provider.Equals(prevRoundState.ProviderInstanceAddr.Config.Config.Provider))
	if isMoveToNewType {
		// Moved to a new resource type
		action = "resource move"
		moveCtx := ctx
		if cb := tracer.StartManagedResourceInstanceObjectMove; cb != nil {
			moveCtx = cb(ctx, addr)
		}

		var moreDiags tfdiags.Diagnostics
		updatedState, moreDiags = resourceType.MoveState(moveCtx, &resources.ManagedResourceMoveStateRequest{
			Provider:              prevRoundState.ProviderInstanceAddr.Config.Config.Provider,
			ResourceType:          prevRoundState.ResourceType,
			SchemaVersion:         prevRoundState.SchemaVersion,
			ValueJSON:             prevRoundState.Value.ValueJSON,
			ValueMarks:            prevRoundState.Value.ValueMarks(),
			Private:               prevRoundState.Private,
			IdentitySchemaVersion: prevRoundState.IdentitySchemaVersion,
			IdentityJSON:          prevRoundState.Identity.ValueJSON,
		}, addr)
		diags = diags.Append(moreDiags)

		if cb := tracer.EndManagedResourceInstanceObjectMove; cb != nil {
			updatedVal := cty.DynamicVal
			if updatedState.Value != cty.NilVal {
				updatedVal = updatedState.Value
			}
			cb(moveCtx, addr, updatedVal, diags)
		}
	} else {
		action = "resource schema upgrade"
		upgradeCtx := ctx
		if cb := tracer.StartManagedResourceInstanceObjectUpgrade; cb != nil {
			upgradeCtx = cb(ctx, addr)
		}

		var moreDiags tfdiags.Diagnostics
		updatedState, moreDiags = resourceType.UpgradeState(upgradeCtx, &resources.ManagedResourceUpgradeStateRequest{
			SchemaVersion:         prevRoundState.SchemaVersion,
			ValueJSON:             prevRoundState.Value.ValueJSON,
			ValueMarks:            prevRoundState.Value.ValueMarks(),
			Private:               prevRoundState.Private,
			IdentitySchemaVersion: prevRoundState.IdentitySchemaVersion,
			IdentityJSON:          prevRoundState.Identity.ValueJSON,
		}, addr)
		diags = diags.Append(moreDiags)

		if cb := tracer.EndManagedResourceInstanceObjectUpgrade; cb != nil {
			updatedVal := cty.DynamicVal
			if updatedState.Value != cty.NilVal {
				updatedVal = updatedState.Value
			}
			cb(upgradeCtx, addr, updatedVal, diags)
		}
	}
	if diags.HasErrors() {
		return updatedState, prevRoundState, diags
	}

	diags = diags.Append(encodeManagedResourceStateWithIdentity(ctx, addr, resourceType, updatedState, prevRoundState, action))

	p.planCtx.upgradeCacheMu.Lock()
	p.planCtx.upgradeCache.Put(addr, managedProcessResult{updatedState, prevRoundState})
	p.planCtx.upgradeCacheMu.Unlock()

	return updatedState, prevRoundState, diags
}

func processImport(
	ctx context.Context,
	addr addrs.AbsResourceInstanceObject,
	providerInst addrs.AbsProviderInstanceCorrect,
	resourceType *resources.ManagedResourceType,
	stmt *eval.ImportStatement,
	configVal cty.Value,
) (*resources.ManagedResourceStateWithIdentity, *states.ResourceInstanceObjectFullSrc, tfdiags.Diagnostics) {
	tracer := contextTracer(ctx)

	importTarget := providers.ImportTarget{
		ID:       stmt.ID,
		Identity: stmt.Identity,
	}
	_, configMarks := configVal.UnmarkDeepWithPaths()

	importCtx := ctx
	if cb := tracer.StartManagedResourceInstanceObjectImport; cb != nil {
		importCtx = cb(ctx, addr, importTarget)
	}
	importState, diags := resourceType.ImportState(importCtx, &resources.ManagedResourceImportStateRequest{
		Target:           importTarget,
		ConfigValueMarks: configMarks,
	}, addr)
	if diags.HasErrors() {
		return nil, nil, diags
	}

	if cb := tracer.EndManagedResourceInstanceObjectImport; cb != nil {
		cb(importCtx, addr)
	}

	// Fake updatedState for refresh
	importStateFull := &states.ResourceInstanceObjectFullSrc{
		Private:              importState.Private,
		Status:               states.ObjectReady,
		ProviderInstanceAddr: providerInst,
		ResourceType:         addr.InstanceAddr.Resource.Resource.Type,
	}

	diags = diags.Append(encodeManagedResourceStateWithIdentity(ctx, addr, resourceType, importState, importStateFull, "resource import"))

	return importState, importStateFull, diags
}

func (p *planGlue) processRefresh(
	ctx context.Context,
	addr addrs.AbsResourceInstanceObject,
	providerInst addrs.AbsProviderInstanceCorrect,
	resourceType *resources.ManagedResourceType,
	requiredResourceInstances addrs.Set[addrs.AbsResourceInstance],
	prevState *resources.ManagedResourceStateWithIdentity,
	prevStateFull *states.ResourceInstanceObjectFullSrc,
) (*resources.ManagedResourceStateWithIdentity, *states.ResourceInstanceObjectFullSrc, tfdiags.Diagnostics) {
	p.planCtx.refreshCacheMu.Lock()
	cached, ok := p.planCtx.refreshCache.GetOk(addr)
	p.planCtx.refreshCacheMu.Unlock()
	if ok {
		return cached.value, cached.state, nil
	}

	var diags tfdiags.Diagnostics

	if prevStateFull != nil {
		prevStateFull = new(*prevStateFull)
		// Update the provider instance for the refreshed state only, not the upgraded state
		prevStateFull.ProviderInstanceAddr = providerInst
	}

	if prevState == nil {
		return prevState, prevStateFull, diags
	}

	tracer := contextTracer(ctx)

	refreshCtx := ctx
	prevValueForTracing := prevState.Value
	if cb := tracer.StartManagedResourceInstanceObjectRefresh; cb != nil {
		refreshCtx = cb(ctx, addr, prevValueForTracing)
	}

	prevState, moreDiags := resourceType.RefreshState(refreshCtx, prevState, addr)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, nil, diags
	}

	if cb := tracer.EndManagedResourceInstanceObjectRefresh; cb != nil {
		cb(refreshCtx, addr, prevValueForTracing, prevState.Value, diags)
	}

	if prevState.Value.IsNull() {
		// Object no longer exists
		return prevState, nil, diags
	}

	diags = diags.Append(encodeManagedResourceStateWithIdentity(ctx, addr, resourceType, prevState, prevStateFull, "resource refresh"))

	p.planCtx.refreshCacheMu.Lock()
	p.planCtx.refreshCache.Put(addr, managedProcessResult{prevState, prevStateFull})
	p.planCtx.refreshCacheMu.Unlock()

	return prevState, prevStateFull, diags
}

func encodeManagedResourceStateWithIdentity(
	ctx context.Context,
	addr addrs.AbsResourceInstanceObject,
	resourceType *resources.ManagedResourceType,
	newState *resources.ManagedResourceStateWithIdentity,
	targetSrc *states.ResourceInstanceObjectFullSrc,
	action string,
) tfdiags.Diagnostics {
	var diags tfdiags.Diagnostics
	schema, moreDiags := resourceType.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return diags
	}

	encodedVal, err := states.EncodeValueJSONWithMetadata(newState.Value, schema.ImpliedType())
	if err != nil {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Failed to encode resource state",
			fmt.Sprintf("Failed to encode state for %s after %s: %s.", addr, action, tfdiags.FormatError(err)),
		))
		return diags
	}
	targetSrc.SchemaVersion = uint64(schema.Version)
	targetSrc.Value = encodedVal
	targetSrc.Private = newState.Private

	if newState.Identity != cty.NilVal && !newState.Identity.IsNull() {
		if schema.IdentitySchema == nil {
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Unexpected Resource Identity",
				fmt.Sprintf("Resource %s has identity after %s, but is missing from the provider schema", addr, action),
			))
			return diags
		}
		encodedIdentity, err := states.EncodeValueJSONWithMetadata(newState.Identity, schema.ImpliedIdentityType())
		if err != nil {
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Failed to encode resource state",
				fmt.Sprintf("Failed to encode identity for %s after %s: %s.", addr, action, tfdiags.FormatError(err)),
			))
			return diags
		}
		targetSrc.IdentitySchemaVersion = new(uint64(schema.IdentitySchemaVersion))
		targetSrc.Identity = encodedIdentity
	}

	return diags
}

// Handle "prevent_destroy" arguments once the changes have been built,
// generating error diagnostics for anything that is proposed for deletion
// when deletion is prohibited.
func checkPreventDestroy(ctx context.Context, meta *exec.ResourceInstanceObjectMeta, obj *resourceInstanceObject) tfdiags.Diagnostics {
	change := obj.PlannedChange
	if change == nil {
		return nil
	}
	if change.Action != plans.Delete && !change.Action.IsReplace() {
		// If we're not attempting to destroy then we'll skip the remaining
		// checks because they are likely to fail dynamically in non-destroy
		// situations even though they could be valid by the time this
		// object actually is planned for destroy.
		return nil
	}

	if meta.DeletionInvalid == nil {
		return nil
	}

	rng := meta.DeletionInvalid.SourceRange
	preventDestroyV, preventDestroyMarks := meta.DeletionInvalid.Unmark()
	// FIXME: What should we do with these marks, if anything?
	_ = preventDestroyMarks

	preventDestroy, ok := preventDestroyV.ValueOk()
	if !ok {
		return tfdiags.New(&hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Invalid value for prevent_destroy",
			Detail: fmt.Sprintf(
				"Resource instance %s has a prevent_destroy argument but its value will not be known until the apply step, so OpenTofu can't predict whether destroying this is acceptable.\n\nTo proceed, exclude instances of this resource from this round using:\n    -exclude=%q",
				change.Addr.String(), change.Addr.ContainingResource().String(),
			),
			Subject: rng.ToHCL().Ptr(),
			Extra:   evalchecks.DiagnosticCausedByUnknown(true),
		})
	}

	if preventDestroy {
		return tfdiags.New(&hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Resource instance cannot be destroyed",
			Detail: fmt.Sprintf(
				"Resource instance %s has prevent_destroy set, but the plan calls for it to be destroyed.\n\nTo proceed, either disable prevent_destroy for this resource or exclude instances of this resource from this round using:\n    -exclude=%q",
				change.Addr.String(), change.Addr.ContainingResource().String(),
			),
			Subject: rng.ToHCL().Ptr(),
		})
	}
	return nil
}

func resolveActionIfUnwanted(wanted bool, ifUnwanted *exec.ResourceInstanceObjectIfUnwanted, ignorePriorState bool) exprs.FromValue[resources.ActionIfUnwanted] {
	fromPriorState := ifUnwanted.ActionFromPriorState
	if ignorePriorState {
		// If we've been asked to ignore the prior state then we'll just
		// force it to "undecided" here and then let the rest of this logic
		// run as normal. This special case is to match a historical quirk
		// of the original runtime which ended up ignoring the prior state
		// flag in the destroy planning mode due to an implementation detail
		// where it "refreshed" prior to destroy-mode planning, thereby
		// forcing the state flag to match the configuration before the decison
		// actually got made.
		fromPriorState = resources.IfUnwantedUndecided
	}

	fromConfig, fromConfigMarks := ifUnwanted.ActionFromConfig.Unmark()
	fromConfigAction, ok := fromConfig.ValueOk()
	if !ok {
		// An unknown value is preserved exactly as-is so that the caller
		// can see that there's an unknown value in the configuration and
		// react accordingly (e.g. by deferring changes for this object
		// until a subsequent round if it turns out to be unwanted in
		// this round.)
		return ifUnwanted.ActionFromConfig
	}
	if fromPriorState == resources.IfUnwantedForget || fromConfigAction == resources.IfUnwantedForget {
		return exprs.Known(resources.IfUnwantedForget).WithMarks(fromConfigMarks)
	}
	if fromConfigAction != resources.IfUnwantedUndecided {
		return exprs.Known(fromConfigAction).WithMarks(fromConfigMarks)
	}

	// If there's no "from config" decision and this is an "unwanted" object
	// (i.e. it no longer appears in the "desired state" represented by the
	// configuration) then tombstone information can potentially act as a
	// fallback describing how the author intends for the object's lifecycle
	// to be concluded.
	fromTombstone, fromTombstoneMarks := ifUnwanted.ActionFromTombstone.Unmark()
	if !wanted {
		fromTombstoneAction, ok := fromTombstone.ValueOk()
		if !ok {
			// An unknown value is preserved exactly as-is so that the caller
			// can see that there's an unknown value in the configuration and
			// react accordingly (e.g. by deferring changes for this object
			// until a subsequent round if it turns out to be unwanted in
			// this round.)
			return ifUnwanted.ActionFromTombstone.WithMarks(fromConfigMarks)
		}
		if fromTombstoneAction != resources.IfUnwantedUndecided {
			// We use both sets of marks here because both of these values
			// contributed to our decision to return this result, due to
			// the tombstone only being consulted when the configuration doesn't
			// have an opinion.
			return exprs.Known(fromTombstoneAction).WithMarks(fromConfigMarks).WithMarks(fromTombstoneMarks)
		}
	}

	// If there aren't any opinions at all then we finally just default to
	// "delete", but still include all of the marks of the values we've checked
	// to make that decision.
	return exprs.Known(resources.IfUnwantedDelete).WithMarks(fromConfigMarks).WithMarks(fromTombstoneMarks)
}
