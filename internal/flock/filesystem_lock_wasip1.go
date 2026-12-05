// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build wasip1

// wasip1 has no syscall.Flock_t/FcntlFlock. This is a no-op stub: it
// provides no real cross-process locking.
package flock

import (
	"context"
	"os"
)

func Lock(f *os.File) error { return nil }

func LockBlocking(ctx context.Context, f *os.File) error { return nil }

func Unlock(f *os.File) error { return nil }
