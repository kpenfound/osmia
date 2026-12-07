package state

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
)

func validateRequest(r Request) error {
	if strings.TrimSpace(r.Text) == "" || (len(r.Projects) == 0 && r.NewRepository == nil) {
		return fmt.Errorf("request requires a neutral brief and projects or repository creation")
	}
	seen := map[string]bool{}
	for _, p := range r.Projects {
		if p.Project == "" || p.Repository == "" || p.SettingsRevision < 1 || seen[string(p.Project)] {
			return fmt.Errorf("project selection requires unique registry identities, repositories and pinned settings")
		}
		seen[string(p.Project)] = true
	}
	if r.NewRepository != nil {
		if len(r.Projects) != 0 || r.NewRepository.Owner == "" || r.NewRepository.Name == "" {
			return fmt.Errorf("repository creation requires owner/name and no existing selections")
		}
	}
	if r.Design != nil && (r.Design.Session == "" || r.Design.Project == "" || r.Design.BriefRevision < 1) {
		return fmt.Errorf("design origin requires project, session and brief revision")
	}
	if r.Parent != nil && (r.Parent.Order == "" || (r.Parent.Reason != FollowUp && r.Parent.Reason != LostMachine)) {
		return fmt.Errorf("linked order requires an original and explicit recovery reason")
	}
	return nil
}

func validateEvent(e Event) error {
	if e.ID == "" || e.At.IsZero() {
		return fmt.Errorf("event requires identity and producer timestamp")
	}
	payloads := 0
	for _, set := range []bool{e.Message != nil, e.Wake != nil, e.Receipt != nil, e.Observation != nil, e.Control != nil, e.Retention != nil} {
		if set {
			payloads++
		}
	}
	if payloads != 1 {
		return fmt.Errorf("event requires exactly one payload")
	}
	switch {
	case e.Message != nil:
		m := e.Message
		if m.Conversation == "" || (m.Author != Owner && m.Author != Chef) || strings.TrimSpace(m.Text) == "" {
			return fmt.Errorf("message requires conversation, author and supplied prose")
		}
	case e.Wake != nil:
		if e.Wake.Conversation == "" || strings.TrimSpace(e.Wake.Reason) == "" {
			return fmt.Errorf("wake requires conversation and reason")
		}
	case e.Receipt != nil:
		r := e.Receipt
		if r.Event == "" || r.Conversation == "" || strings.TrimSpace(r.Evidence) == "" {
			return fmt.Errorf("receipt requires accepted event, conversation and evidence")
		}
		switch r.Stage {
		case ReceivedLocally, Submitted, SubmissionUncertain, ProvenNotSubmitted, ResendAuthorized:
		default:
			return fmt.Errorf("unknown delivery stage %q", r.Stage)
		}
	case e.Observation != nil:
		if e.Observation.Kind == "" || e.Observation.Source.Source == "" || e.Observation.Source.ObservedAt.IsZero() {
			return fmt.Errorf("observation requires kind and timestamped source")
		}
		if c := e.Observation.Cost; c != nil {
			if c.Source.Source == "" || c.Source.ObservedAt.IsZero() || c.Helpers == "" || (c.Coverage != Known && c.Coverage != Approximate && c.Coverage != Unavailable) {
				return fmt.Errorf("cost requires timestamped source, coverage and helper coverage")
			}
			if c.USD != nil && (math.IsNaN(*c.USD) || math.IsInf(*c.USD, 0) || *c.USD < 0) {
				return fmt.Errorf("cost must be finite and nonnegative")
			}
			if c.Coverage != Unavailable && c.USD == nil {
				return fmt.Errorf("measured or approximate cost requires an amount")
			}
		}
		if (e.Observation.Kind == TurnStarted || e.Observation.Kind == TurnEnded) && e.Observation.Conversation == "" {
			return fmt.Errorf("turn observation requires its conversation")
		}
	case e.Control != nil:
		if e.Control.Kind == "" || e.Control.Stage == "" {
			return fmt.Errorf("control requires kind and stage")
		}
	case e.Retention != nil:
		if e.Retention.Kind == "" {
			return fmt.Errorf("retention requires kind")
		}
	}
	return nil
}

func validateReferences(ctx context.Context, tx *sql.Tx, order OrderID, e Event) error {
	var conversation ConversationID
	switch {
	case e.Message != nil:
		conversation = e.Message.Conversation
	case e.Wake != nil:
		conversation = e.Wake.Conversation
		if e.Wake.Message != "" {
			target, err := eventIn(ctx, tx, order, e.Wake.Message)
			if err != nil {
				return err
			}
			if target.Message == nil || target.Message.Conversation != conversation {
				return fmt.Errorf("wake must reference a message in the same conversation")
			}
		}
	case e.Receipt != nil:
		conversation = e.Receipt.Conversation
		target, err := eventIn(ctx, tx, order, e.Receipt.Event)
		if err != nil {
			return err
		}
		var original ConversationID
		if target.Message != nil && target.Message.Author == Owner {
			original = target.Message.Conversation
		} else if target.Wake != nil {
			original = target.Wake.Conversation
		} else {
			return fmt.Errorf("receipt must reference an owner message or wake")
		}
		if conversation != original {
			if e.Receipt.Stage == ReceivedLocally || e.Receipt.Stage == ResendAuthorized {
				return fmt.Errorf("local receipt and resend authorization must retain the accepted conversation")
			}
			current := conversation
			for current != original {
				c, err := readJSON[Conversation](tx.QueryRowContext(ctx, "SELECT body FROM conversations WHERE id = ? AND order_id = ?", current, order))
				if err != nil {
					return err
				}
				if c.Replaces == "" {
					return fmt.Errorf("receipt destination requires an owner-chosen replacement of the accepted conversation")
				}
				current = c.Replaces
			}
		}
	case e.Observation != nil:
		conversation = e.Observation.Conversation
	case e.Control != nil:
		if e.Control.Command != "" {
			target, err := eventIn(ctx, tx, order, e.Control.Command)
			if err != nil {
				return err
			}
			if target.Control == nil {
				return fmt.Errorf("control confirmation must reference a control")
			}
		}
	case e.Retention != nil:
		for _, id := range []EventID{e.Retention.FinalTurn, e.Retention.UnpublishedPermission} {
			if id != "" {
				if _, err := eventIn(ctx, tx, order, id); err != nil {
					return err
				}
			}
		}
	}
	if conversation != "" {
		return conversationIn(ctx, tx, order, conversation)
	}
	return nil
}
