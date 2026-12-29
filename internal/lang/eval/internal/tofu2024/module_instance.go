// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tofu2024

import (
	"context"
	"fmt"
	"iter"
	"maps"

	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/configs"
	"github.com/opentofu/opentofu/internal/getproviders"
	"github.com/opentofu/opentofu/internal/lang/eval/internal/configgraph"
	"github.com/opentofu/opentofu/internal/lang/eval/internal/evalglue"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/lang/grapheval"
	"github.com/opentofu/opentofu/internal/plans"
	"github.com/opentofu/opentofu/internal/refactoring"
	"github.com/opentofu/opentofu/internal/resources"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// CompiledModuleInstance is our implementation of
// [evalglue.CompiledModuleInstance], providing the API that package eval
// uses to interact with tofu2024-edition modules.
type CompiledModuleInstance struct {
	// Any other kinds of "node" we add in future will likely need coverage
	// added in [CompiledModuleInstance.CheckAll]
	moduleInstanceNode  *configgraph.ModuleInstance
	inputVariableNodes  map[addrs.InputVariable]*configgraph.InputVariable
	localValueNodes     map[addrs.LocalValue]*configgraph.LocalValue
	outputValueNodes    map[addrs.OutputValue]*configgraph.OutputValue
	resourceNodes       map[addrs.Resource]*configgraph.Resource
	moduleCallNodes     map[addrs.ModuleCall]*configgraph.ModuleCall
	providerConfigNodes map[addrs.LocalProviderConfig]*configgraph.ProviderConfig
	providerLocalNames  map[addrs.Provider]string
	checkNodes          map[addrs.Check]*configgraph.CheckAssertions

	moveStatements []refactoring.MoveStatement
	importNodes    []*configgraph.Import

	missingProviders rootMissingProviders

	providerRequirements func(ctx context.Context) (getproviders.Requirements, *getproviders.ProvidersQualification, tfdiags.Diagnostics)
}

var _ evalglue.CompiledModuleInstance = (*CompiledModuleInstance)(nil)

// CheckAll implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) CheckAll(ctx context.Context) tfdiags.Diagnostics {
	var cg configgraph.CheckGroup
	cg.CheckChild(ctx, c.moduleInstanceNode)
	for _, n := range c.inputVariableNodes {
		cg.CheckChild(ctx, n)
	}
	for _, n := range c.localValueNodes {
		cg.CheckChild(ctx, n)
	}
	for _, n := range c.outputValueNodes {
		cg.CheckChild(ctx, n)
	}
	for _, n := range c.resourceNodes {
		cg.CheckChild(ctx, n)
	}
	for _, n := range c.moduleCallNodes {
		cg.CheckChild(ctx, n)
		// We also need to visit the module instances that each of the
		// calls caused so we can find errors within their own objects.
		cg.Await(ctx, func(ctx context.Context) {
			insts := n.Instances(ctx)
			for _, inst := range insts {
				// We assume that we're only dealing with ModuleCallInstance
				// objects that this package compiled and therefore the
				// "Glue" implementation should always be our one and
				// we can therefore use it to get the compiled child instance.
				glue := inst.Glue.(*moduleCallInstanceGlue)
				maybeCompiled, _ := glue.compiledModuleInstance(ctx)
				compiled, ok := maybeCompiled.ValueOk()
				if !ok {
					return
				}
				cg.CheckChild(ctx, compiled)
			}
		})
	}
	for _, n := range c.providerConfigNodes {
		cg.CheckChild(ctx, n)
	}
	for _, n := range c.importNodes {
		cg.CheckChild(ctx, n)
	}
	for _, n := range c.checkNodes {
		cg.CheckChild(ctx, n)
	}

	// TODO: Once we have support for module calls we'll need to check both
	// the calls _and_ the nested [evalglue.CompiledModuleInstance] objects
	// that encapsulate the child contents, which might potentially use a
	// different implementation of [evalglue.CompiledModuleInstance] if the
	// other module is targeting for a different language edition.
	return cg.Complete(ctx)
}

// ResultValuer implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ResultValuer(ctx context.Context) exprs.Valuer {
	// This causes our module instance to effectively be bridged directly into
	// the calling module instance, without the caller needing to be aware
	// of that implementation detail.
	return c.moduleInstanceNode
}

