// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package configgraph

import (
	"fmt"
	"iter"
	"maps"

	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/ctymarks"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/plans/objchange"
)

// As an implementation detail within this package we use cty marks as the
// primary mechanism for tracking dependencies between resource instances:
// the object values representing resource instances are marked with the
// addrs.AbsResourceInstance they each belong to, so that any expressions
// deriving from those will automatically track that they are relying on
// a resource instance result.
//
// We don't expose these marks outside of the "internal/lang/eval" family
// of packages. The rest of the system only needs to know the relationships
// between resource instances as a whole, because operations on entire
// resource instances are our atomic unit of change as far as OpenTofu core
// is concerned.

// ResourceInstanceMark is a cty mark value used only internally within the
// evaluation system to track when a particular expression is derived from the
// result object for a resource instance.
type ResourceInstanceMark struct {
	// instance is a pointer to the resource instance this mark relates to.
	instance *ResourceInstance

	ctymarks.ProvenanceMark
}

// NewResourceInstanceMark constructs a new [ResourceInstanceMark] referring
// to the given resource instance.
//
// This is here so that code in other packages can describe dependencies caused
// by language features that this package is not aware of.
func NewResourceInstanceMark(inst *ResourceInstance) ResourceInstanceMark {
	return ResourceInstanceMark{instance: inst}
}

func (m ResourceInstanceMark) GoString() string {
	// This is not actually a valid way to construct this value, but it's
	// close enough for humans to debug with, and that's the main point.
	return fmt.Sprintf("configgraph.ResourceInstanceMark(%q)", m.instance.Addr)
}

// ContributingResourceInstances returns an iterable sequence of all of the
// resource instances whose result values may have contributed to the
// given value.
//
// The results are not guaranteed to be unique: if different nested parts
// of the same value were derived from the same resource instance then it
// may or may not appear twice in the sequence. Deduplicating, if needed, is
// the caller's responsibility.
//
// If sending the result somewhere outside of the evaluation system, which
// therefore shouldn't be aware of the [ResourceInstance] type, consider
// passing the result to [ResourceInstanceAddrs] to provide a sequence of
// absolute resource instance addresses instead.
func ContributingResourceInstances(v cty.Value) iter.Seq[*ResourceInstance] {
	// We search deeply for marks here because we want to know which resource
	// instances contributed to _any part_ of the given value, since that
	// means changes to the resource instance could potentially change the
	// value.
	// (This current implementation _does_ mean that we'll deduplicate
	// multiple references to the same resource instance as long as the
	// pointers are unique, but the doc comment above reserves the right
	// to change our approach here in future, if needed.)
	return func(yield func(*ResourceInstance) bool) {
		for mark := range cty.ValueMarksOfTypeDeep[ResourceInstanceMark](v) {
			if !yield(mark.instance) {
				break
			}
		}
	}
}

// PrepareOutgoingValue returns a modified version of the given value that
// has been stripped of all of the marks we use internally to the evaluation
// system, and so is ready to be sent to other parts of OpenTofu that aren't
// aware of these details.
func PrepareOutgoingValue(v cty.Value) cty.Value {
	// Currently our two kinds of special internal marks are this package's
	// own [ResourceInstanceMark], and the [exprs.EvalError] mark used to
	// represent when something has been derived from an unknown value
	// used as the placeholder for an evaluation error.
	return WithoutResourceInstanceMarks(exprs.WithoutEvalErrorMarks(v))
}

// prepareResourceInstanceResult returns a modified version of the given value
// that has had its marks adjusted so that derived values will track that
// they depend on this resource instance's result.
//
// The result is also marked as depending on all of the other resource instances
// that the configuration value depends on, which is important because a
// provider is allowed to decide results of other attributes based on anything
// in the configuration and so we must conservatively assume that all parts
// of the result could be derived from any part of the config.
func prepareResourceInstanceResult(resultVal exprs.Value, thisRI *ResourceInstance, configVal exprs.Value) exprs.Value {
	v := resultVal.Mark(NewResourceInstanceMark(thisRI))
	// TODO the rest of this is not needed
	for ri := range ContributingResourceInstances(configVal.Value) {
		v = v.Mark(NewResourceInstanceMark(ri))
	}
	// TODO: We need to transfer certain other marks from the configVal too,
	// but others need to be transferred more surgically. For example,
	// any path that is "sensitive" in configVal should also be sensitive
	// in the result, but we mustn't hoist _that_ mark up to toplevel because
	// that would be too conservative and make our plan diffs useless.
	return v
}

// WithoutResourceInstanceMarks returns a copy of the given value with
// any [ResourceInstanceMark] marks removed from it, but with all other marks
// left intact.
//
// This MUST be used at any boundary between the eval system and the rest
// of the OpenTofu codebase, because [ResourceInstanceMark] is an implementation
// detail of our evaluation strategy that the rest of the system does not
// expect to encounter.
func WithoutResourceInstanceMarks(v cty.Value) cty.Value {
	v, _ = v.WrangleMarksDeep(func(mark any, path cty.Path) (ctymarks.WrangleAction, error) {
		if _, isOurMark := mark.(ResourceInstanceMark); isOurMark {
			return ctymarks.WrangleDrop, nil
		}
		return nil, nil // leave all other marks alone
	})
	return v
}

// WithoutResourceInstanceDependency returns a copy of the given value with
// any [ResourceInstanceMark] marks removed which match the given [addrs.AbsResourceInstance],
// but with all other marks left intact.
//
// This is primarilly used when dealing with "self" dependencies
func WithoutResourceInstanceDependency(v cty.Value, addr addrs.AbsResourceInstance) cty.Value {
	v, _ = v.WrangleMarksDeep(func(mark any, path cty.Path) (ctymarks.WrangleAction, error) {
		if mark, isOurMark := mark.(ResourceInstanceMark); isOurMark && mark.instance.Addr.Equal(addr) {
			return ctymarks.WrangleDrop, nil
		}
		return nil, nil // leave all other marks alone
	})
	return v
}

// ResourceInstanceAddrs maps a sequence of [ResourceInstance] pointers into
// a sequence of their [addrs.AbsResourceInstance] addresses.
func ResourceInstanceAddrs(insts iter.Seq[*ResourceInstance]) iter.Seq[addrs.AbsResourceInstance] {
	return func(yield func(addrs.AbsResourceInstance) bool) {
		for inst := range insts {
			if !yield(inst.Addr) {
				break
			}
		}
	}
}

// IsDependencyMark returns true if the given value is something that could
// be used to mark a [cty.Value] to represent a "dependency".
//
// "Dependency" here means that some sort of externally-visible change must
// be made before the associated value could be used during the apply phase.
//
// Currently only values of type [ResourceInstanceMark] and [PendingChange]
// are considered to be dependency-related, but that might change in future
// if we begin tracking other information about how values relate to changes
// that will happen during the apply phase.
func IsDependencyMark(mark any) bool {
	// Currently only [ResourceInstanceMark] and [PendingChange]
	// are considered to be "dependency-related".
	_, okRI := mark.(ResourceInstanceMark)
	_, okPC := mark.(objchange.PendingChange)
	// TODO Do we care about drift marks here?
	return okRI || okPC
}

// RemoveNonDependencyMarks modifies the given mark set in-place to remove
// any marks for which [IsDependencyMark] returns true.
func RemoveNonDependencyMarks(from cty.ValueMarks) {
	maps.DeleteFunc(from, func(mark any, _ struct{}) bool {
		return !IsDependencyMark(mark)
	})
}
