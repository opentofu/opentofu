// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tofu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/configs/configschema"
	"github.com/opentofu/opentofu/internal/providers"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

// stateTransformArgs is a struct for convenience that holds the parameters required for state transformations
type stateTransformArgs struct {
	// currentAddr is the current/latest address of the resource
	currentAddr addrs.AbsResourceInstance
	// currentProviderAddr is the current/latest address of the resource's provider
	currentProviderAddr addrs.Provider

	// prevAddr is the previous address of the resource
	prevAddr addrs.AbsResourceInstance
	// prevProviderAddr is the previous address of the resource's provider
	prevProviderAddr addrs.Provider

	provider  providers.Interface
	objectSrc *states.ResourceInstanceObjectSrc
	// currentSchema is the latest schema of the resource type
	currentSchema *configschema.Block
	// currentSchemaVersion is the latest schema version of the resource type
	currentSchemaVersion uint64
	// currentIdentitySchema is the latest identity schema of the resource type
	currentIdentitySchema *configschema.Object
	// currentIdentitySchemaVersion is the latest identity schema version of the resource type
	currentIdentitySchemaVersion uint64
}

// providerStateTransform transforms the state given the current and the previous AbsResourceInstance, Provider and ResourceInstanceObjectSrc
// and returns a new state and identity as cty.Value, new private state as []byte and diagnostics
type providerStateTransform func(args stateTransformArgs) (
	newState cty.Value,
	newPrivate []byte,
	newIdentity cty.Value,
	diags tfdiags.Diagnostics,
)

// upgradeResourceState will, if necessary, run the provider-defined upgrade
// logic against the given state object to make it compliant with the
// current schema version.
//
// If any errors occur during upgrade, error diagnostics are returned. In that
// case it is not safe to proceed with using the original state object.
func upgradeResourceState(args stateTransformArgs) (*states.ResourceInstanceObjectSrc, tfdiags.Diagnostics) {
	return transformResourceState(args, upgradeResourceStateTransform)
}

