package github

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
)

const association = "kitchen-pr-association"
const observed = "kitchen-pr-observed"
const news = "kitchen-pr-news"
const authorized = "kitchen-pr-authorized-news"

func identity(parts ...string) state.EventID {
	return state.EventID(fmt.Sprintf("kitchen-pr:%x", sha256.Sum256([]byte(strings.Join(parts, "\x00")))))
}

func key(repo string, number int) string { return fmt.Sprintf("%s#%d", strings.ToLower(repo), number) }

func repository(raw string) string {
	raw = strings.TrimSuffix(strings.TrimSpace(raw), ".git")
	raw = strings.TrimPrefix(raw, "git@github.com:")
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host != "github.com" || u.User != nil {
			return ""
		}
		raw = strings.Trim(u.Path, "/")
	}
	parts := strings.Split(raw, "/")
	if len(parts) != 2 {
		return ""
	}
	valid := regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	if !valid.MatchString(parts[0]) || !valid.MatchString(parts[1]) || parts[0] == "." || parts[1] == "." || parts[0] == ".." || parts[1] == ".." {
		return ""
	}
	return strings.ToLower(raw)
}

func selection(order state.Order, id Identity) bool {
	if id.Project == "" || id.Number < 1 || repository(id.Repository) == "" {
		return false
	}
	for _, p := range order.Request.Projects {
		if p.Project == id.Project && repository(p.Repository) == repository(id.Repository) {
			return true
		}
	}
	return false
}

func (o Observer) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func (o Observer) append(ctx context.Context, order state.OrderID, event state.Event) (state.Entry, error) {
	entries, err := o.Store.Entries(ctx, order, 0)
	if err != nil {
		return state.Entry{}, err
	}
	for _, e := range entries {
		if e.Event.ID == event.ID {
			return e, nil
		}
	}
	event.At = o.now()
	if event.Observation != nil {
		event.Observation.Source.ObservedAt = event.At
	}
	return o.Store.Append(ctx, order, event)
}

func factEvent(id state.EventID, kind string, fact state.PullRequestFact) state.Event {
	return state.Event{ID: id, Observation: &state.ExecutionObservation{Kind: state.ObservationKind(kind), PullRequest: &fact, Source: state.Provenance{Source: "github-observer"}}}
}

func reduce(entries []state.Entry) View {
	out := View{Pulls: []state.PullRequestFact{}, News: []state.Entry{}, Notice: "Associations and remote facts are observations. Missing evidence remains unknown. Only the owner merges or resolves attempts; PR opening, readiness and review prose do not finish an order."}
	facts := map[string]state.PullRequestFact{}
	for _, e := range entries {
		obs := e.Event.Observation
		if obs == nil {
			continue
		}
		switch string(obs.Kind) {
		case association, observed:
			if obs.PullRequest != nil {
				facts[key(obs.PullRequest.Repository, obs.PullRequest.Number)] = *obs.PullRequest
			}
		case news, authorized:
			out.News = append(out.News, e)
		}
	}
	for _, fact := range facts {
		out.Pulls = append(out.Pulls, fact)
		if fact.Detached {
			continue
		}
		if !fact.Confirmed || fact.Uncertainty != "" || fact.Details == nil {
			out.Uncertain++
		}
		if fact.Confirmed && fact.State != "merged" && fact.State != "closed" {
			out.Unresolved++
		}
	}
	sort.Slice(out.Pulls, func(i, j int) bool {
		return key(out.Pulls[i].Repository, out.Pulls[i].Number) < key(out.Pulls[j].Repository, out.Pulls[j].Number)
	})
	return out
}

// View reads durable association, uncertainty and resolution facts without polling GitHub.
func (o Observer) View(ctx context.Context, id state.OrderID) (View, error) {
	if _, err := o.Store.Order(ctx, id); err != nil {
		return View{}, err
	}
	entries, err := o.Store.Entries(ctx, id, 0)
	if err != nil {
		return View{}, err
	}
	return reduce(entries), nil
}

func (o Observer) pin(ctx context.Context, id state.OrderID, operation string, input any) error {
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	return o.Store.PinSubmission(ctx, state.OperationID(identity(string(id), operation, "operation")), data, data)
}

