package attention

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kpenfound/osmia/internal/kitchen/localstate"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/pulls"
)

// Controller persists reads, subscriptions and event decisions across reconnects and restarts.
type Controller struct {
	Directory         string
	Store             *state.Store
	Now               func() time.Time
	WebhookConfigured bool
	Signals           func(context.Context, state.Order) ([]Signal, error)
}

type orderRecord struct {
	Muted      bool
	Through    int64
	Reads      map[state.EventID]bool
	Responses  []Response
	Events     []Event
	Blocks     map[string]string
	Conditions map[string]string
	Evidence   map[state.EventID]bool
	Generation int64
	PRs        map[string]string
}

type record struct {
	Subscription Subscription
	Orders       map[state.OrderID]*orderRecord
}

func (c Controller) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

func (c Controller) update(ctx context.Context, kitchen state.KitchenID, change func(*record, *localstate.File) error) error {
	if _, err := c.Store.Kitchen(ctx, kitchen); err != nil {
		return err
	}
	f, err := localstate.Open(filepath.Join(c.Directory, "attention"), string(kitchen))
	if err != nil {
		return err
	}
	defer f.Close()
	r := record{Orders: map[state.OrderID]*orderRecord{}}
	if err := f.Load(&r); err != nil {
		return err
	}
	orders, err := c.Store.Orders(ctx, kitchen)
	if err != nil {
		return err
	}
	for _, order := range orders {
		o := r.Orders[order.ID]
		if o == nil {
			o = &orderRecord{Reads: map[state.EventID]bool{}, Blocks: map[string]string{}, Responses: []Response{}, Events: []Event{}, Conditions: map[string]string{}, PRs: map[string]string{}}
			r.Orders[order.ID] = o
		}
		if o.Evidence == nil {
			o.Evidence = map[state.EventID]bool{}
		}
		entries, err := c.Store.Entries(ctx, order.ID, o.Through)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := c.observe(&r, o, entry, order.Conversation); err != nil {
				return err
			}
			o.Through = entry.Sequence
		}
		if c.Signals != nil {
			signals, err := c.Signals(ctx, order)
			if err != nil {
				return err
			}
			active := map[string]string{}
			for _, signal := range signals {
				active[signal.Key] = signal.Reason
				if o.Blocks[signal.Key] == signal.Reason {
					continue
				}
				o.Generation++
				c.add(&r, o, Event{ID: state.EventID(fmt.Sprintf("attention:%s:%d", order.ID, o.Generation)), Kind: "operational-block", At: c.now(), Reason: signal.Reason})
			}
			o.Blocks = active
		}
	}
	if err := change(&r, f); err != nil {
		return err
	}
	return f.Save(r)
}

func (c Controller) add(r *record, o *orderRecord, e Event) {
	e.InApp = !o.Muted
	e.Webhook = "skipped"
	if e.InApp && r.Subscription.Webhook && c.WebhookConfigured {
		e.Webhook = "pending"
	}
	o.Events = append(o.Events, e)
}

