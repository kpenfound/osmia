package checkselect

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

// ListingQuery reads complete check coordinates without evaluating checks.
const ListingQuery = `query OsmiaChecks($root: String!) {
  currentWorkspace {
    checks: artifacts {
      modules { name description }
      definitions: dimensionDefinitions { identifier name kind }
      selection: filterUri(uri: $root) {
        items { path moduleName description dimensionKeys(all: true) { dimension key } }
      }
    }
  }
}`

// Descriptions holds the module and check text reported for each listed link.
type Descriptions map[string]description

type description struct {
	Module            string `json:"module,omitempty"`
	ModuleDescription string `json:"-"`
	Check             string `json:"check,omitempty"`
}

// List reads top-level CLI links or expanded check metadata. Expanded links
// retain their full path and every collection key, in parent-to-child order.
func (d Descriptions) List(ctx context.Context, all bool, roots []string, run func(context.Context, io.Writer, io.Writer, ...string) (int, error)) ([]string, error) {
	args := []string{"list", "checks", "--format=link"}
	if all {
		file, err := os.CreateTemp("", "osmia-check-list-*.graphql")
		if err != nil {
			return nil, err
		}
		defer os.Remove(file.Name())
		_, writeErr := file.WriteString(ListingQuery)
		closeErr := file.Close()
		if writeErr != nil {
			return nil, writeErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		root := "dag+check://"
		if len(roots) == 1 {
			root = roots[0]
		} else if len(roots) > 1 {
			return nil, fmt.Errorf("check listing accepts at most one root")
		}
		args = []string{"api", "query", "-M", "--doc", file.Name(), "--var", "root=" + root}
	}
	var stdout, stderr limitedListing
	exit, err := run(ctx, &stdout, &stderr, args...)
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("dagger list checks exited %d: %s", exit, strings.TrimSpace(stderr.String()+"\n"+stdout.String()))
	}
	if stdout.over || stderr.over {
		return nil, fmt.Errorf("dagger check listing exceeds %d bytes", listingLimit)
	}
	if !all {
		return distinct(Links(stdout.String())), nil
	}
	return d.MetadataLinks([]byte(stdout.String()))
}

const listingLimit = 16 << 20

type limitedListing struct {
	strings.Builder
	over bool
}

func (w *limitedListing) Write(p []byte) (int, error) {
	n := min(len(p), listingLimit-w.Len())
	w.Builder.Write(p[:n])
	w.over = w.over || n < len(p)
	return len(p), nil
}

// MetadataLinks builds lossless selectors from Dagger's check metadata.
// Static dimensions are carried by the full check path, never cut as levels.
func (d Descriptions) MetadataLinks(data []byte) ([]string, error) {
	var response struct {
		CurrentWorkspace *struct {
			Checks *struct {
				Modules     []struct{ Name, Description string }
				Definitions []struct{ Identifier, Name, Kind string }
				Selection   *struct {
					Items []struct {
						Path                    []string
						ModuleName, Description string
						DimensionKeys           []struct{ Dimension, Key string }
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, fmt.Errorf("decode Dagger check metadata: %w", err)
	}
	if response.CurrentWorkspace == nil || response.CurrentWorkspace.Checks == nil || response.CurrentWorkspace.Checks.Selection == nil || response.CurrentWorkspace.Checks.Selection.Items == nil {
		return nil, fmt.Errorf("dagger check metadata lacks items")
	}
	checks := response.CurrentWorkspace.Checks
	modules := map[string]string{}
	for _, module := range checks.Modules {
		modules[module.Name] = module.Description
	}
	names, counts := map[string]string{}, map[string]int{}
	for _, d := range checks.Definitions {
		counts[d.Name]++
	}
	for _, d := range checks.Definitions {
		if d.Kind != "COLLECTION" {
			continue
		}
		name := d.Identifier
		if d.Name != "" && counts[d.Name] == 1 {
			name = d.Name
		}
		names[d.Identifier] = name
	}
	var links []string
	for _, item := range checks.Selection.Items {
		if len(item.Path) == 0 || item.DimensionKeys == nil {
			return nil, fmt.Errorf("dagger check metadata lacks a path or coordinates")
		}
		path := make([]string, len(item.Path))
		for i, part := range item.Path {
			if part == "" || strings.Contains(part, "/") {
				return nil, fmt.Errorf("dagger check metadata has an invalid path segment %q", part)
			}
			path[i] = escapeCoordinate(part)
		}
		link := "dag+check://" + strings.Join(path, "/")
		var pairs []string
		for _, key := range item.DimensionKeys {
			if key.Dimension == "module" || key.Dimension == "name" || strings.HasPrefix(key.Dimension, "type:") {
				continue
			}
			name, ok := names[key.Dimension]
			if !ok {
				return nil, fmt.Errorf("dagger check metadata has unknown dimension %q", key.Dimension)
			}
			pairs = append(pairs, escapeCoordinate(name)+"="+escapeCoordinate(key.Key))
		}
		if len(pairs) > 0 {
			link += "?" + strings.Join(pairs, "&")
		}
		text := d[link]
		text.Module = cmp.Or(item.ModuleName, text.Module)
		text.ModuleDescription = cmp.Or(modules[text.Module], text.ModuleDescription)
		text.Check = cmp.Or(item.Description, text.Check)
		if text.ModuleDescription != "" || text.Check != "" {
			d[link] = text
		}
		links = append(links, link)
	}
	return distinct(links), nil
}

func escapeCoordinate(value string) string {
	return strings.NewReplacer("+", "%20", "%2F", "/").Replace(url.QueryEscape(value))
}

func (d Descriptions) covered(candidates []string) map[string][]string {
	members := make(map[string][]string)
	selectors := make([]*address, len(candidates))
	for i, link := range candidates {
		selectors[i] = parseAddress(link)
	}
	for listed := range d {
		item := parseAddress(listed)
		for i, selector := range selectors {
			link := candidates[i]
			if listed == link || !selector.opaque && selector.covers(item) {
				members[link] = append(members[link], listed)
			}
		}
	}
	return members
}

func (d Descriptions) attach(instructions map[string]any, links []string) {
	modules := map[string]string{}
	checks := map[string]description{}
	for _, link := range links {
		if text, ok := d[link]; ok {
			checks[link] = text
			if text.ModuleDescription != "" {
				modules[text.Module] = text.ModuleDescription
			}
		}
	}
	if len(checks) > 0 {
		instructions["descriptions"] = map[string]any{"modules": modules, "checks": checks}
	}
}
