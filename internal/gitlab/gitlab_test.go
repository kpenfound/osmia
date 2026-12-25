package gitlab

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func redirecting(from, to string, sent *[]string) transport {
	return func(r *http.Request) (*http.Response, error) {
		*sent = append(*sent, r.URL.String())
		header := http.Header{}
		status := http.StatusOK
		if r.URL.String() == from {
			status = http.StatusTemporaryRedirect
			header.Set("Location", to)
		}
		return &http.Response{StatusCode: status, Header: header, Body: http.NoBody, Request: r}, nil
	}
}

func TestARedirectIsFollowedOnlyToTheConfiguredSchemeHostAndPort(t *testing.T) {
	t.Parallel()
	const secure, plain, custom = "https://gitlab.example.com/api/v4/old", "http://gitlab.example.com/api/v4/old", "https://gitlab.example.com:8443/api/v4/old"
	for _, tc := range []struct {
		name, from, to string
		followed       bool
	}{
		{"relative", secure, "/api/v4/new", true},
		{"absolute", secure, "https://gitlab.example.com/api/v4/new", true},
		{"explicit default port", secure, "https://gitlab.example.com:443/api/v4/new", true},
		{"host in another case", secure, "https://GitLab.Example.com/api/v4/new", true},
		{"same custom port", custom, "https://gitlab.example.com:8443/api/v4/new", true},
		{"another host", secure, "https://elsewhere.example.com/api/v4/new", false},
		{"subdomain", secure, "https://cdn.gitlab.example.com/api/v4/new", false},
		{"host behind user information", secure, "https://gitlab.example.com@elsewhere.example.com/api/v4/new", false},
		{"scheme-relative host", secure, "//elsewhere.example.com/api/v4/new", false},
		{"another port", secure, "https://gitlab.example.com:8443/api/v4/new", false},
		{"custom port dropped", custom, "https://gitlab.example.com/api/v4/new", false},
		{"downgraded scheme", secure, "http://gitlab.example.com/api/v4/new", false},
		{"downgraded scheme on the same port", secure, "http://gitlab.example.com:443/api/v4/new", false},
		{"upgraded scheme", plain, "https://gitlab.example.com/api/v4/new", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sent []string
			req, err := http.NewRequest(http.MethodGet, tc.from, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := Do(&http.Client{Transport: redirecting(tc.from, tc.to, &sent)}, req)
			if tc.followed {
				if err != nil || resp.StatusCode != http.StatusOK || len(sent) != 2 {
					t.Fatalf("answered %v, %v after %v", resp, err, sent)
				}
				return
			}
			if err != ErrRedirect || resp != nil || len(sent) != 1 {
				t.Fatalf("answered %v, %v after %v", resp, err, sent)
			}
		})
	}
}

func TestALaterRedirectIsHeldToTheFirstAddress(t *testing.T) {
	t.Parallel()
	var sent []string
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.URL.String())
		next := "/second"
		if r.URL.Path == next {
			next = "https://elsewhere.example.com/third"
		}
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {next}}, Body: http.NoBody, Request: r}, nil
	})}
	req, _ := http.NewRequest(http.MethodGet, "https://gitlab.example.com/first", nil)
	if _, err := Do(client, req); err != ErrRedirect || len(sent) != 2 {
		t.Fatalf("answered %v after %v", err, sent)
	}
}

func TestTheCallersClientKeepsItsBehaviourAndIsNotChanged(t *testing.T) {
	t.Parallel()
	const from = "https://gitlab.example.com/old"
	refused := errors.New("the caller follows nothing")
	var sent []string
	client := &http.Client{Timeout: time.Minute, Transport: redirecting(from, "/new", &sent), CheckRedirect: func(*http.Request, []*http.Request) error { return refused }}
	req, _ := http.NewRequest(http.MethodGet, from, nil)
	if _, err := Do(client, req); !errors.Is(err, refused) || len(sent) != 1 {
		t.Fatalf("the caller's redirect policy gave %v after %v", err, sent)
	}
	if err := client.CheckRedirect(nil, nil); err != refused {
		t.Fatalf("the caller's redirect policy became %v", err)
	}

	slow := &http.Client{Timeout: 10 * time.Millisecond, Transport: transport(func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Context().Deadline(); !ok {
			return nil, errors.New("the request has no deadline")
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	req, _ = http.NewRequest(http.MethodGet, from, nil)
	if _, err := Do(slow, req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the caller's timeout gave %v", err)
	}

	loop := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.URL.String())
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"/old"}}, Body: http.NoBody, Request: r}, nil
	})}
	sent = nil
	req, _ = http.NewRequest(http.MethodGet, from, nil)
	if _, err := Do(loop, req); err == nil || len(sent) != 10 {
		t.Fatalf("a redirect loop gave %v after %d requests", err, len(sent))
	}
}
