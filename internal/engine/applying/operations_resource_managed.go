// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package applying

import (
	"context"
	"fmt"
	"log"
	"slices"

	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/engine/internal/exec"
	"github.com/opentofu/opentofu/internal/lang/contextstop"
	"github.com/opentofu/opentofu/internal/lang/eval"
	"github.com/opentofu/opentofu/internal/lang/marks"
	"github.com/opentofu/opentofu/internal/providers"
	"github.com/opentofu/opentofu/internal/resources"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// ManagedFinalPlan implements [exec.Operations].
func (ops *execOperations) ManagedFinalPlan(
	ctx context.Context,
	metadata *exec.ResourceInstanceObjectMeta,
	desired *eval.DesiredResourceInstance,
	prior *exec.ResourceInstanceObject,
	initialPlannedVal cty.Value,
) (*exec.ManagedResourceObjectFinalPlan, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	var instAddr addrs.AbsResourceInstance
	var providerConfigAddr addrs.AbsProviderInstanceCorrect
	var resourceTypeName string
	var requiredConfigResources addrs.Set[addrs.AbsResourceInstance]
	var provisionersBefore, provisionersAfter []*eval.ResourceProvisioner
	deposedKey := states.NotDeposed
	if desired != nil {
		// By the time we're in the apply phase the desired and prior addresses
		// should already match because the plan phase is responsible for
		// handling concerns like 'moved" blocks that can cause addresses to
		// change, so we'll arbitrarily choose to prefer the desired address
		// whenever both are set.
		instAddr = desired.Addr
		// (deposed objects are never "desired")
		resourceTypeName = metadata.ResourceType
		providerInstUnmarked, providerInstMarks := metadata.ProviderInstance.Unmark()
		// TODO: What should we do with these marks, if anything?
		_ = providerInstMarks
		// TODO: could this actually be unknown at this point?
		providerConfigAddr = providerInstUnmarked.KnownValue()
		requiredConfigResources = desired.RequiredResourceInstances
	} else if prior != nil {
		instAddr = prior.Addr.InstanceAddr
		deposedKey = prior.Addr.DeposedKey
		resourceTypeName = prior.State.ResourceType
		providerConfigAddr = prior.State.ProviderInstanceAddr
	} else {
		// Both should not be nil but if they are then we'll treat it the same
		// way as if we dynamically discover that no change is actually
		// required, by returning a nil final plan to represent "noop".
		log.Printf("[TRACE] apply phase: ManagedFinalPlan without either desired or prior state, so no change is needed")
		return nil, diags
	}
	objAddr := instAddr.Object(deposedKey)
	log.Printf("[TRACE] apply phase: ManagedFinalPlan %s using %s", objAddr, providerConfigAddr)

	newSkipDestroy := false
	if metadata.NewActionIfUnwanted.IsKnown() {
		// The state only gets to optionally force choosing "forget" on the
		// next round, and otherwise it gets no opinion at all.
		// FIXME: Should we be doing anything with these marks?
		if action, _ := metadata.ActionIfUnwanted.Unmark(); action.KnownValue() == resources.IfUnwantedForget {
			newSkipDestroy = true
		}
	} else {
		// We should not get here because the planning phase should refuse to
		// produce a plan if we wouldn't know what to set this to during the
		// apply phase.
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			`Unknown value for "destroy" argument`,
			fmt.Sprintf("The \"destroy\" argument for %s has an unknown value. It's a bug in OpenTofu that this wasn't caught during the planning phase.", instAddr),
		))
		return nil, diags
	}

	if desired != nil && prior == nil { // creating
		provisionersAfter = metadata.PostCreateProvisioners
	} else if prior != nil && desired == nil { // deleting
		if prior.State.Status == states.ObjectTainted {
			// No point in provisioning an object that is already tainted, since
			// it's going to get recreated on the next apply anyway.
			log.Printf("[TRACE] %s is tainted, so skipping provisioning", instAddr)
		} else {
			provisionersBefore = metadata.PreDeleteProvisioners
		}
	}

	tracer := contextTracer(ctx)
	if cb := tracer.StartManagedResourceInstanceObjectFinalPlan; cb != nil {
		priorVal := cty.NullVal(cty.DynamicPseudoType)
		if prior != nil && prior.State != nil {
			priorVal = prior.State.Value
		}
		configVal := cty.NullVal(cty.DynamicPseudoType)
		if desired != nil {
			configVal = desired.ConfigVal
		}
		ctx = cb(ctx, objAddr, priorVal, configVal, initialPlannedVal)
	}
	diags = diags.Append(contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}
	plannedVal := cty.DynamicVal // reassigned once we have a final value to return
	if cb := tracer.EndManagedResourceInstanceObjectFinalPlan; cb != nil {
		priorVal := cty.NullVal(cty.DynamicPseudoType)
		if prior != nil && prior.State != nil {
			priorVal = prior.State.Value
		}
		defer func() { // Extra closure to delay evaluating plannedVal and diags until we actually return
			diags = diags.Append(contextstop.CheckStop(ctx))
			cb(ctx, objAddr, priorVal, plannedVal, diags)
		}()
	}

	providerClient, moreDiags := ops.configOracle.ProviderInstance(ctx, providerConfigAddr)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, diags
	}

	providerAddr := providerConfigAddr.Config.Config.Provider
	resourceType := resources.NewManagedResourceType(providerAddr, resourceTypeName, providerClient)

	var desiredVal, currentVal, currentIdentity cty.Value
	var currentPrivate []byte
	var ignoreChangesPaths []cty.Path
	if desired != nil {
		desiredVal, moreDiags = ops.resourceDependenciesMissingCheck("resource", instAddr.String(), desired.ConfigVal)
		diags = diags.Append(moreDiags)
		if moreDiags.HasErrors() {
			return nil, diags
		}
		ignoreChangesPaths = desired.IgnoreChangesPaths
	}
	if prior != nil {
		currentVal = prior.State.Value
		currentPrivate = prior.State.Private
		currentIdentity = prior.State.Identity
	}

	resp, moreDiags := resourceType.PlanChanges(ctx, &resources.ManagedResourcePlanRequest{
		Current: resources.ManagedResourceStateWithIdentity{
			ValueWithPrivate: resources.ValueWithPrivate{
				Value:   currentVal,
				Private: currentPrivate,
			},
			Identity: currentIdentity,
		},
		DesiredValue:       desiredVal,
		IgnoreChangesPaths: ignoreChangesPaths,
	}, objAddr)
	diags = diags.Append(moreDiags)
	if moreDiags.HasErrors() {
		return nil, diags
	}

	// The final plan must be a valid concretization of the initial plan,
	// which includes the rule that any known values from the initial plan
	// remain unchanged in the final plan.
	moreDiags = resourceType.ValidateFinalPlan(ctx, initialPlannedVal, resp.Planned.Value, objAddr)
	diags = diags.Append(moreDiags)
	if moreDiags.HasErrors() {
		return nil, diags
	}

	plannedVal = resp.Planned.Value // for our deferred call to tracer.EndManagedResourceInstanceObjectFinalPlan
	return &exec.ManagedResourceObjectFinalPlan{
		Addr:                      instAddr.Object(deposedKey),
		ResourceType:              resourceTypeName,
		RequiredResourceInstances: requiredConfigResources,
		PriorStateVal:             resp.Current.Value,
		ConfigVal:                 resp.DesiredValue,
		PlannedVal:                resp.Planned.Value,
		PlannedIdentity:           resp.Planned.Identity,
		ProvisionersBefore:        provisionersBefore,
		ProvisionersAfter:         provisionersAfter,
		ProviderInstance:          providerConfigAddr,
		ProviderPrivate:           resp.Planned.Private,
		NewSkipDestroy:            newSkipDestroy,
	}, diags
}

