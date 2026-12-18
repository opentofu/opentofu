// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package eval

import (
	"context"
	"log"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/lang/eval/internal/configgraph"
	"github.com/opentofu/opentofu/internal/lang/eval/internal/evalglue"
	"github.com/opentofu/opentofu/internal/lang/grapheval"
	"github.com/opentofu/opentofu/internal/tfdiags"
	"github.com/zclconf/go-cty/cty"
)

// A PlanningOracle provides information from the configuration that is needed
// by the planning engine to help orchestrate the planning process.
type PlanningOracle struct {
	root evalglue.CompiledModuleInstance
}

func (o *PlanningOracle) CheckTarget(ctx context.Context, target addrs.Targetable) {
	ctx = grapheval.ContextWithNewWorker(ctx)

	addTarget := func(ri *configgraph.ResourceInstance) {
		// Populate the value before the glue disables itself for the rest of processing
		log.Printf("[TRACE] %s targeting %s", target, ri.Addr)
		ri.Value(ctx)
	}

	switch target.AddrType() {
	case addrs.ConfigResourceAddrType:
		configResource := target.(addrs.ConfigResource)
		for _, modInst := range evalglue.ConfigModuleInstances(ctx, o.root, configResource.Module) {
			for resInst := range modInst.ResourceInstancesForResource(ctx, configResource.Resource) {
				addTarget(resInst)
			}
		}
	case addrs.AbsResourceAddrType:
		absResource := target.(addrs.AbsResource)
		modInst := evalglue.ModuleInstance(ctx, o.root, absResource.Module)
		if modInst != nil {
			for resInst := range modInst.ResourceInstancesForResource(ctx, absResource.Resource) {
				addTarget(resInst)
			}
		}
	case addrs.AbsResourceInstanceAddrType:
		absResourceInstance := target.(addrs.AbsResourceInstance)
		resInst := evalglue.ResourceInstance(ctx, o.root, absResourceInstance)
		if resInst != nil {
			addTarget(resInst)
		}
	case addrs.ModuleAddrType:
		module := target.(addrs.Module)
		for _, modInst := range evalglue.ConfigModuleInstances(ctx, o.root, module) {
			for resInst := range evalglue.ResourceInstancesDeep(ctx, modInst) {
				addTarget(resInst)
			}
		}
	case addrs.ModuleInstanceAddrType:
		moduleInstance := target.(addrs.ModuleInstance)
		modInst := evalglue.ModuleInstance(ctx, o.root, moduleInstance)
		if modInst != nil {
			for resInst := range evalglue.ResourceInstancesDeep(ctx, modInst) {
				addTarget(resInst)
			}
		}
	}
}
func (o *PlanningOracle) CheckAll(ctx context.Context) tfdiags.Diagnostics {
	// The plan phase is driven forward by us evaluating expressions during
	// the "checkAll" process, and so we can just run that here and then
	// it'll cause various calls out to the "glue" object whenever we're
	// ready to provide configuration for a resource instance and need to
	// obtain its result for downstream use.
	return o.root.CheckAll(ctx)
}

func (o *PlanningOracle) PlanningResult(ctx context.Context) *PlanningResult {
	checkDeps := addrs.MakeSet[addrs.AbsResourceInstance]()

	for _, mod := range evalglue.ModuleInstancesDeep(ctx, o.root) {
		for check := range mod.CheckAssertions(ctx) {
			for dep := range check.ResourceDependencies(ctx) {
				checkDeps.Add(dep)
			}
		}
	}

	return &PlanningResult{
		RootModuleOutputs:      CollectRootModuleOutputs(ctx, o.root),
		CheckBlockDependencies: checkDeps,
	}
}

// DetectImplicitMoveForAddress spiders the configuration, attempting to determine if there is an implicit
// move that could be found given the supplied state address.
func (o *PlanningOracle) DetectImplicitMoveForAddress(ctx context.Context, addr addrs.AbsResourceInstance) *addrs.AbsResourceInstance {
	return o.root.DetectImplicitMoveForAddress(ctx, addr)
}

