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
	"github.com/opentofu/opentofu/internal/checks"
	"github.com/opentofu/opentofu/internal/engine/contextstop"
	"github.com/opentofu/opentofu/internal/engine/internal/exec"
	"github.com/opentofu/opentofu/internal/lang/eval"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/resources"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// DataRead implements [exec.Operations].
func (ops *execOperations) DataRead(
	ctx context.Context,
	metadata *exec.ResourceInstanceObjectMeta,
	desired *eval.DesiredResourceInstance,
) (ret *exec.ResourceInstanceObject, diags tfdiags.Diagnostics) {
	if metadata.NestedCheckAddr != nil {
		defer func() {
			if ret.State == nil {
				// Placeholder
				ret.State = &states.ResourceInstanceObjectFull{
					Value: cty.DynamicVal,
				}
			}
			if diags.HasErrors() {
				// I don't love doing the check reporting in the engine.  It's weird and feels wrong.
				// However, given the design of the diags flow in the apply engine, this is currently
				// the only option.
				checks.ReportCheckInContext(ctx, metadata.NestedCheckAddr, addrs.CheckDataResource, checks.StatusFail, diags.Err().Error())
				ret.State.Value = exprs.AsEvalError(ret.State.Value)
			} else {
				checks.ReportCheckInContext(ctx, metadata.NestedCheckAddr, addrs.CheckDataResource, checks.StatusPass, "")
			}
			// We're just going to jump in here and hide away any errors for nested
			// data blocks.
			// NOTE: this only works because of named return values and I don't love it.
			diags = tfdiags.OverrideAll(diags, tfdiags.Warning, func() tfdiags.DiagnosticExtraWrapper {
				return &addrs.CheckRuleDiagnosticExtra{
					CheckRule: addrs.NewCheckRule(ret.Addr.InstanceAddr, addrs.CheckDataResource, 0),
				}
			})
		}()
	}

	ret = &exec.ResourceInstanceObject{
		Addr: desired.Addr.CurrentObject(),
	}

	providerAddr, ok := metadata.ProviderInstance.ValueOk()
	if !ok {
		return ret, diags
	}
	log.Printf("[TRACE] apply phase: DataRead %s using %s", desired.Addr, providerAddr)
	providerClient, moreDiags := ops.configOracle.ProviderInstance(ctx, providerAddr)
	if providerClient == nil {
		moreDiags = moreDiags.Append(tfdiags.AttributeValue(
			tfdiags.Error,
			"Provider instance not available",
			fmt.Sprintf("Cannot apply %s because its associated provider instance %s cannot initialize.", desired.Addr, providerAddr),
			nil,
		))
	}
	diags = diags.Append(moreDiags)
	if moreDiags.HasErrors() {
		return ret, diags
	}

	resourceType := resources.NewDataResourceType(metadata.Provider, metadata.ResourceType, providerClient)
	schema, schemaDiags := resourceType.LoadSchema(ctx)
	diags = diags.Append(schemaDiags)
	if schemaDiags.HasErrors() {
		return ret, diags
	}

	// Note: we do not need to run config validation at this point;
	// the configuration was validated in the plan phase, which produced
	// the opcode to trigger this operation.

	tracer := contextTracer(ctx)
	if cb := tracer.StartDataResourceInstanceRead; cb != nil {
		ctx = cb(ctx, desired.Addr)
	}
	diags = diags.Append(contextstop.CheckStop(ctx))

	resp, readDiags := resourceType.Read(ctx, &resources.DataResourceReadRequest{
		ResourceAddress: desired.Addr,
		ConfigValue:     desired.ConfigVal,
	}, desired.Addr.CurrentObject())

	diags = diags.Append(readDiags)

	if cb := tracer.EndDataResourceInstanceRead; cb != nil {
		defer func() { // closure to delay evaluating diags until we return
			resultVal := cty.DynamicVal
			if ret.State != nil {
				resultVal = ret.State.Value
			}
			diags = diags.Append(contextstop.CheckStop(ctx))
			cb(ctx, desired.Addr, resultVal, diags)
		}()
	}

	if resp.Result == cty.NilVal {
		// TODO handle provider giving us a hard time;
		// From the OG runtime:
		// This can happen with incompletely-configured mocks. We'll allow it
		// and treat it as an alias for a properly-typed null value.
		resp.Result = cty.NullVal(schema.Block.ImpliedType())
	}

	// TODO: consider doing an objchange.AssertObjectCompatible to verify that the result is
	// consistent with what was planned.

	var state *states.ResourceInstanceObjectFull
	if !resp.Result.IsNull() {
		status := states.ObjectTainted
		if !diags.HasErrors() {
			status = states.ObjectReady
		}

		// TODO unsure if we should unmark it here, if we're saving it into state...
		unmarkedVal, _ := resp.Result.UnmarkDeep()

		state = &states.ResourceInstanceObjectFull{
			Status:               status,
			Value:                unmarkedVal,
			ProviderInstanceAddr: providerAddr,
			ResourceType:         metadata.ResourceType,

			SchemaVersion: uint64(schema.IdentitySchemaVersion),
			Dependencies:  slices.Collect(desired.RequiredResourceInstances.All()),
		}

		stateSrc, err := states.EncodeResourceInstanceObjectFull(state, schema.ImpliedType(), schema.ImpliedIdentityType())
		if err != nil {
			// TODO maybe a more elegant error handling
			// like, with tfdiags.FormatError(err)
			diags = diags.Append(err)
			return ret, diags
		}
		err = ops.workingState.SetResourceInstanceObjectFull(desired.Addr.CurrentObject(), stateSrc)
		if err != nil {
			// TODO maybe a more elegant error handling
			// like, with tfdiags.FormatError(err)
			diags = diags.Append(err)
			return ret, diags
		}
	}

	ret.State = state // nil if the object was deleted

	return ret, diags
}

// DataDestroy implements [exec.Operations].
func (ops *execOperations) DataDestroy(ctx context.Context, metadata *exec.ResourceInstanceObjectMeta) tfdiags.Diagnostics {
	// TODO double-check that calling KnownValue for the ProviderInstance address is kosher here
	err := ops.workingState.RemoveResourceInstanceObjectFull(metadata.Addr, metadata.ProviderInstance.KnownValue())
	if err != nil {
		return tfdiags.New(err)
	}
	return nil
}