// ManagedFinalPlanForget implements [exec.Operations].
func (ops *execOperations) ManagedFinalPlanForget(
	ctx context.Context,
	metadata *exec.ResourceInstanceObjectMeta,
	prior *exec.ResourceInstanceObject,
) (*exec.ManagedResourceObjectFinalPlan, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	if prior == nil {
		// It's weird for prior to be dynamically nil, but if that turns out to
		// be true then we'll assume this was already dealt with some other
		// way and return a nil final plan to represent "noop".
		log.Printf("[TRACE] apply phase: ManagedFinalPlanForget without prior state, so no change is needed")
		return nil, diags
	}

	// TODO: Right now the code here is independent of the code in
	// [execOperations.ManagedFinalPlan] even though there's a tiny amount of
	// overlap in the handling of provisioners. Is it worth trying to factor
	// out that small amount of common code, or would that just make each
	// of these functions harder to read linearly?

	// Note that an object being "forgotten" can still potentially be
	// participating in a "move", if for example there was a chain of moves
	// leading to a "removed" block with destroy = false specified. In that
	// case as usual prior.Addr represents the address of the object in the
	// previous round state, while metadata.Addr represents the address of
	// the object in the current configuration. We should generally use
	// metadata.Addr for most external-facing things unless we're intentionally
	// talking about how things _were_, rather than how things are intended
	// to become after applying this plan.

	var provisionersBefore []*eval.ResourceProvisioner
	if prior.State.Status == states.ObjectTainted {
		// No point in provisioning an object that is already tainted, since
		// it's going to get recreated on the next apply anyway.
		log.Printf("[TRACE] %s is tainted in prior state, so skipping provisioning", prior.Addr)
	} else {
		provisionersBefore = metadata.PreDeleteProvisioners
	}

	priorVal := prior.State.Value
	plannedVal := cty.NullVal(cty.DynamicPseudoType)

	// We'll just re-use the main "final plan" tracer function here because
	// this is close enough for intended caller uses of tracing. Note that
	// since we're not actually making any provider calls here there will
	// be very little time passing between these, and no child spans for
	// callers that are using this for stuff like OpenTelemetry tracing.
	tracer := contextTracer(ctx)
	if cb := tracer.StartManagedResourceInstanceObjectFinalPlan; cb != nil {
		ctx = cb(ctx, metadata.Addr, priorVal, plannedVal, plannedVal)
	}
	diags = diags.Append(contextstop.CheckStop(ctx))
	if cb := tracer.EndManagedResourceInstanceObjectFinalPlan; cb != nil {
		defer func() { // Extra closure to delay evaluating diags until we actually return
			diags = diags.Append(contextstop.CheckStop(ctx))
			cb(ctx, metadata.Addr, priorVal, plannedVal, diags)
		}()
	}

	// This variant of planning intentionally doesn't configure the provider
	// at all, because "forgetting" is sometimes used as a last resort to get
	// rid of something that has become completely unplannable, such as if
	// the API it belongs to just doesn't exist at all anymore.
	//
	// We just synthesize a reasonable "final plan" that's suitable for what
	// [execOperations.ManagedForget] will do downstream.
	return &exec.ManagedResourceObjectFinalPlan{
		Addr:                      metadata.Addr,
		ResourceType:              metadata.ResourceType,
		RequiredResourceInstances: nil,
		PriorStateVal:             priorVal,
		ConfigVal:                 plannedVal,
		PlannedVal:                plannedVal,
		ProvisionersBefore:        provisionersBefore,
		ProvisionersAfter:         nil,                              // there would be nothing to provision if forgetting succeeds
		ProviderInstance:          prior.State.ProviderInstanceAddr, // unused but populated anyway for consistency
	}, diags
}

