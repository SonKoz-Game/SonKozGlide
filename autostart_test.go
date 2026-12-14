package main

import "testing"

func TestShouldRestoreAutoStart(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name                 string
		pref                 *bool
		taskExists, runEntry bool
		want                 bool
	}{
		{"enabled but the task is gone", &on, false, false, true},
		{"enabled and the task points at an old exe", &on, true, false, true},
		{"disabled stays disabled", &off, true, true, false},
		{"task from an older release", nil, true, false, true},
		{"run entry from an older release", nil, false, true, true},
		{"never enabled", nil, false, false, false},
	}
	for _, c := range cases {
		if got := shouldRestoreAutoStart(c.pref, c.taskExists, c.runEntry); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
