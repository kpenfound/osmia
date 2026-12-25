// Package gitlab sends the GitLab clients' authenticated requests. The merge
// request, issue and CI status clients share it, so one rule keeps the GitLab
// token at the configured GitLab.
package gitlab

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// ErrRedirect is a redirect that Do refused to follow. It names no address,
// because a server chooses what a redirect's address holds.
var ErrRedirect = errors.New("GitLab redirected outside its configured address")

// maxRedirects is how many redirects net/http follows by default.
const maxRedirects = 10

// Do sends req, an authenticated request to the configured GitLab, through
// client, or through http.DefaultClient when client is nil. It follows a
// redirect only to the scheme, host and port req was addressed to. Any other
// redirect is refused with ErrRedirect before a request is sent to it, because
// net/http would repeat the PRIVATE-TOKEN header there. The client itself is
// not changed, and its own redirect policy still applies to the redirects Do
// allows.
func Do(client *http.Client, req *http.Request) (*http.Response, error) {
	if client == nil {
		client = http.DefaultClient
	}
	confined := *client
	confined.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if !sameOrigin(via[0].URL, next.URL) {
			return ErrRedirect
		}
		if client.CheckRedirect != nil {
			return client.CheckRedirect(next, via)
		}
		if len(via) >= maxRedirects {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	resp, err := confined.Do(req)
	if errors.Is(err, ErrRedirect) {
		return nil, ErrRedirect
	}
	return resp, err
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}
