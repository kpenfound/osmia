package trace

import "testing"

func TestOwnPullRequestResolutionRequiresDeliveredCurrentMerge(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, state, outcome string
		publication          int
		resolution           string
	}{
		{"assembled merged", "assembled", "merged", 7, "unresolved"},
		{"delivered merged", "delivered", "merged", 7, "merged"},
		{"unclassified merge", "delivered", "merged", 7, "unresolved"},
		{"delivered closed", "delivered", "closed", 7, "unresolved"},
		{"delivered older merge", "delivered", "merged", 8, "unresolved"},
	} {
		t.Run(c.name, func(t *testing.T) {
			publication := "{\"status\":\"opened\",\"pull_request\":7}"
			if c.publication == 8 {
				publication = "{\"status\":\"opened\",\"pull_request\":8}"
			}
			outcome := "{\"pull_request\":7,\"outcome\":\"" + c.outcome + "\",\"merge_commit\":\"merged-commit\"}"
			docs := []Document{
				{Header: Header{ID: "final-publication", Revision: 1}, Content: publication},
				{Header: Header{ID: "own-pull-request-outcome", Revision: 1}, Content: outcome},
			}
			if c.name != "unclassified merge" {
				_, work, err := OwnPullRequestEvidenceKeys(docs)
				if err != nil {
					t.Fatal(err)
				}
				docs[1].Cause = work + "-covered"
			}
			evidence, err := MemberResolutionFrom(docs)
			if err != nil {
				t.Fatal(err)
			}
			if got := evidence.Resolution(c.state); got != c.resolution {
				t.Fatalf("resolution %s, want %s", got, c.resolution)
			}
		})
	}
}
