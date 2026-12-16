// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tofu2024

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"

	"github.com/hashicorp/hcl/v2"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/gocty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/instances"
	"github.com/opentofu/opentofu/internal/lang/eval/internal/configgraph"
	"github.com/opentofu/opentofu/internal/lang/evalchecks"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/lang/marks"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

const maxCount = int64(math.MaxInt32)

func compileInstanceSelector(ctx context.Context, addr fmt.Stringer, declScope exprs.Scope, forEachExpr hcl.Expression, countExpr hcl.Expression, enabledExpr hcl.Expression, deps dependsOn) configgraph.InstanceSelector {
	return compileInstanceSelectorInternal(ctx, addr, declScope, forEachExpr, countExpr, enabledExpr, deps, false)
}
func compileInstanceSelectorAllowTuple(ctx context.Context, addr fmt.Stringer, declScope exprs.Scope, forEachExpr hcl.Expression, countExpr hcl.Expression, enabledExpr hcl.Expression, deps dependsOn) configgraph.InstanceSelector {
	return compileInstanceSelectorInternal(ctx, addr, declScope, forEachExpr, countExpr, enabledExpr, deps, true)
}

func compileInstanceSelectorInternal(ctx context.Context, addr fmt.Stringer, declScope exprs.Scope, forEachExpr hcl.Expression, countExpr hcl.Expression, enabledExpr hcl.Expression, deps dependsOn, allowTuple bool) configgraph.InstanceSelector {
	// We don't current verify that only one of the given expressions is set
	// because we expect the configs package to check that.

	if forEachExpr != nil {
		return compileInstanceSelectorForEach(ctx, addr, exprs.NewClosure(
			exprs.EvalableHCLExpression(forEachExpr),
			declScope,
		), deps, allowTuple)
	}
	if countExpr != nil {
		return compileInstanceSelectorCount(ctx, addr, exprs.NewClosure(
			exprs.EvalableHCLExpression(countExpr),
			declScope,
		), deps)
	}
	if enabledExpr != nil {
		return compileInstanceSelectorEnabled(ctx, addr, exprs.NewClosure(
			exprs.EvalableHCLExpression(enabledExpr),
			declScope,
		), deps)
	}
	return compileInstanceSelectorSingleton(ctx, deps)
}

func compileInstanceSelectorSingleton(_ context.Context, deps dependsOn) configgraph.InstanceSelector {
	return &instanceSelector{
		keyType:     addrs.NoKeyType,
		sourceRange: nil,
		selectInstances: func(ctx context.Context) (exprs.FromValue[configgraph.InstancesSeq], tfdiags.Diagnostics) {
			depMarks, diags := deps.Marks(ctx)
			seq := func(yield func(addrs.InstanceKey, instances.RepetitionData) bool) {
				yield(addrs.NoKey, instances.RepetitionData{})
			}
			return exprs.Known(seq).WithMarks(depMarks), diags
		},
	}
}

func compileInstanceSelectorCount(_ context.Context, addr fmt.Stringer, countValuer exprs.Valuer, deps dependsOn) configgraph.InstanceSelector {
	countValuer = configgraph.ValuerOnce(countValuer, "Count of %s", addr)
	return &instanceSelector{
		keyType:     addrs.IntKeyType,
		sourceRange: countValuer.ValueSourceRange(),
		selectInstances: func(ctx context.Context) (exprs.FromValue[configgraph.InstancesSeq], tfdiags.Diagnostics) {
			var count int

			countValWithSource, diags := countValuer.Value(ctx)
			if diags.HasErrors() {
				return exprs.Unknown[configgraph.InstancesSeq](), diags
			}

			countVal, countMarks := countValWithSource.Value.Unmark()

			// We do not allow ephemeral values in the count value
			if _, ok := countMarks[marks.Ephemeral]; ok {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid count argument",
					Detail:   "Ephemeral values, or values derived from ephemeral values, cannot be used as count arguments. If used, the ephemeral value could be exposed as a resource instance key.",
					//Subject:    expr.Range().Ptr(),
					//Expression: expr,
					Extra: evalchecks.DiagnosticCausedByConfidentialValues(true),
				})
				return exprs.Unknown[configgraph.InstancesSeq](), diags
			}

			depMarks, moreDiags := deps.Marks(ctx)
			diags = diags.Append(moreDiags)
			if len(depMarks) != 0 {
				if countMarks == nil {
					countMarks = make(cty.ValueMarks)
				}
				maps.Copy(countMarks, depMarks)
			}

			countVal, err := convert.Convert(countVal, cty.Number)
			if err == nil && !countVal.IsKnown() {
				// We will still report what marks we found on the unknown value.
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(countMarks), diags
			}
			if err == nil && countVal.IsNull() {
				err = errors.New("must not be null")
			}
			if err == nil {
				// We'll do a few range checks explicitly here just because
				// cty's own error messages for numeric range are quite general
				// and overpromise what is actually allowed here.
				bf := countVal.AsBigFloat()
				if !bf.IsInt() {
					err = errors.New("must be a whole number")
				} else if bf.Cmp(big.NewFloat(0)) < 0 {
					err = errors.New("must not be a negative number")
				} else if v, acc := bf.Int64(); acc != big.Exact || v > maxCount {
					err = fmt.Errorf("must be between 0 and %d, inclusive", maxCount)
				}
			}
			if err == nil {
				// If all of the checks above failed then the following should
				// always succeed, but we check and handle the error anyway for
				// robustness.
				err = gocty.FromCtyValue(countVal, &count)
			}
			if err != nil {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid value for instance count",
					Detail:   fmt.Sprintf("Unsuitable value for the \"count\" meta-argument: %s.", tfdiags.FormatError(err)),
					Subject:  configgraph.MaybeHCLSourceRange(countValuer.ValueSourceRange()),
				})
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(countMarks), diags
			}
			// If we manage to get here then "count" is the desired number of
			// instances, and so we'll yield incrementing integers up to
			// that number, exclusive.
			seq := func(yield func(addrs.InstanceKey, instances.RepetitionData) bool) {
				for i := range count {
					more := yield(addrs.IntKey(i), instances.RepetitionData{
						CountIndex: cty.NumberIntVal(int64(i)),
					})
					if !more {
						break
					}
				}
			}
			return exprs.Known(seq).WithMarks(countMarks), nil
		},
	}
}