// ResourceInstanceObjectMeta implements [evalglue.CompiledModuleInstance].
func (c *CompiledModuleInstance) ResourceInstanceObjectMeta(ctx context.Context, relativeModuleInst []addrs.ModuleInstanceStep, addr addrs.AbsResourceInstanceObject) *evalglue.ConfiguredResourceInstanceObjectMeta {
	// Start with everything we know about the resource from the module context
	var ret *evalglue.ConfiguredResourceInstanceObjectMeta
	// We'll allocate a Meta object only once we know we have something to
	// report.
	ensureRet := func() {
		if ret == nil {
			ret = evalglue.NewDefaultConfiguredInstanceObjectMeta()
		}
	}
	// We'll populate the Provider fields below only once we have
	// a specific resource and resource instance in mind.

	if len(c.moveStatements) != 0 {
		if ret == nil {
			ensureRet()
		}
		ret.MoveStatements = c.moveStatements
	}
	// Add all applicable import identities from this module
	configAddr := addr.InstanceAddr.ConfigResource()
	for _, importNode := range c.importNodes {
		if !importNode.Addr.Equal(configAddr) {
			continue
		}
		instances, _ := importNode.Instances(ctx)
		for _, instance := range instances {
			statement, _ := instance.Statement(ctx)
			if statement != nil && statement.Addr.Equal(addr.InstanceAddr) {
				ensureRet()
				// Conflicts are handled by callers of c.ImportStatements()
				ret.ImportStatement = &evalglue.ImportStatement{
					Addr:      statement.Addr,
					DeclRange: &statement.DeclRange,
					ID:        statement.ID,
					Identity:  statement.Identity,
				}

				// Inject information that's only used in the GenConfig path
				ret.Provider = &evalglue.ResourceInstanceObjectProvider{
					Provider: instance.Provider,

					// In this language edition the author-specified resource type always
					// matches the provider's chosen resource type name, so we can just
					// derive these directly from the resource address.
					ResourceMode: addr.InstanceAddr.Resource.Resource.Mode,
					ResourceType: addr.InstanceAddr.Resource.Resource.Type,
				}

				providerInst, _ := instance.ProviderInstance(ctx)
				providerInstAddr, _ := providerInst.Derive(func(providerInst *configgraph.ProviderInstance) (addrs.AbsProviderInstanceCorrect, error) {
					return providerInst.Addr, nil
				})
				ret.Provider.Instance = &providerInstAddr
			}
		}
	}

	// TODO: If any "removed" block relating to this object is present:
	// - set ret.Want to ResourceInstanceObjectUnwanted
	// - set ret.ActionIfUnwanted based on the removed block's "destroy" argument
	// We'll then return early just below if the removed block is in an ancestor
	// of the module that the object belongs to, or the remaining code can
	// potentially overwrite Want and ActionIfUnwanted based on the resource
	// block if we're the module that owns the resource, so that the resource
	// block takes priority.
	// (It's the responsibility of some other part of the system to reject there
	// being both a "removed" and a "resource" block for the same object in the
	// same module.)
	//
	// A "removed" block can also potentially pre-set some other fields, like
	// PreDeleteProvisioners, so we should either deal with that at the same
	// time as resolving this TODO or leave behind a new TODO covering the
	// remaining things.

	if len(relativeModuleInst) != 0 {
		return ret
	}

	// After this point we're definitely going to return something, because
	// this object belongs to a resource in the current module.
	ensureRet()
	if addr.IsDeposed() {
		// Deposed objects are always unwanted.
		ret.Want = evalglue.ResourceInstanceObjectUnwanted
	}

	rsrc, ok := c.resourceNodes[addr.InstanceAddr.Resource.Resource]
	if !ok {
		// If there's no mention of this resource in this module at all then
		// we have nothing to say about it, and so any metadata will need to
		// come either from an ancestor module or from the previous run state.
		ret.OrphanActionReason = plans.ResourceInstanceDeleteBecauseNoResourceConfig
		return ret
	}

	// We'll start with a suitable placeholder to use if there's no mention
	// of this object in the configuration at all, and then improve it gradually
	// as we find relevant information in the configuration.
	ret.Provider = &evalglue.ResourceInstanceObjectProvider{
		Provider: rsrc.Provider,

		// In this language edition the author-specified resource type always
		// matches the provider's chosen resource type name, so we can just
		// derive these directly from the resource address.
		ResourceMode: addr.InstanceAddr.Resource.Resource.Mode,
		ResourceType: addr.InstanceAddr.Resource.Resource.Type,
	}

	ret.PrimaryDeclRange = &rsrc.DeclRange

	// In the remaining code we intentionally ignore all diagnostics from
	// accessing the configgraph.Resource and configgraph.ResourceInstance
	// methods because our caller is expected to collect them separately
	// using [CompiledModuleInstance.CheckAll].

	actionIfUnwanted, _ := rsrc.ActionIfUnwanted(ctx)
	ret.ActionIfUnwanted = actionIfUnwanted

	preventDestroy, _ := rsrc.PreventDestroy(ctx)
	ret.DeletionInvalid = &preventDestroy

	destroyProvisioners := rsrc.DestroyProvisioners(ctx, addr.InstanceAddr.Resource)
	ret.PreDeleteProvisioners = prepareResourceProvisioners(destroyProvisioners)

	insts := rsrc.Instances(ctx)
	inst, ok := insts[addr.InstanceAddr.Resource.Key]
	if !ok {
		// Only the resource-level settings are used when we're dealing with
		// a resource instance that is not currently declared in the configuration.
		ret.OrphanActionReason = configgraph.OrphanActionForInstanceKey(rsrc.InstanceSelector, addr.InstanceAddr.Resource.Key)

		return ret
	}

	// Once we get to here we can assume that this object is definitely
	// "desired" if it's a non-deposed object.
	if addr.IsCurrent() {
		ret.Want = evalglue.ResourceInstanceObjectDesired

		// If we get here then we're definitely in the module that owns this
		// object, there's definitely a resource block present, and it
		// definitely declares the current object as desired, in which
		// case we _always_ have an opinion about the "action if unwanted"
		// even if it's just implied to be "delete" by default: omitting the
		// argument and setting it to true are always considered equivalent.
		actionIfUnwanted, marks := ret.ActionIfUnwanted.Unmark()
		if action, ok := actionIfUnwanted.ValueOk(); ok && action == resources.IfUnwantedUndecided {
			ret.ActionIfUnwanted = exprs.WithSourceRange[resources.ActionIfUnwanted]{
				FromValue:   exprs.Known(resources.IfUnwantedDelete).WithMarks(marks),
				SourceRange: ret.ActionIfUnwanted.SourceRange,
			}
		}
	}

	// TODO: Should ReplaceOrder actually be modeled as a resource-level
	// setting rather than an instance-level setting? For now assuming not
	// because for non-desired objects we'll use the value from the prior state
	// instead anyway, but we should check whether the old runtime let the
	// resource-level config "win" for an orphaned resource instance.
	replaceOrder, _, _ := inst.ReplaceOrder(ctx)
	ret.ReplaceOrder = &replaceOrder

	if !inst.Provider.Equals(rsrc.Provider) {
		// If this happens then it's a bug in the code that constructed this
		// pair of Resource and ResourceInstance, because all instances of a
		// resource are required to agree about which provider and resource
		// type they are associated with.
		panic(fmt.Sprintf("resource %s uses %s, but its instance %s uses %s", rsrc.Addr, rsrc.Provider, inst.Addr, inst.Provider))
	}
	providerInst, _ := inst.ProviderInstance(ctx)
	providerInstAddr, _ := providerInst.Derive(func(providerInst *configgraph.ProviderInstance) (addrs.AbsProviderInstanceCorrect, error) {
		if !providerInst.Addr.Config.Config.Provider.Equals(rsrc.Provider) {
			// If this happens then it's a bug in [ResourceInstance.ProviderInstance],
			// because it's supposed to treat a user selecting a different
			// provider for each instance as an evaluation error and thus return
			// an unknown value with diagnostics, which would prevent us from
			// getting into this callback. (This matching is also statically
			// enforced by how the "providers sidechannel" in tofu2024 works,
			// so even that dynamic failure is not possible in that case.)
			panic(fmt.Sprintf("resource %s uses %s, but its instance %s selects an instance of %s", rsrc.Addr, rsrc.Provider, inst.Addr, inst.Provider))
		}
		return providerInst.Addr, nil
	})
	ret.Provider.Instance = &providerInstAddr

	ret.PostCreateProvisioners = prepareResourceProvisioners(inst.CreateProvisioners)

	ret.NestedCheckAddr = inst.NestedCheckAddr

	// TODO: All of the other fields of ConfiguredResourceInstanceObjectMeta

	return ret
}

