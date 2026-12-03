// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package resources

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/configs/configschema"
	"github.com/opentofu/opentofu/internal/engine/contextstop"
	"github.com/opentofu/opentofu/internal/lang/marks"
	"github.com/opentofu/opentofu/internal/plans/objchange"
	"github.com/opentofu/opentofu/internal/providers"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

type ManagedResourceMoveStateRequest struct {
	Provider     addrs.Provider
	ResourceType string

	SchemaVersion uint64
	ValueJSON     []byte
	ValueMarks    []cty.PathValueMarks
	Private       []byte

	IdentitySchemaVersion *uint64
	IdentityJSON          []byte
}

func (rt *ManagedResourceType) MoveState(ctx context.Context, req *ManagedResourceMoveStateRequest, dispAddr addrs.AbsResourceInstanceObject) (*ManagedResourceStateWithIdentity, tfdiags.Diagnostics) {
	diags := contextstop.CheckStop(ctx)
	if diags.HasErrors() {
		return nil, diags
	}

	providerSchema := rt.client.GetProviderSchema(ctx)
	if !providerSchema.ServerCapabilities.MoveResourceState {
		// For providers that don't support this operation at all we'll produce
		// a more relevant error message because otherwise we'd just return
		// the generic "Not implemented" error message, which isn't very helpful.
		// Unfortunately we don't have source information for the "moved" block
		// in here, so we'll just accept a sourceless diagnostic for now.
		return nil, tfdiags.New(tfdiags.Sourceless(
			tfdiags.Error,
			"Unsupported move between resource types",
			fmt.Sprintf(
				"Cannot automatically move %s into %s: provider %s does not support migrating this resource type from provider %s.",
				req.ResourceType, rt.typeName,
				req.Provider, rt.providerAddr,
			),
		))
	}

	schema, moreDiags := rt.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, diags
	}

	// log.Printf("[TRACE] moveResourceStateTransform: new address: %s, previous address: %s", inst.Addr, prevRunAddr)
	moveReq := providers.MoveResourceStateRequest{
		SourceProviderAddress: req.Provider.String(),
		SourceTypeName:        req.ResourceType,
		SourceSchemaVersion:   req.SchemaVersion,
		// We'll make the same assumption as [ResourceInstanceObjectFullSrc] and
		// assume we'll never encounter a legacy state snapshot that uses AttrsFlat.
		SourceStateJSON: req.ValueJSON,
		// SourceStateFlatmap:    prevRoundState.AttrsFlat,
		SourcePrivate:  req.Private,
		TargetTypeName: rt.typeName,
	}
	if req.IdentitySchemaVersion != nil {
		moveReq.SourceIdentityJSON = req.IdentityJSON
		moveReq.SourceIdentitySchemaVersion = *req.IdentitySchemaVersion
	}
	resp := rt.client.MoveResourceState(ctx, moveReq)
	diags = diags.Append(resp.Diagnostics, contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}

	targetValue := resp.TargetState

	diags = diags.Append(rt.TestValueConformance(ctx, targetValue, dispAddr))
	if diags.HasErrors() {
		return nil, diags
	}

	targetValue = targetValue.MarkWithPaths(marks.CombinePathValueMarks(
		req.ValueMarks,
		schema.Block.ValueMarks(targetValue, nil, new(dispAddr.InstanceAddr)),
	))

	return &ManagedResourceStateWithIdentity{
		ValueWithPrivate: ValueWithPrivate{
			Value:   targetValue,
			Private: resp.TargetPrivate,
		},
		Identity: resp.TargetIdentity,
	}, diags
}

type ManagedResourceUpgradeStateRequest struct {
	SchemaVersion uint64
	ValueJSON     []byte
	ValueMarks    []cty.PathValueMarks
	Private       []byte

	IdentitySchemaVersion *uint64
	IdentityJSON          []byte
}