func (c Controller) observe(r *record, o *orderRecord, entry state.Entry, original state.ConversationID) error {
	e := entry.Event
	conversation := original
	response := false
	if m := e.Message; m != nil && m.Author == state.Chef {
		conversation, response = m.Conversation, true
	}
	if ob := e.Observation; ob != nil && ob.Kind == state.TurnEnded {
		if ob.Conversation != "" {
			conversation = ob.Conversation
		}
		response = true
		c.add(r, o, Event{ID: e.ID, Sequence: entry.Sequence, Kind: "turn-ended", At: e.At, Reason: ob.Error})
	}
	if response {
		o.Responses = append(o.Responses, Response{Event: e.ID, Sequence: entry.Sequence, Conversation: conversation, At: e.At})
	}
	key, reason := "", ""
	if ob := e.Observation; ob != nil {
		switch ob.Kind {
		case "execution-uncertain":
			key, reason = "execution", ExecutionRepair
		case state.TurnStarted, state.TurnEnded:
			key = "execution"
		}
	}
	if receipt := e.Receipt; receipt != nil {
		key = "delivery:" + string(receipt.Event)
		if receipt.Stage == state.SubmissionUncertain {
			reason = receipt.Evidence
		}
	}
	if ctl := e.Control; ctl != nil && ctl.Stage == "uncertain" {
		key, reason = "control:"+string(ctl.Command), ctl.Reason
	}
	if retention := e.Retention; retention != nil {
		key = "cleanup"
		switch retention.Kind {
		case "deferred", "permission-required", "cleanup-interrupted":
			reason = retention.Reason
		case "repair", "removed", "unpublished-permission":
		default:
			key = ""
		}
	}
	if key != "" {
		if reason != "" && o.Conditions[key] != reason {
			c.add(r, o, Event{ID: e.ID, Sequence: entry.Sequence, Kind: "operational-block", At: e.At, Reason: reason})
		}
		o.Conditions[key] = reason
	}
	if ob := e.Observation; ob != nil && ob.Kind == "kitchen-pr-observed" && ob.PullRequest != nil {
		version, err := pullVersion(*ob.PullRequest)
		if err != nil {
			return err
		}
		key := fmt.Sprintf("%s#%d", ob.PullRequest.Repository, ob.PullRequest.Number)
		if o.PRs[key] != version && r.Subscription.PREvents {
			c.add(r, o, Event{ID: e.ID, Sequence: entry.Sequence, Kind: "pr-event", At: e.At, Reason: key + " observed facts changed"})
		}
		o.PRs[key] = version
	}
	if ob := e.Observation; ob != nil && r.Subscription.PREvents {
		switch ob.Kind {
		case "kitchen-pr-association", "kitchen-pr-news", "kitchen-pr-authorized-news":
			c.add(r, o, Event{ID: e.ID, Sequence: entry.Sequence, Kind: "pr-event", At: e.At, Reason: ob.Text})
		}
	}
	return nil
}

func pullVersion(fact state.PullRequestFact) (string, error) {
	fact.ObservedAt, fact.Association.ObservedAt = time.Time{}, time.Time{}
	if fact.Details != nil {
		details := *fact.Details
		details.Checks = slices.Clone(details.Checks)
		details.Comments = slices.Clone(details.Comments)
		slices.SortFunc(details.Checks, func(a, b pulls.Check) int { return strings.Compare(a.ID, b.ID) })
		slices.SortFunc(details.Comments, func(a, b pulls.Comment) int { return strings.Compare(a.ID, b.ID) })
		fact.Details = &details
	}
	body, err := json.Marshal(fact)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(body)), nil
}

func view(id state.OrderID, o *orderRecord) View {
	out := View{Order: id, Muted: o.Muted, Responses: slices.Clone(o.Responses), Events: slices.Clone(o.Events)}
	contiguous := true
	for i := range out.Responses {
		response := &out.Responses[i]
		response.Read = o.Reads[response.Event]
		if !response.Read {
			out.Unread++
			contiguous = false
		}
		if contiguous {
			out.ReadThrough = response.Sequence
		}
	}
	return out
}

func (c Controller) order(ctx context.Context, id state.OrderID, change func(*orderRecord) error) (View, error) {
	order, err := c.Store.Order(ctx, id)
	if err != nil {
		return View{}, err
	}
	var out View
	err = c.update(ctx, order.Kitchen, func(r *record, _ *localstate.File) error {
		o := r.Orders[id]
		if err := change(o); err != nil {
			return err
		}
		out = view(id, o)
		return nil
	})
	return out, err
}

// View reads attention without acknowledging any response.
func (c Controller) View(ctx context.Context, id state.OrderID) (View, error) {
	return c.order(ctx, id, func(*orderRecord) error { return nil })
}

// MarkRead acknowledges only named response events; older gaps remain unread.
func (c Controller) MarkRead(ctx context.Context, id state.OrderID, read Read) (View, error) {
	return c.order(ctx, id, func(o *orderRecord) error {
		for _, id := range read.Events {
			if !slices.ContainsFunc(o.Responses, func(r Response) bool { return r.Event == id }) {
				return ErrValidation
			}
		}
		for _, id := range read.Events {
			o.Reads[id] = true
		}
		return nil
	})
}