// ResourceInstanceObjectMeta collects all of the metadata provided by modules
// on the path to the specified resource instance object, ordered by module
// instance depth with the shallowest module instance first.
//
// This is intended to be called by methods of the [PlanGlue] implementation
// provided by the planning engine during the planning process, when handling
// both desired and non-desired objects, whereas only desired objects have
// a full [DesiredResourceInstance]. Callers should typically combine the
// result of this method with information from the prior state to produce the
// full metadata for the requested object.
//
// Callers must be careful about how they ask this question if a particular
// resource instance is changing its address as part of the current plan, such
// as with "moved" blocks. The config-based metadata for a desired object is
// always associated with the new address that the object would be bound to
// after the apply phase completes, whereas the associated state-based metadata
// would belong instead to the old address.
//
// This method returns a zero-length slice if there is absolutely no
// configuration-based metadata for the given object, in which case the caller
// will need to rely on the state exclusively for deciding the metadata. Callers
// can assume that a "desired" resource instance object will always have at
// least one result representing the leaf module instance that the object
// directly belongs to.
//
// If errors in the configuration prevent producing the full metadata for the
// resource instance then the result may include unknown values as placeholders
// for the erroneous configuration values, marked with [exprs.EvalError] to
// allow callers to distinguish them from truly-unknown values whenever that's
// needed. In particular, callers should avoid reporting any new errors based
// on unknown values that are marked in that way, because that'll tend to cause
// the same problem to be reported more than once in different ways and that's
// confusing.
func (o *PlanningOracle) ResourceInstanceObjectMeta(ctx context.Context, addr addrs.AbsResourceInstanceObject) []ModuleConfiguredResourceInstanceObjectMeta {
	return collectResourceInstanceObjectMeta(ctx, addr, o.root)
}

// ProviderInstanceConfig returns a value representing the configuration to
// use when configuring the provider instance with the given address.
//
// The result might contain unknown values, but those should still typically
// be sent to the provider so that it can decide how to deal with them. Some
// providers just immediately fail in that case, but others are able to work
// in a partially-configured mode where some resource types are plannable while
// others need to be deferred to a later plan/apply round.
//
// If the requested provider instance does not exist in the configuration at
// all then this will return nil. That should not occur for any
// provider instance address reported by this package as part of the same
// planning phase, but could occur in subsequent work done by the planning
// phase to deal with resource instances that are in prior state but no longer
// in desired state, if their provider instances have also been removed from
// the desired state at the same time. In that case the planning phase must
// report that the "orphaned" resource instance cannot be planned for deletion
// unless its provider instance is re-added to the configuration.
func (o *PlanningOracle) ProviderInstanceConfig(ctx context.Context, addr addrs.AbsProviderInstanceCorrect) (cty.Value, tfdiags.Diagnostics) {
	ctx = grapheval.ContextWithNewWorker(ctx)

	providerInst := evalglue.ProviderInstance(ctx, o.root, addr)
	if providerInst == nil {
		// This suggests that the provider instance has an invalid
		// configuration. The main diagnostics for that get returned by
		// another channel but also return an error, so we just return
		// nil to prompt the caller to generate its own error saying that
		// whatever operation the provider was going to be used for cannot
		// be performed.
		//
		// FIXME: This currently doesn't handle the case where there's
		// an orphan or deposed resource instance object in the previous
		// run state referring to a provider instance whose configuration
		// was originally just implied to be empty by the existence of
		// some resource elsewhere in the configuration. Removing all
		// desired resource instances for such an implied provider when
		// there's still at least one object tracked in the state causes
		// us to return nil, here, whereas we ought to somehow attempt
		// to perform the implicit empty configuration behavior in that
		// case too.
		return cty.NilVal, nil
	}
	// We ignore diagnostics here because the CheckAll tree walk should collect
	// them when it visits the provider instance, and so they'll emerge through
	// a different path.
	configVal, _ := providerInst.ConfigValue(ctx)
	return configgraph.PrepareOutgoingValue(configVal), nil
}

// CollectImports returns all import statements in the configuration. Currently it only
// checks the root module as import statements are not allowed in modules. This will need
// to be re-written to use ModuleInstances deep if we ever decide to add support for it.
func (o *PlanningOracle) CollectImports(ctx context.Context) []*ImportStatement {
	var statements []*ImportStatement
	for _, statement := range o.root.ImportStatements(ctx) {
		statements = append(statements, &ImportStatement{
			Addr:      statement.Addr,
			DeclRange: &statement.DeclRange,
			ID:        statement.ID,
			Identity:  statement.Identity,
		})
	}
	return statements
}
