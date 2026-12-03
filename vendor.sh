#!/bin/bash
# Copyright (c) The OpenTofu Authors
# SPDX-License-Identifier: MPL-2.0
# Copyright (c) 2023 HashiCorp, Inc.
# SPDX-License-Identifier: MPL-2.0

TARGET="./go-vendor/"

echo "Removing vendor dir \"$TARGET\""
rm -r "$TARGET"
mkdir "$TARGET"
pushd "$TARGET" || exit 1

function vendor() {
	local dir="$1"; shift
	local repo="$1"; shift
	local commit="$1"; shift
	git clone --separate-git-dir="/tmp/$$"  --depth=1 --branch="$commit" "$repo" "$dir"
	rm -rf "/tmp/$$"
	sed -e 's,^\t.*,// disabled for vendor \0,' -i "$dir/go.mod"
	rm -r "$dir"/.release "$dir"/*.md "$dir"/.go* "$dir"/cmd "$dir"/.git* "$dir"/testdata "$dir"/test-fixtures "$dir"/version
	find "$dir" -type f | grep "_test.go" | xargs rm
}

vendor "go-getter" "https://github.com/hashicorp/go-getter.git" "v1.8.10"

popd || exit 1