func (rt *ManagedResourceType) UpgradeState(ctx context.Context, req *ManagedResourceUpgradeStateRequest, dispAddr addrs.AbsResourceInstanceObject) (*ManagedResourceStateWithIdentity, tfdiags.Diagnostics) {
	diags := contextstop.CheckStop(ctx)
	if diags.HasErrors() {
		return nil, diags
	}

	schema, moreDiags := rt.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, diags
	}

	// Let's do a schema version comparison before upgrade
	if req.SchemaVersion > uint64(schema.Version) {
		return nil, diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Resource instance managed by newer provider version",
			// This is not a very good error message, but we don't retain enough
			// information in state to give good feedback on what provider
			// version might be required here. :(
			// Or maybe we do. I dunno, I just copied the comment+diag from
			// upgrade_resource_state.go:upgradeResourceStateTransform :P
			fmt.Sprintf("The current state of %s was created by a newer provider version than is currently selected. Upgrade %s to work with this state.", dispAddr, rt.providerAddr.ForDisplay()),
		))
	}

	// Remove any attributes from state that are not present in the schema.
	// This was previously taken care of by the provider, but data sources do
	// not go through the UpgradeResourceState process.
	//
	// Required for upgrade not for move,
	// since the deprecated fields might still be relevant for the migration.
	if req.SchemaVersion == uint64(schema.Version) {
		req.ValueJSON = stripRemovedStateAttributes(req.ValueJSON, schema.Block.ImpliedType())
	}

	upgradeReq := providers.UpgradeResourceStateRequest{
		TypeName: rt.typeName,

		// TODO: The internal schema version representations are all using
		// uint64 instead of int64, but unsigned integers aren't friendly
		// to all protobuf target languages so in practice we use int64
		// on the wire. In future we will change all of our internal
		// representations to int64 too.
		Version: int64(req.SchemaVersion),

		// We'll make the same assumption as [ResourceInstanceObjectFullSrc] and
		// assume we'll never encounter a legacy state snapshot that uses AttrsFlat.
		RawStateJSON: req.ValueJSON,
	}
	upgradeResp := rt.client.UpgradeResourceState(ctx, upgradeReq)
	diags = diags.Append(upgradeResp.Diagnostics, contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}

	upgradedValue := upgradeResp.UpgradedState

	diags = diags.Append(rt.TestValueConformance(ctx, upgradedValue, dispAddr))
	if diags.HasErrors() {
		return nil, diags
	}

	upgradedValue = upgradedValue.MarkWithPaths(marks.CombinePathValueMarks(
		req.ValueMarks,
		schema.Block.ValueMarks(upgradedValue, nil, new(dispAddr.InstanceAddr)),
	))

	var newIdentity cty.Value
	// This is pulled directly from upgrade_resource_state.go
	// If the prior object has identity information then we might need to
	// upgrade that to the latest schema version too.
	if req.IdentitySchemaVersion != nil {
		if schema.IdentitySchema == nil || *req.IdentitySchemaVersion > uint64(schema.IdentitySchemaVersion) {
			// No downgrading allowed
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Resource identity managed by newer provider version",
				fmt.Sprintf("The current identity of %s was created by a newer provider version than is currently selected. Upgrade the %s provider to work with this identity.", dispAddr, rt.providerAddr.ForDisplay()),
			))
			return nil, diags.Append()
		}
		// Unlike for the main UpgradeResourceState, the Terraform plugin
		// framework implementation of UpgradeResourceIdentity returns an error
		// if it's asked merely to decode the identity JSON using its current
		// schema, so we'll only ask it if the current version is lower and
		// otherwise we'll just attempt to decode what we have with the current
		// schema directly.
		if *req.IdentitySchemaVersion < uint64(schema.IdentitySchemaVersion) {
			// We need to upgrade the resource identity information too, then.
			resp := rt.client.UpgradeResourceIdentity(ctx, providers.UpgradeResourceIdentityRequest{
				TypeName: rt.typeName,

				// TODO: The internal schema version representations are all using
				// uint64 instead of int64, but unsigned integers aren't friendly
				// to all protobuf target languages so in practice we use int64
				// on the wire. In future we will change all of our internal
				// representations to int64 too.
				Version:         int64(*req.IdentitySchemaVersion),
				RawIdentityJSON: req.IdentityJSON,
			})
			diags = diags.Append(resp.Diagnostics)
			if resp.Diagnostics.HasErrors() {
				log.Printf("[TRACE] upgradeResourceStateTransform: failed upgrading resource identity for %s", dispAddr)
				return nil, diags
			}
			newIdentity = resp.UpgradedIdentity
		} else {
			var err error
			ty := schema.IdentitySchema.ImpliedType()
			newIdentity, err = ctyjson.Unmarshal(req.IdentityJSON, ty)
			if err != nil {
				// If we get here then it suggests that one of the following
				// unexpected situations has occurred:
				// - A newer version of the provider has an incompatible
				//   identity schema but did not increase the schema version
				//   to represent that.
				// - Someone has tinkered with the latest state snapshot outside
				//   of OpenTofu and made it not conform to the schema.
				diags = diags.Append(tfdiags.Sourceless(
					tfdiags.Error,
					"Invalid resource identity data",
					fmt.Sprintf(
						"The prior state for %s has resource identity information that does not match the provider schema: %s.",
						dispAddr, tfdiags.FormatError(err),
					),
				))
				return nil, diags
			}
		}
	}

	return &ManagedResourceStateWithIdentity{
		ValueWithPrivate: ValueWithPrivate{
			Value:   upgradedValue,
			Private: req.Private, // Pass through
		},
		Identity: newIdentity,
	}, diags
}

