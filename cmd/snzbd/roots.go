//go:build !e2e

package main

import "github.com/srliao/snzbd/internal/usenet"

// poolOptions is empty in a release build: providers are checked against
// the system roots only.
func poolOptions() []usenet.Option { return nil }