func prepareResourceProvisioners(pcs []configgraph.Provisioner) []*evalglue.ResourceProvisioner {
	if len(pcs) == 0 {
		return nil
	}
	ret := make([]*evalglue.ResourceProvisioner, 0, len(pcs))
	for _, pc := range pcs {
		provisioner := &evalglue.ResourceProvisioner{
			Type: pc.Type,
			BuildConfig: func(ctx context.Context, selfValue cty.Value) (evalglue.ResourceProvisionerConfig, tfdiags.Diagnostics) {
				cfg, diags := pc.Config(ctx, selfValue)
				return evalglue.ResourceProvisionerConfig{
					MainConfig:       cfg.Value,
					ConnectionConfig: cfg.Connection,
				}, diags
			},
		}
		if pc.OnFailure == configs.ProvisionerOnFailureContinue {
			provisioner.ContinueOnFailure = true
		}
		ret = append(ret, provisioner)
	}
	return ret
}

// ChildModuleCalls implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ChildModuleCalls(_ context.Context) iter.Seq[addrs.ModuleCall] {
	return maps.Keys(c.moduleCallNodes)
}

// ChildModuleInstance implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ChildModuleInstance(ctx context.Context, addr addrs.ModuleCallInstance) evalglue.CompiledModuleInstance {
	callNode, ok := c.moduleCallNodes[addr.Call]
	if !ok {
		return nil
	}
	callInsts := callNode.Instances(ctx)
	callInst, ok := callInsts[addr.Key]
	if !ok {
		return nil
	}
	// We assume that we're only dealing with ModuleCallInstance
	// objects that this package compiled and therefore the
	// "Glue" implementation should always be our one and
	// we can therefore use it to get the compiled child instance.
	glue := callInst.Glue.(*moduleCallInstanceGlue)
	maybeCompiled, _ := glue.compiledModuleInstance(ctx)
	compiled, ok := maybeCompiled.ValueOk()
	if !ok {
		return nil
	}
	return compiled
}