// ManagedApply implements [exec.Operations].
func (ops *execOperations) ManagedApply(
	ctx context.Context,
	plan *exec.ManagedResourceObjectFinalPlan,
	fallback *exec.ResourceInstanceObject,
) (*exec.ResourceInstanceObject, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics
	if plan == nil {
		// TODO: if "fallback" is set then we should set it as current here to
		// honor the overall contract. In practice we currently never construct
		// an execution graph where it's possible for there to be a fallback
		// when there's no plan -- the dynamic absense of a plan is only
		// possible for in-place updates when we learn that no change is
		// actually needed, while fallback is only used for "create then
		// destroy" replacement -- so we'll skip this for now and just do nothing.
		log.Printf("[TRACE] apply phase: ManagedApply skipped because no change is needed")
		return nil, diags
	}

	providerConfigAddr := plan.ProviderInstance

	log.Printf("[TRACE] apply phase: ManagedApply %s using %s", plan.Addr, providerConfigAddr)
	if fallback != nil {
		if plan.Addr.IsDeposed() {
			// This should not happen: we can't have a fallback deposed object
			// when the object we're applying is already deposed itself.
			// (This is just a safety check because below we're still using the
			// old states.SyncState API that wants to model the fallback as
			// "maybe restore the deposed object to current" instead of just
			// generically rewriting the fallback object's address to not be deposed.
			diags = diags.Append(fmt.Errorf("can't apply changes to %s with fallback to deposed object %s", plan.Addr, fallback.Addr.DeposedKey))
			return nil, diags
		}
		if !fallback.Addr.IsDeposed() {
			// This should also not happen: the fallback object must always
			// be a deposed object that would become current again if we
			// fail to create the new object.
			diags = diags.Append(fmt.Errorf("can't apply changes to %s with fallback to non-deposed object %s", plan.Addr, fallback.Addr))
			return nil, diags
		}
		if !fallback.Addr.InstanceAddr.Equal(plan.Addr.InstanceAddr) {
			// This should also not happen: we should always be falling back
			// to a deposed object from the same resource instance we're trying
			// to create a new current object for here, since the fallback
			// will become the current instead if creation fails.
			diags = diags.Append(fmt.Errorf("can't apply changes to %s with fallback to %s: resource instance must match", plan.Addr, fallback.Addr))
		}
	}

	// This particular operation has a broader scope than most of them because
	// applying changes required careful coordination between the provider
	// calls and the state updates to make sure we always produce a consistent
	// result even in the face of partial failures. We have all of that behavior
	// grouped together into a single operation so that it's easier to read
	// through as normal, linear code without any special control flow, but
	// that comes at the expense of this function doing considerably more
	// work than most other operation methods do.

	tracer := contextTracer(ctx)
	if cb := tracer.StartManagedResourceInstanceObjectApply; cb != nil {
		ctx = cb(ctx, plan.Addr, plan.PriorStateVal, plan.PlannedVal)
	}
	diags = diags.Append(contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}
	resultVal := cty.DynamicVal // reassigned once we have a final value to return
	if cb := tracer.EndManagedResourceInstanceObjectApply; cb != nil {
		defer func() { // Extra closure to delay evaluating resultVal and diags until we actually return
			diags = diags.Append(contextstop.CheckStop(ctx))
			cb(ctx, plan.Addr, resultVal, diags)
		}()
	}

	providerAddr := providerConfigAddr.Config.Config.Provider
	schema, moreDiags := ops.plugins.ResourceTypeSchema(
		ctx,
		providerAddr,
		addrs.ManagedResourceMode,
		plan.ResourceType,
	)
	diags = diags.Append(moreDiags)
	if moreDiags.HasErrors() {
		return nil, diags
	}

	objAddr := plan.Addr

	// TODO: Encapsulate most of the following logic into a method of
	// [resources.ManagedResourceType].

	// TODO: We should preserve the marks from prior and config and reapply
	// them to the result.
	priorValUnmarked, _ := plan.PriorStateVal.UnmarkDeep()
	configValUnmarked, _ := plan.ConfigVal.UnmarkDeep()
	plannedValUnmarked, plannedPaths := plan.PlannedVal.UnmarkDeepWithPaths()

	// Some provider client implementations can't tolerate the values being
	// completely nil, so we'll substitute null values to avoid crashes.
	if priorValUnmarked == cty.NilVal {
		priorValUnmarked = cty.NullVal(schema.Block.ImpliedType())
	}
	if configValUnmarked == cty.NilVal {
		configValUnmarked = cty.NullVal(schema.Block.ImpliedType())
	}
	if plannedValUnmarked == cty.NilVal {
		plannedValUnmarked = cty.NullVal(schema.Block.ImpliedType())
	}

	// TODO if action == Update && Prior == Planned && priorMarks != plannedMarks { Update marks and don't bother the provider }

	providerClient, moreDiags := ops.configOracle.ProviderInstance(ctx, providerConfigAddr)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, diags
	}

	if provs := plan.ProvisionersBefore; len(provs) != 0 {
		log.Printf("[TRACE] apply phase: ManagedApply running %d pre-apply provisioner(s) for %s", len(provs), plan.Addr)
		for _, prov := range provs {
			cont, provDiags := ops.runProvisioner(ctx, objAddr, prov, plan.PriorStateVal)
			diags = diags.Append(provDiags)
			if !cont {
				log.Printf("[TRACE] apply phase: ManagedApply %s pre-apply provisioner failed, so aborting", plan.Addr)
				return nil, diags
			}
		}
		log.Printf("[TRACE] apply phase: ManagedApply %s pre-apply provisioners finished", plan.Addr)
	}

	resp := providerClient.ApplyResourceChange(ctx, providers.ApplyResourceChangeRequest{
		TypeName:        plan.ResourceType,
		PriorState:      priorValUnmarked,
		Config:          configValUnmarked,
		PlannedState:    plannedValUnmarked,
		PlannedIdentity: plan.PlannedIdentity,
		PlannedPrivate:  plan.ProviderPrivate,
	})
	diags = diags.Append(resp.Diagnostics)
	if resp.NewState == cty.NilVal {
		if !plan.PlannedVal.IsNull() && !diags.HasErrors() {
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Provider produced inconsistent result after apply",
				fmt.Sprintf(
					"Provider %s did not return an error when applying changes for %s, but it also didn't return a new object to save.\n\nThis is a bug in the provider, which should be reported in the provider's own issue tracker.",
					providerAddr, plan.Addr,
				),
			))
		}
		// If we were given a "fallback" object then we need to restore it
		// back to being the current object for our resource instance before
		// we return.
		if fallback != nil {
			ok, err := ops.workingState.MaybeRestoreResourceInstanceDeposed(fallback.Addr.InstanceAddr, fallback.Addr.DeposedKey)
			diags = diags.Append(err)
			if !ok {
				diags = diags.Append(tfdiags.Sourceless(
					tfdiags.Error,
					"Failed to restore deposed object",
					fmt.Sprintf(
						"Failed to restore %s deposed object %s as the current object after failing to create its replacement.\n\nThe next plan will propose to destroy this deposed object. This is a bug in OpenTofu.",
						fallback.Addr.InstanceAddr, fallback.Addr.DeposedKey,
					),
				))
			}
		}
		result, moreDiags := ops.resourceInstanceStateObject(ctx, plan.Addr.InstanceAddr, states.NotDeposed)
		diags = diags.Append(moreDiags)
		return result, diags
	}

	if provs := plan.ProvisionersAfter; len(provs) != 0 {
		log.Printf("[TRACE] apply phase: ManagedApply running %d post-apply provisioner(s) for %s", len(provs), plan.Addr)
		for _, prov := range provs {
			// FIXME: resp.NewState isn't the correct value to use here because
			// it hasn't yet had marks applied to it, and so provisioner
			// execution won't be able to notice when arguments are sensitive,
			// etc.
			cont, provDiags := ops.runProvisioner(ctx, objAddr, prov, resp.NewState)
			diags = diags.Append(provDiags)
			if !cont {
				log.Printf("[TRACE] apply phase: ManagedApply %s post-apply provisioner failed, so aborting", plan.Addr)
				break
			}
		}
		log.Printf("[TRACE] apply phase: ManagedApply %s post-apply provisioners finished", plan.Addr)
	}

	// TODO: objchange.AssertObjectCompatible to verify that the result is
	// consistent with what was planned. (That'll need the provider schema
	// we fetched above, but currently we're just discarding that schema.)

	var state *states.ResourceInstanceObjectFull
	if !resp.NewState.IsNull() {
		// By this point there must not be any unknown values remaining in our
		// object, because we've applied the change and we can't save unknowns
		// in our persistent state. If any are present then we will indicate an
		// error (which is always a bug in the provider) but we will also replace
		// them with nulls so that we can successfully save the portions of the
		// returned value that are known.
		if !resp.NewState.IsWhollyKnown() {
			// To generate better error messages, we'll go for a walk through the
			// value and make a separate diagnostic for each unknown value we
			// find.
			// We don't care about the error return here as it's only to help build a more detailed error message
			_ = cty.Walk(resp.NewState, func(path cty.Path, val cty.Value) (bool, error) {
				if !val.IsKnown() {
					pathStr := tfdiags.FormatCtyPath(path)
					diags = diags.Append(tfdiags.Sourceless(
						tfdiags.Error,
						"Provider returned invalid result object after apply",
						fmt.Sprintf(
							"After the apply operation, the provider still indicated an unknown value for %s%s. All values must be known after apply, so this is always a bug in the provider and should be reported in the provider's own repository. OpenTofu will still save the other known object values in the state.",
							plan.Addr, pathStr,
						),
					))
				}
				return true, nil
			})

			// NOTE: This operation can potentially be lossy if there are multiple
			// elements in a set that differ only by unknown values: after
			// replacing with null these will be merged together into a single set
			// element. Since we can only get here in the presence of a provider
			// bug, we accept this because storing a result here is always a
			// best-effort sort of thing.
			resp.NewState = cty.UnknownAsNull(resp.NewState)
		}

		status := states.ObjectReady
		if plan.Addr.IsCurrent() && diags.HasErrors() {
			status = states.ObjectTainted

			prev := ops.priorState.ResourceInstanceObjectFull(plan.Addr)
			if prev != nil && prev.Status == states.ObjectTainted {
				// If the current object was already tainted, don't modify state
				// TestContext2Apply_errorRestoreStatus covers this functionallity.
				// NOTE: we are ignoring the providers new value here, which
				// may or may not be correct after attempting a provider operation.
				return nil, diags
			}
		}

		newVal := resp.NewState
		newVal = newVal.MarkWithPaths(marks.CombinePathValueMarks(
			states.FilterEncodableMarks(plannedPaths),
			schema.Block.ValueMarks(newVal, nil, nil),
		))

		state = &states.ResourceInstanceObjectFull{
			Status:               status,
			Value:                newVal,
			Private:              resp.Private,
			ProviderInstanceAddr: providerConfigAddr,
			ResourceType:         plan.ResourceType,
			SchemaVersion:        uint64(schema.Version),
			SkipDestroy:          plan.NewSkipDestroy,

			// TODO: Propagate the dependencies from the desired object into
			// the final plan and then populate "Dependencies" here.
			// TODO: Propagate whether this resource instance has
			// "create_before_destroy" set into the final plan and then
			// populate CreateBeforeDestroy here.
		}

		if resp.NewIdentity != cty.NilVal && !resp.NewIdentity.IsNull() {
			state.Identity = resp.NewIdentity
			state.IdentitySchemaVersion = new(uint64(schema.IdentitySchemaVersion))
		}

		// Legacy: This translates abs resource instances to config resources
		configDeps := addrs.MakeSet[addrs.ConfigResource]()
		for inst := range plan.RequiredResourceInstances.All() {
			configDeps.Add(inst.ConfigResource())
		}
		state.ConfigDependencies = slices.Collect(configDeps.All())

		// Modern: Precise dependencies
		state.Dependencies = slices.Collect(plan.RequiredResourceInstances.All())

		stateSrc, err := states.EncodeResourceInstanceObjectFull(state, schema.ImpliedType(), schema.ImpliedIdentityType())
		if err != nil {
			// This is a worst-case scenario where we've successfully changed
			// something but we can't represent what changed in the state for some
			// reason, and so the changes just get lost. It shouldn't be possible
			// to get here in practice though, because resp.NewState would've
			// already been decoded using the same schema if it came from a plugin,
			// and so it should definitely conform to that schema.
			// FIXME: A proper error message for this.
			diags = diags.Append(fmt.Errorf("failed to encode the new state for %s: %w", plan.Addr, err))
			return nil, diags
		}
		err = ops.workingState.SetResourceInstanceObjectFull(objAddr, stateSrc)
		diags = diags.Append(err)
	} else {
		// A null value for "new state" represents that the object has been
		// deleted, so we now just need to remove it from the state.
		// Unfortunately this API is still a little quirkly and wants us to
		// pass the provider instance address so that it can update some
		// resource-level and instance-level metadata as a side-effect.
		err := ops.workingState.RemoveResourceInstanceObjectFull(objAddr, providerConfigAddr)
		diags = diags.Append(err)
	}

	if state != nil {
		resultVal = state.Value // for our deferred call to tracer.EndManagedResourceInstanceObjectApply
	} else {
		resultVal = cty.NullVal(schema.Block.ImpliedType())
	}

	ret := &exec.ResourceInstanceObject{
		Addr:  plan.Addr,
		State: state, // nil if the object was deleted
	}
	return ret, diags
}

