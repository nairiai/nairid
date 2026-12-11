package clients

import (
	"regexp"
	"strings"
)

// WithoutLogin leaves the login out of an address, as in https://user:password@host/path or ssh://name@host/path:
// all between the scheme and the last '@' before the path. Any other address comes back as it is.
func WithoutLogin(address string) string {
	scheme, rest, found := strings.Cut(address, "://")
	if !found {
		return address
	}
	hostEnd := strings.IndexAny(rest, "/?#")
	if hostEnd < 0 {
		hostEnd = len(rest)
	}
	at := strings.LastIndex(rest[:hostEnd], "@")
	if at < 0 {
		return address
	}
	return scheme + "://" + rest[at+1:]
}

// linkLogin is the login of a link in a text. White space, a path, quotes and brackets end the part a login can
// be in, so a Markdown link ends there too.
var linkLogin = regexp.MustCompile("([A-Za-z][A-Za-z0-9+.-]*://)[^\\s/?#()<>\\[\\]{}\"'`]*@")

// LinksWithoutLogin leaves the login out of every link in text. A text whose links hold none comes back as it is.
func LinksWithoutLogin(text string) string {
	return linkLogin.ReplaceAllString(text, "$1")
}
