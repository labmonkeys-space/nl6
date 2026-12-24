/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import "strings"

// repeatedStringFlag is a flag.Value for a flag that may be given more than
// once. It keeps every value in command-line order, and its String() reports
// them joined with a comma, so the value in force is visible after parsing.
type repeatedStringFlag []string

// Set implements flag.Value by appending v. It accepts any value: callers
// validate the entries once parsing is done.
func (f *repeatedStringFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// String implements flag.Value.
func (f *repeatedStringFlag) String() string {
	if f == nil {
		return ""
	}
	return strings.Join(*f, ",")
}