// upgradeResourceStateTransform is a providerStateTransform that upgrades the state via provider upgrade logic
func upgradeResourceStateTransform(args stateTransformArgs) (
	newState cty.Value,
	newPrivate []byte,
	newIdentity cty.Value,
	diags tfdiags.Diagnostics,
) {
	log.Printf("[TRACE] upgradeResourceStateTransform: address: %s", args.currentAddr)

	// Remove any attributes from state that are not present in the schema.
	// This was previously taken care of by the provider, but data sources do
	// not go through the UpgradeResourceState process.
	//
	// Required for upgrade not for move,
	// since the deprecated fields might still be relevant for the migration.
	//
	// Legacy flatmap state is already taken care of during conversion.
	// If the schema version is be changed, then allow the provider to handle
	// removed attributes.
	if len(args.objectSrc.AttrsJSON) > 0 && args.objectSrc.SchemaVersion == args.currentSchemaVersion {
		args.objectSrc.AttrsJSON = stripRemovedStateAttributes(args.objectSrc.AttrsJSON, args.currentSchema.ImpliedType())
	}

	providerType := args.currentProviderAddr

	if args.objectSrc.SchemaVersion > args.currentSchemaVersion {
		log.Printf("[TRACE] upgradeResourceStateTransform: can't downgrade state for %s from version %d to %d", args.currentAddr, args.objectSrc.SchemaVersion, args.currentSchemaVersion)
		var diags tfdiags.Diagnostics
		return cty.NilVal, nil, cty.NilVal, diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Resource instance managed by newer provider version",
			// This is not a very good error message, but we don't retain enough
			// information in state to give good feedback on what provider
			// version might be required here. :(
			fmt.Sprintf("The current state of %s was created by a newer provider version than is currently selected. Upgrade the %s provider to work with this state.", args.currentAddr, providerType),
		))
	}
	// If we get down here then we need to transform the state, with the
	// provider's help.
	// If this state was originally created by a version of OpenTofu prior to
	// v0.12, this also includes translating from legacy flatmap to new-style
	// representation, since only the provider has enough information to
	// understand a flatmap built against an older schema.
	if args.objectSrc.SchemaVersion != args.currentSchemaVersion {
		log.Printf("[TRACE] transformResourceState: upgrading state for %s from version %d to %d using provider %q", args.currentAddr, args.objectSrc.SchemaVersion, args.currentSchemaVersion, providerType)
	} else {
		log.Printf("[TRACE] transformResourceState: schema version of %s is still %d; calling provider %q for any other minor fixups", args.currentAddr, args.currentSchemaVersion, providerType)
	}

	req := providers.UpgradeResourceStateRequest{
		TypeName: args.currentAddr.Resource.Resource.Type,

		// TODO: The internal schema version representations are all using
		// uint64 instead of int64, but unsigned integers aren't friendly
		// to all protobuf target languages so in practice we use int64
		// on the wire. In future we will change all of our internal
		// representations to int64 too.
		Version: int64(args.objectSrc.SchemaVersion),
	}

	stateIsFlatmap := len(args.objectSrc.AttrsJSON) == 0
	if stateIsFlatmap {
		req.RawStateFlatmap = args.objectSrc.AttrsFlat
	} else {
		req.RawStateJSON = args.objectSrc.AttrsJSON
	}

	resp := args.provider.UpgradeResourceState(context.TODO(), req)
	diags = resp.Diagnostics
	if diags.HasErrors() {
		log.Printf("[TRACE] upgradeResourceStateTransform: failed - address: %s", args.currentAddr)
		return cty.NilVal, nil, cty.NilVal, diags
	}

	// If the prior object has identity information then we might need to
	// upgrade that to the latest schema version too.
	if args.objectSrc.IdentitySchemaVersion != nil {
		if args.currentIdentitySchema == nil || *args.objectSrc.IdentitySchemaVersion > args.currentIdentitySchemaVersion {
			// No downgrading allowed
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Resource identity managed by newer provider version",
				fmt.Sprintf("The current identity of %s was created by a newer provider version than is currently selected. Upgrade the %s provider to work with this identity.", args.currentAddr, args.currentProviderAddr),
			))
			return cty.NilVal, nil, cty.NilVal, diags.Append()
		}
		// Unlike for the main UpgradeResourceState, the Terraform plugin
		// framework implementation of UpgradeResourceIdentity returns an error
		// if it's asked merely to decode the identity JSON using its current
		// schema, so we'll only ask it if the current version is lower and
		// otherwise we'll just attempt to decode what we have with the current
		// schema directly.
		if *args.objectSrc.IdentitySchemaVersion < args.currentIdentitySchemaVersion {
			// We need to upgrade the resource identity information too, then.
			resp := args.provider.UpgradeResourceIdentity(context.TODO(), providers.UpgradeResourceIdentityRequest{
				TypeName: args.currentAddr.Resource.Resource.Type,

				// TODO: The internal schema version representations are all using
				// uint64 instead of int64, but unsigned integers aren't friendly
				// to all protobuf target languages so in practice we use int64
				// on the wire. In future we will change all of our internal
				// representations to int64 too.
				Version:         int64(*args.objectSrc.IdentitySchemaVersion),
				RawIdentityJSON: args.objectSrc.IdentityJSON,
			})
			diags = diags.Append(resp.Diagnostics)
			if resp.Diagnostics.HasErrors() {
				log.Printf("[TRACE] upgradeResourceStateTransform: failed upgrading resource identity for %s", args.currentAddr)
				return cty.NilVal, nil, cty.NilVal, diags
			}
			newIdentity = resp.UpgradedIdentity
		} else {
			var err error
			ty := args.currentIdentitySchema.ImpliedType()
			newIdentity, err = ctyjson.Unmarshal(args.objectSrc.IdentityJSON, ty)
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
						args.currentAddr, tfdiags.FormatError(err),
					),
				))
				return cty.NilVal, nil, cty.NilVal, diags
			}
		}
	}

	return resp.UpgradedState, args.objectSrc.Private, newIdentity, diags
}

