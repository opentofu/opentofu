// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build componentizego_async

// Go's net/http (and therefore the AWS SDK's default transport) cannot
// make outbound TCP connections under the async WASI component build:
// wasi:sockets outbound TCP support doesn't work here, independent of DNS.
// go.bytecodealliance.org/wasi/wasihttp routes net/http requests through
// wasi:http instead, which does work. It needs `export
// wasi:http/handler@0.3.0;` declared in the component's WIT world (see
// cmd/tofu/wit/world.wit) even though nothing calls it, because its
// client and server code share one Go package.
package command

import (
	"net/http"

	"go.bytecodealliance.org/wasi/wasihttp"
)

func awsHTTPClient() *http.Client {
	return wasihttp.DefaultClient
}
