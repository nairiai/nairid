package clients

import "testing"

func TestParseRemoteHead(t *testing.T) {
	oid := "2910e21210d0513bd5d0449a837b5944dfdd738c"
	answers := map[string]string{
		"ref: refs/heads/main\tHEAD\n" + oid + "\tHEAD\n":                                       "main",
		"ref: refs/heads/release/v2\tHEAD\n" + oid + "\tHEAD\n":                                 "release/v2",
		"ref: refs/heads/main\tHEAD\nref: refs/remotes/origin/main\trefs/remotes/origin/HEAD\n": "main",
		"":               "",
		oid + "\tHEAD\n": "",
		"ref: refs/heads/zzz\tHEAD\nref: refs/heads/main\tHEAD\n" + oid + "\tHEAD\n": "",
		"ref: refs/tags/main\tHEAD\n":                                         "",
		"ref: refs/heads/\tHEAD\n":                                            "",
		"ref: refs/heads/a b\tHEAD\n":                                         "",
		"ref: refs/heads/+main\tHEAD\n":                                       "",
		"warning: x\nref: refs/heads/zzz\tHEAD\nref: refs/heads/main\tHEAD\n": "",
		"ref: refs/heads/main\tHEAD\r\n":                                      "",
	}
	for stdout, want := range answers {
		got, err := parseRemoteHead(stdout)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("parseRemoteHead(%q) = %q, %v; want %q", stdout, got, err, want)
		}
	}
}