// ChildModuleInstances implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ChildModuleInstances(ctx context.Context) iter.Seq2[addrs.ModuleCallInstance, evalglue.CompiledModuleInstance] {
	ctx = grapheval.ContextWithNewWorker(ctx)
	return func(yield func(addrs.ModuleCallInstance, evalglue.CompiledModuleInstance) bool) {
		for callAddr := range c.ChildModuleCalls(ctx) {
			for instAddr, compiled := range c.ChildModuleInstancesForCall(ctx, callAddr) {
				if !yield(instAddr, compiled) {
					return
				}
			}
		}
	}
}

// ChildModuleInstancesForCall implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ChildModuleInstancesForCall(ctx context.Context, callAddr addrs.ModuleCall) iter.Seq2[addrs.ModuleCallInstance, evalglue.CompiledModuleInstance] {
	ctx = grapheval.ContextWithNewWorker(ctx)
	return func(yield func(addrs.ModuleCallInstance, evalglue.CompiledModuleInstance) bool) {
		callNode, ok := c.moduleCallNodes[callAddr]
		if !ok {
			return
		}
		for instKey, callInst := range callNode.Instances(ctx) {
			addr := callAddr.Instance(instKey)
			// We assume that we're only dealing with ModuleCallInstance
			// objects that this package compiled and therefore the
			// "Glue" implementation should always be our one and
			// we can therefore use it to get the compiled child instance.
			glue := callInst.Glue.(*moduleCallInstanceGlue)
			maybeCompiled, _ := glue.compiledModuleInstance(ctx)
			compiled, ok := maybeCompiled.ValueOk()
			if !ok {
				continue
			}
			if !yield(addr, compiled) {
				return
			}
		}
	}
}

// ProviderInstances implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ProviderInstances(ctx context.Context) iter.Seq[*configgraph.ProviderInstance] {
	ctx = grapheval.ContextWithNewWorker(ctx)
	return func(yield func(*configgraph.ProviderInstance) bool) {
		for _, node := range c.providerConfigNodes {
			for _, compiled := range node.Instances(ctx) {
				if !yield(compiled) {
					return
				}
			}
		}
	}
}

// ProviderInstance implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ProviderInstance(ctx context.Context, addr addrs.ProviderInstanceCorrect) *configgraph.ProviderInstance {
	localName, ok := c.providerLocalNames[addr.Config.Provider]
	if !ok {
		localName = addr.Config.Provider.Type
	}
	localAddr := addrs.LocalProviderConfig{
		LocalName: localName,
		Alias:     addr.Config.Alias,
	}
	node, ok := c.providerConfigNodes[localAddr]
	if !ok && c.missingProviders != nil {
		// Try root fallback
		var diags tfdiags.Diagnostics
		node, diags = c.missingProviders(localAddr)
		// TODO we are swallowing a diagnostic here
		ok = !diags.HasErrors()
	}
	if !ok {
		return nil
	}
	// This call is where we will block if there isn't yet enough information
	// to evaluate the expression that decides the instances.
	insts := node.Instances(ctx)
	return insts[addr.Key]
}