// Change records explicit owner association decisions and preserves superseded history.
func (o Observer) Change(ctx context.Context, id state.OrderID, change Change) (View, error) {
	if change.Operation == "" || strings.TrimSpace(change.Reason) == "" {
		return View{}, ErrValidation
	}
	order, err := o.Store.Order(ctx, id)
	if err != nil {
		return View{}, err
	}
	if !selection(order, change.Pull) || (change.Replaces != nil && (!selection(order, *change.Replaces) || change.Detach || key(change.Pull.Repository, change.Pull.Number) == key(change.Replaces.Repository, change.Replaces.Number))) {
		return View{}, ErrValidation
	}
	lock, err := localstate.Open(o.Directory, "pr:"+string(id))
	if err != nil {
		return View{}, err
	}
	defer lock.Close()
	if err := o.pin(ctx, id, change.Operation, change); err != nil {
		return View{}, err
	}
	apply := func(target Identity, detached bool, suffix string) error {
		view, err := o.View(ctx, id)
		if err != nil {
			return err
		}
		fact := state.PullRequestFact{Project: target.Project, Repository: repository(target.Repository), Number: target.Number}
		for _, prior := range view.Pulls {
			if key(prior.Repository, prior.Number) == key(fact.Repository, fact.Number) {
				fact = prior
			}
		}
		fact.Project = target.Project
		fact.Confirmed, fact.Detached = !detached, detached
		fact.Association = state.Provenance{Source: "owner: " + change.Reason, Revision: change.Operation, ObservedAt: o.now()}
		fact.Uncertainty = ""
		if fact.Details == nil {
			fact.Uncertainty = "Remote PR identity and head have not been observed"
		}
		_, err = o.append(ctx, id, factEvent(identity(string(id), change.Operation, suffix), association, fact))
		return err
	}
	if change.Replaces != nil {
		if err := apply(*change.Replaces, true, "replaced"); err != nil {
			return View{}, err
		}
	}
	if err := apply(change.Pull, change.Detach, "changed"); err != nil {
		return View{}, err
	}
	return o.View(ctx, id)
}

