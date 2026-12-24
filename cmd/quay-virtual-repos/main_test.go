// Copyright 2026 The quay-virtual-repos authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
	"time"
)

func TestEnvFallbacks(t *testing.T) {
	t.Setenv("T_STR", "  value ")
	t.Setenv("T_INT", "42")
	t.Setenv("T_DUR", "90s")
	t.Setenv("T_BAD", "x")
	if got := envOr("T_STR", "def"); got != "value" {
		t.Errorf("envOr = %q", got)
	}
	if got := envOr("T_UNSET", "def"); got != "def" {
		t.Errorf("envOr default = %q", got)
	}
	if envInt("T_INT", 1) != 42 || envInt("T_BAD", 1) != 1 || envInt("T_UNSET", 7) != 7 {
		t.Error("envInt")
	}
	if envDur("T_DUR", time.Second) != 90*time.Second || envDur("T_BAD", time.Second) != time.Second {
		t.Error("envDur")
	}
}

func TestHelpNamesTheServiceAccountVariables(t *testing.T) {
	for _, v := range []string{"QUAY_VREPOS_QUAY_USERNAME", "QUAY_VREPOS_QUAY_PASSWORD"} {
		if !strings.Contains(envHelp, v) {
			t.Errorf("--help does not mention %s", v)
		}
	}
}