// ManagedForget implements [exec.Operations].
func (ops *execOperations) ManagedForget(
	ctx context.Context,
	plan *exec.ManagedResourceObjectFinalPlan,
) (*exec.ResourceInstanceObject, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics
	if plan == nil || plan.PriorStateVal.IsNull() {
		log.Printf("[TRACE] apply phase: ManagedForget skipped because no change is needed")
		return nil, diags
	}
	if !plan.PlannedVal.IsNull() {
		// This suggests a bug in whatever constructed the execution graph,
		// because "forgetting" something can never result in a non-nil value.
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Inconsistent request to forget object",
			fmt.Sprintf(
				"This plan calls for OpenTofu to \"forget\" %s, but also expects it to have a non-null final value. This is a bug in OpenTofu.",
				plan.Addr,
			),
		))
		return nil, diags
	}

	objAddr := plan.Addr
	log.Printf("[TRACE] apply phase: ManagedForget %s", objAddr)

	tracer := contextTracer(ctx)
	if cb := tracer.StartManagedResourceInstanceObjectForget; cb != nil {
		ctx = cb(ctx, objAddr, plan.PriorStateVal)
	}
	if cb := tracer.EndManagedResourceInstanceObjectForget; cb != nil {
		defer func() { // Extra closure to delay evaluating diags until we actually return
			cb(ctx, objAddr, diags)
		}()
	}

	if provs := plan.ProvisionersBefore; len(provs) != 0 {
		log.Printf("[TRACE] apply phase: ManagedForget running %d pre-apply provisioner(s) for %s", len(provs), plan.Addr)
		for _, prov := range provs {
			cont, provDiags := ops.runProvisioner(ctx, objAddr, prov, plan.PriorStateVal)
			diags = diags.Append(provDiags)
			if !cont {
				log.Printf("[TRACE] apply phase: ManagedForget %s pre-apply provisioner failed, so aborting", plan.Addr)
				return nil, diags
			}
		}
		log.Printf("[TRACE] apply phase: ManagedForget %s pre-apply provisioners finished", plan.Addr)
	}

	// For "forget" we just unconditionally remove the object from the state.
	err := ops.workingState.RemoveResourceInstanceObjectFull(objAddr, plan.ProviderInstance)
	diags = diags.Append(err)

	if provs := plan.ProvisionersAfter; len(provs) != 0 {
		// Post-apply provisioners are only relevant when there's still an
		// object left to run them with, and in this operation that's never
		// true so we just skip them unconditionally, but we'll trace that just
		// in case it's somehow relevant when debugging something.
		log.Printf("[TRACE] apply phase: ManagedForget ignoring %d post-apply provisioner(s) for %s, because there's no longer any object to apply them to", len(provs), plan.Addr)
	}

	ret := &exec.ResourceInstanceObject{
		Addr:  plan.Addr,
		State: nil, // because the object no longer exists as far as OpenTofu is concerned
	}
	return ret, diags
}

