// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build componentizego_async

// os/signal.Notify, even with no listener goroutine running yet,
// deadlocks any subsequent wasi:filesystem async read in this build
// (plain goroutines blocked on an unrelated channel don't reproduce
// this; it's specific to signal registration). There's also no real
// process to deliver OS signals to under the component model, so this
// build skips signal registration entirely.
package main

// makeShutdownCh returns a channel that is never signaled, since signal
// delivery is neither meaningful nor safe to register for in this build.
func makeShutdownCh() <-chan struct{} {
	return make(chan struct{})
}