var pullURL = regexp.MustCompile(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([0-9]+)\b`)

func (o Observer) discover(ctx context.Context, order state.Order) error {
	entries, err := o.Store.Entries(ctx, order.ID, 0)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for _, fact := range reduce(entries).Pulls {
		existing[key(fact.Repository, fact.Number)] = true
	}
	suggest := func(fact state.PullRequestFact, source string, entry state.Entry) error {
		fact.Repository = repository(fact.Repository)
		if !selection(order, Identity{fact.Project, fact.Repository, fact.Number}) || existing[key(fact.Repository, fact.Number)] {
			return nil
		}
		fact.Confirmed, fact.Detached, fact.Details, fact.Authorization = false, false, nil, nil
		original := fact.Association
		fact.Association = state.Provenance{Source: source, Revision: string(entry.Event.ID), ObservedAt: entry.Event.At}
		if original.Source != "" {
			fact.Association.Source += ": " + original.Source
			fact.Association.Revision = original.Revision
			fact.Association.Artifact = original.Artifact
		}
		fact.Uncertainty = "Suggested association; owner confirmation required"
		fact.ObservedAt = entry.Event.At
		_, err := o.append(ctx, order.ID, factEvent(identity(string(order.ID), "suggest", key(fact.Repository, fact.Number)), association, fact))
		existing[key(fact.Repository, fact.Number)] = true
		return err
	}
	for _, e := range entries {
		text := ""
		if obs := e.Event.Observation; obs != nil {
			if strings.HasPrefix(string(obs.Kind), "kitchen-pr-") {
				continue
			}
			text = obs.Text
			if obs.PullRequest != nil {
				if err := suggest(*obs.PullRequest, "clone/output observation", e); err != nil {
					return err
				}
			}
		}
		if e.Event.Message != nil && e.Event.Message.Author == state.Chef {
			text = e.Event.Message.Text
		}
		for _, match := range pullURL.FindAllStringSubmatch(text, -1) {
			number, _ := strconv.Atoi(match[2])
			for _, p := range order.Request.Projects {
				if repository(p.Repository) == strings.ToLower(match[1]) {
					if err := suggest(state.PullRequestFact{Project: p.Project, Repository: match[1], Number: number}, "output URL; ownership unverified", e); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (o Observer) wake(ctx context.Context, order state.OrderID, event state.Entry, suffix string) error {
	view, err := o.Store.View(ctx, order)
	if err != nil {
		return err
	}
	_, err = o.append(ctx, order, state.Event{ID: identity(string(order), string(event.Event.ID), suffix), Wake: &state.Wake{Conversation: view.Conversations[len(view.Conversations)-1].ID, Reason: event.Event.Observation.Text}})
	return err
}

// Forward accepts explicit owner forwarding even when automatic review authority is absent.
func (o Observer) Forward(ctx context.Context, id state.OrderID, request Forward) (View, error) {
	if request.Operation == "" || request.News == "" {
		return View{}, ErrValidation
	}
	lock, err := localstate.Open(o.Directory, "pr:"+string(id))
	if err != nil {
		return View{}, err
	}
	defer lock.Close()
	view, err := o.View(ctx, id)
	if err != nil {
		return View{}, err
	}
	for _, e := range view.News {
		if e.Event.ID != request.News {
			continue
		}
		if err := o.pin(ctx, id, request.Operation, request); err != nil {
			return View{}, err
		}
		if err := o.wake(ctx, id, e, "owner-forward:"+request.Operation); err != nil {
			return View{}, err
		}
		if o.Deliver != nil {
			if err := o.Deliver(ctx, id); err != nil {
				return View{}, err
			}
		}
		return o.View(ctx, id)
	}
	return View{}, state.ErrNotFound
}

func (o Observer) emit(ctx context.Context, id state.OrderID, fact state.PullRequestFact, event, head, text string, automatic bool) error {
	kind := news
	if automatic {
		kind = authorized
	}
	reference := state.PullRequestFact{Project: fact.Project, Repository: fact.Repository, Number: fact.Number, Head: head, State: fact.State, ObservedAt: fact.ObservedAt, Confirmed: fact.Confirmed, Association: fact.Association}
	_, err := o.append(ctx, id, state.Event{ID: identity(string(id), key(fact.Repository, fact.Number), head, event, kind), Observation: &state.ExecutionObservation{PullRequest: &reference, Kind: state.ObservationKind(kind), Text: fmt.Sprintf("%s#%d: %s", fact.Repository, fact.Number, text), Source: state.Provenance{Source: "github", Revision: head, Artifact: event}}})
	return err
}

// Poll discovers suggestions and observes associated PRs through the configured GitHub and capacity seams.
func (o Observer) Poll(ctx context.Context, id state.OrderID) (View, error) {
	lock, err := localstate.Open(o.Directory, "pr:"+string(id))
	if err != nil {
		return View{}, err
	}
	defer lock.Close()
	order, err := o.Store.Order(ctx, id)
	if err != nil {
		return View{}, err
	}
	if err := o.discover(ctx, order); err != nil {
		return View{}, err
	}
	view, err := o.View(ctx, id)
	if err != nil {
		return View{}, err
	}
	for _, fact := range view.Pulls {
		if fact.Detached {
			continue
		}
		if err := o.pollPull(ctx, id, fact); err != nil {
			return View{}, err
		}
	}
	view, err = o.View(ctx, id)
	if err != nil {
		return View{}, err
	}
	current := map[string]state.PullRequestFact{}
	for _, fact := range view.Pulls {
		current[key(fact.Repository, fact.Number)] = fact
	}
	for _, e := range view.News {
		if string(e.Event.Observation.Kind) == authorized {
			reference := e.Event.Observation.PullRequest
			if reference == nil {
				continue
			}
			fact := current[key(reference.Repository, reference.Number)]
			if !fact.Confirmed || fact.Detached || (reference.Head != "" && reference.Head != fact.Head) {
				continue
			}
			if err := o.wake(ctx, id, e, "automatic"); err != nil {
				return View{}, err
			}
		}
	}
	if o.Deliver != nil {
		if err := o.Deliver(ctx, id); err != nil {
			return View{}, err
		}
	}
	return o.View(ctx, id)
}
