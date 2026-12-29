// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package command

import (
	"github.com/opentofu/opentofu/internal/configs/configload"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

const (
	ExitSuccess      = 0
	ExitFailure      = 1
	ExitInitRequired = 4
)

func ExitStatusFromDiags(diags tfdiags.Diagnostics) int {
	switch {
	case configload.InitRequired(diags):
		return ExitInitRequired
	case diags.HasErrors():
		return ExitFailure
	}
	return ExitSuccess
}