type ManagedResourceImportStateRequest struct {
	Target           providers.ImportTarget
	ConfigValueMarks []cty.PathValueMarks
}

type ManagedResourceStateWithIdentity struct {
	ValueWithPrivate
	Identity cty.Value
}

func (rt *ManagedResourceType) ImportState(ctx context.Context, req *ManagedResourceImportStateRequest, dispAddr addrs.AbsResourceInstanceObject) (*ManagedResourceStateWithIdentity, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	schema, moreDiags := rt.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, diags
	}
	diags = diags.Append(contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}
	resp := rt.client.ImportResourceState(ctx, providers.ImportResourceStateRequest{
		TypeName: rt.typeName,
		Target:   req.Target,
	})
	diags = diags.Append(resp.Diagnostics, contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}

	imported := resp.ImportedResources

	if len(imported) == 0 {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Import returned no resources",
			fmt.Sprintf("While attempting to import with ID %s, the provider "+
				"returned no instance states.",
				req.Target,
			),
		))
		return nil, diags
	}
	for _, obj := range imported {
		log.Printf("[TRACE] graphNodeImportState: import %s %q produced instance object of type %s", dispAddr, req.Target, obj.TypeName)
	}
	if len(imported) > 1 {
		// Note: This was previously supported, but only through the `tofu import` command and not through
		// import blocks. The plugin sdk still technically allows this, but the plugin framework forbids it.
		// Additionally, any providers which decide to try to make this work, will be fundimentally incompatible
		// with import blocks, the preferred method if interacting with the import feature.
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Multiple import states not supported",
			fmt.Sprintf("While attempting to import with ID %s, the provider "+
				"returned multiple resource instance states. This "+
				"is not currently supported.",
				req.Target,
			),
		))
		return nil, diags
	}

	if imported[0].TypeName == "" {
		diags = diags.Append(fmt.Errorf("import of %s didn't set type", dispAddr))
		return nil, diags
	}

	if rt.typeName != imported[0].TypeName {
		// See above comment on multiple imports
		diags = diags.Append(fmt.Errorf("import of %s expected to produce resoure type %s, but instead produced %s.  This is likely a provider bug and should be reported", dispAddr, rt.typeName, imported[0].TypeName))
		return nil, diags
	}

	importedValue := imported[0].State
	importedPrivate := imported[0].Private
	importedIdentity := imported[0].Identity

	if importedValue.IsNull() {
		importDesc := req.Target.ID
		if importDesc == "" {
			importDesc = req.Target.Identity.GoString()
		}
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Import returned null resource",
			fmt.Sprintf("While attempting to import with %s, the provider "+
				"returned an instance with no state.",
				importDesc,
			),
		))
	}

	importedValue = importedValue.MarkWithPaths(marks.CombinePathValueMarks(
		req.ConfigValueMarks,
		schema.Block.ValueMarks(importedValue, nil, new(dispAddr.InstanceAddr)),
	))

	return &ManagedResourceStateWithIdentity{
		ValueWithPrivate: ValueWithPrivate{Value: importedValue, Private: importedPrivate},
		Identity:         importedIdentity,
	}, diags
}

