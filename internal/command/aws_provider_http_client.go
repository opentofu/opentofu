// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

//go:build !componentizego_async

package command

import "net/http"

// awsHTTPClient returns nil on this platform: let the AWS SDK use its own
// default HTTP client. See aws_provider_http_client_async.go for the
// async-component build, where that default can't reach the network at
// all and needs to be replaced.
func awsHTTPClient() *http.Client {
	return nil
}
