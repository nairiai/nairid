package handlers

// plainGitName reports whether name has only the characters of a plain git name, so in a thread it is never a
// mention, a link or formatting.
func plainGitName(name string) bool {
	return name != "" && textSafeBranch(name) == name
}

// branchPhrase names a branch in a thread: "branch <name>" for a plain git name, "another branch" otherwise.
func branchPhrase(branch string) string {
	if plainGitName(branch) {
		return "branch " + branch
	}
	return "another branch"
}
