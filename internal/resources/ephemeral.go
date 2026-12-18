// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package resources

import (
	"context"
	"fmt"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/engine/contextstop"
	"github.com/opentofu/opentofu/internal/providers"
	"github.com/opentofu/opentofu/internal/tfdiags"
	"github.com/zclconf/go-cty/cty"
)

// This may be modified to expedite tests
var EphemeralResourceCloseTimeout = 10 * time.Second

// EphemeralResourceType represents a named resource type in a specific provider,
// and also carries a client for interacting with that provider.
type EphemeralResourceType struct {
	// providerAddr is the provider that this resource type belongs to.
	providerAddr addrs.Provider

	// typeName is the resource type name as expected by the associated provider.
	typeName string

	// client is the client to use to interact with the provider that this
	// resource type belongs to.
	client providers.Interface
}

// NewEphemeralResourceType constructs a new [EphemeralResourceType] for the
// given resource type name in the provider whose client is provided.
//
// It's the caller's responsibility to make sure that the given client is
// actually for the provider indicated.
func NewEphemeralResourceType(providerAddr addrs.Provider, typeName string, client providers.Interface) *EphemeralResourceType {
	return &EphemeralResourceType{
		providerAddr: providerAddr,
		typeName:     typeName,
		client:       client,
	}
}

// ResourceMode implements [ResourceType].
func (rt *EphemeralResourceType) ResourceMode() addrs.ResourceMode {
	return addrs.EphemeralResourceMode
}

// ResourceTypeName implements [ResourceType].
func (rt *EphemeralResourceType) ResourceTypeName() string {
	return rt.typeName
}

// LoadSchema loads the schema for this resource type from its provider.
//
// This method performs no direct caching of the result, so the underlying
// provider client (originally passed to [NewEphemeralResourceType]) should
// provide its own caching.
func (rt *EphemeralResourceType) LoadSchema(ctx context.Context) (providers.Schema, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	// This is awkward because we already have higher-level objects that
	// can answer this question given an entire provider manager, but by the
	// time we get here we've already used the provider manager to instantiate
	// the client and no longer have access to the manager.
	//
	// TODO: Find a different way to structure this so that this concern
	// can be centralized in one place while still accessing it indirectly
	// through a fully-encapsulated "resource type" object that we can pass
	// around independently of the plugin library it came from. The overall
	// idea here is to move away from the pattern of passing around
	// the provider manager, provider address, and resource type name as
	// three separate arguments to functions and have it all encapsulated
	// in a single object we can pass around, similar to how exprs.Valuer
	// encapsulates everything needed to evaluate something.

	resp := rt.client.GetProviderSchema(ctx)
	diags = diags.Append(resp.Diagnostics)
	if resp.Diagnostics.HasErrors() {
		return providers.Schema{}, diags
	}
	ret, ok := resp.EphemeralResources[rt.typeName]
	if !ok {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Unsupported resource type",
			fmt.Sprintf("Provider %s does not support a ephemeral resource type named %q.", rt.providerAddr.String(), rt.typeName),
		))
		return providers.Schema{}, diags
	}

	return ret, diags
}

// ValidateConfig asks the provider whether the given value is valid.
//
// The given value should already conform to the schema of the resource type.
func (rt *EphemeralResourceType) ValidateConfig(ctx context.Context, configVal cty.Value) tfdiags.Diagnostics {
	configValUnmarked, _ := configVal.UnmarkDeep()
	resp := rt.client.ValidateEphemeralConfig(ctx, providers.ValidateEphemeralConfigRequest{
		TypeName: rt.typeName,
		Config:   configValUnmarked,
	})
	return resp.Diagnostics
}

type EphemeralResourceOpenRequest struct {
	Addr        addrs.AbsResourceInstance
	ConfigValue cty.Value
}

type OpenEphemeralResource struct {
	private []byte
	renewAt *time.Time
}

type EphemeralResourceOpenResponse struct {
	Value cty.Value
	Open  *OpenEphemeralResource
}

func (rt *EphemeralResourceType) Open(ctx context.Context, req *EphemeralResourceOpenRequest) (*EphemeralResourceOpenResponse, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	schema, moreDiags := rt.LoadSchema(ctx)
	diags = diags.Append(moreDiags)
	if diags.HasErrors() {
		return nil, diags
	}

	// Unmark before sending to provider, will re-mark before returning
	configVal, pvm := req.ConfigValue.UnmarkDeepWithPaths()

	diags = diags.Append(contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}

	openReq := providers.OpenEphemeralResourceRequest{
		TypeName: rt.typeName,
		Config:   configVal,
	}
	openResp := rt.client.OpenEphemeralResource(ctx, openReq)
	diags = diags.Append(openResp.Diagnostics)
	diags = diags.Append(contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}

	resp := &EphemeralResourceOpenResponse{
		Open: &OpenEphemeralResource{
			private: openResp.Private,
			renewAt: openResp.RenewAt,
		},
	}

	newVal := openResp.Result

	for _, err := range newVal.Type().TestConformance(schema.ImpliedType()) {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Provider produced invalid object",
			fmt.Sprintf(
				"Provider %q produced an invalid value for %s.\n\nThis is a bug in the provider, which should be reported in the provider's own issue tracker.",
				rt.providerAddr, tfdiags.FormatErrorPrefixed(err, req.Addr.String()),
			),
		))
	}
	if diags.HasErrors() {
		return resp, diags
	}

	if newVal.IsNull() {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Provider produced null object",
			fmt.Sprintf(
				"Provider %q produced a null value for %s.\n\nThis is a bug in the provider, which should be reported in the provider's own issue tracker.",
				rt.providerAddr, req.Addr,
			),
		))
		return resp, diags
	}

	if !newVal.IsNull() && !newVal.IsWhollyKnown() {
		diags = diags.Append(tfdiags.Sourceless(
			tfdiags.Error,
			"Provider produced invalid object",
			fmt.Sprintf(
				"Provider %q produced a value for %s that is not wholly known.\n\nThis is a bug in the provider, which should be reported in the provider's own issue tracker.",
				rt.providerAddr, req.Addr,
			),
		))
		return resp, diags
	}

	// Set the response value now that we've passed validation and know that the value is usable
	// TODO schema marks
	resp.Value = newVal.MarkWithPaths(pvm)

	return resp, diags
}

