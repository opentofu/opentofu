// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package exec

import (
	"fmt"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/lang/eval"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/plans"
	"github.com/opentofu/opentofu/internal/resources"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// ManagedResourceObjectFinalPlan represents a final plan -- ready to actually
// be applied -- for some managed resource instance object that could be any of
// a current object for a desired resource instance, a current object for
// an orphan resource instance, or a deposed object for any resource
// instance.
//
// Note that for execution graph purposes a "replace" action is always
// represented as two separate "final plans", where the "delete" leg is
// represented by the configuration being null and the "create" leg is
// represented by the prior state being null. This struct type intentionally
// does not carry any information about the identity of the object the
// plan is for because that is implied by the relationships in the graph and
// there should be no assumptions about e.g. there being exactly one final
// plan per resource instance, etc.
type ManagedResourceObjectFinalPlan struct {
	// Addr describes which resource instance object this plan was created for.
	//
	// This is to be used only for recording the new state of the object
	// after applying this plan, and should be treated opaquely. In particular,
	// nothing from these fields should be sent to a provider as part of
	// applying the plan because how we track resource instance objects between
	// rounds is an implementation detail that providers should not rely on so
	// that we can potentially change it in future while staying compatible
	// with existing provider plugins.
	Addr addrs.AbsResourceInstanceObject

	ProviderInstance addrs.AbsProviderInstanceCorrect

	// ResourceType is the resource type of the object this plan is for, as
	// would be understood by the provider that generated this plan.
	ResourceType string

	// RequiredResourceInstances are the addresses of zero or more resource
	// instances that must exist and must be fully converged before the
	// final plan for this resource instance could be calculated.
	//
	// These addresses can potentially contain unknown instance keys if the
	// configuration for this resource instance was derived from placeholders
	// for upstream resource instances that had unknown keys in their own
	// addresses.
	RequiredResourceInstances addrs.Set[addrs.AbsResourceInstance]

	// ConfigVal is the value representing the configuration for this
	// object, but only if it's a "desired" object. This is always a null
	// value for "orphan" instances and deposed objects, because they have
	// no configuration by definition.
	ConfigVal cty.Value
	// PriorStateVal is the value representing this object in the prior
	// state, or a null value if this object didn't previously exist and
	// is therefore presumably being created.
	PriorStateVal cty.Value
	// PlannedVal is the value returned by the provider when it was asked
	// to produce a plan. This is an approximation of the final result
	// with unknown values as placeholders for anything that won't be known
	// until after the change has been applied.
	PlannedVal      cty.Value
	PlannedIdentity cty.Value
	// ProviderPrivate is the raw "private" value that the provider returned
	// in its planning response, which must be sent back to the provider
	// verbatim when applying the plan.
	ProviderPrivate []byte
	// TODO: Anything else we'd need to populate an "ApplyResourceChanges"
	// request to the associated provider.

	// ProvisionersBefore and ProvisionersAfter are provisioners to run
	// before or after applying the plan, respectively.
	//
	// If ProvisionersBefore fail and are not configured to continue on failure
	// then the changes are not applied at all.
	//
	// ProvisionersAfter run only if the changes are applied successfully, and
	// then if they fail the object is left in a "tainted" state so that the
	// next plan/apply round knows that the object is not yet ready to use.
	ProvisionersBefore, ProvisionersAfter []*eval.ResourceProvisioner

	// NewSkipDestroy specifies what the "SkipDestroy" value ought to be set
	// to in the new state for this object, assuming it still exists once
	// this change has been applied.
	NewSkipDestroy bool
}

// IntoDeposed returns a new [ManagedResourceObjectFinalPlan] that represents
// the same change as the receiver but has DeposedKey set the given value.
//
// Note that the result is only a shallow copy of the reciever, so nothing
// reachable through pointers should be modified in either object. Final plan
// objects are immutable by convention.
//
// This function does not (and cannot) verify that the chosen deposed key is
// unique for the resource instance. It's the caller's responsibility to
// allocate a unique deposed key to use.
func (p *ManagedResourceObjectFinalPlan) IntoDeposed(key states.DeposedKey) *ManagedResourceObjectFinalPlan {
	ret := *p // shallow copy
	ret.Addr.DeposedKey = key
	return &ret
}

// ResourceInstanceObject associates a [states.ResourceInstanceObjectFull] with
// a resource instance address and optional deposed key.
//
// Objects of this type should be treated as immutable. Use the methods of this
// type to derive new objects when modelling changes.
//
// This is intended to model the idea that an object can move between different
// tracking addresses without being modified: an instance of this type
// represents the object existing at a particular address, with the intention
// that a caller would create a new object of this type whenever an object
// moves between addresses but should not need to change the underlying object
// itself.
//
// If an operation _does_ cause an object to move to a new tracking address then
// it should be designed to take an object of this type as an argument
// representing the starting location and then to return a newly-constructed
// separate object of this type representing the new location, so that the
// change of address is modelled in the data flow between operations rather than
// as global mutable state.
type ResourceInstanceObject struct {
	Addr addrs.AbsResourceInstanceObject

	// State is the object currently associated with the given address.
	State *states.ResourceInstanceObjectFull
}

// IntoCurrent returns a new [ResourceInstanceObject] that has the same
// State as the receiver but has DeposedKey set to [states.NotDeposed].
func (o *ResourceInstanceObject) IntoCurrent() *ResourceInstanceObject {
	return &ResourceInstanceObject{
		Addr:  o.Addr.InstanceAddr.CurrentObject(),
		State: o.State,
	}
}

// IntoDeposed returns a new [ResourceInstanceObject] that has the same
// State as the receiver but has DeposedKey set the given value.
//
// This function does not (and cannot) verify that the chosen deposed key is
// unique for the resource instance. It's the caller's responsibility to
// allocate a unique deposed key to use.
func (o *ResourceInstanceObject) IntoDeposed(key states.DeposedKey) *ResourceInstanceObject {
	if key == states.NotDeposed {
		panic("ResourceInstanceObject.IntoDeposed called without a deposed key")
	}
	return &ResourceInstanceObject{
		Addr:  o.Addr.InstanceAddr.Object(key),
		State: o.State,
	}
}

// WithNewAddr returns a new [ResourceInstanceObject] that has the same
// State as the receiver but has InstanceAddr set to the given address.
func (o *ResourceInstanceObject) WithNewAddr(addr addrs.AbsResourceInstance) *ResourceInstanceObject {
	return &ResourceInstanceObject{
		Addr:  addr.Object(o.Addr.DeposedKey),
		State: o.State,
	}
}

// IntoCurrent returns a new [ResourceInstanceObject] that has the same
// address information as the receiver but has State set to the given object.
//
// If the given state object is nil then the result is also nil, to represent
// the absense of an object. [ResourceInstanceObject] instances should only
// represent objects that actually exist.
func (o *ResourceInstanceObject) WithNewState(newState *states.ResourceInstanceObjectFull) *ResourceInstanceObject {
	if newState == nil {
		return nil
	}
	return &ResourceInstanceObject{
		Addr:  o.Addr,
		State: newState,
	}
}

// ResourceInstanceObjectMeta represents various metadata for a resource
// instance object.
//
// "Metadata" is loosely defined as including the sort of information we rely
// on even when an object is no longer "desired" and thus we'd plan to delete
// it, and so there's no normal declaration for the resource instance left
// in the configuration anymore but nonetheless there might be other information
// assembled from any combination of the following:
//   - Metadata that was copied from configuration into prior state in the
//     previous round.
//   - Arguments in a "removed" block that's acting as a sort of "tombstone" for
//     a previously-present resource block.
//   - The resource block that an "orphan" resource instance was previously
//     declared from, which remains in the configuration and possibly declares
//     some settings that apply to all instances of the resource.
//
// This type lives at the execution engine layer because it's an abstraction
// over a mixture of information from the configuration and information from
// the prior state, whereas the "evaluator"'s scope is strictly limited only
// to the configuration.
type ResourceInstanceObjectMeta struct {
	// Addr identifies which resource instance object this metadata applies to.
	//
	// When an existing object will be moved to a new address during the
	// apply phase, for example using a "moved" block, this reflects the address
	// it's expected to have at the end of a successful apply phase. The address
	// in this field must therefore NOT be used to identify objects to retrieve
	// from the prior state.
	//
	// However, for objects being replaced in the create-then-destroy order note
	// that successful execution causes the original object to be deleted and a
	// new one to be created at the same address, and in that case we use the
	// address where the new object would be placed instead of the address
	// that the old object would be temporarily deposed to during the process.
	// This reflects a small inconsistency/ambiguity in our usual terminology
	// where "object" normally refers to the actual remote object, but in this
	// case it refers only to the _object address_ from OpenTofu's perspective,
	// and two different remote objects will appear at this address over
	// the course of the apply phase.
	Addr addrs.AbsResourceInstanceObject

	// PrimaryDeclRange is the source range that should be used to represent
	// the declaration of this resource instance object in the configuration,
	// if any.
	//
	// This is nil when there is no suitable declaration to use. Note that this
	// can potentially be non-nil even for a non-desired resource instance
	// object, such as if an instance of a resource has been removed while the
	// overall resource block remains present, or when this refers to an
	// explicit "removed" block instead of to a resource block. Generally we
	// make a best effort to put _something_ in this field so that any errors
	// relating to the resource instance object have some source code element
	// to refer to.
	//
	// Do not mutate the object this pointer refers to.
	PrimaryDeclRange *tfdiags.SourceRange

	// Provider is the address of the provider that the resource type in
	// [ResourceInstanceObjectMeta.ResourceType] belongs to.
	Provider addrs.Provider
	// ResourceType is the resource type of the object this metadata is for,
	// as would be understood by the provider identified in
	// [ResourceInstanceObjectMeta.Provider].
	ResourceType string

	// ProviderInstance is the address of the provider instance that is
	// currently considered responsible for this resource instance object.
	// If populated, this is always an instance of the provider specified in the
	// Provider field.
	//
	// A resource instance object is associated with a specific provider
	// instance throughout a plan/apply round, but may change which provider
	// instance it is associated with between rounds based on changes in the
	// configuration.
	ProviderInstance exprs.FromValue[addrs.AbsProviderInstanceCorrect]

	// PostCreateProvisioners are the provisioners to execute immediately after
	// the resource instance object has been created.
	//
	// The contents of this field can only be relied on during a round where
	// the apply phase would create a resource instance object at the associated
	// address. Its contents are unspecified in other cases.
	PostCreateProvisioners []*eval.ResourceProvisioner

	// PreDeleteProvisioners are the provisioners to execute immediately before
	// the resource instance object would be deleted.
	//
	// The contents of this field can only be relied on during a round where
	// the apply phase would delete a resource instance object at the associated
	// address. Its contents are unspecified in other cases.
	PreDeleteProvisioners []*eval.ResourceProvisioner

	// ReplaceOrder describes the configured constraint on what order the
	// create and delete steps of a  "replace" action for this resource instance
	// object must happen in.
	//
	// The result can be [resources.ReplaceAnyOrder] for objects that have no
	// such constraint, in which case the planning phase must decide on an
	// ordering based on the constraints of other objects that are dependencies
	// or dependents of this one.
	//
	// This setting also affects how actions for this object may be ordered
	// with actions from other objects even when not replacing, in order to
	// produce a well-defined execution order when this object's actions are
	// combined with actions of other objects in the apply-time execution graph.
	//
	// This field is relevant only for managed resource mode and its value is
	// unspecified for other resource modes.
	ReplaceOrder exprs.FromValue[resources.ReplaceOrder]

	// IfUnwanted describes what ought to happen if the object turns out to
	// be "unwanted", as defined in the documentation of
	// [ResourceInstanceObjectIfUnwanted].
	//
	// Some other fields of this type include the word "delete" because that is
	// the common case, but they also apply to other "unwanted" situations
	// unless otherwise stated.
	IfUnwanted ResourceInstanceObjectIfUnwanted

	// DeletionInvalid is true if the author has configured that any execution
	// plan that involves deleting this object should be considered immediately
	// invalid. If false then deleting is a valid action to include.
	//
	// This only applies when the action is actually "delete", and not when
	// the action is "forget" due to the ActionIfUnwanted field.
	//
	// This field is relevant only for managed resource mode and its value is
	// unspecified for other resource modes.
	DeletionInvalid *exprs.WithSourceRange[bool]

	ImportStatement *eval.ImportStatement

	// Note that we intentionally do not aggregate
	// [eval.ConfiguredResourceInstanceObjectMeta.MoveStatements] elements
	// here because by the time the caller knows enough to ask for the
	// final aggregate metadata they must already have processed all of the
	// relevant moved statements in order to know which previous run and
	// desired object addresses to specify. There is a separate function in
	// the planning engine that deals with aggregating those, and no other
	// part of the system should be interacting with individual move statements
	// because the planning engine should already have resolved them into a
	// more convenient, finalized form.

	Status states.ObjectStatus

	OrphanActionReason plans.ResourceInstanceChangeActionReason

	NestedCheckAddr *addrs.AbsCheck
}

// BuildResourceInstanceObjectMeta constructs a [ResourceInstanceObjectMeta]
// object that incorporates information from both the configuration and the
// prior state, generally preferring to use the configuration information when
// possible but using the prior state as a fallback.
//
// This is our primary logic for deciding the effective metadata for a resource
// instance object based on all of the information currently known. The planning
// and applying engines should both use this function to ensure that they always
// agree about the metadata for a given resource instance object.
//
// It's the caller's responsibility to ensure that all of the arguments agree
// about which resource instance object they are describing. The given object
// address will be the value of [ResourceInstanceObjectMeta.Addr] and so must
// be consistent with the documentation of that field.
//
// If there are no configuration objects and no the state object is nil then
// this function will panic. There is no reason to ask for metadata for an
// object that exists in neither the desired nor the prior state.
func BuildResourceInstanceObjectMeta[SV states.ValueOrJSONEquivalent](
	addr addrs.AbsResourceInstanceObject,
	fromConfig []eval.ModuleConfiguredResourceInstanceObjectMeta,
	state *states.ResourceInstanceObjectRepr[SV], // We only care about metadata, so either the decoded or encoded variant is acceptable
) *ResourceInstanceObjectMeta {
	// NOTE: This function should always to return something reasonable even if
	// the given metadata objects are inconsistent with one another, because
	// callers sometimes need to construct a best-effort merged metadata before
	// they validate whether the individual module instances are valid. It's
	// the planning engine's responsibility to detect and report conflicting
	// information between the fromConfig objects and thus prevent the metadata
	// from being used for any actual planning or applying work.

	if len(fromConfig) == 0 && state == nil {
		panic(fmt.Sprintf("cannot build resource instance object metadata for %s with neither configured nor prior state metadata", addr))
	}
	ret := &ResourceInstanceObjectMeta{
		Addr: addr,

		// We'll start with the usual implied provider based on the resource
		// type, but hopefully at least one of the sources we consider below
		// will override this with something more explicit.
		Provider: addrs.ImpliedProviderForUnqualifiedType(addr.InstanceAddr.Resource.Resource.ImpliedProvider()),
	}

	// The "action if unwanted" field has some special priority rules, so we
	// keep track of a few different opinions about it and then choose one
	// at the end.
	var actionIfUnwantedFromPrior resources.ActionIfUnwanted
	actionIfUnwantedFromTombstone := exprs.Known(resources.IfUnwantedUndecided)
	actionIfUnwantedFromOwningModule := exprs.Known(resources.IfUnwantedUndecided)

	// If both state and fromConfig are present then we'll start with state
	// so that the config values can potentially override the state values.
	if state != nil {
		// Note that if this object is participating in a cross-resource-type
		// move in this plan/apply round this will initially reflect the
		// old provider and resource type, but then we'll overwrite it with the
		// new provider and resource type from the configuration object below.
		ret.Provider = state.ProviderInstanceAddr.Config.Config.Provider
		ret.ResourceType = state.ResourceType

		ret.ProviderInstance = exprs.Known(state.ProviderInstanceAddr)

		// TODO: Consider making state also model this as a
		// [resources.ReplaceOrder] too, for consistency.
		if state.CreateBeforeDestroy {
			ret.ReplaceOrder = exprs.Known(resources.ReplaceCreateFirst)
		} else {
			ret.ReplaceOrder = exprs.Known(resources.ReplaceAnyOrder)
		}

		if state.SkipDestroy {
			// The only opinion the state is allowed to express is forcing
			// "forget" if there is no explicit "unwanted" declaration. In
			// all other cases the configuration decides.
			actionIfUnwantedFromPrior = resources.IfUnwantedForget
		}

		ret.Status = state.Status

		// TODO: Everything else
	}

	for _, fromModule := range fromConfig {
		if p := fromModule.Provider; p != nil {
			ret.Provider = p.Provider
			ret.ResourceType = p.ResourceType
			if p.Instance != nil {
				ret.ProviderInstance = *p.Instance
			}
		}

		// belongsToModule is true if the current fromModule is supplied by the
		// same module that the object belongs to, regardless of whether the
		// object is "desired" in that module or not.
		belongsToModule := fromModule.ModuleInstance.Equal(addr.InstanceAddr.Module)

		ret.PrimaryDeclRange = fromModule.PrimaryDeclRange

		if fromModule.OrphanActionReason != plans.ResourceInstanceChangeNoReason {
			ret.OrphanActionReason = fromModule.OrphanActionReason
		}

		ret.PostCreateProvisioners = append(ret.PostCreateProvisioners, fromModule.PostCreateProvisioners...)
		ret.PreDeleteProvisioners = append(ret.PreDeleteProvisioners, fromModule.PreDeleteProvisioners...)
		if fromModule.ReplaceOrder != nil {
			ret.ReplaceOrder = *fromModule.ReplaceOrder
		}

		if belongsToModule {
			actionIfUnwantedFromOwningModule = fromModule.ActionIfUnwanted.FromValue
		} else if fromModule.Want == eval.ResourceInstanceObjectUnwanted {
			if actionIfUnwantedFromTombstone.IsKnown() {
				a, _ := actionIfUnwantedFromTombstone.Unmark()
				if a.KnownValue() == resources.IfUnwantedUndecided {
					actionIfUnwantedFromTombstone = fromModule.ActionIfUnwanted.FromValue
				}
			}
		}

		if fromModule.DeletionInvalid != nil {
			ret.DeletionInvalid = fromModule.DeletionInvalid
		}

		if fromModule.ImportStatement != nil {
			// Conflicts are handled during plan finalize
			ret.ImportStatement = fromModule.ImportStatement
		}

		if fromModule.NestedCheckAddr != nil {
			ret.NestedCheckAddr = fromModule.NestedCheckAddr
		}

		// TODO: Everything else
	}

	// We just report the three different verticts on the "action if unwanted"
	// separately here because unfortunately the rules for how these get
	// resolved into a single final decision are quite subtle and can vary
	// depending on context such as what planning mode is being used. Therefore
	// the planning engine is responsible for making that final decision for
	// planning purposes, while the applying engine just directly uses
	// ActionFromConfig to decide what ActionFromPriorState ought to be set to
	// in the next round.
	ret.IfUnwanted = ResourceInstanceObjectIfUnwanted{
		ActionFromConfig:     actionIfUnwantedFromOwningModule,
		ActionFromTombstone:  actionIfUnwantedFromTombstone,
		ActionFromPriorState: actionIfUnwantedFromPrior,
	}

	return ret
}

// PrimaryDeclRangeHCL returns the same information as in
// [ResourceInstanceObjectMeta.PrimaryDeclRange], but using HCL's range type
// instead of OpenTofu's.
//
// Use this instead of calling [tfdiags.SourceRange.ToHCL] directly to avoid
// causing a nil pointer panic when it's unset.
func (m *ResourceInstanceObjectMeta) PrimaryDeclRangeHCL() *hcl.Range {
	if m.PrimaryDeclRange == nil {
		return nil
	}
	return m.PrimaryDeclRange.ToHCL().Ptr()
}

// ResourceInstanceObjectIfUnwanted contains both the configuration's and the
// state's opinion about what actions should be chosen for a resource instance
// object if it turns out to be "unwanted", which means that it's orphaned,
// it's deposed, or it's being replaced.
//
// All of the action fields can be "undecided" if the corresponding source has
// no explicit opinion about what should happen when the object is unwanted,
// in which case it's up to some other subsystem (e.g. the planning engine) to
// somehow decide a default, possibly by letting one of the other fields take
// priority.
type ResourceInstanceObjectIfUnwanted struct {
	// ActionFromConfig describes the action selected by the main configuration
	// for the object, its associated instance, or its associated resource
	// within the module instance that the object belongs to.
	//
	// For example, in tofu2024 this is the action selected by the "destroy"
	// lifecycle argument in the "resource" block whose header matches the
	// type and name in the resource instance address.
	ActionFromConfig exprs.FromValue[resources.ActionIfUnwanted]

	// ActionFromTombstone describes the action selected by a "tombstone"
	// element in whatever is the shallowest module instance that declares
	// one.
	//
	// A "tombstone" is any configuration element which declares that something
	// used to exist but is no longer present, such as the "removed" blocks
	// in tofu2024. The purpose of these is to allow metadata for an object
	// to remain in the configuration longer than the object itself, which is
	// particularly important for "action if unwanted" because the main way
	// for something to be unwanted it is no longer declared as "desired" in the
	// configuration.
	ActionFromTombstone exprs.FromValue[resources.ActionIfUnwanted]

	// ActionFromPriorState describes the action selected by metadata in the
	// prior state, which is decided based on what ActionFromConfig was set
	// to on the previous round.
	ActionFromPriorState resources.ActionIfUnwanted
}
