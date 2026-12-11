package app

import "testing"

// Every package that adds a step to control.db picks its own version. Two
// steps with one number would leave the second unapplied on an existing
// install, since the store skips versions at or below user_version.
func TestControlMigrationVersionsAreUnique(t *testing.T) {
	seen := map[int]bool{}
	for _, m := range controlMigrations {
		if seen[m.Version] {
			t.Fatalf("two control.db migrations use version %d", m.Version)
		}
		seen[m.Version] = true
	}
}
