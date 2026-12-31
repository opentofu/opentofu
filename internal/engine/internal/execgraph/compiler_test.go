// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package execgraph

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"testing"

	gcmp "github.com/google/go-cmp/cmp"
	"github.com/zclconf/go-cty-debug/ctydebug"
	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/engine/internal/exec"
	"github.com/opentofu/opentofu/internal/lang/eval"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/lang/grapheval"
	"github.com/opentofu/opentofu/internal/states"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

func TestCompiler_resourceInstanceBasics(t *testing.T) {
	// The following approximates might appear in the planning engine's code
	// for building the execution subgraph for a desired resource instance,
	// arranging for its changes to be planned and applied with whatever
	// provider instance was selected in the configuration.
	//
	// FIXME: This test became more gnarly and less maintainable as a result
	// of the recent changes to the execgraph operations, but so far we've
	// just done the minimum to make it work again. In future commits we should
	// find a different way to test this that doesn't require so much
	// boilerplate and mocking.
	builder := NewBuilder()
	resourceInstAddr := addrs.Resource{
		Mode: addrs.ManagedResourceMode,
		Type: "bar_thing",
		Name: "example",
	}.Absolute(addrs.RootModuleInstance).Instance(addrs.NoKey)
	resourceInstAddrMissing := addrs.Resource{
		Mode: addrs.ManagedResourceMode,
		Type: "bar_thing",
		Name: "missing",
	}.Absolute(addrs.RootModuleInstance).Instance(addrs.NoKey)
	providerAddr := addrs.MustParseProviderSourceString("example.com/foo/bar")
	providerInstAddr := addrs.AbsProviderInstanceCorrect{
		Config: addrs.AbsProviderConfigCorrect{
			Config: addrs.ProviderConfigCorrect{
				Provider: providerAddr,
			},
		},
	}
	initialPlannedValue := builder.ConstantValue(cty.ObjectVal(map[string]cty.Value{
		"name": cty.StringVal("thingy"),
	}))
	instAddrResult := builder.ConstantResourceInstAddr(resourceInstAddr)
	priorState := builder.ResourceInstancePrior(instAddrResult)
	metadata := builder.ResourceInstanceCurrentMeta(instAddrResult, priorState)
	desiredInst := builder.ResourceInstanceDesired(metadata)
	finalPlan := builder.ManagedFinalPlan(
		metadata,
		desiredInst,
		priorState,
		initialPlannedValue,
	)
	newState := builder.ManagedApply(
		finalPlan,
		NilResultRef[*exec.ResourceInstanceObject](),
		nil,
	)
	builder.SetResourceInstanceFinalStateResult(resourceInstAddr, newState)
	sourceGraph := builder.Finish()
	t.Log("source graph:\n" + sourceGraph.DebugRepr())

	inConfigBody := func(ctx context.Context, d tfdiags.Diagnostics) tfdiags.Diagnostics { return d }

	// The rest of this is approximating what the apply phase might do, although
	// only the part that relates to this package in particular since we're
	// focused only on testing the compiler and our ability to execute what
	// it produces.
	ops := &mockOperations{
		ResourceInstanceCurrentMetaFunc: func(ctx context.Context, instAddr addrs.AbsResourceInstance, prior *exec.ResourceInstanceObject) (*exec.ResourceInstanceObjectMeta, tfdiags.Diagnostics) {
			if !instAddr.Equal(resourceInstAddr) {
				return nil, nil
			}
			return &exec.ResourceInstanceObjectMeta{
				Addr:             instAddr.CurrentObject(),
				ProviderInstance: exprs.Known(providerInstAddr),
				ResourceType:     instAddr.Resource.Resource.Type,
				InConfigBody:     inConfigBody,
			}, nil
		},
		ResourceInstanceDesiredFunc: func(ctx context.Context, meta *exec.ResourceInstanceObjectMeta) (*eval.DesiredResourceInstance, tfdiags.Diagnostics) {
			if !meta.Addr.InstanceAddr.Equal(resourceInstAddr) {
				return nil, nil
			}
			return &eval.DesiredResourceInstance{
				Addr: meta.Addr.InstanceAddr,
				ConfigVal: cty.ObjectVal(map[string]cty.Value{
					"name": cty.StringVal("thingy"),
				}),
			}, nil
		},
		ResourceInstancePriorFunc: func(ctx context.Context, addr addrs.AbsResourceInstance) (*exec.ResourceInstanceObject, tfdiags.Diagnostics) {
			return &exec.ResourceInstanceObject{
				Addr: addr.CurrentObject(),
				State: &states.ResourceInstanceObjectFull{
					Status: states.ObjectReady,
					Value: cty.ObjectVal(map[string]cty.Value{
						"name": cty.StringVal("prior"),
					}),
					ProviderInstanceAddr: addrs.AbsProviderInstanceCorrect{
						Config: addrs.AbsProviderConfigCorrect{
							Config: addrs.ProviderConfigCorrect{
								Provider: addrs.NewBuiltInProvider("test"),
							},
						},
					},
					ResourceType: addr.Resource.Resource.Type,
				},
			}, nil
		},
		ManagedFinalPlanFunc: func(ctx context.Context, _ *exec.ResourceInstanceObjectMeta, desired *eval.DesiredResourceInstance, prior *exec.ResourceInstanceObject, plannedVal cty.Value) (*exec.ManagedResourceObjectFinalPlan, tfdiags.Diagnostics) {
			return &exec.ManagedResourceObjectFinalPlan{
				Addr:          desired.Addr.CurrentObject(),
				ResourceType:  desired.Addr.Resource.Resource.Type, // not valid to do this in non-test code, but okay for this contrived test
				ConfigVal:     desired.ConfigVal,
				PriorStateVal: prior.State.Value,
				PlannedVal:    plannedVal,
				InConfigBody:  inConfigBody,
			}, nil
		},
		ManagedApplyFunc: func(ctx context.Context, plan *exec.ManagedResourceObjectFinalPlan, fallback *exec.ResourceInstanceObject) (*exec.ResourceInstanceObject, tfdiags.Diagnostics) {
			return &exec.ResourceInstanceObject{
				Addr: plan.Addr,
				State: &states.ResourceInstanceObjectFull{
					Status:               states.ObjectReady,
					Value:                plan.PlannedVal,
					ResourceType:         plan.ResourceType,
					ProviderInstanceAddr: providerInstAddr,
				},
			}, nil
		},
	}
	compiledGraph, diags := sourceGraph.Compile(ops)
	if diags.HasErrors() {
		t.Fatal("unexpected compile errors\n" + diags.Err().Error())
	}

	ctx := t.Context()
	ctx = grapheval.ContextWithRequestTracker(ctx, grapheval.NewRequestTracker())

	// Simulate asking for a resource that is not in the plan
	gotValue := compiledGraph.ResourceInstanceValue(grapheval.ContextWithNewWorker(ctx), resourceInstAddrMissing)
	wantValue := cty.DynamicVal.Mark(ResourceInstanceDependencyMissingMark{Target: resourceInstAddrMissing.String()})
	if diff := gcmp.Diff(wantValue, gotValue, ctydebug.CmpOptions); diff != "" {
		t.Errorf("wrong result for %s: %s", resourceInstAddr, diff)
	}

	var wg sync.WaitGroup
	diagsCh := make(chan tfdiags.Diagnostics, 1)
	wg.Go(func() {
		diagsCh <- compiledGraph.Execute(ctx)
		close(diagsCh)
	})

	wg.Wait()

	gotValue = compiledGraph.ResourceInstanceValue(grapheval.ContextWithNewWorker(ctx), resourceInstAddr)
	wantValue = cty.ObjectVal(map[string]cty.Value{
		"name": cty.StringVal("thingy"),
	})
	if diff := gcmp.Diff(wantValue, gotValue, ctydebug.CmpOptions); diff != "" {
		t.Errorf("wrong result for %s: %s", resourceInstAddr, diff)
	}

	diags = <-diagsCh
	if diags.HasErrors() {
		t.Fatal("unexpected execute errors\n" + diags.Err().Error())
	}

	gotLog := ops.Calls
	// There are multiple valid call orders, so we'll just discard the order
	// by sorting the log by method name since we only expect one call to
	// each method in this particular test.
	slices.SortFunc(gotLog, func(a, b mockOperationsCall) int {
		return cmp.Compare(a.MethodName, b.MethodName)
	})
	wantLog := []mockOperationsCall{
		{
			MethodName: "ManagedApply",
			Args: []any{
				&exec.ManagedResourceObjectFinalPlan{
					Addr:         resourceInstAddr.CurrentObject(),
					ResourceType: resourceInstAddr.Resource.Resource.Type,
					ConfigVal:    wantValue,
					PlannedVal:   wantValue,
					PriorStateVal: cty.ObjectVal(map[string]cty.Value{
						"name": cty.StringVal("prior"),
					}),
					InConfigBody: inConfigBody,
				},
				(*exec.ResourceInstanceObject)(nil),
			},
			Result: &exec.ResourceInstanceObject{
				Addr: resourceInstAddr.CurrentObject(),
				State: &states.ResourceInstanceObjectFull{
					Status:               states.ObjectReady,
					Value:                wantValue,
					ProviderInstanceAddr: providerInstAddr,
					ResourceType:         resourceInstAddr.Resource.Resource.Type,
				},
			},
		},
		{
			MethodName: "ManagedFinalPlan",
			Args: []any{
				&eval.DesiredResourceInstance{
					Addr:      resourceInstAddr,
					ConfigVal: wantValue,
				},
				&exec.ResourceInstanceObject{
					Addr: resourceInstAddr.CurrentObject(),
					State: &states.ResourceInstanceObjectFull{
						Status: states.ObjectReady,
						Value: cty.ObjectVal(map[string]cty.Value{
							"name": cty.StringVal("prior"),
						}),
						ProviderInstanceAddr: addrs.AbsProviderInstanceCorrect{
							Config: addrs.AbsProviderConfigCorrect{
								Config: addrs.ProviderConfigCorrect{
									Provider: addrs.NewBuiltInProvider("test"),
								},
							},
						},
						ResourceType: resourceInstAddr.Resource.Resource.Type,
					},
				},
				wantValue,
			},
			Result: &exec.ManagedResourceObjectFinalPlan{
				Addr:         resourceInstAddr.CurrentObject(),
				ResourceType: resourceInstAddr.Resource.Resource.Type,
				ConfigVal:    wantValue,
				PriorStateVal: cty.ObjectVal(map[string]cty.Value{
					"name": cty.StringVal("prior"),
				}),
				PlannedVal:   wantValue,
				InConfigBody: inConfigBody,
			},
		},
		{
			MethodName: "ResourceInstanceDesired",
			Args: []any{
				&exec.ResourceInstanceObjectMeta{
					Addr:             resourceInstAddr.CurrentObject(),
					ProviderInstance: exprs.Known(providerInstAddr),
					ResourceType:     resourceInstAddr.Resource.Resource.Type,
					InConfigBody:     inConfigBody,
				},
			},
			Result: &eval.DesiredResourceInstance{
				Addr:      resourceInstAddr,
				ConfigVal: wantValue,
			},
		},
		{
			MethodName: "ResourceInstanceObjectMeta",
			Args: []any{
				resourceInstAddr,
			},
			Result: &exec.ResourceInstanceObjectMeta{
				Addr:             resourceInstAddr.CurrentObject(),
				ProviderInstance: exprs.Known(providerInstAddr),
				ResourceType:     resourceInstAddr.Resource.Resource.Type,
				InConfigBody:     inConfigBody,
			},
		},
		{
			MethodName: "ResourceInstancePrior",
			Args: []any{
				resourceInstAddr,
			},
			Result: &exec.ResourceInstanceObject{
				Addr: resourceInstAddr.CurrentObject(),
				State: &states.ResourceInstanceObjectFull{
					Status: states.ObjectReady,
					Value: cty.ObjectVal(map[string]cty.Value{
						"name": cty.StringVal("prior"),
					}),
					ProviderInstanceAddr: addrs.AbsProviderInstanceCorrect{
						Config: addrs.AbsProviderConfigCorrect{
							Config: addrs.ProviderConfigCorrect{
								Provider: addrs.NewBuiltInProvider("test"),
							},
						},
					},
					ResourceType: resourceInstAddr.Resource.Resource.Type,
				},
			},
		},
	}
	equateInConfigBody := gcmp.Comparer(func(a, b func(context.Context, tfdiags.Diagnostics) tfdiags.Diagnostics) bool {
		return (a != nil) == (b != nil)
	})
	if diff := gcmp.Diff(wantLog, gotLog, ctydebug.CmpOptions, equateInConfigBody); diff != "" {
		t.Errorf("wrong ExecContext calls: %s", diff)
	}
}