// moveResourceState moves the state from one type or provider to another
// this function runs the provider-defined logic for MoveResourceState and performs the additional validation defined int transformResourceState
// If any error occurs during the validation or state transformation, error diagnostics are returned.
// Otherwise, the new state object is returned.
func moveResourceState(params stateTransformArgs) (*states.ResourceInstanceObjectSrc, tfdiags.Diagnostics) {
	return transformResourceState(params, moveResourceStateTransform)
}

// moveResourceStateTransform is a providerStateTransform that moves the state via provider move logic
func moveResourceStateTransform(args stateTransformArgs) (
	newState cty.Value,
	newPrivate []byte,
	newIdentity cty.Value,
	diags tfdiags.Diagnostics,
) {
	log.Printf("[TRACE] moveResourceStateTransform: new address: %s, previous address: %s", args.currentAddr, args.prevAddr)
	schema := args.provider.GetProviderSchema(context.TODO())
	if !schema.ServerCapabilities.MoveResourceState {
		// For providers that don't support this operation at all we'll produce
		// a more relevant error message because otherwise we'd just return
		// the generic "Not implemented" error message, which isn't very helpful.
		// Unfortunately we don't have source information for the "moved" block
		// in here, so we'll just accept a sourceless diagnostic for now.
		return cty.NilVal, nil, cty.NilVal, tfdiags.New(tfdiags.Sourceless(
			tfdiags.Error,
			"Unsupported move between resource types",
			fmt.Sprintf(
				"Cannot automatically move %s into %s: provider %s does not support migrating this resource type from provider %s.",
				args.prevAddr, args.currentAddr,
				args.currentProviderAddr, args.prevProviderAddr,
			),
		))
	}
	req := providers.MoveResourceStateRequest{
		SourceProviderAddress: args.prevProviderAddr.String(),
		SourceTypeName:        args.prevAddr.Resource.Resource.Type,
		SourceSchemaVersion:   args.objectSrc.SchemaVersion,
		SourceStateJSON:       args.objectSrc.AttrsJSON,
		SourceStateFlatmap:    args.objectSrc.AttrsFlat,
		SourcePrivate:         args.objectSrc.Private,
		TargetTypeName:        args.currentAddr.Resource.Resource.Type,
	}
	if args.objectSrc.IdentitySchemaVersion != nil {
		req.SourceIdentityJSON = args.objectSrc.IdentityJSON
		req.SourceIdentitySchemaVersion = *args.objectSrc.IdentitySchemaVersion
	}
	resp := args.provider.MoveResourceState(context.TODO(), req)
	diags = resp.Diagnostics
	if diags.HasErrors() {
		log.Printf("[TRACE] moveResourceStateTransform: failed - new address: %s %s, previous address: %s %s - diags: %s", args.currentProviderAddr, args.currentAddr, args.prevProviderAddr, args.prevAddr, diags.Err().Error())
		return cty.NilVal, nil, cty.NilVal, diags
	}
	return resp.TargetState, resp.TargetPrivate, resp.TargetIdentity, diags
}

