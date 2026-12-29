//go:build !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

// Register the vz driver on darwin so pkg/store can inspect instance status.
import _ "github.com/lima-vm/lima/v2/pkg/driver/vz"
