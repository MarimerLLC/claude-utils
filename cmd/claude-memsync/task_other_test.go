//go:build !windows

package main

import (
	"strings"
	"testing"
)

// multi-user.target doesn't exist in the systemd user manager, so a user unit
// wanted by it never auto-starts.
func TestSystemdUserUnit_StartsWithUserManager(t *testing.T) {
	if !strings.Contains(systemdUserUnit, "\nWantedBy=default.target\n") {
		t.Error("user unit is not wanted by default.target")
	}
	if strings.Contains(systemdUserUnit, "multi-user.target") {
		t.Error("user unit refers to multi-user.target")
	}
}
