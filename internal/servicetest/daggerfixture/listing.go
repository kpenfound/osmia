package daggerfixture

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kpenfound/osmia/internal/checkselect"
)

// ListingArgs validates the metadata query and returns its equivalent listing
// selector for test doubles that script expanded and scoped membership.
func ListingArgs(args []string) ([]string, bool) {
	if len(args) != 7 || strings.Join(args[:4], " ") != "api query -M --doc" || args[5] != "--var" || !strings.HasPrefix(args[6], "root=") {
		return args, false
	}
	query, err := os.ReadFile(args[4])
	if err != nil || string(query) != checkselect.ListingQuery {
		return args, false
	}
	root := strings.TrimPrefix(args[6], "root=")
	listed := []string{"list", "checks", "--all", "--format=link"}
	if root != "dag+check://" {
		listed = append(listed, root)
	}
	return listed, true
}

// MetadataJSON supplies full coordinates for the fixture's path selectors.
func MetadataJSON(links []string) string {
	type coordinate struct{ Dimension, Key string }
	type item struct {
		Path          []string
		DimensionKeys []coordinate
	}
	items := []item{}
	definitions := []map[string]string{}
	seen := map[string]bool{}
	for _, link := range links {
		path, query, _ := strings.Cut(strings.TrimPrefix(link, "dag+check://"), "?")
		row := item{Path: strings.Split(path, "/"), DimensionKeys: []coordinate{}}
		for pair := range strings.SplitSeq(query, "&") {
			if pair == "" {
				continue
			}
			key, value, _ := strings.Cut(pair, "=")
			if key == "check" {
				panic(fmt.Sprintf("metadata fixture requires a full path: %s", link))
			}
			row.DimensionKeys = append(row.DimensionKeys, coordinate{key, value})
			if !seen[key] {
				definitions = append(definitions, map[string]string{"identifier": key, "name": key, "kind": "COLLECTION"})
				seen[key] = true
			}
		}
		items = append(items, row)
	}
	data, _ := json.Marshal(map[string]any{"currentWorkspace": map[string]any{"checks": map[string]any{"definitions": definitions, "selection": map[string]any{"items": items}}}})
	return string(data)
}
