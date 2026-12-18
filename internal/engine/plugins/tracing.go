// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package plugins

import (
	"context"

	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// Tracer represents a set of tracing event handlers for events that are common
// across the planning and applying phases.
type Tracer struct {
	////////// Ephemeral Resource Events

	// StartEphemeralResourceInstanceOpen and EndEphemeralResourceInstanceOpen
	// mark the beginning and end of the work to open the identified ephemeral
	// resource instance.
	StartEphemeralResourceInstanceOpen func(ctx context.Context, addr addrs.AbsResourceInstance) context.Context
	EndEphemeralResourceInstanceOpen   func(ctx context.Context, addr addrs.AbsResourceInstance, diags tfdiags.Diagnostics)

	// StartEphemeralResourceInstanceRenew and EndEphemeralResourceInstanceRenew
	// mark the beginning and end of the work to renew the identified ephemeral
	// resource instance.
	StartEphemeralResourceInstanceRenew func(ctx context.Context, addr addrs.AbsResourceInstance) context.Context
	EndEphemeralResourceInstanceRenew   func(ctx context.Context, addr addrs.AbsResourceInstance, diags tfdiags.Diagnostics)

	// StartEphemeralResourceInstanceClose and EndEphemeralResourceInstanceClose
	// mark the beginning and end of the work to close the identified ephemeral
	// resource instance.
	StartEphemeralResourceInstanceClose func(ctx context.Context, addr addrs.AbsResourceInstance) context.Context
	EndEphemeralResourceInstanceClose   func(ctx context.Context, addr addrs.AbsResourceInstance, diags tfdiags.Diagnostics)
}