// Resources implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) Resources(_ context.Context) iter.Seq[addrs.Resource] {
	return maps.Keys(c.resourceNodes)
}

// Resource implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) Resource(ctx context.Context, addr addrs.Resource) *configgraph.Resource {
	return c.resourceNodes[addr]
}

// ResourceInstances implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ResourceInstances(ctx context.Context) iter.Seq[*configgraph.ResourceInstance] {
	return func(yield func(*configgraph.ResourceInstance) bool) {
		for addr := range c.Resources(ctx) {
			for inst := range c.ResourceInstancesForResource(ctx, addr) {
				if !yield(inst) {
					return
				}
			}
		}
	}
}

// ResourceInstancesForResource implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ResourceInstancesForResource(ctx context.Context, addr addrs.Resource) iter.Seq[*configgraph.ResourceInstance] {
	return func(yield func(*configgraph.ResourceInstance) bool) {
		r, ok := c.resourceNodes[addr]
		if !ok {
			return
		}
		// NOTE: r.Instances will block if the resource's [InstanceSelector]
		// depends on other parts of the configuration that aren't yet
		// ready to produce their value.
		for _, inst := range r.Instances(ctx) {
			if !yield(inst) {
				return
			}
		}
	}
}

// ResourceInstancesForResource implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ProviderRequirements(ctx context.Context) (getproviders.Requirements, *getproviders.ProvidersQualification, tfdiags.Diagnostics) {
	return c.providerRequirements(ctx)
}

// ImportStatements implements evalglue.CompiledModuleInstance.
func (c *CompiledModuleInstance) ImportStatements(ctx context.Context) []*configgraph.ImportStatement {
	var statements []*configgraph.ImportStatement
	for _, importNode := range c.importNodes {
		instances, _ := importNode.Instances(ctx)
		for _, instance := range instances {
			statement, _ := instance.Statement(ctx)
			if statement != nil {
				statements = append(statements, statement)
			}
		}
	}

	return statements
}

func (c *CompiledModuleInstance) DetectImplicitMoveForAddress(ctx context.Context, addr addrs.AbsResourceInstance) *addrs.AbsResourceInstance {
	invertKey := func(normal addrs.InstanceKey, currentType addrs.InstanceKeyType) addrs.InstanceKey {
		switch currentType {
		case addrs.NoKeyType:
			if ik, ok := normal.(addrs.IntKey); ok && ik == 0 {
				return addrs.NoKey
			}
		case addrs.IntKeyType:
			if normal == addrs.NoKey {
				return addrs.IntKey(0)
			}
		}
		return normal
	}

	if len(c.moduleInstanceNode.Addr) < len(addr.Module) {
		// Find child module and recurse
		childStep := addr.Module[len(c.moduleInstanceNode.Addr)]
		childCall := addrs.ModuleCall{Name: childStep.Name}
		callInstance := addrs.ModuleCallInstance{Call: childCall, Key: childStep.InstanceKey}

		if instance := c.ChildModuleInstance(ctx, callInstance); instance != nil {
			return instance.DetectImplicitMoveForAddress(ctx, addr)
		}

		call, ok := c.moduleCallNodes[childCall]
		if !ok {
			// Child call not found
			return nil
		}

		callInstance.Key = invertKey(callInstance.Key, call.InstanceSelector.InstanceKeyType())

		if instance := c.ChildModuleInstance(ctx, callInstance); instance != nil {
			return instance.DetectImplicitMoveForAddress(ctx, addr)
		}

		// No child instance found
		return nil
	}

	resource := c.Resource(ctx, addr.Resource.Resource)
	if resource == nil {
		return nil
	}

	// Find potential instances
	normal := addr.Resource
	invert := addr.Resource
	invert.Key = invertKey(normal.Key, resource.InstanceSelector.InstanceKeyType())

	instances := resource.Instances(ctx)
	if len(instances) == 0 && invert.Key != normal.Key {
		// count == 0 || enabled == false
		return new(resource.Addr.Instance(invert.Key))
	}

	if ri, ok := instances[normal.Key]; ok {
		return new(ri.Addr)
	}
	if ri, ok := instances[invert.Key]; ok {
		return new(ri.Addr)
	}

	return nil
}

func (c *CompiledModuleInstance) CheckAssertions(ctx context.Context) iter.Seq[*configgraph.CheckAssertions] {
	return func(yield func(*configgraph.CheckAssertions) bool) {
		for _, check := range c.checkNodes {
			if !yield(check) {
				return
			}
		}
	}
}
