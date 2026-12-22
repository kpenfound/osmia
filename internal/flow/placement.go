package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/machine"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *Factory) authorizedHosts(p ProjectData) map[string]config.BuilderHost {
	allowed := map[string]config.BuilderHost{}
	for name, h := range f.Config.BuilderHosts {
		if h.Upstream != "" && h.Upstream != p.Upstream {
			continue
		}
		if slices.Contains(p.BuilderHosts, h) || (p.BuilderHosts == nil && h.Upstream != "") {
			allowed[name] = h
		}
	}
	return allowed
}

func (f *Factory) inventoryTool(group store.Subject) turns.Tool {
	return turns.Tool{Name: "workers", Description: "List connected workers, advertised sandboxes, slots and permitted native builder environments for group projects. A declaration is not evidence of a successful run.", Schema: schema(""), Call: func(ctx context.Context, _ json.RawMessage) (string, error) {
		allowed := map[string]map[string]config.BuilderHost{}
		err := f.Store.View(ctx, func(r *store.Reader) error {
			members, err := r.Members(group.ID)
			if err != nil {
				return err
			}
			for _, ws := range members {
				_, p, err := f.Project(r, ws.Project)
				if err != nil {
					return err
				}
				allowed[ws.Project] = f.authorizedHosts(p)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		data, err := json.Marshal(map[string]any{"connected": f.Workers(), "authorized": allowed})
		return string(data), err
	}}
}

func (f *Factory) placementTool(group store.Subject, t store.Turn) turns.Tool {
	return turns.Tool{Name: "place_builder", Description: "Select an owner-authorized native environment by name for one unit's implementation sessions. An empty name restores ordinary placement. Never moves a running process. Record why the task needs this.", Schema: schema(`"unit":{"type":"string"},"name":{"type":"string"},"reason":{"type":"string"}`, "unit", "name", "reason"), Call: func(ctx context.Context, input json.RawMessage) (string, error) {
		var in struct {
			Unit, Reason string
			Name         *string
		}
		if json.Unmarshal(input, &in) != nil || in.Name == nil || strings.TrimSpace(in.Reason) == "" || len(in.Reason) > 2048 {
			return "", &core.Refused{Reason: "provide a unit ID, placement name and reason"}
		}
		err := f.Store.Update(ctx, func(tx *store.Tx) error {
			r := tx.Reader()
			if err := liveTurn(r, t); err != nil {
				return err
			}
			unit, err := f.inGroup(r, group, in.Unit)
			if err != nil || unit.Kind != "unit" || f.Core.Table.IsTerminal(machine.Kind(unit.Kind), machine.State(unit.State)) {
				return &core.Refused{Reason: "choose a live builder unit of this workgroup"}
			}
			_, project, err := f.Project(r, unit.Project)
			if err != nil {
				return err
			}
			host, ok := f.authorizedHosts(project)[*in.Name]
			if *in.Name != "" && !ok {
				return &core.Refused{Reason: "this placement is not authorized for this project"}
			}
			active, err := r.ActiveTurnsOn(unit.ID)
			if err != nil {
				return err
			}
			for _, a := range active {
				if a.Type == "implement" && a.State == store.TurnRunning {
					return &core.Refused{Reason: "the builder is running; ask it to yield with ask before changing its placement"}
				}
			}
			if _, _, err = f.saveWorkstream(tx, unit.Workstream, func(d *WorkstreamData) {
				if *in.Name == "" {
					delete(d.BuilderHosts, unit.ID)
					return
				}
				if d.BuilderHosts == nil {
					d.BuilderHosts = map[string]config.BuilderHost{}
				}
				d.BuilderHosts[unit.ID] = host
			}); err != nil {
				return err
			}
			body, _ := json.Marshal(host)
			return tx.Append(store.Event{Project: unit.Project, Subject: unit.ID, Workstream: unit.Workstream, Workgroup: group.ID, Actor: t.Role, Kind: "builder-placement", Body: body, Summary: fmt.Sprintf("Placement %q for %s: %s", *in.Name, unit.Name, in.Reason)})
		})
		return "Placement recorded for this unit.", err
	}}
}

// Placement returns the unit's requested host and whether it is still authorized.
func (f *Factory) Placement(r *store.Reader, t store.Turn) (config.BuilderHost, bool, error) {
	if !turns.BuilderPlacement(t.Type, t.Role) || t.Workstream == "" {
		return config.BuilderHost{}, true, nil
	}
	ws, err := r.Subject(t.Workstream)
	if err != nil {
		return config.BuilderHost{}, false, err
	}
	data, err := Workstream(ws)
	if err != nil {
		return config.BuilderHost{}, false, err
	}
	host, selected := data.BuilderHosts[t.Subject]
	if t.Type == "investigate" {
		var task investigation
		if err := json.Unmarshal(t.Assignment, &task); err != nil {
			return host, false, err
		}
		host, selected = task.Host, task.Host.Environment != ""
	}
	if !selected {
		return host, true, nil
	}
	_, project, err := f.Project(r, t.Project)
	if err != nil {
		return host, false, err
	}
	return host, slices.Contains(slices.Collect(maps.Values(f.authorizedHosts(project))), host), nil
}
