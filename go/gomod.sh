#!/usr/bin/env bash
# Copyright 2025 Sharon Aicler <saichler@gmail.com>
# Copyright The nl6 Authors
# SPDX-License-Identifier: Apache-2.0

# Fail on errors and don't open cover file
set -e
# clean up
rm -rf go.mod
rm -rf go.sum
rm -rf vendor

# fetch dependencies
go mod init
GOPROXY=direct GOPRIVATE=github.com go mod tidy
go mod vendor