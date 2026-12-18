// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package resources

import (
	"context"
	"fmt"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/tfdiags"
	"github.com/zclconf/go-cty/cty"
)

// ValueWithPrivate is a [cty.Value] associated with an arbitrary "private"
// byte array that is somehow related to it.
//
// Refer to the documentation of any field or argument using this type to
// learn how the value and the byte array are related. Typically this is used
// to allow a provider to transfer some additional out-of-band information
// alongside a value that it will use when the same value is resubmitted to
// the same provider later.
type ValueWithPrivate struct {
	Value   cty.Value
	Private []byte
}

func (rt *ManagedResourceType) NullValue(ctx context.Context) (cty.Value, tfdiags.Diagnostics) {
	schema, diags := rt.LoadSchema(ctx)
	if diags.HasErrors() {
		return cty.NilVal, diags
	}
	return cty.NullVal(schema.Block.ImpliedType()), diags
}

func (rt *ManagedResourceType) TestValueConformance(ctx context.Context, value cty.Value, dispAddr addrs.AbsResourceInstanceObject) tfdiags.Diagnostics {
	var diags tfdiags.Diagnostics

	schema, moreDiags := rt.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return diags
	}

	// After transforming the state, the new value must conform to the current schema. When
	// going over RPC this is actually already ensured by the
	// marshaling/unmarshaling of the new value, but we'll check it here
	// anyway for robustness, e.g. for in-process providers.
	if errs := value.Type().TestConformance(schema.Block.ImpliedType()); len(errs) > 0 {
		for _, err := range errs {
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Invalid resource state transformation",
				fmt.Sprintf("The %s provider changed the state for %s, but produced an invalid result: %s.", rt.providerAddr, dispAddr, tfdiags.FormatError(err)),
			))
		}
	}
	return diags
}