// ManagedPerformDepose implements [exec.Operations].
func (ops *execOperations) ManagedPerformDepose(
	ctx context.Context,
	currentObj *exec.ResourceInstanceObject,
	deletePlan *exec.ManagedResourceObjectFinalPlan,
) (*exec.ResourceInstanceObject, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics
	if currentObj == nil {
		log.Println("[TRACE] apply phase: ManagedPerformDepose with nil object (ignored)")
		return nil, diags
	}
	if deletePlan == nil || deletePlan.Addr.IsCurrent() || !deletePlan.PlannedVal.IsNull() || !deletePlan.Addr.InstanceAddr.Equal(currentObj.Addr.InstanceAddr) {
		// None of these situations should arise for a correct execution graph.
		diags = diags.Append(fmt.Errorf(
			"invalid delete plan for %s; this is a bug in OpenTofu",
			currentObj.Addr.InstanceAddr,
		))
		return nil, diags
	}
	log.Printf("[TRACE] apply phase: ManagedPerformDepose %s as %s", currentObj.Addr, deletePlan.Addr.DeposedKey)
	if currentObj.Addr.IsDeposed() {
		diags = diags.Append(fmt.Errorf(
			"attempting do depose %s when it's already deposed; this is a bug in OpenTofu",
			currentObj.Addr,
		))
		return nil, diags
	}

	deposedKey := deletePlan.Addr.DeposedKey
	err := ops.workingState.DeposeResourceInstanceObjectForceKey(deletePlan.Addr.InstanceAddr, deposedKey)
	diags = diags.Append(err)
	return currentObj.IntoDeposed(deposedKey), diags
}

