package main

import (
	"strings"
	"testing"
)

func TestDailyOpsAreUniqueAndNonDestructive(t *testing.T) {
	forbidden := []string{"delete", "destroy", "evict", "drain", "stop", "restore", "unregister", "remove", "unmount", "disable"}
	check := func(label string, list []string) {
		seen := make(map[string]bool, len(list))
		for _, name := range list {
			if !strings.HasPrefix(name, "haify_") {
				t.Errorf("%s: tool %q lacks haify_ prefix", label, name)
			}
			if seen[name] {
				t.Errorf("%s: duplicate tool %q", label, name)
			}
			seen[name] = true
			for _, bad := range forbidden {
				// undrain is the safe inverse of drain.
				if bad == "drain" && strings.HasSuffix(name, "_undrain") {
					continue
				}
				if strings.Contains(name, "_"+bad) {
					t.Errorf("%s: destructive tool %q must not be in write allowlist", label, name)
				}
			}
		}
	}
	check("dailyOps", dailyOps)
	check("k8sDailyOps", k8sDailyOps)
}