func compileInstanceSelectorEnabled(_ context.Context, addr fmt.Stringer, enabledValuer exprs.Valuer, deps dependsOn) configgraph.InstanceSelector {
	enabledValuer = configgraph.ValuerOnce(enabledValuer, "Enabled %s", addr)
	return &instanceSelector{
		keyType:     addrs.NoKeyType,
		sourceRange: nil,
		selectInstances: func(ctx context.Context) (exprs.FromValue[configgraph.InstancesSeq], tfdiags.Diagnostics) {
			var enabled bool
			enabledValWithSource, diags := enabledValuer.Value(ctx)
			if diags.HasErrors() {
				return exprs.Unknown[configgraph.InstancesSeq](), diags
			}
			enabledVal, enabledMarks := enabledValWithSource.Value.Unmark()

			depMarks, moreDiags := deps.Marks(ctx)
			diags = diags.Append(moreDiags)
			if len(depMarks) != 0 {
				if enabledMarks == nil {
					enabledMarks = make(cty.ValueMarks)
				}
				maps.Copy(enabledMarks, depMarks)
			}

			if enabledMarks.Has(marks.Sensitive) {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid enabled argument",
					Detail:   "Sensitive values, or values derived from sensitive values, cannot be used in \"enabled\" arguments. If used, the sensitive value would be exposed by whether an instance is present.",
					Subject:  configgraph.MaybeHCLSourceRange(enabledValuer.ValueSourceRange()),
					//Expression: expr,
					//EvalContext: hclCtx,
					Extra: evalchecks.DiagnosticCausedByUnknown(true),
				})
			}

			if enabledMarks.Has(marks.Ephemeral) {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid enabled argument",
					Detail:   `The given "enabled" argument value is unsuitable: the given value is ephemeral.`,
					Subject:  configgraph.MaybeHCLSourceRange(enabledValuer.ValueSourceRange()),
					//Expression:  expr,
					//EvalContext: hclCtx,
				})
			}

			if enabledVal.IsNull() {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid enabled argument",
					Detail:   `The given "enabled" argument value is unsuitable: the given value is null.`,
					Subject:  configgraph.MaybeHCLSourceRange(enabledValuer.ValueSourceRange()),
					//Expression:  expr,
					//EvalContext: hclCtx,
				})
			}

			if diags.HasErrors() {
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(enabledMarks), diags
			}

			enabledVal, err := convert.Convert(enabledVal, cty.Bool)
			if err == nil && !enabledVal.IsKnown() {
				// we will still report what marks we found on the unknown value
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(enabledMarks), diags
			}
			if err == nil {
				err = gocty.FromCtyValue(enabledVal, &enabled)
			}
			if err != nil {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid value for instance enabled",
					Detail:   fmt.Sprintf("Unsuitable value for the \"enabled\" meta-argument: %s.", tfdiags.FormatError(err)),
					Subject:  configgraph.MaybeHCLSourceRange(enabledValuer.ValueSourceRange()),
				})
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(enabledMarks), diags
			}
			// If we manage to get here then "enabled" is true only if there
			// should be an instance of this resource.
			seq := func(yield func(addrs.InstanceKey, instances.RepetitionData) bool) {
				if enabled {
					yield(addrs.NoKey, instances.RepetitionData{})
				}
			}
			return exprs.Known(seq).WithMarks(enabledMarks), nil
		},
	}
}

