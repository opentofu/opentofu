// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package exprs

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/tfdiags"
)

// WithEvalSource annotates either a [cty.Value] or some instantiation of
// [FromValue] with optional [hcl.EvalContext], [hcl.Expression], [hcl.Body],
// and/or [tfdiags.SourceRange] describing what it was evaluated from. Any or
// all of the extra fields can potentially be nil.
//
// Because [FromValue] is generic itself while [cty.Value] is not, we have
// a slightly-quirky convention for using this:
//
//   - When T is a [FromValue] instantiation, Inner is the type it wraps.
//   - When T is [cty.Value], Inner should always be struct {} to represent the absense of an inner type. [ValueWithEvalSource] is a more readable alias for that.
//
// As with the [FromValue] type itself, it's useless to set T to
// FromValue[cty.Value] even though the Go type system technically allows it.
// Use cty.Value directly instead.
type WithEvalSource[Inner any, T interface{ cty.Value | FromValue[Inner] }] struct {
	Value T

	// Expression represents the expression that the value was derived from,
	// if any. This is intended only for use in diagnostics.
	Expression hcl.Expression

	// Body represents the body that the value was derived from, using
	// the "hcldec" facility. This is intended only for annotating contextual
	// diagnostics.
	Body hcl.Body

	// EvalContext is the evaluation context that was used when evaluating
	// either Expression or Body to produce the value.
	EvalContext *hcl.EvalContext

	// SourceRange describes a source range that the value was somehow
	// derived from, or nil if no source range is known or applicable.
	SourceRange *tfdiags.SourceRange
}

// ValueWithEvalSource is a more readable alias for the type we use when
// annotating a [cty.Value] with source location information using
// [WithEvalSource].
//
// The "Inner" generic parameter is always struct{} in that case because
// cty.Value is not generic, so there is no statically-known inner type to
// represent in that case.
type ValueWithEvalSource = WithEvalSource[struct{}, cty.Value]

// ValueWithoutEvalSource wraps a [cty.Value] in a [WithEvalSource] container
// with all of the additional fields set to nil, indicating that it was not
// derived from any relevant HCL objects at all.
//
// This is for situations where the compile-time signature of a method
// is designed to allow returning evaluation source information but a particular
// implementation of that method has none to report.
func ValueWithoutEvalSource(val cty.Value) ValueWithEvalSource {
	return ValueWithEvalSource{
		Value: val,
	}
}

// ValueWithSourceRange wraps a [cty.Value] in a [WithEvalSource] that only has
// its SourceRange field set.
//
// Prefer to use [ValueFromHCLExpression] or [ValueFromHCLBody] in situations
// where those are applicable.
func ValueWithSourceRange(val cty.Value, rng tfdiags.SourceRange) ValueWithEvalSource {
	return ValueWithEvalSource{
		Value:       val,
		SourceRange: &rng,
	}
}

// ValueFromHCLExpression wraps a [cty.Value] in a [WithEvalSource] container
// to annotate it with the HCL expression and evaluation context it was derived
// from.
//
// This also automatically populates the SourceRange field with the source range
// of the expression.
func ValueFromHCLExpression(val cty.Value, expr hcl.Expression, hclCtx *hcl.EvalContext) ValueWithEvalSource {
	var rng *tfdiags.SourceRange
	if expr != nil {
		rng = new(tfdiags.SourceRangeFromHCL(expr.Range()))
	}
	return ValueWithEvalSource{
		Value:       val,
		EvalContext: hclCtx,
		Expression:  expr,
		SourceRange: rng,
	}
}

// ValueFromHCLExpression wraps a [cty.Value] in a [WithEvalSource] container
// to annotate it with the HCL body and evaluation context it was derived
// from.
//
// This also automatically populates the SourceRange field with the "missing
// item range" of the body, but callers may choose to overwrite that with
// something more relevant if possible.
func ValueFromHCLBody(val cty.Value, body hcl.Body, hclCtx *hcl.EvalContext) ValueWithEvalSource {
	var rng *tfdiags.SourceRange
	if body != nil {
		rng = new(tfdiags.SourceRangeFromHCL(body.MissingItemRange()))
	}
	return ValueWithEvalSource{
		Value:       val,
		EvalContext: hclCtx,
		Body:        body,
		SourceRange: rng,
	}
}

