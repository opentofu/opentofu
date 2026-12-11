// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package configgraph

import (
	"context"
	"fmt"
	"iter"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/checks"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/lang/grapheval"
	"github.com/opentofu/opentofu/internal/plans/objchange"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

type InputVariable struct {
	// Addr is the absolute address of this input variable.
	Addr addrs.AbsInputVariableInstance

	// RawValue produces the "raw" value, as chosen by the caller of the
	// module, which has not yet been type-converted or validated.
	RawValue *OnceValuer

	// TargetType and targetDefaults together represent the type conversion
	// and default object attribute value insertions that must be applied
	// to rawValue to produce the final result.
	TargetType     cty.Type
	TargetDefaults *typeexpr.Defaults

	// FinalizeValue is an optional callback which, if provided, is called
	// during [InputVariable.Value] returns to allow
	// language-edition-specific code to apply any final checks or
	// transformations to the value. The provided value has already been
	// subjected to type conversion, but has not yet had the validation
	// rules applied to it. The result of this function is passed to the
	// validation checks.
	//
	// For example, this is used by package tofu2024 to deal with the various
	// arguments in a variable declaration that affect the interpretation of
	// the value, such as marking it as sensitive.
	//
	// The given context has the values needed to support potentially evaluating
	// other expressions inside the callback.
	FinalizeValue func(context.Context, exprs.ValueWithEvalSource) (exprs.ValueWithEvalSource, tfdiags.Diagnostics)

	// Validation rules are user-defined checks that must succeed for the
	// final value to be considered valid for use in downstream expressions.
	//
	// CompileValidationRules takes the value of the variable after
	// type conversion and built-in validation rules have been applied to
	// it, and returns a sequence of compiled [CheckRule] objects that
	// test whether the author's configured conditions have been met
	// for the given value.
	CompileValidationRules func(ctx context.Context, value exprs.ValueWithEvalSource) iter.Seq[*CheckRule]

	// valueOnce helps us to memoize the result from [InputVariable.Value]
	// so that we'll definitely return a consistent value to every call without
	// re-running whatever logic is behind the [InputVariable.FinalizeValue]
	// implementation, which might involve side-effects that could produce
	// different results
	valueOnce grapheval.Once[exprs.ValueWithEvalSource]
}

var _ exprs.Valuer = (*InputVariable)(nil)

// StaticCheckTraversal implements exprs.Valuer.
func (i *InputVariable) StaticCheckTraversal(traversal hcl.Traversal) tfdiags.Diagnostics {
	// We're checking against the type constraint that the final value is
	// guaranteed to conform to, rather than whatever type the raw value
	// has, because conversion to a target type with optional attributes
	// can potentially introduce new attributes. However, we need to
	// discard the optional attribute information first because
	// exprs.StaticCheckTraversalThroughType wants a type constraint, not
	// a "target type" for type conversion.
	typeConstraint := i.TargetType.WithoutOptionalAttributesDeep()
	return exprs.StaticCheckTraversalThroughType(traversal, typeConstraint)
}

// Value implements exprs.Valuer.
func (i *InputVariable) Value(ctx context.Context) (exprs.ValueWithEvalSource, tfdiags.Diagnostics) {
	ctx = withDebugAddr(ctx, i.Addr, "Value")
	return i.valueOnce.Do(ctx, func(ctx context.Context) (exprs.ValueWithEvalSource, tfdiags.Diagnostics) {
		return i.value(ctx)
	}, i.ValueSourceRange(), "Value of %s", i.Addr)
}

func (i *InputVariable) value(ctx context.Context) (exprs.ValueWithEvalSource, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	rawV, moreDiags := i.RawValue.Value(ctx)
	diags = diags.Append(moreDiags)
	if i.TargetDefaults != nil {
		rawV, _ = exprs.DeriveValueWithEvalSource(rawV, func(v cty.Value) (cty.Value, error) {
			return i.TargetDefaults.Apply(v), nil
		})
	}
	finalV, err := exprs.DeriveValueWithEvalSource(rawV, func(v cty.Value) (cty.Value, error) {
		return convert.Convert(v, i.TargetType)
	})
	if err != nil {
		diags = diags.Append(&hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Invalid value for input variable",
			Detail:   fmt.Sprintf("Unsuitable value for variable %q: %s.", i.Addr.Variable.Name, tfdiags.FormatError(err)),
			Subject:  MaybeHCLSourceRange(i.ValueSourceRange()),
		})
		finalV = exprs.ValueWithoutEvalSource(exprs.AsEvalError(cty.UnknownVal(i.TargetType.WithoutOptionalAttributesDeep())))
	}

	// Apply any language-edition-specific transforms or checks to the value
	// before we handle the author-provided validation rules, so that they
	// are always validating the final form of the value.
	if i.FinalizeValue != nil {
		finalV, moreDiags = i.FinalizeValue(ctx, finalV)
		diags = diags.Append(moreDiags)
		if moreDiags.HasErrors() {
			// If finalization failed then the result is likely to be something
			// surprising to any author-provided validation rules, and so we'll
			// proceed with an unknown value of the expected type meaning we
			// can still catch static-type-related problems in the validation
			// rules but won't trigger confusing additional responses to
			// whatever was wrong with finalV.
			finalV.Value = cty.UnknownVal(i.TargetType.WithoutOptionalAttributesDeep())
			finalV = exprs.DeriveEvalErrorValueWithEvalSource(finalV)
		}
	}

	// Pending changes do not propagate through input vars
	// See TestContext2Plan_dataReferencesResourceIndirectly
	finalV, _ = exprs.DeriveValueWithEvalSource(finalV, func(v cty.Value) (cty.Value, error) {
		return objchange.RemovePendingChangesMark(v), nil
	})

	// Once we have our converted and prepared value we can finally compile
	// the validation rules against it and then check them.
	var validationMarks cty.ValueMarks
	if i.CompileValidationRules != nil {
		validationMarks, moreDiags = CheckAllRules(ctx,
			i.CompileValidationRules(ctx, finalV),
			func(ruleDeclRange tfdiags.SourceRange, status checks.Status, errMsg string) tfdiags.Diagnostics {
				checks.ReportCheckInContext(ctx, i.Addr, addrs.InputValidation, status, errMsg)
				var diags tfdiags.Diagnostics
				if status == checks.StatusFail {
					var srcRange *hcl.Range
					valueRange := i.ValueSourceRange()
					if valueRange != nil {
						srcRange = valueRange.ToHCL().Ptr()
					}
					diags = diags.Append(&hcl.Diagnostic{
						Severity: checks.SeverityFromContext(ctx, i.Addr).ToHCL(),
						Summary:  "Invalid value for variable",
						Detail:   fmt.Sprintf("%s\n\nThis problem was reported by the validation rule at %s.", errMsg, ruleDeclRange.StartString()),
						Subject:  srcRange,
					})
				}
				return diags
			},
		)
		diags = diags.Append(moreDiags)
	}

	if diags.HasErrors() {
		// If we found any problems then we'll use an unknown result of the
		// expected type so that downstream expressions will only report
		// new problems and not consequences of the problems we already
		// reported.
		finalV = exprs.AsEvalError(cty.UnknownVal(i.TargetType.WithoutOptionalAttributesDeep())).WithMarks(validationMarks)
	}
	return finalV.WithMarks(validationMarks), diags
}

// ValueSourceRange implements exprs.Valuer.
func (i *InputVariable) ValueSourceRange() *tfdiags.SourceRange {
	return i.RawValue.ValueSourceRange()
}

func (i *InputVariable) CheckAll(ctx context.Context) tfdiags.Diagnostics {
	var cg CheckGroup
	// We do a check on the InputVariable as a whole here, rather than
	// treating its CheckRules as children, because a CheckRule isn't
	// a standalone object that can self-check but rather just a detail
	// of our own evaluation that might contribute additional errors.
	cg.CheckValuer(ctx, i)
	return cg.Complete(ctx)
}