func (rt *ManagedResourceType) RefreshState(ctx context.Context, req *ManagedResourceStateWithIdentity, dispAddr addrs.AbsResourceInstanceObject) (*ManagedResourceStateWithIdentity, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	schema, moreDiags := rt.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, diags
	}

	priorVal := req.Value
	var priorPaths []cty.PathValueMarks
	if priorVal.ContainsMarked() {
		priorVal, priorPaths = req.Value.UnmarkDeepWithPaths()
	}

	providerReq := providers.ReadResourceRequest{
		TypeName:      rt.typeName,
		PriorState:    priorVal,
		Private:       req.Private,
		PriorIdentity: req.Identity,
	}

	diags = diags.Append(contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}

	resp := rt.client.ReadResource(ctx, providerReq)
	diags = diags.Append(resp.Diagnostics, contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}

	if resp.NewState == cty.NilVal {
		// This ought not to happen in real cases since it's not possible to
		// send NilVal over the plugin RPC channel, but it can come up in
		// tests due to sloppy mocking.
		panic("new state is cty.NilVal")
	}

	for _, err := range resp.NewState.Type().TestConformance(schema.Block.ImpliedType()) {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Provider produced invalid object",
			fmt.Sprintf(
				"Provider %q planned an invalid value for %s during refresh: %s.\n\nThis is a bug in the provider, which should be reported in the provider's own issue tracker.",
				rt.providerAddr.String(), dispAddr, tfdiags.FormatError(err),
			),
		))
	}
	if diags.HasErrors() {
		return nil, diags
	}

	newState := objchange.NormalizeObjectFromLegacySDK(resp.NewState, schema.Block)
	if !newState.RawEquals(resp.NewState) {
		// We had to fix up this object in some way, and we still need to
		// accept any changes for compatibility, so all we can do is log a
		// warning about the change.
		log.Printf("[WARN] Provider %q produced an invalid new value containing null blocks for %q during refresh\n", dispAddr, rt.providerAddr)
	}

	// We have no way to exempt provider using the legacy SDK from this check,
	// so we can only log inconsistencies with the updated state values.
	// In most cases these are not errors anyway, and represent "drift" from
	// external changes which will be handled by the subsequent plan.
	if errs := objchange.AssertObjectCompatible(schema.Block, req.Value, newState); len(errs) > 0 {
		var buf strings.Builder
		fmt.Fprintf(&buf, "[WARN] Provider %q produced an unexpected new value for %s during refresh.", rt.providerAddr, dispAddr)
		for _, err := range errs {
			fmt.Fprintf(&buf, "\n      - %s", tfdiags.FormatError(err))
		}
		log.Print(buf.String())
	}

	// Bring in the marks from the schema for the value, this will be merged with the marks from the
	// previous value to preserve user-marked values, for example: someone passing a sensitive arg to a non-sensitive
	// prop on a resource
	// Deprecated marks are not added here (..., nil, false)
	marks := marks.CombinePathValueMarks(priorPaths, schema.Block.ValueMarks(newState, nil, new(dispAddr.InstanceAddr)))
	newState = newState.MarkWithPaths(marks)

	return &ManagedResourceStateWithIdentity{
		ValueWithPrivate: ValueWithPrivate{
			Value:   newState,
			Private: resp.Private,
		},
		Identity: resp.NewIdentity,
	}, diags
}