// ValueWithoutEvalSource wraps the [cty.Value] in a [WithEvalSource] container
// with all of the additional fields set to nil, indicating that it was not
// derived from any relevant HCL objects at all.
//
// This is for situations where the compile-time signature of a method
// is designed to allow returning evaluation source information but a particular
// implementation of that method has none to report.
func (fv FromValue[T]) WithoutEvalSource() WithEvalSource[T, FromValue[T]] {
	return WithEvalSource[T, FromValue[T]]{
		Value: fv,
	}
}

// ValueWithoutEvalSource wraps the [cty.Value] in a [WithEvalSource] container
// that only has its SourceRange field set.
//
// Prefer to use [FromValue.FromHCLExpression] or [FromValue.FromHCLBody] in
// situations where those are applicable.
func (fv FromValue[T]) WithSourceRange(rng tfdiags.SourceRange) WithEvalSource[T, FromValue[T]] {
	return WithEvalSource[T, FromValue[T]]{
		Value:       fv,
		SourceRange: &rng,
	}
}

// ValueFromHCLExpression wraps the [FromValue] in a [WithEvalSource] container
// to annotate it with the HCL expression and evaluation context it was derived
// from.
//
// This also automatically populates the SourceRange field with the source range
// of the expression.
func (fv FromValue[T]) FromHCLExpression(expr hcl.Expression, hclCtx *hcl.EvalContext) WithEvalSource[T, FromValue[T]] {
	var rng *tfdiags.SourceRange
	if expr != nil {
		rng = new(tfdiags.SourceRangeFromHCL(expr.Range()))
	}
	return WithEvalSource[T, FromValue[T]]{
		Value:       fv,
		EvalContext: hclCtx,
		Expression:  expr,
		SourceRange: rng,
	}
}

// FromHCLBody wraps the [FromValue] in a [WithEvalSource] container
// to annotate it with the HCL body and evaluation context it was derived
// from.
//
// This also automatically populates the SourceRange field with the "missing
// item range" of the body, but callers may choose to overwrite that with
// something more relevant if possible.
func (fv FromValue[T]) FromHCLBody(body hcl.Body, hclCtx *hcl.EvalContext) WithEvalSource[T, FromValue[T]] {
	var rng *tfdiags.SourceRange
	if body != nil {
		rng = new(tfdiags.SourceRangeFromHCL(body.MissingItemRange()))
	}
	return WithEvalSource[T, FromValue[T]]{
		Value:       fv,
		EvalContext: hclCtx,
		Body:        body,
		SourceRange: rng,
	}
}

// NewHCLDiagnostic constructs a new [hcl.Diagnostic] using the given severity,
// summary and detail, and potentially also (if available) evaluation context
// and source location information from the [WithEvalSource] fields.
//
// This uses HCL diagnostics in particular because its purpose is to populate
// diagnostic fields that are HCL-specific, but we expect that most callers
// will convert them to [tfdiags.Diagnostic] relatively soon after the call,
// perhaps after modifying some of the other fields that this helper function
// doesn't populate.
//
// If you already have some contextual diagnostics created with
// [tfdiags.AttributeValue] and simply want to "elaborate" them with source
// information from inside the body they were derived from, use
// [WithEvalSource.ElaborateDiagnostics] instead.
func (wes WithEvalSource[Inner, T]) NewDiagnostic(
	severity hcl.DiagnosticSeverity,
	summary, detail string,
) *hcl.Diagnostic {
	var rng *hcl.Range
	if wes.SourceRange != nil {
		rng = wes.SourceRange.ToHCL().Ptr()
	}
	return &hcl.Diagnostic{
		Severity: severity,
		Summary:  summary,
		Detail:   detail,
		Subject:  rng,

		Expression:  wes.Expression,
		EvalContext: wes.EvalContext,
	}
}

