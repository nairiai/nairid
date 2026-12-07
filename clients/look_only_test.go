package clients

import "testing"

// Entries of HEAD's record as git 2.50 wrote them in a run of each command.
func TestWhichEntriesOfHEADsRecordMakeACommit(t *testing.T) {
	for subject, want := range map[string]bool{
		"commit: x1":                          true,
		"commit (amend): x1b":                 true,
		"commit (merge): Merge branch 'side'": true,
		"commit (cherry-pick): c2A":           true,
		"commit (initial): first":             true,
		"cherry-pick: s3":                     true,
		`revert: Revert "c2A"`:                true,
		"am: c2A":                             true,
		"rebase (pick): s1":                   true,
		"rebase (reword): renamed":            true,
		"rebase (squash): # This is a combination of 2 commits.": true,
		"rebase (fixup): r1":                                               true,
		"rebase (continue): c2A":                                           true,
		"pull -q --rebase (pick): x3":                                      true,
		"merge side: Merge made by the 'ort' strategy.":                    true,
		"pull -q --no-rebase --no-edit: Merge made by the 'ort' strategy.": true,
		"checkout: moving from main to side":                               false,
		"reset: moving to HEAD~1":                                          false,
		"pull -q --ff-only: Fast-forward":                                  false,
		"merge side: Fast-forward":                                         false,
		"rebase (start): checkout main":                                    false,
		"rebase (finish): returning to refs/heads/side":                    false,
		"rebase (abort): returning to refs/heads/side":                     false,
		"rebase: fast-forward":                                             false,
		"pull -q --rebase (start): checkout ff6ac226e45bc14901059c":        false,
		"pull -q --rebase (finish): returning to refs/heads/main":          false,
	} {
		if got := makesACommit(subject); got != want {
			t.Errorf("%q: got %v, want %v", subject, got, want)
		}
	}
}