// PlanChanges encapsulates the logic for deciding what changes, if any, to make
// to a managed resource instance object by comparing its current and desired
// states.
//
// The caller must ensure that all of the provided values conform to the schema
// of the named resource type in the given provider, or the results are
// unspecified. [ManagedResourceType.LoadSchema] returns the expected schema.
//
// The dispAddr argument is used only to name the corresponding resource
// instance object when generating diagnostics. If no diagnostics are returned
// then that argument is completely ignored. Some of the returned diagnostics
// can be config-contextual diagnostics expecting to be elaborated by calling
// [tfdiags.Diagnostics.InConfigBody] with the configuration body that the
// desired value was built from, if any.
//
// If the returned diagnostics contains errors then the response object might
// either be nil or be a partial description of the invalid plan, depending on
// the nature of the failure. Callers should use defensive programming
// techniques if interacting with a partial response associated with an error.
func (rt *ManagedResourceType) PlanChanges(ctx context.Context, req *ManagedResourcePlanRequest, dispAddr addrs.AbsResourceInstanceObject) (*ManagedResourcePlanResponse, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	schema, moreDiags := rt.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, diags
	}
	ty := schema.Block.ImpliedType().WithoutOptionalAttributesDeep()

	var currentVal, currentIdentity, desiredVal cty.Value
	var currentPrivate []byte
	if req.Current.Value != cty.NilVal {
		currentVal = req.Current.Value
		currentPrivate = req.Current.Private
		currentIdentity = req.Current.Identity
	} else {
		currentVal = cty.NullVal(ty)
	}
	if req.DesiredValue != cty.NilVal {
		desiredVal = req.DesiredValue
	} else {
		desiredVal = cty.NullVal(ty)
	}

	// If inst.IgnoreChangesPaths has any entries then we need to
	// transform desiredVal so that any paths specified in there are
	// forced to match the corresponding value from currentVal, if any.
	desiredVal = processIgnoreChanges(currentVal, desiredVal, req.IgnoreChangesPaths, schema.Block)

	currentValUnmarked, _ := currentVal.UnmarkDeepWithPaths()
	desiredValUnmarked, desiredMarks := desiredVal.UnmarkDeepWithPaths()

	// proposedVal is essentially a default answer for how to merge currentVal
	// and desiredVal, which providers are allowed to use as a shortcut in
	// their planning logic for simple cases where no special planning behavior
	// is needed. Providers are allowed to ignore this value completely and
	// implement their own merging logic though, as long as the result conforms
	// to the rules that [objchange.AssertPlanValid] enforces.
	var proposedValUnmarked cty.Value
	if !desiredValUnmarked.IsNull() {
		proposedValUnmarked = objchange.ProposedNew(schema.Block, currentValUnmarked, desiredValUnmarked)
	} else {
		proposedValUnmarked = cty.NullVal(ty)
	}

	var resp providers.PlanResourceChangeResponse
	if !desiredValUnmarked.IsNull() || rt.providerCanPlanDestroy(ctx) {
		diags = diags.Append(contextstop.CheckStop(ctx))
		if diags.HasErrors() {
			return nil, diags
		}
		resp = rt.client.PlanResourceChange(ctx, providers.PlanResourceChangeRequest{
			TypeName:         rt.typeName,
			PriorState:       currentValUnmarked,
			PriorPrivate:     currentPrivate,
			PriorIdentity:    currentIdentity,
			Config:           desiredValUnmarked,
			ProposedNewState: proposedValUnmarked,
		})
		stopDiags := contextstop.CheckStop(ctx)
		diags = diags.Append(resp.Diagnostics, stopDiags)
		if resp.Diagnostics.HasErrors() || stopDiags.HasErrors() {
			return nil, diags
		}
	} else {
		// For older providers that are not capable of generating destroy plans
		// themselves, we generate a synthetic destroy plan.
		resp = rt.fakeDestroyPlan(ty)
	}

	plannedValUnmarked := resp.PlannedState
	plannedPrivate := resp.PlannedPrivate
	plannedIdentity := resp.PlannedIdentity
	if errs := objchange.AssertPlanValid(schema.Block, currentValUnmarked, desiredValUnmarked, plannedValUnmarked); len(errs) > 0 {
		if resp.LegacyTypeSystem {
			// The shimming of the old type system in the legacy SDK is not precise
			// enough to pass this consistency check, so we'll give it a pass here,
			// but we will generate a warning about it so that we are more likely
			// to notice in the logs if an inconsistency beyond the type system
			// leads to a downstream provider failure.
			var buf strings.Builder
			fmt.Fprintf(&buf,
				"[WARN] Provider %q produced an invalid plan for %s, but we are tolerating it because it is using the legacy plugin SDK.\n    The following problems may be the cause of any confusing errors from downstream operations:",
				rt.providerAddr, dispAddr,
			)
			for _, err := range errs {
				fmt.Fprintf(&buf, "\n      - %s", tfdiags.FormatError(err))
			}
			log.Print(buf.String())
		} else {
			for _, err := range errs {
				diags = diags.Append(tfdiags.Sourceless(
					tfdiags.Error,
					"Provider produced invalid plan",
					fmt.Sprintf(
						"Provider %q planned an invalid value for %s.\n\nThis is a bug in the provider, which should be reported in the provider's own issue tracker.",
						rt.providerAddr, tfdiags.FormatErrorPrefixed(err, dispAddr.String()),
					),
				))
			}
			return nil, diags
		}
	}

	if resp.LegacyTypeSystem {
		// Because we allow legacy providers to depart from the contract and
		// return changes to non-computed values, the plan response may have
		// altered values that were already suppressed with ignore_changes.
		// A prime example of this is where providers attempt to obfuscate
		// config data by turning the config value into a hash and storing the
		// hash value in the state. There are enough cases of this in existing
		// providers that we must accommodate the behavior for now, so for
		// ignore_changes to work at all on these values, we will revert the
		// ignored values once more.
		// A nil schema is passed to processIgnoreChanges to indicate that we
		// don't want to fixup a config value according to the schema when
		// ignoring "all", rather we are reverting provider imposed changes.
		plannedValUnmarked = processIgnoreChanges(currentValUnmarked, plannedValUnmarked, req.IgnoreChangesPaths, nil)
	}

	var requiresReplace cty.PathSet
	if len(resp.RequiresReplace) != 0 {
		if currentVal.IsNull() || desiredVal.IsNull() {
			// RequiresReplace is only applicable when the plan request had both
			// a current and a desired value, because it specifies attributes that
			// cannot be updated-in-place, but unfortunately existing providers
			// do generate spurious "requires replace" signals for non-update
			// plans and so we need to just ignore them.
			log.Printf("[WARN] Ignoring nonsensical RequiresReplace values from provider %s while planning a non-update change for %s", rt.providerAddr, dispAddr)
			// We intentionally leave requiresReplace unpopulated here just so
			// that the rest of the system can assume that this is populated
			// only when it actually needs to be acted on.
		} else {
			pathSet, moreDiags := rt.filteredRequiresReplace(resp.RequiresReplace, currentVal, plannedValUnmarked, schema.Block)
			diags = diags.Append(moreDiags)
			requiresReplace = pathSet
		}
	}

	plannedVal := plannedValUnmarked.MarkWithPaths(marks.CombinePathValueMarks(
		desiredMarks,
		schema.Block.ValueMarks(plannedValUnmarked, nil, new(dispAddr.InstanceAddr)),
	))

	// This mark is needed for data resources downstream, which
	// implicitly depend on the entire managed resource having no pending changes.
	plannedVal = objchange.MarkPendingChanges(schema.Block, currentVal, plannedVal, dispAddr.InstanceAddr)

	return &ManagedResourcePlanResponse{
		Current: ManagedResourceStateWithIdentity{ValueWithPrivate{
			Value:   currentVal,
			Private: currentPrivate,
		}, currentIdentity},
		DesiredValue: desiredVal,
		Planned: ManagedResourceStateWithIdentity{ValueWithPrivate{
			Value:   plannedVal,
			Private: plannedPrivate,
		}, plannedIdentity},
		RequiresReplace: requiresReplace,
	}, diags
}

