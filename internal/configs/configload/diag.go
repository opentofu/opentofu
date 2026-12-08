// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package configload

import (
	"github.com/opentofu/opentofu/internal/tfdiags"
)

type diagnosticInitRequired interface {
	initRequired()
}

type DiagInitRequired struct{}

func (e DiagInitRequired) initRequired() {}

// InitRequired checks if any of the diagnostics includes a
// DiagInitRequired in the ExtraInfo and returns true if found
func InitRequired(diags tfdiags.Diagnostics) bool {
	for _, d := range diags {
		// The first diagnostic with a diagnosticInitRequired in the
		// extra info will result in true here, as the issues they
		// pertain to are fixed, those exit codes will be used in
		// future runs
		if _, ok := d.ExtraInfo().(diagnosticInitRequired); ok {
			return true
		}
	}
	return false
}
