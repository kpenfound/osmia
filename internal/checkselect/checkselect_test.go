package checkselect

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/agentcore/jev/systemone"
)

func TestCandidatesCollapseTheLargestCollections(t *testing.T) {
	t.Parallel()
	tests := "dag+check://go/packages/tests/test"
	stale := "dag+check://go/packages/generate/stale"
	release := "dag+check://release/version"
	links := []string{release, stale + "?go-package=a", stale + "?go-package=b", tests + "?go-package=b&go-test=TestX", tests + "?go-package=b&go-test=TestY"}
	for i := range 5 {
		links = append(links, fmt.Sprintf("%s?go-package=a&go-test=Test%d", tests, i))
	}
	for _, c := range []struct {
		limit int
		want  []string
	}{
		{10, slices.Sorted(slices.Values(links))},
		{7, []string{stale + "?go-package=a", stale + "?go-package=b", tests + "?go-package=a", tests + "?go-package=b&go-test=TestX", tests + "?go-package=b&go-test=TestY", release}},
		{5, []string{stale + "?go-package=a", stale + "?go-package=b", tests + "?go-package=a", tests + "?go-package=b", release}},
	} {
		got, ok := Candidates(links, c.limit)
		if !ok || !slices.Equal(got, c.want) {
			t.Fatalf("limit %d: %q %t, want %q", c.limit, got, ok, c.want)
		}
	}
	for _, limit := range []int{4, 3, 2} {
		if got, ok := Candidates(links, limit); ok {
			t.Fatalf("limit %d: links narrowed to roots: %q", limit, got)
		}
	}
	for link, want := range map[string]string{tests + "?go-package=a&go-test=T": tests + "?go-package=a", tests + "?go-package=a": tests, tests: ""} {
		if got, _ := parentLink(link); got != want {
			t.Fatalf("parent of %s is %q, want %q", link, got, want)
		}
	}
}

func TestStageBudgetsIncludeStateAndQuestionText(t *testing.T) {
	t.Parallel()
	request := func(size int) systemone.Request {
		return Request(map[string]any{"process": strings.Repeat("a", size)}, []string{"dag+check://test"}, nil)
	}
	base := request(0)
	state, _ := json.Marshal(base.State)
	questions, _ := json.Marshal(base.Questions)
	overhead := len(state) + len(questions)
	for _, tc := range []struct {
		size                int
		enabled, fits, long bool
	}{
		{32_000, false, true, false},
		{32_001, false, false, false},
		{32_000, true, true, false},
		{32_001, true, true, true},
		{262_000, true, true, true},
		{262_001, true, false, false},
	} {
		batches, _, err := Batches(request(tc.size-overhead), "model", tc.enabled)
		if (err == nil) != tc.fits || tc.fits && (len(batches) != 1 || batches[0].Long != tc.long) {
			t.Fatalf("size %+v: got %d batches, %v", tc, len(batches), err)
		}
	}
}

func TestLinksReadsAListing(t *testing.T) {
	t.Parallel()
	output := "Loading modules\n  dag+check://go/packages/tests/test?go-package=a  \nnot a link\ndag+check://release/version\n"
	if got, want := Links(output), []string{"dag+check://go/packages/tests/test?go-package=a", "dag+check://release/version"}; !slices.Equal(got, want) {
		t.Fatalf("links %q, want %q", got, want)
	}
}

func TestSelectedAppliesTheThreshold(t *testing.T) {
	t.Parallel()
	candidates := []string{"dag+check://a", "dag+check://b", "dag+check://c", "dag+check://d"}
	request := Request(map[string]any{"changed_files": "- a.go (+1 -0)\n"}, candidates, nil)
	if err := request.Validate(); err != nil || len(request.Questions) != len(candidates) {
		t.Fatalf("request %+v: %v", request, err)
	}
	for i, link := range candidates {
		if q := request.Questions[Question(i)]; q.Kind != systemone.KindNoul || !strings.Contains(q.Instructions.(map[string]any)["stage"].(string), "`"+link+"`?") {
			t.Fatalf("question %d %+v does not ask about %s", i, q, link)
		}
	}
	response := systemone.Response{Answers: map[string]systemone.Answer{
		Question(0): {Kind: systemone.KindNoul, Noul: 0.9},
		Question(1): {Kind: systemone.KindNoul, Noul: 0.5},
		Question(2): {Kind: systemone.KindNoul, Noul: 0.29},
	}}
	if got, want := Selected(response, candidates, 0.5), candidates[:2]; !slices.Equal(got, want) {
		t.Fatalf("selected %q, want %q", got, want)
	}
	if got := Selected(response, candidates, 0.95); got != nil {
		t.Fatalf("selected %q above every answer", got)
	}
}

func TestFallbackPicksRankScoredCandidatesStably(t *testing.T) {
	t.Parallel()
	candidates := []string{"a", "b", "c", "d", "e"}
	r := systemone.Response{Answers: map[string]systemone.Answer{
		Question(0): {Kind: systemone.KindNoul, Noul: .1},
		Question(1): {Kind: systemone.KindNoul, Noul: .4},
		Question(2): {Kind: systemone.KindNoul, Noul: .4},
		Question(3): {Kind: systemone.KindChoice},
	}}
	for range 20 {
		for _, tc := range []struct {
			count int
			want  []string
		}{{0, nil}, {1, []string{"b"}}, {2, []string{"b", "c"}}, {9, []string{"b", "c", "a"}}} {
			if got := FallbackPicks(r, candidates, tc.count); !slices.Equal(got, tc.want) {
				t.Fatalf("%d: %v, want %v", tc.count, got, tc.want)
			}
		}
	}
	if got := FallbackPicks(systemone.Response{}, candidates, 2); len(got) != 0 {
		t.Fatalf("unscored picks: %v", got)
	}
}