// ValidateFinalPlan compares two planned values returned by calls to
// [ManagedResourceType.PlanChanges] -- typically comparing the initial plan
// found during the planning phase with the final plan decided during the apply
// phase -- and returns diagnostics if the two differ in any way that is not
// allowed by the resource instance object lifecycle rules.
//
// dispAddr is used only as part of any returned diagnostic messages, to explain
// which object had an invalid final plan.
func (rt *ManagedResourceType) ValidateFinalPlan(ctx context.Context, initialPlannedValue, finalPlannedValue cty.Value, dispAddr addrs.AbsResourceInstanceObject) tfdiags.Diagnostics {
	var diags tfdiags.Diagnostics

	schema, moreDiags := rt.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return diags
	}

	initialValueUnmarked, _ := initialPlannedValue.UnmarkDeep()
	finalValueUnmarked, _ := finalPlannedValue.UnmarkDeep()
	for _, err := range objchange.AssertObjectCompatible(schema.Block, initialValueUnmarked, finalValueUnmarked) {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Provider produced inconsistent final plan",
			fmt.Sprintf(
				"When expanding the plan for %s to include new values learned so far during apply, provider %q produced an invalid new value for %s.\n\nThis is a bug in the provider, which should be reported in the provider's own issue tracker.",
				dispAddr, rt.providerAddr, tfdiags.FormatError(err),
			),
		))
	}
	return diags
}

