package flow

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
)

type budgetLimits struct {
	usd, hours float64
}

func (f *Factory) effectiveBudget(d WorkstreamData) budgetLimits {
	limits := budgetLimits{d.BudgetUSD, d.BudgetHours}
	if d.Started.IsZero() {
		usd, hours := f.Budget(d.Direct)
		if limits.usd == 0 && !d.UnlimitedUSD {
			limits.usd = usd
		}
		if limits.hours == 0 && !d.UnlimitedHours {
			limits.hours = hours
		}
	}
	return limits
}

func dollars(usd float64) string {
	s := strconv.FormatFloat(usd, 'f', -1, 64)
	if _, fraction, _ := strings.Cut(s, "."); len(fraction) < 2 {
		s = fmt.Sprintf("%.2f", usd)
	}
	return s + " USD"
}

func (limits budgetLimits) String() string {
	hours, cost := "unlimited run time", "unlimited cost"
	if limits.hours > 0 {
		hours = fmt.Sprintf("%g hours of run time", limits.hours)
	}
	if limits.usd > 0 {
		cost = dollars(limits.usd)
	}
	return hours + " and " + cost
}

func budgetUsage(d WorkstreamData) string {
	hours := "run hours have not started accruing"
	if !d.Started.IsZero() {
		hours = fmt.Sprintf("%g run hours", d.RanHours)
	}
	return fmt.Sprintf("Recorded usage: %s, %s.", dollars(d.CostUSD), hours)
}

func (f *Factory) ratificationSpend(r *store.Reader, members []store.Subject) (string, error) {
	var projects []string
	var first budgetLimits
	same := true
	if len(members) == 0 {
		return "", nil
	}
	for i, m := range members {
		data, err := Workstream(m)
		if err != nil {
			return "", err
		}
		project, err := r.Subject(m.Project)
		if err != nil {
			return "", err
		}
		limits := f.effectiveBudget(data)
		if i == 0 {
			first = limits
		}
		same = same && limits == first
		projects = append(projects, fmt.Sprintf("%s: %s", project.Name, limits))
	}
	if same {
		return fmt.Sprintf("Ratifying gives each workstream %s.", first), nil
	}
	return "Ratifying gives these limits per project. " + strings.Join(projects, ". ") + ".", nil
}

func (f *Factory) refreshSpend(tx *store.Tx, open []store.Decision) error {
	for _, d := range open {
		if d.Kind != string(machine.ShedOutcome) && d.Kind != string(machine.Ratify) {
			continue
		}
		members, err := tx.Reader().Members(d.Workgroup)
		if err != nil {
			return err
		}
		spend, err := f.ratificationSpend(tx.Reader(), members)
		if err != nil {
			return err
		}
		if spend != d.Spend {
			d.Spend = spend
			if err := tx.SaveDecision(d); err != nil {
				return err
			}
		}
	}
	return nil
}

func (f *Factory) refreshGroupSpend(tx *store.Tx, group string) error {
	open, err := tx.Reader().OpenDecisionsOn(group)
	if err != nil {
		return err
	}
	return f.refreshSpend(tx, open)
}

// RefreshBudgetQuotes applies the configured defaults to pending quotes at startup.
func (f *Factory) RefreshBudgetQuotes(tx *store.Tx) error {
	open, err := tx.Reader().OpenDecisions()
	if err != nil {
		return err
	}
	return f.refreshSpend(tx, open)
}

type budgetEdit struct {
	usd, hours *float64
}

func (f *Factory) applyBudget(tx *store.Tx, w store.Subject, d WorkstreamData, edit budgetEdit) (budgetLimits, error) {
	if edit.usd != nil {
		d.BudgetUSD = *edit.usd
		d.UnlimitedUSD = d.Started.IsZero() && d.BudgetUSD == 0
	}
	if edit.hours != nil {
		d.BudgetHours = *edit.hours
		d.UnlimitedHours = d.Started.IsZero() && d.BudgetHours == 0
	}
	limits := f.effectiveBudget(d)
	switch {
	case limits.usd > 0 && limits.usd <= d.CostUSD:
		return limits, &core.Refused{Reason: fmt.Sprintf("workstream %s has already cost %s. Give a budget above that", w.ID, dollars(d.CostUSD))}
	case limits.hours > 0 && limits.hours <= d.RanHours:
		return limits, &core.Refused{Reason: fmt.Sprintf("sessions and operations on workstream %s have already run for %g hours. Give a budget above that", w.ID, d.RanHours)}
	}
	_, err := tx.SetData(w, d)
	return limits, err
}
