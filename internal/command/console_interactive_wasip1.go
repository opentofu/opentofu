// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build wasip1

// github.com/chzyer/readline has no wasm/wasip1 support, so the
// interactive console REPL falls back to the piped/scripted mode on this
// platform.

package command

import (
	"github.com/opentofu/opentofu/internal/command/views"
	"github.com/opentofu/opentofu/internal/repl"
)

func (c *ConsoleCommand) modeInteractive(session *repl.Session, view views.Console) int {
	return c.modePiped(session, view)
}
