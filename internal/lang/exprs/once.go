// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package exprs

import (
	"context"

	"github.com/apparentlymart/go-workgraph/workgraph"
	"github.com/opentofu/opentofu/internal/lang/grapheval"
	"github.com/opentofu/opentofu/internal/tfdiags"
	"github.com/zclconf/go-cty/cty"
)

type valueWithSource struct {
	val cty.Value
	src ValueSource
}

type ValueOnce struct {
	once grapheval.Once[valueWithSource]
}

func (o *ValueOnce) Do(ctx context.Context, f func(ctx context.Context) (cty.Value, ValueSource, tfdiags.Diagnostics), rng *tfdiags.SourceRange, label string, labelArgs ...any) (cty.Value, ValueSource, tfdiags.Diagnostics) {
	vws, diags := o.once.Do(ctx, func(ctx context.Context) (valueWithSource, tfdiags.Diagnostics) {
		v, src, diags := f(ctx)
		return valueWithSource{v, src}, diags
	}, rng, label, labelArgs...)
	return vws.val, vws.src, diags
}

func (o *ValueOnce) RequestID() workgraph.RequestID {
	return o.once.RequestID()
}