func compileInstanceSelectorForEach(_ context.Context, addr fmt.Stringer, forEachValuer exprs.Valuer, deps dependsOn, allowTuple bool) configgraph.InstanceSelector {
	forEachValuer = configgraph.ValuerOnce(forEachValuer, "For each of %s", addr)
	return &instanceSelector{
		keyType:     addrs.StringKeyType,
		sourceRange: forEachValuer.ValueSourceRange(),
		selectInstances: func(ctx context.Context) (exprs.FromValue[configgraph.InstancesSeq], tfdiags.Diagnostics) {
			const errSummary = "Invalid for_each argument"

			rawValWithSource, diags := forEachValuer.Value(ctx)
			if diags.HasErrors() {
				return exprs.Unknown[configgraph.InstancesSeq](), diags
			}
			rawVal, rawMarks := rawValWithSource.Value.Unmark()

			depMarks, moreDiags := deps.Marks(ctx)
			diags = diags.Append(moreDiags)
			if len(depMarks) != 0 {
				if rawMarks == nil {
					rawMarks = make(cty.ValueMarks)
				}
				maps.Copy(rawMarks, depMarks)
			}

			if rawMarks.Has(marks.Sensitive) {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  errSummary,
					Detail:   "Sensitive values, or values derived from sensitive values, cannot be used as for_each arguments. If used, the sensitive value could be exposed as a resource instance key.",
					//Subject:     expr.Range().Ptr(),
					//Expression:  expr,
					//EvalContext: hclCtx,
					Extra: evalchecks.DiagnosticCausedByConfidentialValues(true),
				})
			}
			if rawMarks.Has(marks.Ephemeral) {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  errSummary,
					Detail:   "Ephemeral values, or values derived from ephemeral values, cannot be used as for_each arguments. If used, the ephemeral value could be exposed as a resource instance key.",
					//Subject:     expr.Range().Ptr(),
					//Expression:  expr,
					//EvalContext: hclCtx,
					Extra: evalchecks.DiagnosticCausedByConfidentialValues(true),
				})
			}

			if rawVal.IsNull() {
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  errSummary,
					Detail:   `The given "for_each" argument value is unsuitable: the given "for_each" argument value is null.`,
					Subject:  forEachValuer.ValueSourceRange().ToHCL().Ptr(),
					// TODO: Need some way to get the expression and evalcontext
					// that were used in forEachValuer.Value above so that
					// we can describe what upstream values contributed
					// to this result. (This is true for all of the other
					// diagnostics based on rawVal below, too.)
				})
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
			}

			typ := rawVal.Type()

			// This is a weird hack for allowTuple (import)
			if allowTuple && typ.IsTupleType() {
				if !rawVal.IsKnown() {
					return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
				}
				obj := map[string]cty.Value{}
				for i, v := range rawVal.AsValueSlice() {
					obj[fmt.Sprintf("%v", i)] = v
				}
				rawVal = cty.ObjectVal(obj)
				typ = rawVal.Type()
			}

			if typ.IsSetType() {
				// We accept only sets of string or of unknown element type.
				// We must accept unknown element type so that it's valid to
				// write:
				//   for_each = toset([])
				// ...since the toset function can't infer an element type
				// automatically in that case, so it leaves it unspecified.
				if !typ.ElementType().Equals(cty.String) && !typ.ElementType().Equals(cty.DynamicPseudoType) {
					diags = diags.Append(&hcl.Diagnostic{
						Severity: hcl.DiagError,
						Summary:  errSummary,
						Detail:   fmt.Sprintf(`The given "for_each" argument value is unsuitable: "for_each" supports sets of strings, but you have provided a set containing type %s.`, typ.ElementType().FriendlyName()),
						Subject:  forEachValuer.ValueSourceRange().ToHCL().Ptr(),
					})
					return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
				}
				if !rawVal.IsWhollyKnown() {
					return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
				}
				// For sets it's also possible for an author to provide a null
				// element, so we need to screen for that and reject it here
				// to avoid problems below when we try to treat every element
				// as a non-null string.
				for k := range rawVal.Elements() {
					if k.IsNull() {
						diags = diags.Append(&hcl.Diagnostic{
							Severity: hcl.DiagError,
							Summary:  errSummary,
							Detail:   `The given "for_each" argument value is unsuitable: "for_each" sets must not contain null values.`,
							Subject:  forEachValuer.ValueSourceRange().ToHCL().Ptr(),
						})
						return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
					}
				}
			} else if typ.IsMapType() {
				if !rawVal.IsKnown() {
					return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
				}
			} else if typ.IsObjectType() {
				// An object type is always acceptable, because in that case
				// the attribute names are part of the type and so available
				// even if the value isn't known yet.
				//
				// If the value is unknown though, then we need to produce the
				// result differently by iterating the attributes from the
				// type instead of from the value.
				if !rawVal.IsKnown() {
					seq := func(yield func(addrs.InstanceKey, instances.RepetitionData) bool) {
						for name, ty := range typ.AttributeTypes() {
							more := yield(addrs.StringKey(name), instances.RepetitionData{
								EachKey:   cty.StringVal(name),
								EachValue: cty.UnknownVal(ty),
							})
							if !more {
								break
							}
						}
					}
					return exprs.Known(seq).WithMarks(rawMarks), nil

				}
			} else if typ.Equals(cty.DynamicPseudoType) {
				// If we don't even know the type then we have to just assume
				// it'll become something valid in a later phase.
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
			} else {
				allowedTypesMessage := "map, or set of strings"
				if allowTuple {
					allowedTypesMessage = "map, set of strings, or a tuple"
				}
				diags = diags.Append(&hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  errSummary,
					Detail:   fmt.Sprintf(`The given "for_each" argument value is unsuitable: the "for_each" argument must be a %s, and you have provided a value of type %s.`, allowedTypesMessage, typ.FriendlyName()),
					Subject:  forEachValuer.ValueSourceRange().ToHCL().Ptr(),
				})
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
			}

			for keyVal := range rawVal.Elements() {
				// If a whole map is marked, or a set contains marked values (which means the set is then marked)
				// give an error diagnostic as this value cannot be used in for_each
				if keyVal.HasMark(marks.Sensitive) {
					diags = diags.Append(&hcl.Diagnostic{
						Severity: hcl.DiagError,
						Summary:  "Invalid for_each argument",
						Detail:   "Sensitive values, or values derived from sensitive values, cannot be used as for_each arguments. If used, the sensitive value could be exposed as a resource instance key.",
						//Subject:     expr.Range().Ptr(),
						//Expression:  expr,
						//EvalContext: hclCtx,
						Extra: evalchecks.DiagnosticCausedByConfidentialValues(true),
					})
				}
				if keyVal.HasMark(marks.Ephemeral) {
					diags = diags.Append(&hcl.Diagnostic{
						Severity: hcl.DiagError,
						Summary:  errSummary,
						Detail:   "Ephemeral values, or values derived from ephemeral values, cannot be used as for_each arguments. If used, the ephemeral value could be exposed as a resource instance key.",
						//Subject:     expr.Range().Ptr(),
						//Expression:  expr,
						//EvalContext: hclCtx,
						Extra: evalchecks.DiagnosticCausedByConfidentialValues(true),
					})
				}
			}
			if diags.HasErrors() {
				return exprs.Unknown[configgraph.InstancesSeq]().WithMarks(rawMarks), diags
			}

			// For all of the types we accepted above, cty.Value.Elements
			// returns a sequence that we can directly use for each.key
			// and each.value, because this feature is designed to be a subset
			// of the behavior of HCL's 'for' expressions and they also
			// rely on cty.Value.Elements. In particular, the rules above
			// should ensure that the key is always a known, non-null string.
			seq := func(yield func(addrs.InstanceKey, instances.RepetitionData) bool) {
				for k, v := range rawVal.Elements() {
					keyStr := k.AsString()
					more := yield(addrs.StringKey(keyStr), instances.RepetitionData{
						EachKey:   k,
						EachValue: v,
					})
					if !more {
						break
					}
				}
			}
			return exprs.Known(seq).WithMarks(rawMarks), nil
		},
	}
}

type instanceSelector struct {
	keyType         addrs.InstanceKeyType
	sourceRange     *tfdiags.SourceRange
	selectInstances func(ctx context.Context) (exprs.FromValue[configgraph.InstancesSeq], tfdiags.Diagnostics)
}

// InstanceKeyType implements configgraph.InstanceSelector.
func (i *instanceSelector) InstanceKeyType() addrs.InstanceKeyType {
	return i.keyType
}

// Instances implements configgraph.InstanceSelector.
func (i *instanceSelector) Instances(ctx context.Context) (exprs.FromValue[configgraph.InstancesSeq], tfdiags.Diagnostics) {
	return i.selectInstances(ctx)
}

// InstancesSourceRange implements configgraph.InstanceSelector.
func (i *instanceSelector) InstancesSourceRange() *tfdiags.SourceRange {
	return i.sourceRange
}
