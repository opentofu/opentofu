// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package planning

import (
	"testing"

	"github.com/opentofu/opentofu/internal/engine/internal/exec"
	"github.com/opentofu/opentofu/internal/lang/exprs"
	"github.com/opentofu/opentofu/internal/resources"
)

func TestResolveActionIfUnwanted(t *testing.T) {
	tests := map[string]struct {
		Wanted         bool
		IfUnwanted     exec.ResourceInstanceObjectIfUnwanted
		ConfigPriority bool

		Want exprs.FromValue[resources.ActionIfUnwanted]
	}{
		"wanted with no opinions at all and no config priority": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedUndecided),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedUndecided,
			},
			ConfigPriority: false,
			Want:           exprs.Known(resources.IfUnwantedDelete),
		},
		"wanted with no opinions at all and config priority": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedUndecided),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedUndecided,
			},
			ConfigPriority: true,
			Want:           exprs.Known(resources.IfUnwantedDelete),
		},
		"unwanted with no opinions at all and no config priority": {
			Wanted: false,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedUndecided),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedUndecided,
			},
			ConfigPriority: false,
			Want:           exprs.Known(resources.IfUnwantedDelete),
		},
		"unwanted with no opinions at all and config priority": {
			Wanted: false,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedUndecided),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedUndecided,
			},
			ConfigPriority: true,
			Want:           exprs.Known(resources.IfUnwantedDelete),
		},

		"wanted with config delete": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedDelete).Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedUndecided,
			},
			ConfigPriority: false,
			Want:           exprs.Known(resources.IfUnwantedDelete).Mark("a"),
		},
		"wanted with config forget": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedForget).Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedUndecided,
			},
			ConfigPriority: false,
			Want:           exprs.Known(resources.IfUnwantedForget).Mark("a"),
		},
		"wanted with config unknown": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Unknown[resources.ActionIfUnwanted]().Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedUndecided,
			},
			ConfigPriority: false,
			Want:           exprs.Unknown[resources.ActionIfUnwanted]().Mark("a"),
		},

		"wanted with prior state delete": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedUndecided).Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedDelete,
			},
			ConfigPriority: false,
			Want:           exprs.Known(resources.IfUnwantedDelete).Mark("a"),
		},
		"wanted with prior state forget": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedUndecided).Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedForget,
			},
			ConfigPriority: false,
			Want:           exprs.Known(resources.IfUnwantedForget).Mark("a"),
		},

		"wanted with config delete and state forget, no config priority": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedDelete).Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedForget,
			},
			ConfigPriority: false,
			Want:           exprs.Known(resources.IfUnwantedForget).Mark("a"),
		},
		"wanted with config delete and state forget, config priority": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedDelete).Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedForget,
			},
			ConfigPriority: true,
			Want:           exprs.Known(resources.IfUnwantedDelete).Mark("a"),
		},
		"wanted with config forget and state delete, no config priority": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedForget).Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedDelete,
			},
			ConfigPriority: false,
			Want:           exprs.Known(resources.IfUnwantedForget).Mark("a"),
		},
		"wanted with config forget and state delete, config priority": {
			Wanted: true,
			IfUnwanted: exec.ResourceInstanceObjectIfUnwanted{
				ActionFromConfig:     exprs.Known(resources.IfUnwantedForget).Mark("a"),
				ActionFromTombstone:  exprs.Known(resources.IfUnwantedUndecided),
				ActionFromPriorState: resources.IfUnwantedDelete,
			},
			ConfigPriority: true,
			Want:           exprs.Known(resources.IfUnwantedForget).Mark("a"),
		},

		// FIXME: The above test cases are incomplete, focused just on the main
		// situations at first because we already have broader coverage of this
		// through the "skip destroy" integration tests in package tofu.
		// We should full out all of the possibilities here eventually though,
		// so that we are directly unit-testing this function instead of testing
		// it only indirectly as part of a broader integration test.
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got := resolveActionIfUnwanted(test.Wanted, &test.IfUnwanted, test.ConfigPriority)
			want := test.Want

			if !want.Equal(got) {
				t.Errorf(
					"wrong result\nwanted:          %t\nif unwanted:     %#v\nconfig priority: %t\n\ngot:  %#v\nwant: %#v",
					test.Wanted, test.IfUnwanted, test.ConfigPriority,
					got, want,
				)
			}
		})
	}
}
