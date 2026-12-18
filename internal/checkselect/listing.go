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

const listingQuery = `query OsmiaChecks($root: String!) {
  currentWorkspace {
    checks: artifacts {
      modules { name description }
      definitions: dimensionDefinitions { identifier name kind }
      selection: filterUri(uri: $root) {
        items { path moduleName description dimensionKeys { dimension key } }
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

// Listing shares the engine's query and check descriptions across one selection.
type Listing struct {
	Descriptions
	query string
}

type listCommand func(context.Context, io.Writer, io.Writer, ...string) (int, error)

// List reads top-level CLI links or expanded check metadata. Expanded links
// retain their full path and every collection key, in parent-to-child order.
func (l *Listing) List(ctx context.Context, all bool, roots []string, run listCommand) ([]string, error) {
	if !all {
		output, err := run.output(ctx, "list", "checks", "--format=link")
		if err != nil {
			return nil, err
		}
		return distinct(Links(output)), nil
	}
	root := "dag+check://"
	if len(roots) == 1 {
		root = roots[0]
	} else if len(roots) > 1 {
		return nil, fmt.Errorf("check listing accepts at most one root")
	}
	if l.query == "" {
		query, err := run.coordinateQuery(ctx)
		if err != nil {
			return nil, err
		}
		l.query = query
		l.Descriptions = Descriptions{}
	}
	output, err := run.graphql(ctx, l.query, "--var", "root="+root)
	if err != nil {
		return nil, err
	}
	return l.MetadataLinks([]byte(output))
}

func (run listCommand) coordinateQuery(ctx context.Context) (string, error) {
	output, err := run.graphql(ctx, `{ artifact: __type(name: "Artifact") { fields { name args { name } } } }`)
	if err != nil {
		return "", err
	}
	var schema struct {
		Artifact struct {
			Fields []struct {
				Name string
				Args []struct{ Name string }
			}
		}
	}
	if err := json.Unmarshal([]byte(output), &schema); err != nil {
		return "", fmt.Errorf("decode Dagger artifact schema: %w", err)
	}
	for _, field := range schema.Artifact.Fields {
		if field.Name != "dimensionKeys" {
			continue
		}
		for _, arg := range field.Args {
			if arg.Name == "all" {
				return strings.Replace(listingQuery, "dimensionKeys", "dimensionKeys(all: true)", 1), nil
			}
		}
		return listingQuery, nil
	}
	return "", fmt.Errorf("missing dimensionKeys in Dagger artifact schema")
}

func (run listCommand) graphql(ctx context.Context, query string, args ...string) (string, error) {
	file, err := os.CreateTemp("", "osmia-check-list-*.graphql")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(query)
	closeErr := file.Close()
	if writeErr != nil {
		return "", writeErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return run.output(ctx, append([]string{"api", "query", "-M", "--doc", file.Name()}, args...)...)
}

func (run listCommand) output(ctx context.Context, args ...string) (string, error) {
	var stdout, stderr limitedListing
	exit, err := run(ctx, &stdout, &stderr, args...)
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", fmt.Errorf("dagger %s exited %d: %s", strings.Join(args[:2], " "), exit, strings.TrimSpace(stderr.String()+"\n"+stdout.String()))
	}
	if stdout.over || stderr.over {
		return "", fmt.Errorf("dagger check listing exceeds %d bytes", listingLimit)
	}
	return stdout.String(), nil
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
