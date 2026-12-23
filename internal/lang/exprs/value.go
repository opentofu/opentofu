// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package exprs

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/opentofu/opentofu/internal/tfdiags"
	"github.com/zclconf/go-cty/cty"
)

type Value struct {
	// TODO consider implications of EvalError
	Value cty.Value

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

	Diagnostics tfdiags.Diagnostics
}

func ValuePack(val cty.Value, diags tfdiags.Diagnostics, rng *tfdiags.SourceRange) Value {
	return Value{
		Value:       val,
		Diagnostics: diags,
		SourceRange: rng,
	}
}

func (v Value) Set(val cty.Value) Value {
	v.Value = val
	return v
}

func (v Value) SetIfError(val cty.Value) Value {
	if v.HasErrors() {
		// TODO consider WithSameMarks?
		return v.Set(val)
	}
	return v
}

func (v Value) DeriveValue(fn func(cty.Value) cty.Value) Value {
	v.Value = fn(v.Value)
	return v
}

func (v Value) Derive(fn func(cty.Value) (cty.Value, tfdiags.Diagnostics)) Value {
	orig, diags := v.Unpack()
	val, moreDiags := fn(orig)
	v.Value = val
	v.Diagnostics = tfdiags.New(diags, moreDiags)
	return v
}

func (v Value) Contextualize(diag *hcl.Diagnostic) *hcl.Diagnostic {
	if diag.Subject == nil {
		var rng *hcl.Range
		if v.SourceRange != nil {
			rng = v.SourceRange.ToHCL().Ptr()
		}
		diag.Subject = rng
	}

	if diag.Expression == nil {
		diag.Expression = v.Expression
	}
	if diag.EvalContext == nil {
		diag.EvalContext = v.EvalContext
	}

	return diag
}

func (v Value) NewDiagnostic(severity hcl.DiagnosticSeverity, summary, detail string) *hcl.Diagnostic {
	var rng *hcl.Range
	if v.SourceRange != nil {
		rng = v.SourceRange.ToHCL().Ptr()
	}
	return &hcl.Diagnostic{
		Severity:    severity,
		Summary:     summary,
		Detail:      detail,
		Subject:     rng,
		Expression:  v.Expression,
		EvalContext: v.EvalContext,
	}
}

func (v Value) Unpack() (cty.Value, tfdiags.Diagnostics) {
	return EvalResult(v.Value, v.Diagnostics)
}

// Wrapper Helpers

func (v Value) Append(diags ...any) Value {
	v.Diagnostics = tfdiags.New(v.Diagnostics).Append(diags...)
	return v
}

func (v Value) HasErrors() bool {
	return v.Diagnostics.HasErrors()
}

func (v Value) IsKnown() bool {
	return v.Value.IsKnown()
}

func (v Value) Unmark() (Value, cty.ValueMarks) {
	cv, cm := v.Value.Unmark()
	v.Value = cv
	return v, cm
}

func (v Value) WithMarks(marks cty.ValueMarks) Value {
	v.Value = v.Value.WithMarks(marks)
	return v
}

func (v Value) Mark(mark any) Value {
	v.Value = v.Value.Mark(mark)
	return v
}

func (v Value) Type() cty.Type {
	return v.Value.Type()
}