// ManagedDeposedMeta implements [exec.Operations].
func (ops *execOperations) ManagedDeposedMeta(ctx context.Context, instAddr addrs.AbsResourceInstance, deposedKey states.DeposedKey, prior *exec.ResourceInstanceObject) (*exec.ResourceInstanceObjectMeta, tfdiags.Diagnostics) {
	log.Printf("[TRACE] apply phase: ManagedDeposedMeta %s deposed object %s", instAddr, deposedKey)

	objAddr := instAddr.Object(deposedKey)
	configMeta := ops.configOracle.ResourceInstanceObjectMeta(ctx, objAddr)
	var state *states.ResourceInstanceObjectFull
	if prior != nil {
		state = prior.State
	}

	return exec.BuildResourceInstanceObjectMeta(objAddr, configMeta, state), nil
}

// ManagedAlreadyDeposed implements [exec.Operations].
func (ops *execOperations) ManagedAlreadyDeposed(
	ctx context.Context,
	instAddr addrs.AbsResourceInstance,
	deposedKey states.DeposedKey,
) (*exec.ResourceInstanceObject, tfdiags.Diagnostics) {
	log.Printf("[TRACE] apply phase: ManagedAlreadyDeposed %s deposed object %s", instAddr, deposedKey)
	// This is essentially the same as ResourceInstancePrior, but for deposed
	// objects rather than "current" objects. Therefore we'll share most of the
	// implementation between these two.
	return ops.resourceInstanceStateObject(ctx, instAddr, deposedKey)
}