// fakeDestroyPlan is used instead of [providers.Interface.PlanResourceChange]
// if planning to destroy an existing object and the provider has not announced
// that it is capable of producing such a plan itself.
//
// This situation exists because the original provider protocol only expected
// providers to participate in planning "create" or "update" changes, with
// "delete" ones always generated synthetically inside the runtime. That was
// later generalized, but existing providers would crash if asked to plan with
// a null desired state and so providers are expected to opt-in using the
// capabilities system.
func (rt *ManagedResourceType) fakeDestroyPlan(ty cty.Type) providers.PlanResourceChangeResponse {
	return providers.PlanResourceChangeResponse{
		PlannedState: cty.NullVal(ty),
	}
}

// ManagedResourcePlanRequest is the request type for [ManagedResourceType.PlanChanges].
type ManagedResourcePlanRequest struct {
	// Current is a value representing the current state of the object, bundled
	// with an arbitrary byte array that was associated with that value by
	// the provider that previously generated it.
	//
	// Providers sometimes use the "private" blob to track additional metadata
	// that is not exposed as part of the value but is still needed to track
	// the object between plan/apply rounds.
	//
	// This field is typically set to the result of "refreshing" the object
	// that was saved at the end of the previous apply phase, in which case
	// the Private field must also match the blob returned from that refresh
	// operation.
	//
	// When planning to create a new object, this should be set to the zero
	// value of [ManagedResourceStateWithIdentity].
	Current ManagedResourceStateWithIdentity

	// DesiredValue is a value representing the desired state for the
	// object, which is typically the result of evaluating the arguments
	// in a block in the configuration.
	//
	// There is no "private" counterpart to this one because it is evaluated
	// fresh from the configuration each time, rather than being generated
	// by a provider.
	//
	// This field is typically set to a value obtained by evaluating a resource
	// block in the configuration. When planning to destroy an existing object,
	// this should be set to the zero value of [cty.Value], which is
	// [cty.NilVal].
	DesiredValue cty.Value

	IgnoreChangesPaths []cty.Path
}

// ManagedResourcePlanResponse is the response type for [ManagedResourceType.PlanChanges].
type ManagedResourcePlanResponse struct {
	// TODO: Include some representation of a provider's "deferred" signal
	// in here, once we've updated our provider clients to support that,
	// and then update callers to handle responses with that set.

	// Current echoes back the value given in the corresponding request field,
	// possibly with some normalization such as transforming an absent value
	// into null.
	Current ManagedResourceStateWithIdentity

	// DesiredValue echoes back the value  given in the corresponding request
	// field, possibly with some normalization such as transforming an absent
	// value into null.
	DesiredValue cty.Value

	// Planned has a prediction for what value will be associated with
	// this resource instance object after applying the planned change, along
	// with an optional opaque byte array that must be sent back to the
	// provider verbatim if this planned change is applied.
	//
	// The value typically includes unknown values as placeholders for specific
	// values that the provider cannot predict, such as opaque unique
	// identifiers selected by the remote system only once an object has
	// been created.
	//
	// Any part of the value that is not unknown is required to be identical
	// in the final object returned after applying the planned change, and so
	// it's reasonable to use this value when evaluating downstream expressions
	// that refer to a symbol representing this resource instance object.
	//
	// If the plan is to destroy the object, this is set to the zero value of
	// [ValueWithPrivate]. Otherwise, the caller must compare the value with
	// the request's "Current" value to determine whether any changes are
	// actually needed, taking no action at all if this value equals the
	// current value.
	Planned ManagedResourceStateWithIdentity

	// RequiresReplace describes paths within the planned value whose changes
	// require this change to be handled as a "replace" rather than as an
	// in-place update.
	//
	// If this collection is not empty then this change must be applied across
	// two separate [ApplyManagedResourceChange] calls, where one destroys the
	// prior object and the other creates a new object using the value from the
	// Planned field.
	//
	// If this collection is zero-length then this change should instead be
	// applied with only a single call to [ApplyManagedResourceChange].
	RequiresReplace cty.PathSet
}