// SetMute consumes prior events before changing future emission and suppresses queued alerts.
func (c Controller) SetMute(ctx context.Context, id state.OrderID, mute Mute) (View, error) {
	return c.order(ctx, id, func(o *orderRecord) error {
		o.Muted = mute.Muted
		if mute.Muted {
			suppress(o)
		}
		return nil
	})
}

func suppress(o *orderRecord) {
	for i := range o.Events {
		if o.Events[i].Webhook == "pending" {
			o.Events[i].Webhook = "suppressed"
		}
	}
}

// Subscription reads the kitchen's off-by-default webhook and PR preferences.
func (c Controller) Subscription(ctx context.Context, id state.KitchenID) (Subscription, error) {
	var out Subscription
	err := c.update(ctx, id, func(r *record, _ *localstate.File) error { out = r.Subscription; return nil })
	return out, err
}

// Subscribe changes future emission after consuming all already accepted events.
func (c Controller) Subscribe(ctx context.Context, id state.KitchenID, subscription Subscription) (Subscription, error) {
	err := c.update(ctx, id, func(r *record, _ *localstate.File) error {
		r.Subscription = subscription
		for _, o := range r.Orders {
			for i := range o.Events {
				e := &o.Events[i]
				if e.Webhook == "pending" && (!subscription.Webhook || e.Kind == "pr-event" && !subscription.PREvents) {
					e.Webhook = "suppressed"
				}
			}
		}
		return nil
	})
	return subscription, err
}

// Report records or clears an explicit operational block from its owning controller.
func (c Controller) Report(ctx context.Context, id state.OrderID, key, reason string) error {
	return c.report(ctx, id, key, reason, "")
}

// ReportEvidence consumes operational evidence once, independently of the current block.
func (c Controller) ReportEvidence(ctx context.Context, id state.OrderID, key, reason string, evidence state.EventID) error {
	return c.report(ctx, id, key, reason, evidence)
}

func (c Controller) report(ctx context.Context, id state.OrderID, key, reason string, evidence state.EventID) error {
	order, err := c.Store.Order(ctx, id)
	if err != nil {
		return err
	}
	return c.update(ctx, order.Kitchen, func(r *record, _ *localstate.File) error {
		o := r.Orders[id]
		if evidence != "" {
			if o.Evidence[evidence] {
				return nil
			}
			o.Evidence[evidence] = true
		}
		if reason == "" {
			delete(o.Conditions, key)
			return nil
		}
		if o.Conditions[key] != reason {
			if evidence == "" {
				o.Generation++
				evidence = state.EventID(fmt.Sprintf("attention:%s:%d", id, o.Generation))
			}
			c.add(r, o, Event{ID: evidence, Kind: "operational-block", At: c.now(), Reason: reason})
		}
		o.Conditions[key] = reason
		return nil
	})
}

// Deliver attempts pending events once, durably claiming before posting to the existing channel.
// An interrupted or failed attempt remains visible and is never replayed on reconnect.
func (c Controller) Deliver(ctx context.Context, id state.KitchenID, post func(context.Context, state.OrderID, Event) error) error {
	return c.update(ctx, id, func(r *record, f *localstate.File) error {
		for order, o := range r.Orders {
			for i := range o.Events {
				e := &o.Events[i]
				if e.Webhook != "pending" {
					continue
				}
				if o.Muted || !r.Subscription.Webhook || !c.WebhookConfigured {
					e.Webhook = "suppressed"
					continue
				}
				e.Webhook = "attempted"
				if err := f.Save(r); err != nil {
					return err
				}
				if err := post(ctx, order, *e); err != nil {
					e.Webhook, e.Error = "failed", "Webhook attempt failed; delivery may be uncertain."
				} else {
					e.Webhook = "sent"
				}
			}
		}
		return nil
	})
}