// transformResourceState transforms the state based on passed in providerStateTransform and returns new ResourceInstanceObjectSrc
// the function takes in the current and previous AbsResourceInstance, Provider, ResourceInstanceObjectSrc, current schema and current version
func transformResourceState(args stateTransformArgs, stateTransform providerStateTransform) (*states.ResourceInstanceObjectSrc, tfdiags.Diagnostics) {
	if args.currentAddr.Resource.Resource.Mode != addrs.ManagedResourceMode {
		// We only do state transformation for managed resources.
		// This was a part of the normal workflow in older versions and
		// returned early, so we are only going to log the error for now.
		log.Printf("[ERROR] data resource %s should not require state transformation", args.currentAddr)
		return args.objectSrc, nil
	}

	newState, newPrivate, newIdentity, diags := stateTransform(args)
	if diags.HasErrors() {
		return nil, diags
	}

	providerType := args.currentProviderAddr

	// After upgrading, the new value must conform to the current schema. When
	// going over RPC this is actually already ensured by the
	// marshaling/unmarshaling of the new value, but we'll check it here
	// anyway for robustness, e.g. for in-process providers.
	if errs := newState.Type().TestConformance(args.currentSchema.ImpliedType()); len(errs) > 0 {
		for _, err := range errs {
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Invalid resource state transformation",
				fmt.Sprintf("The %s provider changed the state for %s, but produced an invalid result: %s.", providerType, args.currentAddr, tfdiags.FormatError(err)),
			))
		}
		return nil, diags
	}
	if newIdentity != cty.NilVal {
		if errs := newIdentity.Type().TestConformance(args.currentIdentitySchema.ImpliedType()); len(errs) > 0 {
			for _, err := range errs {
				diags = diags.Append(tfdiags.Sourceless(
					tfdiags.Error,
					"Invalid resource state transformation",
					fmt.Sprintf("The %s provider changed the identity information for %s, but produced an invalid result: %s.", providerType, args.currentAddr, tfdiags.FormatError(err)),
				))
			}
			return nil, diags
		}
	}
	newSrc, err := args.objectSrc.CompleteUpgrade(newState, args.currentSchema.ImpliedType(), args.currentSchemaVersion, newIdentity, args.currentIdentitySchema.ImpliedType(), args.currentIdentitySchemaVersion)
	if err != nil {
		// We already checked for type conformance above, so getting into this
		// codepath should be rare and is probably a bug somewhere under CompleteUpgrade.
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Failed to encode result of resource state transformation",
			fmt.Sprintf("Failed to encode state for %s after resource schema upgrade: %s.", args.currentAddr, tfdiags.FormatError(err)),
		))
	}
	// Assign new private state returned from state transformation
	newSrc.Private = newPrivate
	return newSrc, diags
}

// stripRemovedStateAttributes deletes any attributes no longer present in the
// schema, so that the json can be correctly decoded.
func stripRemovedStateAttributes(state []byte, ty cty.Type) []byte {
	jsonMap := map[string]interface{}{}
	err := json.Unmarshal(state, &jsonMap)
	if err != nil {
		// we just log any errors here, and let the normal decode process catch
		// invalid JSON.
		log.Printf("[ERROR] UpgradeResourceState: stripRemovedStateAttributes: %s", err)
		return state
	}

	// if no changes were made, we return the original state to ensure nothing
	// was altered in the marshaling process.
	if !removeRemovedAttrs(jsonMap, ty) {
		return state
	}

	js, err := json.Marshal(jsonMap)
	if err != nil {
		// if the json map was somehow mangled enough to not marshal, something
		// went horribly wrong
		panic(err)
	}

	return js
}

// strip out the actual missing attributes, and return a bool indicating if any
// changes were made.
func removeRemovedAttrs(v interface{}, ty cty.Type) bool {
	modified := false
	// we're only concerned with finding maps that correspond to object
	// attributes
	switch v := v.(type) {
	case []interface{}:
		switch {
		// If these aren't blocks the next call will be a noop
		case ty.IsListType() || ty.IsSetType():
			eTy := ty.ElementType()
			for _, eV := range v {
				modified = removeRemovedAttrs(eV, eTy) || modified
			}
		}
		return modified
	case map[string]interface{}:
		switch {
		case ty.IsMapType():
			// map blocks aren't yet supported, but handle this just in case
			eTy := ty.ElementType()
			for _, eV := range v {
				modified = removeRemovedAttrs(eV, eTy) || modified
			}
			return modified

		case ty == cty.DynamicPseudoType:
			log.Printf("[DEBUG] UpgradeResourceState: ignoring dynamic block: %#v\n", v)
			return false

		case ty.IsObjectType():
			attrTypes := ty.AttributeTypes()
			for attr, attrV := range v {
				attrTy, ok := attrTypes[attr]
				if !ok {
					log.Printf("[DEBUG] UpgradeResourceState: attribute %q no longer present in schema", attr)
					delete(v, attr)
					modified = true
					continue
				}

				modified = removeRemovedAttrs(attrV, attrTy) || modified
			}
			return modified
		default:
			// This shouldn't happen, and will fail to decode further on, so
			// there's no need to handle it here.
			log.Printf("[WARN] UpgradeResourceState: unexpected type %#v for map in json state", ty)
			return false
		}
	}
	return modified
}
