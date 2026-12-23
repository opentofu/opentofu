package exprs

import (
	"context"

	"github.com/apparentlymart/go-workgraph/workgraph"
	"github.com/opentofu/opentofu/internal/lang/grapheval"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

type OnceValue struct {
	internal grapheval.Once[Value]
}

func (o *OnceValue) Do(ctx context.Context, f func(ctx context.Context) Value, rng *tfdiags.SourceRange, label string, labelArgs ...any) Value {
	vfn := func(ctx context.Context) (Value, tfdiags.Diagnostics) {
		return f(ctx), nil
	}
	val, diags := o.internal.Do(ctx, vfn, rng, label, labelArgs...)
	return val.Append(diags)
}

func (o *OnceValue) RequestID() workgraph.RequestID {
	return o.internal.RequestID()
}