// ManagedChangeAddr implements [exec.Operations].
func (ops *execOperations) ManagedChangeAddr(
	ctx context.Context,
	currentObj *exec.ResourceInstanceObject,
	newAddr addrs.AbsResourceInstance,
) (*exec.ResourceInstanceObject, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics
	if currentObj == nil {
		log.Println("[TRACE] apply phase: ManagedChangeAddr with nil object (ignored)")
		return nil, diags
	}
	log.Printf("[TRACE] apply phase: ManagedChangeAddr from %s to %s", currentObj.Addr, newAddr)

	// Only "current" objects are expected to move between addresses in this
	// way, because the only reasonable thing to do with a deposed object is
	// to destroy it.
	if currentObj.Addr.IsDeposed() {
		diags = diags.Append(fmt.Errorf(
			"can't move %s to %s; this is a bug in OpenTofu",
			currentObj.Addr, newAddr,
		))
		return nil, diags
	}

	moved, err := ops.workingState.MaybeMoveResourceInstance(currentObj.Addr.InstanceAddr, newAddr)
	diags = diags.Append(err)
	if !moved {
		// We should not get here with a correctly-constructed execution graph
		// because currentObj being non-nil means that there should definitely
		// be something to move.
		diags = diags.Append(fmt.Errorf(
			"failed to move %s to %s; this is a bug in OpenTofu",
			currentObj.Addr, newAddr,
		))
		return nil, diags
	}
	return currentObj.WithNewAddr(newAddr), diags
}