func (rt *ManagedResourceType) providerCanPlanDestroy(ctx context.Context) bool {
	// FIXME: Can we capture this somewhere else so that we don't need to
	// pull the whole schema again here? It's not a huge deal in practice
	// because the main implementations of [providers.Interface] do caching
	// of the schema result anyway, but the current factoring of this code
	// makes it hard to encapsulate this behavior nicely.

	resp := rt.client.GetProviderSchema(ctx)
	if resp.Diagnostics.HasErrors() {
		// If the provider can't return schema at all then something else is
		// going to go wrong soon enough anyway, and so we'll just return a
		// conservative default.
		return false
	}
	return resp.ServerCapabilities.PlanDestroy
}

// filteredRequiresReplace filters the "requires replace" paths returned by
// a provider to include only paths to values that are actually different
// between the current and planned values.
//
// This compensates for common provider misbehavior of returning
// "requires replace" paths even when the corresponding value isn't actually
// changing, which unfortunately we must allow because OpenTofu and its
// predecessor accepted it long enough that many existing providers ended up
// inadvertently relying on it.
func (rt *ManagedResourceType) filteredRequiresReplace(returned []cty.Path, currentVal, plannedVal cty.Value, schema *configschema.Block) (cty.PathSet, tfdiags.Diagnostics) {
	var ret cty.PathSet
	var diags tfdiags.Diagnostics
	if len(returned) == 0 {
		return ret, diags
	}
	addPath := func(path cty.Path) {
		if ret.Empty() {
			ret = cty.NewPathSet()
		}
		ret.Add(path)
	}
	for _, path := range returned {
		if currentVal.IsNull() {
			// If currentVal is null then we don't expect any RequiresReplace
			// at all, because this is a Create action.
			continue
		}

		currentChangedVal, currentPathDiags := hcl.ApplyPath(currentVal, path, nil)
		plannedChangedVal, plannedPathDiags := hcl.ApplyPath(plannedVal, path, nil)
		if plannedPathDiags.HasErrors() && currentPathDiags.HasErrors() {
			// This means the path is invalid in both the current and new
			// values, which is an error with the provider itself.
			// (This particular thing is something that both OpenTofu and
			// its predecessor historically enforced, so it's safe for us to
			// continue enforcing it here.)
			diags = diags.Append(tfdiags.AttributeValue(
				tfdiags.Error,
				"Provider produced invalid plan",
				fmt.Sprintf(
					"Provider %q has indicated \"requires replacement\" for a non-existent attribute path %#v.\n\nThis is a bug in the provider, which should be reported in the provider's own issue tracker.",
					rt.providerAddr, path,
				),
				// This path evidently refers to something that doesn't exist
				// and so this won't match exactly, but the caller can still
				// resolve it into something approximately correct even if
				// it's just to the overall resource instance that's affected.
				path,
			))
			continue
		}

		// Make sure we have valid Values for both values.
		// Note: if the opposing value was of the type
		// cty.DynamicPseudoType, the type assigned here may not exactly
		// match the schema. This is fine here, since we're only going to
		// check for equality, but if the NullVal is to be used, we need to
		// check the schema for the true type.
		switch {
		case currentChangedVal == cty.NilVal && plannedChangedVal == cty.NilVal:
			// this should never happen without ApplyPath errors above
			panic("requires replace path returned 2 nil values")
		case currentChangedVal == cty.NilVal:
			currentChangedVal = cty.NullVal(plannedChangedVal.Type())
		case plannedChangedVal == cty.NilVal:
			plannedChangedVal = cty.NullVal(currentChangedVal.Type())
		}

		// Unmark for this value for the equality test. Providers are not
		// aware of marks and so a marks-only change cannot possibly require
		// a provider to replace something.
		unmarkedCurrentChangedVal, _ := currentChangedVal.UnmarkDeep()
		unmarkedPlannedChangedVal, _ := plannedChangedVal.UnmarkDeep()
		eqV := unmarkedPlannedChangedVal.Equals(unmarkedCurrentChangedVal)
		if !eqV.IsKnown() || eqV.False() {
			addPath(path)
			// we continue here to avoid the lookup for the attribute on the next section
			continue
		}

		// If a write-only requests the replacement of the resource, we add that to the
		// reqRep just because it's write-only.
		// Needed because there is no way to apply the path based on the equivalence
		// of the before/after values of this, since both are meant to always be null.
		schemaAttr := schema.AttributeByPath(path)
		isWo := schemaAttr != nil && schemaAttr.WriteOnly
		if isWo {
			addPath(path)
		}
	}
	return ret, diags
}
