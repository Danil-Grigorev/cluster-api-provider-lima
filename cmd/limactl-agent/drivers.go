// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

// Register the qemu driver on all platforms so pkg/store can inspect instance status.
import _ "github.com/lima-vm/lima/v2/pkg/driver/qemu"