func (rt *EphemeralResourceType) Renew(ctx context.Context, req *OpenEphemeralResource) (*OpenEphemeralResource, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics

	diags = diags.Append(contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}
	renewResp := rt.client.RenewEphemeralResource(ctx, providers.RenewEphemeralResourceRequest{
		TypeName: rt.typeName,
		Private:  req.private,
	})
	diags = diags.Append(contextstop.CheckStop(ctx))
	if diags.HasErrors() {
		return nil, diags
	}
	diags = diags.Append(renewResp.Diagnostics)

	// TODO consider what happens if renew fails, do we still want to update private?
	return &OpenEphemeralResource{
		renewAt: renewResp.RenewAt,
		private: renewResp.Private,
	}, diags
}

type EphemeralResourceCloseRequest struct {
	Addr addrs.AbsResourceInstance
	Open *OpenEphemeralResource
}

func (rt *EphemeralResourceType) Close(ctx context.Context, req *OpenEphemeralResource) tfdiags.Diagnostics {
	return rt.client.CloseEphemeralResource(ctx, providers.CloseEphemeralResourceRequest{
		TypeName: rt.typeName,
		Private:  req.private,
	}).Diagnostics
}

type EphemeralResourceRequest struct {
	Addr        addrs.AbsResourceInstance
	ConfigValue cty.Value

	Open  func(req *EphemeralResourceOpenRequest) (*EphemeralResourceOpenResponse, tfdiags.Diagnostics)
	Renew func(req *OpenEphemeralResource) (*OpenEphemeralResource, tfdiags.Diagnostics)
	Close func(req *OpenEphemeralResource) tfdiags.Diagnostics
}

type EphemeralResourceResponse struct {
	Value cty.Value
	Close func(ctx context.Context) tfdiags.Diagnostics
}

func Ephemeral(ctx context.Context, req *EphemeralResourceRequest) (*EphemeralResourceResponse, tfdiags.Diagnostics) {
	openResp, openDiags := req.Open(&EphemeralResourceOpenRequest{
		Addr:        req.Addr,
		ConfigValue: req.ConfigValue,
	})
	if openResp.Open == nil {
		// Critical problem during the opening sequence, return early
		return nil, openDiags
	}

	// Initialize the closing channel and the channel that sends diagnostics back to the close caller.
	closeCh := make(chan context.Context, 1)
	diagsCh := make(chan tfdiags.Diagnostics, 1)
	go func() {
		var diags tfdiags.Diagnostics
		defer func() {
			// The writer is responsible with closing the channel, not the receiver.
			diagsCh <- diags
			close(diagsCh)
		}()

		// We have multiple exit paths that should take the same route
		renewed := openResp.Open
	renew:
		for {
			// This is necessary to block on the select statement in 2 cases:
			//  - if renewAt == nil, then the renewal process is disabled and we
			//    want to wait for the close call or ctx.Done() so we return a nil
			//    chan that will block the select statement for the other cases
			//  - if renewAt != nil, we want to execute the renewal at the given interval
			//    so we return a channel that will trigger after the given interval
			waitForRenewal := func() <-chan time.Time {
				if renewed.renewAt != nil {
					return time.After(time.Until(*renewed.renewAt))
				}
				return nil
			}
			select {
			case <-waitForRenewal():
				var renewDiags tfdiags.Diagnostics
				renewed, renewDiags = req.Renew(renewed)
				diags = diags.Append(renewDiags)
				if diags.HasErrors() {
					break renew
				}
			case <-time.After(time.Second):
				diags = diags.Append(contextstop.CheckStop(ctx))
				if diags.HasErrors() {
					renewed = nil
					break renew
				}
			case ctx = <-closeCh:
				break renew
			case <-ctx.Done():
				break renew
			}
		}

		if renewed == nil {
			// Stop requested
			return
		}
		diags = diags.Append(req.Close(renewed))
	}()

	closeFunc := func(ctx context.Context) tfdiags.Diagnostics {
		closeCh <- ctx
		close(closeCh)

		timeout := EphemeralResourceCloseTimeout
		select {
		case d := <-diagsCh:
			return d
		case <-time.After(timeout):
			return tfdiags.Diagnostics{}.Append(&hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Closing ephemeral resource timed out",
				Detail:   fmt.Sprintf("The ephemeral resource %q timed out on closing after %s", req.Addr.String(), timeout),
			})
		}
	}

	return &EphemeralResourceResponse{
		Value: openResp.Value,
		Close: closeFunc,
	}, openDiags
}
