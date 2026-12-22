// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package planning

import (
	"context"
	"fmt"

	"github.com/opentofu/opentofu/internal/engine/internal/exec"
	"github.com/opentofu/opentofu/internal/lang/eval"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
	"github.com/zclconf/go-cty/cty"
)

func (p *planGlue) planDesiredEphemeralResourceInstance(ctx context.Context, inst *eval.DesiredResourceInstance) (ret *resourceInstanceObject, diags tfdiags.Diagnostics) {
	ret = &resourceInstanceObject{
		Addr:             inst.Addr.CurrentObject(),
		PlaceholderValue: cty.DynamicVal,
	}

	configMeta := p.oracle.ResourceInstanceObjectMeta(ctx, inst.Addr.CurrentObject())
	if configMeta == nil {
		// Should not happen: the evaluator is required to always produce
		// non-nil metadata for a desired object.
		panic(fmt.Sprintf("no metadata available for desired object %s", inst.Addr))
	}
	meta := exec.BuildResourceInstanceObjectMeta(inst.Addr.CurrentObject(), configMeta, (*states.ResourceInstanceObjectFull)(nil))

	if p.desiredResourceInstanceMustBeDeferred(inst, meta) {
		return ret, diags
	}

	providerInstUnmarked, providerInstMarks := meta.ProviderInstance.Unmark()
	// TODO: What should we do with these marks, if anything?
	_ = providerInstMarks
	providerInst, ok := providerInstUnmarked.ValueOk()
	if !ok {
		// If we don't even know which provider instance we're supposed to be
		// talking to then we can't proceed any further.
		return ret, diags
	}

	val, moreDiags := p.providers.OpenEphemeralResourceInstance(ctx, inst.Addr, inst.ConfigVal, providerInst, contextTracer(ctx).Tracer)
	diags = diags.Append(moreDiags)
	if val != cty.NilVal {
		ret.PlaceholderValue = val
	}
	return ret, diags
}
