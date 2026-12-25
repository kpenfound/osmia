package redact

import (
	"strings"
	"testing"
)

func TestSecretsRedactsCredentialURLsAndCallerSecrets(t *testing.T) {
	t.Parallel()
	got := Secrets("push https://x-access-token:hunter2@github.com/acme/widgets.git; key=mysecret", "mysecret")
	if strings.Contains(got, "hunter2") || strings.Contains(got, "mysecret") {
		t.Fatalf("leaked a secret: %q", got)
	}
}

func TestKnownSecretsIncludesRegisteredValues(t *testing.T) {
	const secret = "registered-under-a-custom-name"
	for _, known := range KnownSecrets() {
		if known == secret {
			t.Fatalf("secret already known before Register: %v", KnownSecrets())
		}
	}
	Register(secret)
	found := false
	for _, known := range KnownSecrets() {
		if known == secret {
			found = true
		}
	}
	if !found {
		t.Fatalf("KnownSecrets did not include the registered secret: %v", KnownSecrets())
	}
	if got := Secrets("the value is "+secret, KnownSecrets()...); strings.Contains(got, secret) {
		t.Fatalf("a registered secret was not redacted: %q", got)
	}
}

func TestRegisterIgnoresAnEmptySecret(t *testing.T) {
	before := len(KnownSecrets())
	Register("")
	if got := len(KnownSecrets()); got != before {
		t.Fatalf("registering an empty secret changed KnownSecrets: %d, want %d", got, before)
	}
}

func TestScrubRedactsCallerSecretsAndSecretShapedValues(t *testing.T) {
	t.Parallel()
	const secret = "a-secret-the-service-was-given"
	in := "known " + secret + "\nghp_abcdefghijklmnopqrstuvwxyz0123456789\nAuthorization: Bearer abcdef0123456789\npassword=hunter22\nclone https://user:pw@example.com/r.git\nplain text"
	got := Scrub(in, secret)
	for _, leaked := range []string{secret, "ghp_abcdefghijklmnopqrstuvwxyz0123456789", "abcdef0123456789", "hunter22", "user:pw"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("%q survived: %q", leaked, got)
		}
	}
	if !strings.Contains(got, "plain text") || !strings.Contains(got, Marker) {
		t.Fatalf("scrubbed text %q", got)
	}
}

func bareTokensRedacted(s string) string {
	for _, rule := range ShapedRules[:TokenRules] {
		s = rule.Re.ReplaceAllString(s, rule.Repl)
	}
	return s
}

func TestTheFirstTokenRulesHideEveryBareToken(t *testing.T) {
	t.Parallel()
	const body = "Zq3_x-7KpW9sLm2VtR5y"
	const jwt = "eyJ" + "hbGciOiJSUzI1NiJ9." + "eyJ" + "zdWIiOiJqb2IifQ." + "c2lnbmF0dXJl-_x"
	tokens := map[string]string{
		"github":            "ghp" + "_abcdefghijklmnopqrst",
		"github fine":       "github" + "_pat_abcdefghijklmnopqrst",
		"api key":           "sk" + "-abcdefghijklmnop",
		"json web token":    jwt,
		"aws":               "AKIA" + "ABCDEFGHIJKLMNOP",
		"gitlab routable":   "glpat" + "-" + body + "AbCdEf.01.0z1a2b3c4",
		"gitlab job jwt":    "glcbt" + "-" + jwt,
		"gitlab holding sk": "glpat" + "-Zq3-sk-abcdefghijklmnop.01.0z1a2b3c4",
		"gitlab shortest":   "glpat" + "-abcdefghijklmnop",
	}
	for _, prefix := range []string{"glpat", "gloas", "gldt", "glrt", "glrtr", "glcbt", "gljsrt", "glptt", "glft", "glimt", "glagent", "glwt", "glsoat", "glffct", "glhcat"} {
		tokens[prefix] = prefix + "-" + body
	}
	for name, token := range tokens {
		for in, want := range map[string]string{
			token:                         Marker,
			"left in " + token + ".":      "left in " + Marker + ".",
			"see " + token + ". Then go.": "see " + Marker + ". Then go.",
			"('" + token + "', 1)":        "('" + Marker + "', 1)",
		} {
			if got := bareTokensRedacted(in); got != want {
				t.Errorf("%s: the token rules left %q of %q, want %q", name, got, in, want)
			}
			if got := Scrub(in); got != want {
				t.Errorf("%s: Scrub left %q of %q, want %q", name, got, in, want)
			}
		}
	}
	for _, token := range []string{tokens["glpat"], tokens["gitlab routable"], tokens["gldt"]} {
		if got, want := bareTokensRedacted("acme-"+token+" end"), "acme-"+Marker+" end"; got != want {
			t.Errorf("a token with an instance prefix became %q, want %q", got, want)
		}
	}
	for _, rule := range ShapedRules[TokenRules:] {
		for name, token := range tokens {
			if rule.Re.MatchString(token) {
				t.Errorf("%s: %s matches a bare token but is not among the first %d rules", name, rule.Re, TokenRules)
			}
		}
	}
}

func TestScrubHidesTheValuesOfGitLabHeadersAndParameters(t *testing.T) {
	t.Parallel()
	const value = "custom+format/42"
	for in, want := range map[string]string{
		"PRIVATE-TOKEN: " + value:                        "PRIVATE-TOKEN: " + Marker,
		"private-token:" + value + "\nnext line":         "private-token:" + Marker + "\nnext line",
		"Private-Token = " + value:                       "Private-Token = " + Marker,
		"JOB-TOKEN: " + value:                            "JOB-TOKEN: " + Marker,
		"Job-Token: " + value + ", more":                 "Job-Token: " + Marker + ", more",
		"DEPLOY-TOKEN: " + value:                         "DEPLOY-TOKEN: " + Marker,
		"deploy-token: \"" + value + "\"":                "deploy-token: " + Marker + "\"",
		"GET /api/v4/user?private_token=" + value + "&a": "GET /api/v4/user?private_token=" + Marker + "&a",
		"PRIVATE_TOKEN=" + value + " next":               "PRIVATE_TOKEN=" + Marker + " next",
		"?ref=main&job_token=" + value:                   "?ref=main&job_token=" + Marker,
	} {
		if got := Scrub(in); got != want {
			t.Errorf("Scrub(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrubHidesTheHostTokensOfTheEnvironment(t *testing.T) {
	for _, name := range []string{"GITHUB_TOKEN", "GITLAB_TOKEN"} {
		value := "unregistered value of " + name
		t.Setenv(name, value)
		if got := Scrub("read " + value + " here"); got != "read "+Marker+" here" {
			t.Errorf("the value of %s was scrubbed to %q", name, got)
		}
	}
}

func TestScrubLeavesTextThatOnlyResemblesACredential(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"global-configuration-defaults",
		"glossary-of-configuration-terms",
		"tokens start with glpat- or gldt-, then the value",
		"glpat-<your-access-token-here>",
		"glpat-too-short",
		"myglpat-abcdefghijklmnopqrst",
		"GLPAT-abcdefghijklmnopqrst",
		"the private-token header and the job-token header",
		"private_token and job_token are parameters",
		"job_token: permissions of the pipeline",
		"MY_PRIVATE_TOKEN=kept",
		"ghp_short",
	} {
		if got := Scrub(text); got != text {
			t.Errorf("Scrub(%q) = %q, want it unchanged", text, got)
		}
	}
}
