package badversion

import "testing"

func TestNewerBuildUT(t *testing.T) {
	for _, c := range []struct {
		left, right string
		want        bool
	}{
		{"1.15.0-beta.4-ut.28", "1.15.0-beta.4-ut.27", true},
		{"v1.15.0-beta.4-ut.10", "1.15.0-beta.4-ut.9", true},
		{"1.15.0-beta.4-ut.2", "1.15.0-beta.4-ut", true},
		{"1.15.0-beta.4-ut", "1.15.0-beta.4", true},
		{"1.15.0-ut.2", "1.15.0-ut", true},
		{"1.15.0-beta.4-ut.28", "1.15.0-beta.4-ut.28", false},
		{"1.15.0-beta.4-ut.27", "1.15.0-beta.4-ut.28", false},
		{"1.15.0-beta.4", "1.15.0-beta.4-ut.28", false},
		// Another upstream version is GreaterThan's to judge.
		{"1.15.0-beta.5-ut", "1.15.0-beta.4-ut.28", false},
		{"1.15.0-beta.4-ut.x", "1.15.0-beta.4-ut.1", false},
	} {
		if got := NewerBuildUT(c.left, c.right); got != c.want {
			t.Errorf("NewerBuildUT(%q, %q) = %v, want %v", c.left, c.right, got, c.want)
		}
	}
}