// ElaborateDiagnostics takes a [tfdiags.Diagnostics] where some members may be
// contextual diagnostics created with [tfdiags.AttributeValue] and "elaborates"
// them (populating their source locations) on the assumption that the context
// for the diagnostics is the value included in the [WithEvalSource] receiver,
// wrapping [tfdiags.Diagnostics.InConfigBody].
//
// If either the diagnostics has no attribute value diagnostics or the
// [WithEvalSource] receiver has no Body then this does nothing at all, just
// returning the given diagnostics.
//
// The withAddr argument is passed verbatim to the InConfigBody method,
// optionally specifying an address of the object that the value represents.
// If specified, it'll be included as part of any elaborated diagnostics.
//
// The main intended use for this is when a provider returns diagnostics about
// a value submitted by OpenTofu as the representation of a resource or
// provider configuration. In that case the provider doesn't have any source
// location information and so returns contextual diagnostics, which OpenTofu
// must then retroactively map onto source locations taken from the [hcl.Body].
func (wes WithEvalSource[Inner, T]) ElaborateDiagnostics(diags tfdiags.Diagnostics, withAddr string) tfdiags.Diagnostics {
	if wes.Body == nil {
		return diags // no elaboration possible, then
	}
	return diags.InConfigBody(wes.Body, withAddr)
}

// DeriveFromValueWithEvalSource is a variant of [DeriveFromValue] that starts
// with a value wrapped in a [WithEvalSource] container and preserves all of
// the additional annotations into its result, verbatim.
//
// Use this instead of implementing this mapping manually in callers because
// it'll get updated if we add new annotation fields to [WithEvalSource] in
// future.
func DeriveFromValueWithEvalSource[T any](v ValueWithEvalSource, f func(cty.Value) (T, error)) (WithEvalSource[T, FromValue[T]], error) {
	transformed, err := DeriveFromValue(v.Value, f)
	if err != nil {
		var zero WithEvalSource[T, FromValue[T]]
		return zero, err
	}
	return WithEvalSource[T, FromValue[T]]{
		Value:       transformed,
		Expression:  v.Expression,
		Body:        v.Body,
		EvalContext: v.EvalContext,
		SourceRange: v.SourceRange,
	}, nil
}

// DerivedValueWithEvalSource uses the given function to derive a new value
// from the given value while preserving all of the additional annotations
// from the given [ValueWithEvalSource] object.
func DeriveValueWithEvalSource(v ValueWithEvalSource, f func(cty.Value) (cty.Value, error)) (ValueWithEvalSource, error) {
	transformed, err := f(v.Value)
	if err != nil {
		transformed = AsEvalError(cty.DynamicVal)
	}
	return ValueWithEvalSource{
		Value:       transformed,
		Expression:  v.Expression,
		Body:        v.Body,
		EvalContext: v.EvalContext,
		SourceRange: v.SourceRange,
	}, err
}

// DeriveEvalErrorValueWithEvalSource is a specialized variant of
// [DeriveValueWithEvalSource] which always returns an unknown value of the
// same type as the given value that is marked as being an evaluation error,
// along with all of the source annotations from the given value so that the
// error is still attributed to whatever generated the problematic value.
func DeriveEvalErrorValueWithEvalSource(baseV ValueWithEvalSource) ValueWithEvalSource {
	ret, _ := DeriveValueWithEvalSource(baseV, func(v cty.Value) (cty.Value, error) {
		if v == cty.NilVal {
			// Just to be a little more resilient since error return paths are
			// often a little inconsistent in what values they actually track.
			v = cty.DynamicVal
		}
		return AsEvalError(cty.UnknownVal(v.Type()).WithSameMarks(baseV.Value)), nil
	})
	return ret
}

// DeriveWithEvalSource is a variant of [FromValue.Derive] tat starts with the
// value wrapped in a [WithEvalSource] container and preserves all of the
// additional annotations into its result, verbatim.
//
// Use this instead of implementing this mapping manually in callers because
// it'll get updated if we add new annotation fields to [WithEvalSource] in
// future.
func DeriveWithEvalSource[T, U any](v WithEvalSource[T, FromValue[T]], f func(T) (U, error)) (WithEvalSource[U, FromValue[U]], error) {
	transformed, err := v.Value.Derive(f)
	if err != nil {
		var zero WithEvalSource[U, FromValue[U]]
		return zero, err
	}
	return WithEvalSource[U, FromValue[U]]{
		Value:       transformed,
		Expression:  v.Expression,
		Body:        v.Body,
		EvalContext: v.EvalContext,
		SourceRange: v.SourceRange,
	}, nil
}
